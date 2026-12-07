package runner

import (
	"context"
	"errors"
	"fmt"

	hatua "hatua.dev/go"
)

// Errors Resume reports before it runs anything.
var (
	// ErrNoStoreToResume reports a Resume on an Engine built without
	// WithStore: there is no Run State to carry on from.
	ErrNoStoreToResume = errors.New("runner: no store to resume a run from")
	// ErrRunFinished reports a Resume of a run whose Run State is marked
	// finished: it succeeded, and running any of it again would repeat what it
	// already did.
	ErrRunFinished = errors.New("runner: run has finished")
	// ErrRunIDMismatch reports a Resume whose Session loaded a Run State
	// naming a run other than the one it was started on. Every
	// *RunIDMismatchError matches it with errors.Is.
	ErrRunIDMismatch = errors.New("runner: run state names another run")
)

// Resume carries on the run runID of def from the Run State its last Commit
// stored, on the Engine's Store: the run a failure, a cancellation, a lost
// Execution Session or a crashed worker stopped. It executes at least once
// every Step whose success was not committed, and never one whose success
// was.
//
// Before any Step runs, Resume refuses the run, returning a zero Result and an
// error, when:
//
//   - runID is empty: ErrNoRunID;
//   - the Engine has no Store: ErrNoStoreToResume;
//   - the Store refuses to start an Execution Session on runID — another
//     Session holds it: ErrSessionHeld;
//   - no Run State is stored for runID: ErrNoRunState;
//   - the Run State the Session loaded names a run other than runID:
//     *RunIDMismatchError;
//   - def's id or version is not the one the Run State names:
//     *VersionMismatchError;
//   - the Run State is marked finished: ErrRunFinished;
//   - def is refused as Run refuses it: *InvalidDefinitionError,
//     *UnsupportedStepError, *MissingHandlersError or *UnsafeIDError.
//
// A Session started for a run Resume refuses is closed again before it
// returns.
//
// The resumed run reads the Trigger, its payload, the Run Context and the
// run's instant from the Run State, never from the Engine's clock, and the
// variables of the root Board and of each Block call in progress as the last
// Commit left them. A variable a failed `core.try` attempt wrote after that
// Commit is not among them: what was not committed did not happen.
//
// It then walks def from the root Board as Run does, by Path:
//
//   - a Step whose success the Run State holds is not run: the output it
//     recorded is replayed into the Scope, and a container or Block call so
//     held is skipped whole;
//   - a condition `core.fork` that chose a Branch takes it again;
//   - a `core.repeat` or `core.for_each` in progress continues at the pass it
//     stored, a `core.for_each` over the list it stored, and a `core.repeat`
//     counting the passes it already ran against its ceiling;
//   - a `core.try` whose handler had started runs its handler again with the
//     failure it caught, never its body; any other `core.try` in progress
//     runs its body from its first attempt, with a fresh budget of
//     `attempts`;
//   - a Block call in progress is re-entered with the params and variables it
//     stored.
//
// The Step that was running when the run stopped runs again: its Handler's
// context carries the same idempotency key, an attempt number one higher than
// the last one started, and the Checkpoint it saved. Every commit point of
// Run applies, each Commit one Version above the one Resume loaded and each
// journal entry numbered on from the stored JournalSeq, and the run ends,
// returns and reports its error exactly as Run does.
//
// The resumed run's Workflow Execution is built afresh, and emitted through
// WithRecorder as it changes, as a fresh run's is: it starts when Resume
// does, and holds what this walk did. A Step it replayed is marked succeeded
// with the output it recorded, and no resolved input; the Steps inside a
// container it skipped whole, which the Run State no longer holds, are
// skipped; a loop lists the passes this walk ran, each under its own index.
// Result.Steps lists replayed Steps as completed, where the walk reached them.
func (e *Engine) Resume(ctx context.Context, def hatua.Definition, runID string) (Result, error) {
	if runID == "" {
		return Result{}, ErrNoRunID
	}
	if e.store == nil {
		return Result{}, ErrNoStoreToResume
	}
	session, err := e.store.StartSession(ctx, runID, e.sessionTTL)
	if err != nil {
		return Result{}, fmt.Errorf("runner: resume run %q: start execution session: %w", runID, err)
	}
	state, handlers, err := e.resumable(ctx, session, def, runID)
	if err != nil {
		closeSession(ctx, session, e.sessionTTL)
		return Result{}, err
	}

	in := RunInput{RunID: runID, Trigger: state.Trigger, Payload: state.Payload, Run: state.Run, Now: state.Now}
	scope := newScope(e.functions)
	scope.SetTrigger(in.Trigger, in.Payload)
	scope.SetRun(in.Run)
	scope.SetNow(in.Now)
	for key, value := range state.Vars {
		scope.SetVar(key, value)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	persist := resumedPersister(e, state, session, scope, cancel)
	release := releaseSession(ctx, session, e.sessionTTL, keepAlive(ctx, e.sessionClock, session, e.sessionTTL, func(err error) { _ = persist.lose(err) }))
	defer release()
	return e.walk(ctx, def, in, handlers, scope, persist, release)
}

// resumable loads the Run State of runID through session and checks def may
// carry it on, returning the Handlers check looked up for def.
func (e *Engine) resumable(ctx context.Context, session Session, def hatua.Definition, runID string) (RunState, map[string]Handler, error) {
	state, err := session.Load(ctx)
	if err != nil {
		return RunState{}, nil, fmt.Errorf("runner: resume run %q: load run state: %w", runID, err)
	}
	if state.RunID != runID {
		return RunState{}, nil, &RunIDMismatchError{RunID: runID, Stored: state.RunID}
	}
	stored := hatua.WorkflowRef{ID: state.WorkflowID, Version: state.WorkflowVersion}
	given := hatua.WorkflowRef{ID: def.ID, Version: def.Version}
	if stored != given {
		return RunState{}, nil, &VersionMismatchError{RunID: runID, Stored: stored, Given: given}
	}
	if state.Status != "" {
		return RunState{}, nil, fmt.Errorf("%w: run %q %s", ErrRunFinished, runID, state.Status)
	}
	handlers, err := e.check(def)
	if err != nil {
		return RunState{}, nil, err
	}
	return state, handlers, nil
}

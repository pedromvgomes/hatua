package runner

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"

	hatua "hatua.dev/go"
)

// Errors a resume reports before it runs anything.
var (
	// ErrNoStoreToResume reports a resume on an engine built without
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
	// ErrInvalidRunState reports a Resume whose Session loaded a Run State
	// holding no definition or a value no walk can continue from, or a
	// definition this worker's SDK does not load (see
	// InvalidRunStateError.WorkerDependent). Every *InvalidRunStateError
	// matches it with errors.Is.
	ErrInvalidRunState = errors.New("runner: run state is invalid")
	// ErrUnresumableBranch reports a Resume of a run stopped inside a
	// concurrent fork whose Branch holds progress Resume cannot re-derive.
	// Every *UnresumableBranchError matches it with errors.Is.
	ErrUnresumableBranch = errors.New("runner: branch of a concurrent fork cannot be resumed")
)

// UnresumableBranchError reports a Resume of a run stopped inside the
// concurrent fork at Fork, one of whose Branches holds the Step at Path, a
// container or a Block call whose writes to variables a re-walk cannot
// re-derive (see resume). Nothing of the run is executed, and every
// resume of the same Run State is refused alike. It matches
// ErrUnresumableBranch with errors.Is.
type UnresumableBranchError struct {
	RunID string
	// Fork is the Path of the concurrent fork, and Path that of the Step in
	// one of its Branches, Use its verb.
	Fork Path
	Path Path
	Use  string
}

// Error names the run, the fork and the Step.
func (e *UnresumableBranchError) Error() string {
	return fmt.Sprintf("runner: resume run %q: step %q (%s) in a branch of concurrent fork %q has progress whose variable writes cannot be re-derived", e.RunID, e.Path, e.Use, e.Fork)
}

// Unwrap exposes ErrUnresumableBranch.
func (e *UnresumableBranchError) Unwrap() error { return ErrUnresumableBranch }

// errRunStopped reports a resume, from a worker that took the run off the
// queue, of a run whose Schedule is stopped: it failed or succeeded between
// the Due call that listed it and the worker taking its Session. Only
// Runner.Resume puts a failed run back on the queue.
var errRunStopped = errors.New("runner: run has stopped")

// resume carries on the run runID from the Run State its last Commit stored,
// on the Runner's Store: the run a failure, a cancellation, a lost Execution
// Session or a crashed worker stopped. It executes the Workflow Definition the
// Run State holds, the one the run started with, so no resume meets another,
// each of its secret fields opened through the Runner's Sealer.
// It executes at least once every Step whose success was not committed, and
// never one whose success was.
//
// Before any Step runs, Resume refuses the run, returning a zero Result and an
// error, when:
//
//   - runID is empty: ErrNoRunID;
//   - the Runner has no Store: ErrNoStoreToResume;
//   - the Store refuses to start an Execution Session on runID — another
//     Session holds it: ErrSessionHeld;
//   - no Run State is stored for runID: ErrNoRunState;
//   - the Run State the Session loaded names a run other than runID:
//     *RunIDMismatchError;
//   - the Run State is marked finished: ErrRunFinished;
//   - the Run State holds no definition, or one hatua.LoadDefinition refuses:
//     *InvalidRunStateError, with WorkerDependent set for the latter;
//   - a `kind: secret` field of the definition holds a non-blank value the
//     Runner's Sealer cannot open — one sealed for another run or field, or
//     under a key it does not hold, or any value on a Runner given no
//     Sealer: *SecretFieldError matching ErrSecretUnopenable;
//   - the Run State holds a `core.repeat` or `core.for_each` whose Next pass
//     is below 0, or a `core.for_each` of def whose Next pass is past the end
//     of the list it stored: *InvalidRunStateError;
//   - the definition is refused as Run refuses it: *InvalidDefinitionError,
//     *UnsupportedStepError, *MissingHandlersError
//     or *UnsafeIDError, except that a diagnostic about a schedule Trigger's
//     cron or time zone refuses no resume;
//   - a Branch of a concurrent fork in progress holds progress whose writes
//     to variables cannot be re-derived: *UnresumableBranchError (see
//     "What is resumable" below).
//
// A Session started for a run Resume refuses is closed again before it
// returns. When the refusal is of the Run State itself — an
// *InvalidRunStateError for a Run State holding no definition or invalid loop
// progress, or an *UnresumableBranchError, which no worker resumes any
// better — Resume first commits the Run State as loaded with the Schedule
// failed, so the run stops being due. When that Commit fails the run is still
// due, and the error joins the refusal with the failed stop, so a Host tells a
// run that has stopped from one the next resume will refuse again. Any other refusal leaves the Schedule as
// it was: a run refused for a Sealer without the key, for a definition this
// worker's SDK does not load (an *InvalidRunStateError with WorkerDependent
// set), or for a definition this worker's Handlers and manifests do not
// satisfy, stays due, and a Host's
// scheduler must back off from it itself or leave it to a worker that can carry
// it on. The engine never stops such a run: one whose stored definition no
// worker loads, damaged bytes or every worker on a stricter SDK, stays due
// indefinitely and, since its Schedule never changes, comes first in every Due
// batch. A Host's scheduler backs off from a run it keeps failing to resume,
// and expires (marks failed in its own Store) one it judges no worker will ever
// carry on, recognisable by an *InvalidRunStateError with WorkerDependent set.
//
// The resumed run reads the Trigger, its payload, the Run Context and the
// run's instant from the Run State, never from the Runner's clock, and the
// variables of the root Board, of each Block call in progress and of the
// running Branch of each fork with `concurrent: false` as the last Commit left
// them. A variable a failed `core.try` attempt wrote after that Commit is not
// among them: what was not committed did not happen.
//
// It then walks the definition from the root Board as Run does, by Path:
//
//   - a Step whose success the Run State holds is not run: the output it
//     recorded is replayed into the Scope, and a container or Block call so
//     held is skipped whole;
//   - a `core.fork` with `concurrent: false` in progress runs the Branches it
//     selected, evaluating no `when`, from the first that had not finished,
//     each finished one's writes already in the Board's variables and its
//     Steps' accounts already in the record;
//   - a concurrent `core.fork` in progress runs every Branch it selected,
//     evaluating no `when`, each from the Board's variables as the fork
//     started, finished Branches included. Within a Branch a Step whose
//     success the Run State holds is replayed as above, except a
//     `core.set_var`, which writes its variable again: it records no output,
//     and its Branch's stored variables do not say which of its writes
//     committed. The Branch's variables come out as an uninterrupted run's
//     whenever every `core.set_var` in it resolves to the same value from the
//     fork's starting variables and the outputs replayed before it — true
//     unless it calls an impure function;
//   - a `core.repeat` or `core.for_each` in progress continues at the pass it
//     stored, a `core.for_each` over the list it stored, and a `core.repeat`
//     counting the passes it already ran against its ceiling. The record
//     lists the passes it completed before the resume as succeeded, with no
//     duration and none of their body's accounts: the Run State keeps only
//     their count;
//   - a `core.try` whose handler had started runs its handler again with the
//     failure it caught, never its body, the record holding the body's
//     accounts as its last attempt left them; any other `core.try` in progress
//     runs its body from its first attempt, with a fresh budget of
//     `attempts`;
//   - a Block call in progress is re-entered with the params and variables it
//     stored;
//   - a `core.wait` or `core.signal` that parked the run reads its wake time,
//     deadline and Signal name as stored: it completes, consuming the Signal,
//     or fails with a *SignalTimeoutError, or parks the run again on the same
//     condition when neither holds yet.
//
// What is resumable inside a concurrent fork's Branch is what a re-walk from
// the fork's starting variables re-derives. By the construct the Run State
// holds progress at, or beneath:
//
//   - a Host Step, `core.map` or Block call that completed: resumable, its
//     output replayed;
//   - a `core.set_var`: resumable, written again;
//   - a `core.repeat`, `core.for_each`, `core.try` or nested `core.fork`
//     holding no `core.set_var`, and a Block call in progress whose Block
//     holds none: resumable as anywhere else, since none writes the Branch's
//     variables;
//   - a `core.repeat` or `core.for_each` holding a `core.set_var`: refused,
//     since the passes already run are not run again and their writes are
//     committed nowhere else;
//   - a `core.try` holding one: refused, since a failed attempt's writes stay
//     in an uninterrupted run's variables while its outputs are dropped, and
//     a handling or completed try runs no body again;
//   - a nested `core.fork` holding one: refused, since a finished nested
//     Branch's writes are merged nowhere a re-walk replays;
//   - a Block call in progress whose Block holds one: refused, since the
//     Block's stored variables are no more a record of which writes committed
//     than the Branch's are.
//
// Each refusal is an *UnresumableBranchError, returned before any Step runs.
//
// The Step that was running when the run stopped runs again: its Handler's
// context carries the same idempotency key, an attempt number one higher than
// the last one started, and the Checkpoint it saved. Every commit point of
// Run applies, each Commit one Version above the one Resume loaded and each
// journal entry numbered on from the stored JournalSeq, and the run ends,
// returns and reports its error exactly as Run does.
//
// The resumed run's Workflow Execution is continuous with the one the run
// emitted before it stopped, and emitted through WithRecorder as it changes:
// it starts when the run started, and a Step whose success the Run State
// holds keeps the account it was given as it succeeded — its resolved input,
// its output, how long it ran, and for a container its children's and, for a
// loop, its passes' index, status and duration but not their body's accounts —
// as does each Step listed flat after it. A container in progress
// is restarted in the record as the walk re-enters it, keeping what it
// recorded at its last commit point but for a loop's completed passes, which
// keep only their count. A resumed run's record is the one an uninterrupted
// run gives, except that a loop the run stopped inside lists the passes it
// completed before the resume with no duration and none of their body's
// accounts, and that a container in progress at the resume (a fork, a try or a
// loop) reports its duration from the resume, not from its original start.
// Result.Steps lists replayed Steps as
// completed, where the walk reached them.
//
// When due is set resume is a worker's resume of a run Due listed, and it
// refuses with errRunStopped, before any Step runs, a run whose Schedule the
// Session loaded is neither ScheduleQueued nor ScheduleRunning, nor
// ScheduleParked with its condition met, the Schedules Store.Due lists.
// Without that, a worker holding a stale Due result walks a failed run, or a
// parked one not yet due, since such a run's Run State is unfinished.
//
// running, when set, is called while the Session is held: with the run's
// persister once the run is committed running, before any Step runs, or with
// nil once stopUnresumable has committed a refused run failed.
func (e *engine) resume(ctx context.Context, runID string, due bool, running func(*persister)) (Result, error) {
	if runID == "" {
		return Result{}, ErrNoRunID
	}
	if e.store == nil {
		return Result{}, ErrNoStoreToResume
	}
	ctx, end := enterRun(ctx, runID)
	defer end()
	// A StartSession that stalls until ctx ends would hold a worker's slot for
	// as long as Serve runs, so the call is bounded by a Session ttl, as Due is.
	// The bound covers taking the Session alone: the Session lives on its own
	// ttl and renewals once StartSession returns.
	startCtx, cancelStart := context.WithTimeout(ctx, e.sessionTTL)
	session, err := e.store.StartSession(startCtx, runID, e.sessionTTL)
	cancelStart()
	if err != nil {
		return Result{}, fmt.Errorf("runner: resume run %q: start execution session: %w", runID, err)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The keepalive starts as the Session does: loading the Run State and
	// opening its secrets, through a Sealer that may reach a key service, can
	// outlast the ttl, and without renewals the schedule commit then fails on a
	// lapsed Session and no resume ever runs a Step. A loss before the
	// persister exists is raised through loser, which shares the persister's
	// owner, so the walk ends on it as its own lost Session. walk takes the
	// keepalive over; every refusal below stops it before the Session closes.
	owner := &runOwner{runID: runID}
	loser := &persister{runID: runID, cancel: cancel, owner: owner}
	stop := keepAlive(ctx, e.sessionClock, session, e.sessionTTL, func(err error) { _ = loser.lose(err) })
	handed := false
	defer func() {
		if !handed {
			stop()
			closeSession(ctx, session, e.sessionTTL)
		}
	}()
	state, def, handlers, err := e.resumable(ctx, session, runID, due, running)
	if err != nil {
		return Result{}, err
	}
	setWorkflow(ctx, def)

	in := RunInput{RunID: runID, Trigger: state.Trigger, Payload: state.Payload, Run: state.Run, Now: state.Now}
	triggerKey.Set(ctx, in.Trigger)
	scope := newScope(e.functions)
	scope.SetTrigger(in.Trigger, in.Payload)
	scope.SetRun(in.Run)
	scope.SetNow(in.Now)
	for key, value := range state.Vars {
		scope.SetVar(key, value)
	}

	// Submit creates the Run State with no StartedAt and the first walk's
	// schedule commit stamps it, so a Run State without one is one no walk has
	// begun, however often Runner.Resume queued it meanwhile. The record's
	// duration leaves out the time the run waited in the queue.
	resumed := !state.StartedAt.IsZero()
	if !resumed {
		state.StartedAt = e.clock()
	}
	persist := resumedPersister(e, state, session, scope, cancel)
	persist.owner = owner
	if err := persist.write(ctx); err != nil {
		return Result{}, fmt.Errorf("runner: resume run %q: schedule run: %w", runID, err)
	}
	if running != nil {
		running(persist)
	}
	handed = true
	return e.walk(ctx, def, in, handlers, scope, persist, resumed, stop)
}

// stopUnresumable commits state as it was loaded, one Version higher, with the
// Schedule ScheduleFailed, so a run no resume can carry on stops being due, and
// returns refusal joined with the Commit's error, if any. It is called for a
// refusal every resume of the Run State meets alike, whichever worker takes it:
// a Run State holding no definition, loop progress no walk can continue from,
// or a Branch whose writes cannot be re-derived. A refusal that depends on the
// worker — a Sealer without the key, a definition its SDK does not load, a
// definition its Handlers and manifests do not satisfy — leaves the run to a
// worker that can carry it on. Without the Commit the run stays running, comes
// back from every Store.Due call and crowds healthy runs out of its batches; a
// Commit that fails leaves it so, as a refusal that commits nothing does.
//
// The refusal comes back wrapped in a *stoppedRefusal when the Commit
// succeeded, so a caller can tell a run it stopped, which no later poll lists,
// from one that stays due. running, when set, is called with nil once the
// Commit succeeded, while session is still held.
func (e *engine) stopUnresumable(ctx context.Context, session Session, state RunState, refusal error, running func(*persister)) error {
	commitCtx, cancel := detached(ctx, e.sessionTTL)
	defer cancel()
	expected := state.Version
	state.Version++
	if err := session.Commit(commitCtx, expected, state, Change{Schedule: ScheduleFailed}, nil); err != nil {
		return errors.Join(refusal, fmt.Errorf("runner: resume run %q: stop schedule: %w", state.RunID, err))
	}
	if running != nil {
		running(nil)
	}
	return &stoppedRefusal{err: refusal}
}

// stoppedRefusal is a refusal of a resume whose run stopUnresumable committed
// failed. It unwraps to the refusal.
type stoppedRefusal struct{ err error }

func (s *stoppedRefusal) Error() string { return s.err.Error() }
func (s *stoppedRefusal) Unwrap() error { return s.err }

// resumable loads the Run State of runID through session, and the definition
// it holds, and checks the run may be carried on, returning the Handlers
// check looked up for the definition. A refusal no worker can get past stops
// the run's schedule through stopUnresumable before it is returned. When due
// is set, a run whose Schedule is neither queued nor running is refused with
// errRunStopped. running is handed to stopUnresumable.
func (e *engine) resumable(ctx context.Context, session Session, runID string, due bool, running func(*persister)) (RunState, hatua.Definition, map[string]Handler, error) {
	state, schedule, err := session.Load(ctx)
	if err != nil {
		return RunState{}, hatua.Definition{}, nil, fmt.Errorf("runner: resume run %q: load run state: %w", runID, err)
	}
	if state.RunID != runID {
		return RunState{}, hatua.Definition{}, nil, &RunIDMismatchError{RunID: runID, Stored: state.RunID}
	}
	if state.Status != "" {
		return RunState{}, hatua.Definition{}, nil, fmt.Errorf("%w: run %q %s", ErrRunFinished, runID, state.Status)
	}
	if due {
		ready, err := e.dueSchedule(ctx, session, state, schedule)
		if err != nil {
			return RunState{}, hatua.Definition{}, nil, fmt.Errorf("runner: resume run %q: %w", runID, err)
		}
		if !ready {
			return RunState{}, hatua.Definition{}, nil, fmt.Errorf("%w: run %q %s", errRunStopped, runID, schedule)
		}
	}
	def, err := snapshot(runID, state.Definition)
	if err != nil {
		// Only an empty definition fails alike on every worker: whether one
		// loads depends on the worker's SDK, so no state comes back for it and
		// the run is left to a worker that can open it.
		if state.Definition == "" {
			return RunState{}, hatua.Definition{}, nil, e.stopUnresumable(ctx, session, state, err, running)
		}
		return RunState{}, hatua.Definition{}, nil, err
	}
	if def, err = openSecrets(ctx, def, e.byUse, runID, e.secretSealer()); err != nil {
		return RunState{}, hatua.Definition{}, nil, fmt.Errorf("runner: resume run %q: %w", runID, err)
	}
	if err := validLoops(def, runID, state.Loops); err != nil {
		return RunState{}, hatua.Definition{}, nil, e.stopUnresumable(ctx, session, state, err, running)
	}
	handlers, err := e.check(def, true)
	if err != nil {
		return RunState{}, hatua.Definition{}, nil, err
	}
	if err := rederivable(def, runID, state); err != nil {
		return RunState{}, hatua.Definition{}, nil, e.stopUnresumable(ctx, session, state, err, running)
	}
	return state, def, handlers, nil
}

// dueSchedule reports whether a run Store.Due may list is due as the Session
// loaded it: queued or running, or parked with a wake time not after the
// Runner's clock or a Signal in its inbox that a parked Step waits for. A
// stale Due result names a parked run whose condition has not come as readily
// as a failed one.
//
// A wake time that has passed answers without reading the inbox, so a timed
// wait does not depend on the Store's Inbox. The read it falls back to is
// bounded by a Session ttl: one that stalls until ctx ends would hold a
// worker's slot and a renewable Session for as long as Serve runs.
func (e *engine) dueSchedule(ctx context.Context, session Session, state RunState, schedule Schedule) (bool, error) {
	switch schedule {
	case ScheduleQueued, ScheduleRunning:
		return true, nil
	case ScheduleParked:
		now := e.wakeClock()
		for _, wait := range state.Waits {
			if !wait.Wake.IsZero() && !wait.Wake.After(now) {
				return true, nil
			}
		}
		inboxCtx, cancel := context.WithTimeout(ctx, e.sessionTTL)
		inbox, err := session.Inbox(inboxCtx)
		cancel()
		if err != nil {
			return false, fmt.Errorf("read inbox: %w", err)
		}
		for _, wait := range state.Waits {
			if (Park{Wake: wait.Wake, Signal: wait.Signal}).ready(now, inbox) {
				return true, nil
			}
		}
	}
	return false, nil
}

// snapshot loads source, the definition a Run State holds, refusing with an
// *InvalidRunStateError a Run State holding none or one the SDK refuses.
func snapshot(runID, source string) (hatua.Definition, error) {
	invalid := &InvalidRunStateError{RunID: runID, Field: "definition"}
	if source == "" {
		invalid.Reason = "is empty: there is no definition to resume"
		return hatua.Definition{}, invalid
	}
	def, err := hatua.LoadDefinition([]byte(source))
	if err != nil {
		invalid.Reason = fmt.Sprintf("does not load: %v", err)
		invalid.WorkerDependent = true
		return hatua.Definition{}, invalid
	}
	return *def, nil
}

// rederivable refuses, with an *UnresumableBranchError, a Run State holding
// progress inside a concurrent fork's Branch that a re-walk from the fork's
// Base cannot re-derive the variables of. A Branch's `core.set_var` writes are
// re-derived by executing each again, which reaches only the ones the re-walk
// passes: a container or a Block call the Run State holds progress at or
// beneath is skipped whole, or re-entered past what it already ran.
//
// So a Step in such a Branch, at or above a position the Run State holds an
// entry for, is refused when it is
//
//   - a container — `core.repeat`, `core.for_each`, `core.try` or a nested
//     `core.fork` — holding a `core.set_var` in any of its regions: a pass
//     already run, a failed attempt, a body behind a handler or the merged
//     writes of a finished nested Branch are committed nowhere a re-walk reads;
//   - a Block call in progress whose Block holds a `core.set_var`: its
//     variables are a snapshot a sibling's commit may take between a write and
//     the commit of its success, as a Branch's are.
//
// A `core.try` the Run State holds only its budget for is no such position: a
// re-walk runs its body from the first attempt against that budget, which
// re-derives every write. A try is held of its own once it is handling or
// past its first attempt, and otherwise only through what is held beneath it.
//
// A container holding no `core.set_var`, and a Block call that has completed,
// writes none of the Branch's variables, and is resumed as anywhere else.
// Forks and positions are checked in order, outermost Step first, so the same
// Run State is always refused with the same error.
func rederivable(def hatua.Definition, runID string, state RunState) error {
	var forks []Path
	for path, fork := range state.Forks {
		if fork.Concurrent {
			forks = append(forks, path)
		}
	}
	if len(forks) == 0 {
		return nil
	}
	steps := map[string]hatua.Step{}
	hatua.WalkDocument(def, func(ref hatua.StepRef, step hatua.Step) {
		steps[hatua.StepKey(ref.Board, ref.ID)] = step
	})
	held := map[Path]struct{}{}
	for _, keys := range []iter.Seq[Path]{
		maps.Keys(state.Outputs), maps.Keys(state.Forks), maps.Keys(state.Loops),
		maps.Keys(state.Frames), maps.Keys(state.Attempts),
	} {
		for path := range keys {
			held[path] = struct{}{}
		}
	}
	for path, try := range state.Tries {
		if try.Handling || try.Attempt > 1 {
			held[path] = struct{}{}
		}
	}
	positions := slices.Sorted(maps.Keys(held))
	slices.Sort(forks)
	for _, fork := range forks {
		for _, position := range positions {
			// The Paths from the fork down to position, outermost first; only
			// those naming a Step are looked at below, so the Path of a loop's
			// pass, which names none, is passed over.
			var chain []Path
			for at := position; at.within(fork); at = at.parent() {
				chain = append(chain, at)
			}
			slices.Reverse(chain)
			for _, at := range chain {
				step, ok := steps[at.key()]
				if !ok {
					continue
				}
				var unresumable bool
				if blockID, call := hatua.BlockIDOf(step.Use); call {
					_, inProgress := state.Frames[at]
					block := hatua.BlockOf(def, blockID)
					unresumable = inProgress && block != nil && setsVar(block.Steps)
				} else {
					unresumable = holdsSteps(step) && setsVar([]hatua.Step{step})
				}
				if unresumable {
					return &UnresumableBranchError{RunID: runID, Fork: fork, Path: at, Use: step.Use}
				}
			}
		}
	}
	return nil
}

// setsVar reports whether steps, or a region of any of them at any depth,
// holds a `core.set_var`. A Block call's Block is not looked into: it writes
// the Block's own variables.
func setsVar(steps []hatua.Step) bool {
	found := false
	hatua.WalkSteps(steps, func(step hatua.Step) {
		found = found || step.Use == hatua.SetVarVerb
	})
	return found
}

// maxRestoredPasses is the most passes a completed `core.repeat` is restored
// with. A completed repeat restores one pass record per stored pass whatever the
// ceiling is now, so without a bound a Store returning a huge Next makes every
// resume of the run allocate until it runs out of memory. It sits far above
// DefaultRepeatCeiling, and NewRunner refuses a ceiling above it, so no Runner
// completes a repeat that this refuses to resume.
const maxRestoredPasses = 1 << 20

// validLoops refuses, with an *InvalidRunStateError, loop progress the walk
// cannot continue from: a Next pass below 0, a `core.for_each`'s past the end
// of the list it stored, or a completed `core.repeat`'s above
// maxRestoredPasses. A `core.for_each` indexes its list by Next, so without
// this a Store returning a negative one panics the walk, and every later resume
// of the run panics alike. A running `core.repeat` is not held to the ceiling:
// a Next at or above a lowered ceiling is left for the walk to fail as a
// RepeatCeilingError, and it restores at most the ceiling's passes. A loop's
// verb is told by def, not by its stored Items: a list stored empty
// round-trips through encoding/json as none at all. Paths are checked in
// order, so the same Run State is always refused with the same error.
func validLoops(def hatua.Definition, runID string, loops map[Path]LoopState) error {
	if len(loops) == 0 {
		return nil
	}
	verbs := map[string]string{}
	hatua.WalkDocument(def, func(ref hatua.StepRef, step hatua.Step) {
		verbs[hatua.StepKey(ref.Board, ref.ID)] = step.Use
	})
	for _, path := range slices.Sorted(maps.Keys(loops)) {
		loop := loops[path]
		invalid := &InvalidRunStateError{RunID: runID, Path: path, Field: "loops.next", Value: loop.Next}
		switch {
		case loop.Next < 0:
			invalid.Reason = "is below 0"
			return invalid
		case verbs[path.key()] == hatua.ForEachVerb && loop.Next > len(loop.Items):
			invalid.Reason = fmt.Sprintf("is past the end of the list of %d stored", len(loop.Items))
			return invalid
		case verbs[path.key()] == hatua.RepeatVerb && loop.Done && loop.Next > maxRestoredPasses:
			invalid.Reason = fmt.Sprintf("is above the %d passes a completed repeat is restored with", maxRestoredPasses)
			return invalid
		}
	}
	return nil
}

package runner

import (
	"context"
	"fmt"
	"time"

	hatua "hatua.dev/go"
)

// Failure is how an Observer is told a run, a Step or an attempt failed: the
// code the Workflow Execution record carries for it and its error type, which
// identify it.
type Failure struct {
	Code string
	// Message is the record's text only where the runner fixes it: a lost
	// Session, a cancellation and a panic. It is empty for every other
	// failure, whose record quotes the Go error or a `core.fail`'s resolved
	// message, either of which can carry a Store's error or a resolved input.
	Message string
	// ErrorType is the type a `core.try` handler's error names, as errorType
	// reads it.
	ErrorType string
}

// RunInfo is what an Observer is told when a run starts or resumes. It names
// the run and carries no trigger payload.
type RunInfo struct {
	RunID           string
	Workflow        string
	WorkflowVersion int
	Trigger         string
	// Resumed reports a run continued from its stored Run State.
	Resumed   bool
	StartedAt time.Time
}

// RunEnd is what an Observer is told when a run ends or parks. Status is
// succeeded, failed or waiting; Failure is set only when it is failed.
type RunEnd struct {
	RunInfo
	Status     hatua.RunStatus
	FinishedAt time.Time
	Duration   time.Duration
	Failure    *Failure
}

// StepInfo is what an Observer is told when a Step starts. Path is the Step's
// position in the run, which names it uniquely where its id alone does not:
// the same Step runs once per pass of a loop and once per call of a Block.
type StepInfo struct {
	RunID     string
	Path      string
	StepID    string
	Board     hatua.BoardID
	Use       string
	StartedAt time.Time
}

// StepEnd is what an Observer is told when a Step ends. Failure is set
// only when Status is failed.
type StepEnd struct {
	StepInfo
	Status     hatua.StepStatus
	FinishedAt time.Time
	Duration   time.Duration
	Failure    *Failure
}

// AttemptInfo is what an Observer is told when an attempt of a Step starts.
// Attempt counts from 1 across the Step's retries and resumes.
//
// An attempt its Policy retried after a failure carries that failure as
// PreviousFailure and the wait the Policy applied before it as Delay. The
// first attempt a Step makes in a walk carries neither, the first after a
// resume included: the failure before it belongs to the walk that stopped.
type AttemptInfo struct {
	RunID           string
	Path            string
	StepID          string
	Board           hatua.BoardID
	Use             string
	Attempt         int
	PreviousFailure *Failure
	Delay           time.Duration
	StartedAt       time.Time
}

// AttemptEnd is what an Observer is told when an attempt ends. Failure is
// set only when the attempt failed.
type AttemptEnd struct {
	AttemptInfo
	FinishedAt time.Time
	Duration   time.Duration
	Failure    *Failure
}

// CheckpointInfo is what an Observer is told when a Handler's Checkpoint is
// saved. It names the Step and carries none of the Checkpoint's value.
type CheckpointInfo struct {
	RunID   string
	Path    string
	StepID  string
	Board   hatua.BoardID
	Use     string
	SavedAt time.Time
}

// Observer is told, as a run proceeds, that the run, a Step, an attempt of a
// Step or a Checkpoint started, ended or was saved. It is told identity,
// status, timing and failure, never the data the run handled, and it cannot
// change the run's outcome: its methods return nothing but a context, and a
// panic in one is recovered.
//
// Each Started method returns the context its work runs under, which is how
// an Observer nests what it opens (a span) around the work and around what
// the work calls. A Started method that returns nil leaves the work on the
// context it was given. The matching Finished method is handed the context
// that Started method returned, so an Observer finds what it opened there.
//
// A Step the run replays from its journal on resume fires no event. An
// Observer embeds NopObserver and overrides the events it wants.
type Observer interface {
	RunStarted(ctx context.Context, info RunInfo) context.Context
	RunFinished(ctx context.Context, end RunEnd)
	StepStarted(ctx context.Context, info StepInfo) context.Context
	StepFinished(ctx context.Context, end StepEnd)
	AttemptStarted(ctx context.Context, info AttemptInfo) context.Context
	AttemptFinished(ctx context.Context, end AttemptEnd)
	Checkpointed(ctx context.Context, info CheckpointInfo)
}

// NopObserver is an Observer that does nothing; each Started method returns
// the context it was given. Embed it to override only some events.
type NopObserver struct{}

func (NopObserver) RunStarted(ctx context.Context, _ RunInfo) context.Context { return ctx }
func (NopObserver) RunFinished(context.Context, RunEnd)                       {}
func (NopObserver) StepStarted(ctx context.Context, _ StepInfo) context.Context {
	return ctx
}
func (NopObserver) StepFinished(context.Context, StepEnd) {}
func (NopObserver) AttemptStarted(ctx context.Context, _ AttemptInfo) context.Context {
	return ctx
}
func (NopObserver) AttemptFinished(context.Context, AttemptEnd)  {}
func (NopObserver) Checkpointed(context.Context, CheckpointInfo) {}

// WithObserver registers an Observer to be told of every run of the engine.
// It is additive: each call registers one more, and Observers are called in
// registration order. NewEngine refuses a nil Observer with ErrNilObserver.
//
// Observers are called off the runner's locks, so a slow one delays only the
// goroutine that emitted the event. When WithMaxRunBranches is spent a Branch
// runs on the walking goroutine, so a blocked Observer there delays that
// fork's next Branch.
func WithObserver(o Observer) Option {
	return func(e *Engine) {
		if o == nil {
			e.nilObserver = true
			return
		}
		e.observers = append(e.observers, o)
	}
}

// The methods below dispatch one event to every Observer of an Engine, in
// registration order, recovering a panic in one so that a faulty Observer
// neither stops the run nor hides the event from the Observers after it.
//
// runStarted threads ctx through every Observer's RunStarted and returns the
// context the run executes under.
func (e *Engine) runStarted(ctx context.Context, info RunInfo) context.Context {
	return e.started(ctx, "RunStarted", func(o Observer, c context.Context) context.Context {
		return o.RunStarted(c, info)
	})
}

func (e *Engine) runFinished(ctx context.Context, end RunEnd) {
	e.notify(ctx, "RunFinished", func(o Observer) { o.RunFinished(ctx, end) })
}

// stepStarted threads ctx through every Observer's StepStarted and returns
// the context the Step executes under.
func (e *Engine) stepStarted(ctx context.Context, info StepInfo) context.Context {
	return e.started(ctx, "StepStarted", func(o Observer, c context.Context) context.Context {
		return o.StepStarted(c, info)
	})
}

func (e *Engine) stepFinished(ctx context.Context, end StepEnd) {
	e.notify(ctx, "StepFinished", func(o Observer) { o.StepFinished(ctx, end) })
}

// attemptStarted threads ctx through every Observer's AttemptStarted and
// returns the context the attempt executes under.
func (e *Engine) attemptStarted(ctx context.Context, info AttemptInfo) context.Context {
	return e.started(ctx, "AttemptStarted", func(o Observer, c context.Context) context.Context {
		return o.AttemptStarted(c, info)
	})
}

func (e *Engine) attemptFinished(ctx context.Context, end AttemptEnd) {
	e.notify(ctx, "AttemptFinished", func(o Observer) { o.AttemptFinished(ctx, end) })
}

func (e *Engine) checkpointed(ctx context.Context, info CheckpointInfo) {
	e.notify(ctx, "Checkpointed", func(o Observer) { o.Checkpointed(ctx, info) })
}

// started calls call on each Observer with the context the one before it
// returned. An Observer that panics or returns nil leaves the context as it
// was.
func (e *Engine) started(ctx context.Context, event string, call func(Observer, context.Context) context.Context) context.Context {
	for _, o := range e.observers {
		in := ctx
		e.guard(ctx, event, o, func() {
			if next := call(o, in); next != nil {
				ctx = next
			}
		})
	}
	return ctx
}

// notify calls call on each Observer.
func (e *Engine) notify(ctx context.Context, event string, call func(Observer)) {
	for _, o := range e.observers {
		e.guard(ctx, event, o, func() { call(o) })
	}
}

// guard runs fn and recovers a panic out of it, logging at warn level which
// Observer and event it came from and the type of what it panicked with. The
// panic value itself is never logged: its text can carry the data the event
// withholds.
func (e *Engine) guard(ctx context.Context, event string, o Observer, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			e.logger.WarnContext(ctx, "observer panicked",
				"event", event,
				"observer", fmt.Sprintf("%T", o),
				"panic_type", fmt.Sprintf("%T", r))
		}
	}()
	fn()
}

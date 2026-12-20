package runner

import (
	"context"
	"errors"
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

// clone returns a copy of f, nil for nil. Each Observer is handed its own, so
// that one writing through a Failure changes neither what the Observers after
// it nor the engine's log record see.
func (f *Failure) clone() *Failure {
	if f == nil {
		return nil
	}
	c := *f
	return &c
}

// RunInfo is what an Observer is told when a run starts or resumes. It names
// the run and carries no trigger payload.
type RunInfo struct {
	RunID           string
	Workflow        string
	WorkflowVersion int
	Trigger         string
	// Resumed reports a walk that continues a run something committed to
	// after Submit created its Run State: an earlier walk that began it, or
	// Runner.Resume queueing it again. A run's first walk after Submit is not
	// Resumed.
	Resumed   bool
	StartedAt time.Time
}

// RunEnd is what an Observer is told when a run ends. Status is succeeded or
// failed, a cancelled run being failed with Failure.Code ErrorCodeCancelled;
// Failure is set only when it is failed.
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
// Each Started method returns a context whose values its work runs under,
// which is how an Observer nests what it opens (a span) around the work and
// around what the work calls. Only the returned context's values are adopted:
// its cancellation, deadline and cancel cause are not, and the work stays
// cancelled when the caller cancels the run or the run's Session is lost. A
// Started method returns its argument, or a context derived from it that adds
// values; one that returns nil leaves the work on the context it was given.
// The matching Finished method is handed a context carrying the values that
// Started method returned, so an Observer finds what it opened there.
//
// Every context an Observer is handed is done exactly when the work's is, with
// the same Err, but context.Cause on it, or on a context derived from it,
// reports a cause that carries identity only: a lost Session is a
// *SessionLostError naming only the run, a Step a sibling Branch's failure
// stopped names the fork, and any other cancellation, the caller's own cause
// included, is ctx.Err(). The work's own cause, which the Handler sees, can
// quote a Store's error or whatever the caller cancelled the run with.
//
// A run's Steps on concurrent Branches run on their own goroutines, so an
// Observer's methods may be called concurrently and must be safe for it.
//
// A Step the run replays from its journal on resume fires no event. An
// Observer embeds NopObserver and overrides the events it wants.
type Observer interface {
	// RunStarted returns the context whose values the run executes under;
	// the run keeps ctx's cancellation and deadline.
	RunStarted(ctx context.Context, info RunInfo) context.Context
	RunFinished(ctx context.Context, end RunEnd)
	// StepStarted returns the context whose values the Step executes under;
	// the Step keeps ctx's cancellation and deadline.
	StepStarted(ctx context.Context, info StepInfo) context.Context
	StepFinished(ctx context.Context, end StepEnd)
	// AttemptStarted returns the context whose values the attempt executes
	// under; the attempt keeps ctx's cancellation and deadline.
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
// registration order. NewRunner refuses a nil Observer with ErrNilObserver.
//
// Observers are called off the runner's locks, so a slow one delays only the
// goroutine that emitted the event. When WithMaxRunBranches is spent a Branch
// runs on the walking goroutine, so a blocked Observer there delays that
// fork's next Branch.
func WithObserver(o Observer) Option {
	return func(e *engine) {
		if o == nil {
			e.nilObserver = true
			return
		}
		e.observers = append(e.observers, o)
	}
}

// The methods below dispatch one event to every Observer of a Runner, in
// registration order, recovering a panic in one so that a faulty Observer
// neither stops the run nor hides the event from the Observers after it.
//
// Each Started method threads ctx through every Observer and returns the
// context the work executes under, and the context each Observer's own
// Started left behind: a Finished method is handed that one, so an Observer
// finds what it opened and not what an Observer after it opened under the same
// key.
func (e *engine) runStarted(ctx context.Context, info RunInfo) (context.Context, []context.Context) {
	return e.started(ctx, "RunStarted", func(o Observer, c context.Context) context.Context {
		return o.RunStarted(c, info)
	})
}

func (e *engine) runFinished(own []context.Context, end RunEnd) {
	e.notify(own, "RunFinished", func(o Observer, c context.Context) {
		own := end
		own.Failure = end.Failure.clone()
		o.RunFinished(c, own)
	})
}

func (e *engine) stepStarted(ctx context.Context, info StepInfo) (context.Context, []context.Context) {
	return e.started(ctx, "StepStarted", func(o Observer, c context.Context) context.Context {
		return o.StepStarted(c, info)
	})
}

func (e *engine) stepFinished(own []context.Context, end StepEnd) {
	e.notify(own, "StepFinished", func(o Observer, c context.Context) {
		own := end
		own.Failure = end.Failure.clone()
		o.StepFinished(c, own)
	})
}

func (e *engine) attemptStarted(ctx context.Context, info AttemptInfo) (context.Context, []context.Context) {
	return e.started(ctx, "AttemptStarted", func(o Observer, c context.Context) context.Context {
		own := info
		own.PreviousFailure = info.PreviousFailure.clone()
		return o.AttemptStarted(c, own)
	})
}

func (e *engine) attemptFinished(own []context.Context, end AttemptEnd) {
	e.notify(own, "AttemptFinished", func(o Observer, c context.Context) {
		own := end
		own.PreviousFailure = end.PreviousFailure.clone()
		own.Failure = end.Failure.clone()
		o.AttemptFinished(c, own)
	})
}

func (e *engine) checkpointed(ctx context.Context, info CheckpointInfo) {
	own := make([]context.Context, len(e.observers))
	for i := range own {
		own[i] = observerContext{parent: ctx}
	}
	e.notify(own, "Checkpointed", func(o Observer, c context.Context) { o.Checkpointed(c, info) })
}

// started calls call on each Observer with the context the one before it
// returned, and adopts only the values of what each returns: the result is
// done, has a deadline and has a cancel cause exactly when ctx does. An
// Observer that panics or returns nil leaves the context as it was. own[i] is
// the context as it stood once Observer i's call was folded in, as an
// observerContext; every own[i] shares ctx's cancellation.
func (e *engine) started(ctx context.Context, event string, call func(Observer, context.Context) context.Context) (context.Context, []context.Context) {
	base := ctx
	own := make([]context.Context, len(e.observers))
	for i, o := range e.observers {
		token := new(byte)
		marked := observerContext{parent: ctx, token: token}
		e.guard(ctx, event, o, func() {
			if next := call(o, marked); next != nil {
				ctx = observedContext{Context: base, values: next, prior: ctx, detached: next.Value(derivedKey{}) != token}
			}
		})
		own[i] = observerContext{parent: ctx}
	}
	return ctx, own
}

// derivedKey marks the context handed to an Observer, so that started can tell
// whether the context it returns derives from it.
type derivedKey struct{}

// observedContext is cancelled, timed and caused by its embedded context and
// carries the values of values. A values context derived from the one the
// Observer was given already reaches the embedded context's values, so asking
// the embedded context again would walk its chain twice per level; the
// fallback, to the context the Observer was given, applies only to a detached
// values context, one that is not derived from it. Without the fallback that
// Observer's context would hide the values of the run's own context and of the
// Observers before it.
type observedContext struct {
	context.Context
	values   context.Context
	prior    context.Context
	detached bool
}

// Value resolves the context package's own key for the nearest cancelCtx on
// the embedded context. context.Cause reads the cause through it and
// context.WithCancel attaches a child through it, so resolving it on values
// reports a cause the run was not cancelled with, or none. The Checkpoint
// scope and the Resources are the run's own: values derives from an
// observerContext, which masks them, so they resolve on the embedded context.
func (c observedContext) Value(key any) any {
	if key == cancelCtxKey || key == (checkpointKey{}) || key == (resourcesKey{}) {
		return c.Context.Value(key)
	}
	if v := c.values.Value(key); v != nil || !c.detached {
		return v
	}
	return c.prior.Value(key)
}

// observerContext is the context an Observer is handed: its parent with the
// cancel cause replaced by reportedCause. The parent is neither embedded nor
// exported, so the context API, a type assertion and interface extraction
// yield only the filtered cause. That is not an isolation boundary against
// in-process code: reflection or unsafe can read the retained parent. An
// Observer is Host code, trusted as the Host's own, and what the runner
// withholds is what its events and logs carry. token, when set, is the value derivedKey
// resolves to; holding it here rather than in a context.WithValue wrapper
// keeps AfterFunc on the context an Observer is given.
//
// context.Cause reads a cause through the cancelCtx the context package's own
// key resolves to, and context.WithCancel attaches a child to that cancelCtx,
// which hands the child the same cause when it is cancelled. So the key
// resolves to nothing while the embedded context is live, and a child attaches
// through AfterFunc instead, reading the cause from this context once it is
// done; once it is done the key resolves to a cancelCtx cancelled with
// reportedCause. The Checkpoint scope and the Resources of the context it wraps
// do not resolve: an Observer that could load or overwrite a Checkpoint, or
// lease a resource, would change the run it only watches, and a run started
// from a Handler's context would otherwise hand its Observers the Handler's.
type observerContext struct {
	parent context.Context
	token  *byte
}

func (c observerContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }

func (c observerContext) Done() <-chan struct{} { return c.parent.Done() }

func (c observerContext) Err() error { return c.parent.Err() }

func (c observerContext) Value(key any) any {
	if key == (derivedKey{}) && c.token != nil {
		return c.token
	}
	switch key {
	case checkpointKey{}, resourcesKey{}:
		return nil
	}
	if key != cancelCtxKey {
		return c.parent.Value(key)
	}
	if c.parent.Err() == nil {
		return nil
	}
	reported, cancel := context.WithCancelCause(context.Background())
	cancel(reportedCause(c.parent))
	return reported.Value(key)
}

// AfterFunc arranges for f to run once the parent is done, which is
// how context.WithCancel propagates a cancellation from a parent whose
// cancelCtx it cannot reach.
func (c observerContext) AfterFunc(f func()) func() bool {
	return context.AfterFunc(c.parent, f)
}

// reportedCause is the cause an Observer is told ctx, which is done, was
// cancelled with: a cause the runner raised carrying only identity, and
// ctx.Err() in place of any other, whose text the runner does not control.
func reportedCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	var loss *runLoss
	if errors.As(cause, &loss) {
		runID := loss.lost.RunID
		if loss.owner != nil {
			runID = loss.owner.runID
		}
		return &SessionLostError{RunID: runID}
	}
	var sibling *siblingFailed
	if errors.As(cause, &sibling) {
		return sibling
	}
	return ctx.Err()
}

// cancelCtxKey is the unexported key context.Cause looks a cancelCtx up by,
// captured by asking Cause for the cause of a context that records the key it
// is asked for.
var cancelCtxKey = func() any {
	var p keyProbe
	_ = context.Cause(&p)
	return p.key
}()

// keyProbe is a cancelled context that records the first key it is asked for.
type keyProbe struct {
	context.Context
	key any
}

func (p *keyProbe) Err() error { return context.Canceled }

func (p *keyProbe) Value(key any) any {
	if p.key == nil {
		p.key = key
	}
	return nil
}

// notify calls call on each Observer with its own context, own[i].
func (e *engine) notify(own []context.Context, event string, call func(Observer, context.Context)) {
	for i, o := range e.observers {
		e.guard(own[i], event, o, func() { call(o, own[i]) })
	}
}

// guard runs fn and recovers a panic out of it, logging at warn level which
// Observer and event it came from and the type of what it panicked with. The
// panic value itself is never logged: its text can carry the data the event
// withholds.
func (e *engine) guard(ctx context.Context, event string, o Observer, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			e.warnObserverPanic(ctx, event, o, r)
		}
	}()
	fn()
}

// warnObserverPanic logs a recovered Observer panic. The Host's log handler can
// panic too; its panic is recovered here, because one escaping guard turns a
// contained Observer panic into one that unwinds the run.
func (e *engine) warnObserverPanic(ctx context.Context, event string, o Observer, r any) {
	defer func() { _ = recover() }()
	e.logger.WarnContext(ctx, "observer panicked",
		"event", event,
		"observer", fmt.Sprintf("%T", o),
		"panic_type", fmt.Sprintf("%T", r))
}

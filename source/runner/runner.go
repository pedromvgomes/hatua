package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	hatua "hatua.dev/go"
)

// DefaultPollInterval is how often a Runner asks its Store which runs are due,
// unless WithPollInterval sets another.
const DefaultPollInterval = 30 * time.Second

// DefaultMaxConcurrentRuns is the most whole runs a Runner executes at once,
// unless WithMaxConcurrentRuns sets another.
const DefaultMaxConcurrentRuns = 5

// DefaultAwaitRetention is how many ended runs a Runner keeps the Result of for
// Await, unless WithAwaitRetention sets another.
const DefaultAwaitRetention = 1024

// Errors a Runner reports before it does anything.
var (
	// ErrNilStore reports a Runner constructed without a Store.
	ErrNilStore = errors.New("runner: store is nil")
	// ErrNilClock reports a Clock given through WithSchedulerClock with a nil Now or
	// AfterFunc.
	ErrNilClock = errors.New("runner: clock needs both Now and AfterFunc")
	// ErrNilErrorHook reports a nil hook given through WithErrorHook.
	ErrNilErrorHook = errors.New("runner: error hook is nil")
	// ErrPollInterval reports a poll interval of zero or less given through
	// WithPollInterval.
	ErrPollInterval = errors.New("runner: poll interval must be greater than zero")
	// ErrMaxConcurrentRuns reports a bound below 1 given through
	// WithMaxConcurrentRuns.
	ErrMaxConcurrentRuns = errors.New("runner: max concurrent runs must be at least 1")
	// ErrAwaitRetention reports a retention below 1 given through
	// WithAwaitRetention.
	ErrAwaitRetention = errors.New("runner: await retention must be at least 1")
)

// ErrSubmitContended reports a Submit that found the run's Session held and no
// Run State stored: a Submit of the same id on another Runner is in flight and
// has not committed. Whether the run comes to exist depends on that Submit, so
// the caller retries with the same RunInput.RunID. It matches ErrSessionHeld
// with errors.Is.
var ErrSubmitContended = fmt.Errorf("runner: a submit of the run is in flight elsewhere: %w", ErrSessionHeld)

// Clock is the Runner's source of time: Now reads it, and AfterFunc runs f once
// d has passed on it, returning a stop that cancels f and reports whether it
// did so before f started. A Host gives its own to drive a Runner's timers
// without waiting on the wall clock.
type Clock struct {
	Now       func() time.Time
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// wallClock is the Clock of the system's time.
func wallClock() Clock {
	return Clock{
		Now: time.Now,
		AfterFunc: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
	}
}

// RunnerOption configures a Runner. Every Option configures the engine inside
// the Runner, and the With options below configure the Runner itself.
type RunnerOption interface {
	applyRunner(*runnerConfig)
}

// runnerConfig is what NewRunner collects from its options before it builds
// anything, so an engine option is validated by newEngine.
type runnerConfig struct {
	engine         []Option
	pollInterval   time.Duration
	maxRuns        int
	errorHook      func(runID string, err error)
	awaitRetention int
	clock          Clock
	nilErrorHook   bool
}

func (o Option) applyRunner(c *runnerConfig) { c.engine = append(c.engine, o) }

type runnerOption func(*runnerConfig)

func (o runnerOption) applyRunner(c *runnerConfig) { o(c) }

// WithPollInterval sets how often the Runner asks its Store which runs are due;
// DefaultPollInterval when not given. NewRunner refuses an interval of zero or
// less with ErrPollInterval.
func WithPollInterval(d time.Duration) RunnerOption {
	return runnerOption(func(c *runnerConfig) { c.pollInterval = d })
}

// WithMaxConcurrentRuns bounds the whole runs a Runner executes at once;
// DefaultMaxConcurrentRuns when not given. It is separate from the per-run
// Branch budget WithMaxRunBranches sets. NewRunner refuses a bound below 1 with
// ErrMaxConcurrentRuns.
func WithMaxConcurrentRuns(n int) RunnerOption {
	return runnerOption(func(c *runnerConfig) { c.maxRuns = n })
}

// WithErrorHook gives the Runner a function that receives, once per run, the
// refusal of a resume the Runner attempted on its own, and each panic out of a
// run Serve walked. The hook runs on a goroutine of its own and is given no
// context: a hook slow to return holds no run back, it may run while the next
// run starts, and a Serve that is shutting down does not wait for it. At most
// WithMaxConcurrentRuns calls are outstanding at once: a report made while
// that many have not returned is dropped, and a warning naming the run and the
// error's type is logged in its place. A panic out of the hook is recovered.
// NewRunner refuses a nil hook with ErrNilErrorHook.
func WithErrorHook(hook func(runID string, err error)) RunnerOption {
	return runnerOption(func(c *runnerConfig) {
		c.errorHook = hook
		c.nilErrorHook = hook == nil
	})
}

// WithAwaitRetention sets how many ended runs the Runner keeps the Result of
// for Await, the most recent ones; DefaultAwaitRetention when not given.
// NewRunner refuses a retention below 1 with ErrAwaitRetention.
func WithAwaitRetention(n int) RunnerOption {
	return runnerOption(func(c *runnerConfig) { c.awaitRetention = n })
}

// WithSchedulerClock gives the Runner the Clock its timers and wake times read,
// a `core.wait`'s wake time and a `core.signal`'s deadline included; the wall
// clock when not given. NewRunner refuses a Clock missing either function
// with ErrNilClock.
func WithSchedulerClock(clock Clock) RunnerOption {
	return runnerOption(func(c *runnerConfig) { c.clock = clock })
}

// Runner queues Workflow Definitions as runs on a Store, executes them and
// reports how they end. It holds an engine, which validates a definition and
// executes a run, and the queue the Store keeps: Submit puts a run on it,
// Resume puts a failed one back, and Serve takes due runs off it.
//
// A Runner is safe for concurrent use.
type Runner struct {
	engine         *engine
	store          Store
	pollInterval   time.Duration
	maxRuns        int
	errorHook      func(runID string, err error)
	awaitRetention int
	clock          Clock

	// serving is set while Serve runs, and wake tells it a run was queued.
	serving atomic.Bool
	wake    chan struct{}
	// woken is the runs a Signal's or a wake timer's wake named since Serve last
	// read it, guarded by wokenMu: Serve takes the set as it reads the wake, so
	// a wake meant for one run makes Serve poll again for that run alone.
	// stopping, also guarded by wokenMu, is set while a Serve whose context is
	// done drains its workers: that Serve reads no more wakes, so an id
	// recorded then would stay in the set until Serve returns.
	wokenMu  sync.Mutex
	woken    map[string]bool
	stopping bool
	// endHandled, nil outside tests, is called by Serve's loop each time it
	// has handled a worker's end, with the run and whether that end polls. It
	// is a test seam: it lets a test wait for Serve's decision rather than
	// sleep past it.
	endHandled func(runID string, polled bool)
	// hooks holds a token for each error-hook call that has not returned, and
	// holds WithMaxConcurrentRuns of them: a report that finds it full is
	// dropped rather than given a goroutine of its own.
	hooks chan struct{}

	// results is guarded by mu. order lists the runs it holds, oldest first,
	// waiting the Await callers' rendezvous by run, and submitting the Submit
	// calls in flight by run. marks holds, by run, the mark of the walk this
	// Runner began on it and has not settled, each drawn from attempts and none
	// ever drawn twice.
	mu         sync.Mutex
	results    map[string]Result
	order      []string
	waiting    map[string]*awaited
	submitting map[string]*submission
	marks      map[string]uint64
	attempts   uint64
}

// submission is one Submit call in flight: err and unknown are set before done
// is closed, and a Submit of the same run made meanwhile waits on done and
// returns err. unknown reports that err came from the Commit that creates the
// run, so the run may be stored.
type submission struct {
	done    chan struct{}
	err     error
	unknown bool
}

// awaited is what the Await calls on one run wait for: result is set before
// done is closed. waiters, guarded by the Runner's mu, counts the Await calls
// holding it, so the last one whose ctx ends removes it from waiting: without
// that, every Await on a run this Runner never ends leaves an entry behind.
type awaited struct {
	done    chan struct{}
	result  Result
	waiters int
}

// NewRunner returns a Runner that validates definitions against manifests,
// executes Steps with reg's Handlers and queues runs on store. It takes the
// options the engine takes, and the Runner's own; WithStore is overridden by
// store.
//
// It returns ErrNilStore when store is nil, ErrNilClock, ErrNilErrorHook,
// ErrPollInterval, ErrMaxConcurrentRuns or ErrAwaitRetention for an option
// naming one of them, and what newEngine returns for the rest.
func NewRunner(reg *Registry, manifests []hatua.Manifest, store Store, opts ...RunnerOption) (*Runner, error) {
	if holdsNil(store) {
		return nil, ErrNilStore
	}
	cfg := runnerConfig{
		pollInterval:   DefaultPollInterval,
		maxRuns:        DefaultMaxConcurrentRuns,
		awaitRetention: DefaultAwaitRetention,
		clock:          wallClock(),
	}
	for _, opt := range opts {
		opt.applyRunner(&cfg)
	}
	switch {
	case cfg.nilErrorHook:
		return nil, ErrNilErrorHook
	case cfg.clock.Now == nil || cfg.clock.AfterFunc == nil:
		return nil, ErrNilClock
	case cfg.pollInterval <= 0:
		return nil, fmt.Errorf("%w: %s", ErrPollInterval, cfg.pollInterval)
	case cfg.maxRuns < 1:
		return nil, fmt.Errorf("%w: %d", ErrMaxConcurrentRuns, cfg.maxRuns)
	case cfg.awaitRetention < 1:
		return nil, fmt.Errorf("%w: %d", ErrAwaitRetention, cfg.awaitRetention)
	}
	engine, err := newEngine(reg, manifests, append(cfg.engine, WithStore(store))...)
	if err != nil {
		return nil, err
	}
	engine.wakeClock = cfg.clock.Now
	return &Runner{
		engine:         engine,
		store:          store,
		pollInterval:   cfg.pollInterval,
		maxRuns:        cfg.maxRuns,
		errorHook:      cfg.errorHook,
		awaitRetention: cfg.awaitRetention,
		clock:          cfg.clock,
		wake:           make(chan struct{}, 1),
		hooks:          make(chan struct{}, cfg.maxRuns),
		results:        map[string]Result{},
		waiting:        map[string]*awaited{},
		submitting:     map[string]*submission{},
		marks:          map[string]uint64{},
	}, nil
}

// Submit validates def, commits the run's initial Run State, holding def
// sealed as its snapshot, with the Schedule ScheduleQueued, and returns the
// run's id: in.RunID when it is set, a generated one otherwise. It does not
// wait for the run; a Serve running on the Runner polls for it at once.
//
// A run whose id already exists is returned as it is: Submit compares nothing
// of def or in against it, and validates neither, so a Host retrying a Submit
// that may have landed gets the run it made. A Submit of a run id this Runner is
// already submitting waits for that Submit, or for ctx to end, and returns what
// it returned. A run whose Session another holder has is returned as existing
// when Store.Lookup finds its Run State. When it finds none, the holder is a
// Submit of the same id on another Runner that has not committed, and Submit
// returns the run's id with ErrSubmitContended: a retry once that Submit ends
// returns the run, or creates it if that Submit failed.
//
// The Run State persists in.Payload and in.Run as given, in plaintext, in the
// Host's Store: Submit seals only the fields a Component Manifest declares
// `kind: secret`. A credential a Handler needs belongs in a secret field, or
// the Host encrypts it in its Store.
//
// Submit refuses, before it runs a Step, and returns the error, queueing nothing: an invalid definition, a
// Trigger the definition does not declare, a payload that does not fit it, a
// root variable that does not resolve, a secret field that cannot be sealed. A
// Store that refuses the Commit fails Submit alike.
//
// A Submit that fails returns "" when it certainly queued nothing. When the
// Commit that creates the run fails, whether the run was stored is unknown, and
// Submit returns the run's id with the error: a retry with RunInput.RunID set to
// that id returns the run if the write landed.
func (r *Runner) Submit(ctx context.Context, def hatua.Definition, in RunInput) (string, error) {
	runID, err := r.submit(ctx, def, in)
	if err != nil {
		return runID, err
	}
	signal(r.wake)
	return runID, nil
}

// submit is Submit without the wake. It registers the call in submitting for
// the whole of create, so a Submit of the same run id meanwhile, which create
// would find holding the Session, waits for this one's outcome instead.
func (r *Runner) submit(ctx context.Context, def hatua.Definition, in RunInput) (string, error) {
	if in.RunID == "" {
		in.RunID = rand.Text()
	}
	runID := in.RunID
	r.mu.Lock()
	if prior, ok := r.submitting[runID]; ok {
		r.mu.Unlock()
		select {
		case <-prior.done:
			if prior.err != nil {
				if prior.unknown {
					return runID, prior.err
				}
				return "", prior.err
			}
			return runID, nil
		case <-ctx.Done():
			return "", context.Cause(ctx)
		}
	}
	mine := &submission{done: make(chan struct{})}
	r.submitting[runID] = mine
	r.mu.Unlock()
	returned := false
	defer func() {
		// A create that panics assigns no outcome, and a waiter reading a nil err
		// would acknowledge a run nothing stored; it is told the Submit is
		// contended instead, so it retries. The panic carries on past this.
		if !returned {
			mine.unknown = true
			mine.err = fmt.Errorf("%w: run %q", ErrSubmitContended, runID)
		}
		r.mu.Lock()
		delete(r.submitting, runID)
		r.mu.Unlock()
		close(mine.done)
	}()
	mine.err = r.create(ctx, def, in)
	mine.unknown = errors.As(mine.err, new(*outcomeUnknownError))
	returned = true
	if mine.err != nil {
		if mine.unknown {
			return runID, mine.err
		}
		return "", mine.err
	}
	return runID, nil
}

// create commits the initial Run State of the run in.RunID unless one exists.
// Its Session is closed when it returns, so the Serve that Submit's wake starts
// a poll on finds the run due: a poll that lands while the Session is live
// skips the run until the next interval. An error after which the run may yet
// be stored, one from the Commit that creates the run or ErrSubmitContended,
// is an *outcomeUnknownError.
func (r *Runner) create(ctx context.Context, def hatua.Definition, in RunInput) error {
	runID := in.RunID
	ctx, end := enterRun(ctx, runID)
	defer end()
	setWorkflow(ctx, def)

	e := r.engine
	session, err := e.store.StartSession(ctx, runID, e.sessionTTL)
	if errors.Is(err, ErrSessionHeld) {
		// The holder is a worker on an existing run, or a Submit of the same id
		// on another Runner that may not have committed and may yet fail. Only a
		// stored Run State is a run this Submit can vouch for.
		lookupCtx, cancel := context.WithTimeout(ctx, e.sessionTTL)
		defer cancel()
		_, found, err := e.store.Lookup(lookupCtx, runID)
		if err != nil {
			return fmt.Errorf("runner: submit run %q: look up run: %w", runID, err)
		}
		if !found {
			return &outcomeUnknownError{fmt.Errorf("%w: run %q", ErrSubmitContended, runID)}
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("runner: submit run %q: start execution session: %w", runID, err)
	}
	defer closeSession(ctx, session, e.sessionTTL)
	if _, _, err := session.Load(ctx); err == nil {
		return nil
	} else if !errors.Is(err, ErrNoRunState) {
		return fmt.Errorf("runner: submit run %q: load run state: %w", runID, err)
	}

	prep, err := e.prepare(def, in)
	if err != nil {
		return err
	}
	persist, err := newPersister(ctx, e, prep.def, in, prep.now, prep.scope, func(error) {})
	if err != nil {
		return err
	}
	persist.session = session
	persist.schedule = ScheduleQueued
	// No walk has begun, so the run has no start yet: the first walk stamps
	// it (see resume).
	persist.state.StartedAt = time.Time{}
	// No Run State is stored and the Session is held, so whatever this Runner
	// keeps for the id is an earlier run's. It is dropped before the Commit: a
	// Commit that lands and reports an error, and a retry that then finds the
	// run stored, both return without reaching a later forget, and Await would
	// return the earlier run's Result for this one.
	r.forget(runID)
	if err := persist.write(ctx); err != nil {
		// A conflict means a Run State was committed meanwhile, which the run is
		// only if a Load finds it.
		if errors.Is(err, ErrVersionConflict) {
			if _, _, loadErr := session.Load(ctx); loadErr == nil {
				return nil
			}
		}
		return &outcomeUnknownError{fmt.Errorf("runner: submit run %q: create run state: %w", runID, err)}
	}
	return nil
}

// outcomeUnknownError is an error after which a Submit's run may yet be
// stored, so Submit returns the run's id with it.
type outcomeUnknownError struct{ err error }

func (e *outcomeUnknownError) Error() string { return e.err.Error() }

func (e *outcomeUnknownError) Unwrap() error { return e.err }

// Resume puts the run runID back on the queue with the Schedule ScheduleQueued,
// its Run State otherwise as its last Commit left it: the way to carry on a run
// that failed, which a Serve running on the Runner polls for at once. It
// refuses, queueing nothing:
//
//   - an empty runID: ErrNoRunID;
//   - a run no Run State is stored for: ErrNoRunState;
//   - a run that succeeded: ErrRunFinished;
//   - a run another Session holds: ErrSessionHeld.
//
// Resume queues a run that is queued, running or parked as it does a failed
// one.
func (r *Runner) Resume(ctx context.Context, runID string) error {
	if err := r.queue(ctx, runID); err != nil {
		return err
	}
	// A named wake: a run whose last worker is still in flight is polled for
	// again as that worker ends, rather than at the next poll interval.
	r.wakeFor(runID)
	return nil
}

// ErrNoSignalID reports a Signal sent under WithSignalID with an empty id.
var ErrNoSignalID = errors.New("runner: signal id is empty")

// SignalOption configures one Runner.Signal call.
type SignalOption func(*signalOptions)

type signalOptions struct {
	id    string
	named bool
}

// WithSignalID names the delivery id, the key the Store keeps a Signal once
// under. The id is scoped to the run id for as long as the run is stored:
// Forget, or any removal of the run's state, ends that scope. A Host that
// reuses a run id makes its delivery ids unique across the reuse, for example
// by including an instance number, and does not retry a delivery to a run id
// after the run was forgotten, since a replacement run accepts it. Ids Signal
// generates are unique per call.
func WithSignalID(id string) SignalOption {
	return func(o *signalOptions) { o.id, o.named = id, true }
}

// Signal delivers a Signal named name, carrying payload, to the run runID, and
// wakes a Serve running on the Runner, so a run parked on a `core.signal` of
// that name is carried on at once. A run that is not parked keeps the Signal in
// its inbox for the first `core.signal` of that name it reaches; a failed run
// keeps it for the Resume that carries it on. It refuses:
//
//   - an empty runID: ErrNoRunID;
//   - a run no Run State is stored for: ErrRunNotFound;
//   - a run that succeeded: ErrRunFinished.
//
// A delivery is named by its id. WithSignalID names it, and a call that
// repeats an id the run was already delivered is a no-op, so a Host retries a
// call whose outcome it did not see without the Signal being consumed twice.
// Without WithSignalID every call carries a fresh random id, so two calls with
// the same name and payload are two Signals and a retry is not recognised. An
// empty id is refused with ErrNoSignalID. An id is scoped to the run id only
// while the run is stored; see WithSignalID.
//
// The Store copies payload as copyValue does: every map and slice is new, and
// a value behind a pointer or inside a struct is shared, so a payload is
// immutable once sent. Signal first brings its values into the expression
// value space, where every number is a float64.
func (r *Runner) Signal(ctx context.Context, runID, name string, payload map[string]any, opts ...SignalOption) error {
	if runID == "" {
		return ErrNoRunID
	}
	var o signalOptions
	for _, opt := range opts {
		opt(&o)
	}
	id := rand.Text()
	if o.named {
		id = o.id
	}
	if id == "" {
		return ErrNoSignalID
	}
	if err := r.store.Deliver(ctx, runID, SignalEntry{ID: id, Name: name, Payload: normalizeMap(payload)}); err != nil {
		return err
	}
	r.wakeFor(runID)
	return nil
}

// wakeFor wakes a Serve running on the Runner for the run runID. A Runner
// that is not serving, or whose Serve is draining its workers to return,
// records nothing, so a Host signalling runs it never serves does not grow
// the set; a Serve that starts later polls at once. serving and stopping are
// read under wokenMu, which Serve holds as it sets stopping and as it clears
// both on return, so a wake racing either cannot leave an id behind it.
func (r *Runner) wakeFor(runID string) {
	r.wokenMu.Lock()
	if r.serving.Load() && !r.stopping {
		if r.woken == nil {
			r.woken = map[string]bool{}
		}
		r.woken[runID] = true
	}
	r.wokenMu.Unlock()
	signal(r.wake)
}

// takeWoken returns the runs woken since it was last called, and empties the
// set.
func (r *Runner) takeWoken() map[string]bool {
	r.wokenMu.Lock()
	defer r.wokenMu.Unlock()
	woken := r.woken
	r.woken = nil
	return woken
}

// queue is Resume without the wake, for the reason submit is Submit without it.
func (r *Runner) queue(ctx context.Context, runID string) error {
	if runID == "" {
		return ErrNoRunID
	}
	ctx, end := enterRun(ctx, runID)
	defer end()
	e := r.engine
	session, err := e.store.StartSession(ctx, runID, e.sessionTTL)
	if err != nil {
		return fmt.Errorf("runner: resume run %q: start execution session: %w", runID, err)
	}
	defer closeSession(ctx, session, e.sessionTTL)
	state, _, err := session.Load(ctx)
	if err != nil {
		return fmt.Errorf("runner: resume run %q: load run state: %w", runID, err)
	}
	if state.RunID != runID {
		return &RunIDMismatchError{RunID: runID, Stored: state.RunID}
	}
	if state.Status != "" {
		return fmt.Errorf("%w: run %q %s", ErrRunFinished, runID, state.Status)
	}
	commitCtx, cancel := detached(ctx, e.sessionTTL)
	defer cancel()
	expected := state.Version
	state.Version++
	if err := session.Commit(commitCtx, expected, state, Change{Schedule: ScheduleQueued}, nil); err != nil {
		return fmt.Errorf("runner: resume run %q: queue run: %w", runID, err)
	}
	r.forget(runID)
	return nil
}

// Await returns the Result of the run runID once this Runner has ended or
// parked it, whether that was before or after the call: a parked run's Status
// is StatusWaiting. It returns ctx's error when ctx ends first. A Result is kept for the WithAwaitRetention most recent runs the
// Runner ended, so a run another Runner ended, one the Runner has not ended
// yet, and one older than the retention wait until ctx ends. A run this Runner
// queues again, by Resume or by a Submit that creates it anew, has its kept
// Result dropped, and Await waits for the new attempt to end.
func (r *Runner) Await(ctx context.Context, runID string) (Result, error) {
	r.mu.Lock()
	if result, ok := r.results[runID]; ok {
		r.mu.Unlock()
		return result.clone(), nil
	}
	wait, ok := r.waiting[runID]
	if !ok {
		wait = &awaited{done: make(chan struct{})}
		r.waiting[runID] = wait
	}
	wait.waiters++
	r.mu.Unlock()
	select {
	case <-wait.done:
		return wait.result.clone(), nil
	case <-ctx.Done():
		r.mu.Lock()
		wait.waiters--
		if wait.waiters == 0 && r.waiting[runID] == wait {
			delete(r.waiting, runID)
		}
		r.mu.Unlock()
		return Result{}, context.Cause(ctx)
	}
}

// forget drops the Result kept for the run runID and the mark of any walk of it
// this Runner began, so Await waits for the run's next attempt and a walk begun
// before discards its Result. queue calls it once its Commit puts a new attempt
// of the run on the queue, and create once its Session finds no Run State,
// before the Commit that creates one: without it, Await returns the earlier
// attempt's Result at once — an earlier run's, when a forgotten id is reused —
// and a walk that ends after the Commit puts its Result back.
func (r *Runner) forget(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.marks, runID)
	if _, ok := r.results[runID]; ok {
		delete(r.results, runID)
		r.order = slices.DeleteFunc(r.order, func(id string) bool { return id == runID })
	}
}

// begin returns a new mark for a walk of the run runID, which holds its
// Session. Only a retain with the run's latest mark keeps a Result.
func (r *Runner) begin(runID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	r.marks[runID] = r.attempts
	return r.attempts
}

// abandon settles the walk of the run runID with mark without keeping a Result.
func (r *Runner) abandon(runID string, mark uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.marks[runID] == mark {
		delete(r.marks, runID)
	}
}

// retain keeps result as the Result of the run runID, the newest kept, evicting
// the oldest kept beyond the retention, and wakes the Await calls waiting on
// it. It discards result unless mark is the run's latest from begin: the walk
// that produced it was overtaken by a forget, and its Result is not the
// current attempt's.
func (r *Runner) retain(runID string, mark uint64, result Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.marks[runID]; !ok || current != mark {
		return
	}
	delete(r.marks, runID)
	if _, ok := r.results[runID]; ok {
		r.order = slices.DeleteFunc(r.order, func(id string) bool { return id == runID })
	}
	r.order = append(r.order, runID)
	r.results[runID] = result
	for len(r.order) > r.awaitRetention {
		delete(r.results, r.order[0])
		r.order = r.order[1:]
	}
	if wait, ok := r.waiting[runID]; ok {
		wait.result = result
		close(wait.done)
		delete(r.waiting, runID)
	}
}

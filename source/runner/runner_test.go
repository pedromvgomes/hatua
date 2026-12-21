package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hatua "hatua.dev/go"
)

// newTestRunner returns a Runner over a spyStore, with the engine tests'
// manifests and the Handlers handlers.
func newTestRunner(t *testing.T, handlers map[string]Handler, opts ...RunnerOption) (*Runner, *spyStore) {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	store := &spyStore{inner: NewMemoryStore()}
	opts = append([]RunnerOption{WithRunContext(engineContextKeys)}, opts...)
	runner, err := NewRunner(reg, loadEngineManifests(t), store, opts...)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner, store
}

func TestNewRunnerRefusesWhatItCannotRun(t *testing.T) {
	store := NewMemoryStore()
	var typedNil *MemoryStore
	tests := []struct {
		name  string
		store Store
		opts  []RunnerOption
		want  error
	}{
		{"nil store", nil, nil, ErrNilStore},
		{"typed nil store", typedNil, nil, ErrNilStore},
		{"poll interval", store, []RunnerOption{WithPollInterval(0)}, ErrPollInterval},
		{"max concurrent runs", store, []RunnerOption{WithMaxConcurrentRuns(0)}, ErrMaxConcurrentRuns},
		{"await retention", store, []RunnerOption{WithAwaitRetention(0)}, ErrAwaitRetention},
		{"error hook", store, []RunnerOption{WithErrorHook(nil)}, ErrNilErrorHook},
		{"clock", store, []RunnerOption{WithSchedulerClock(Clock{Now: time.Now})}, ErrNilClock},
		{"engine option", store, []RunnerOption{WithRepeatCeiling(0)}, ErrRepeatCeiling},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewRunner(NewRegistry(), nil, tt.store, tt.opts...); !errors.Is(err, tt.want) {
				t.Fatalf("NewRunner = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := NewRunner(nil, nil, store); !errors.Is(err, ErrNilRegistry) {
		t.Fatalf("NewRunner without a registry = %v, want ErrNilRegistry", err)
	}
}

func TestSubmitRefusesWhatRunRefusesAndQueuesNothing(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, flowDefinition)
	def.Steps[1].With = nil

	runID, err := runner.Submit(context.Background(), def, startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *InvalidDefinitionError", err)
	}
	if runID != "" {
		t.Fatalf("run id = %q, want none", runID)
	}

	in := startInput()
	in.Trigger = "nowhere"
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in); !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("err = %v, want ErrUnknownTrigger", err)
	}
	if got := store.accepted(); len(got) != 0 {
		t.Fatalf("commits = %d, want none", len(got))
	}
}

func TestSubmitCommitsTheRunQueuedWithItsDefinition(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if runID != "run_1" {
		t.Fatalf("run id = %q, want run_1", runID)
	}
	commits := store.accepted()
	if len(commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(commits))
	}
	c := commits[0]
	if c.expected != NoRunStateVersion || c.state.Version != 0 || c.schedule != ScheduleQueued {
		t.Fatalf("commit = expected %d, version %d, schedule %q; want a first commit queued", c.expected, c.state.Version, c.schedule)
	}
	if c.state.Definition == "" || c.state.Status != "" || c.state.Trigger != "start" {
		t.Fatalf("state = %+v, want an unfinished run holding its definition", c.state)
	}
	due, err := store.Due(context.Background(), time.Now(), 10)
	if err != nil || !reflect.DeepEqual(due, []string{"run_1"}) {
		t.Fatalf("Due = %v, %v; want run_1", due, err)
	}
}

func TestSubmitGeneratesARunID(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	in := startInput()
	in.RunID = ""

	first, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in)
	if err != nil || first == "" {
		t.Fatalf("Submit = %q, %v; want an id", first, err)
	}
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in)
	if err != nil || second == first {
		t.Fatalf("second Submit = %q, %v; want another id than %q", second, err, first)
	}
}

func TestSubmitOfAnExistingRunIDReturnsThatRunUnchanged(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// The second definition is invalid, and nothing of it is compared.
	def := loadDefinition(t, flowDefinition)
	def.Steps[1].With = nil
	runID, err := runner.Submit(context.Background(), def, startInput())
	if err != nil || runID != "run_1" {
		t.Fatalf("Submit again = %q, %v; want run_1", runID, err)
	}
	if got := len(store.accepted()); got != 1 {
		t.Fatalf("commits = %d, want 1", got)
	}
}

// identityStore is a Store that notes the run and workflow each StartSession's
// execution context names.
type identityStore struct {
	Store
	mu   sync.Mutex
	seen []string
}

func (s *identityStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	run, _ := runIDKey.Get(ctx)
	workflow, _ := workflowKey.Get(ctx)
	version, _ := workflowVersionKey.Get(ctx)
	s.mu.Lock()
	s.seen = append(s.seen, run+" "+workflow+" "+version)
	s.mu.Unlock()
	return s.Store.StartSession(ctx, runID, ttl)
}

func TestSubmitCallsTheStoreUnderTheRunsIdentity(t *testing.T) {
	store := &identityStore{Store: NewMemoryStore()}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}))

	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if want := []string{"run_1 wf_flow 1"}; !reflect.DeepEqual(store.seen, want) {
		t.Fatalf("StartSession saw %q, want %q", store.seen, want)
	}
}

func TestResumeRequeuesAFailedRun(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("down")
	}
	runner, store := newTestRunner(t, handlers)
	ctx := context.Background()
	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	stop := serve(t, runner)
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	stop()
	if due, _ := store.Due(ctx, time.Now(), 10); len(due) != 0 {
		t.Fatalf("Due = %v, want the failed run stopped", due)
	}

	if err := runner.Resume(ctx, runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	commits := store.accepted()
	if last := commits[len(commits)-1]; last.schedule != ScheduleQueued || last.state.Status != "" {
		t.Fatalf("last commit = schedule %q, status %q; want queued, unfinished", last.schedule, last.state.Status)
	}
	if due, _ := store.Due(ctx, time.Now(), 10); !reflect.DeepEqual(due, []string{runID}) {
		t.Fatalf("Due = %v, want %s", due, runID)
	}
}

// Runner.Resume of a run no walk has begun queues it again without
// beginning it, so its first walk is not Resumed and its record starts when
// that walk does.
func TestAQueuedRunResumedBeforeAnyWalkStartsAsItsFirstWalk(t *testing.T) {
	var offset atomic.Int64
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return base.Add(time.Duration(offset.Load())) }
	log := &eventLog{}
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithClock(clock), WithObserver(log))
	ctx := context.Background()
	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if err := runner.Resume(ctx, runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	offset.Store(int64(time.Hour))
	serve(t, runner)

	result := awaitRun(t, runID, runner)
	if result.Status != StatusSucceeded {
		t.Fatalf("run = %q, %v; want succeeded", result.Status, result.Err)
	}
	if want := "2026-01-02T04:04:05.000Z"; result.Execution.StartedAt != want {
		t.Errorf("started_at = %s, want %s", result.Execution.StartedAt, want)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.runs) != 1 || log.runs[0].Resumed {
		t.Errorf("runs = %+v, want one walk, not Resumed", log.runs)
	}
}

func TestResumeRefusesWhatItCannotQueue(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()
	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	stop := serve(t, runner)
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("status = %q, want succeeded", result.Status)
	}
	stop()
	before := len(store.accepted())

	if err := runner.Resume(ctx, runID); !errors.Is(err, ErrRunFinished) {
		t.Fatalf("Resume of a succeeded run = %v, want ErrRunFinished", err)
	}
	if err := runner.Resume(ctx, "unknown"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Resume of an unknown run = %v, want ErrNoRunState", err)
	}
	if err := runner.Resume(ctx, ""); !errors.Is(err, ErrNoRunID) {
		t.Fatalf("Resume of no run = %v, want ErrNoRunID", err)
	}
	if got := len(store.accepted()); got != before {
		t.Fatalf("commits = %d, want %d", got, before)
	}
}

func TestAwaitReturnsAResultRetainedBeforeAndAfterTheCall(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()

	runner.retain("early", runner.begin("early"), Result{Status: StatusSucceeded})
	got, err := runner.Await(ctx, "early")
	if err != nil || got.Status != StatusSucceeded {
		t.Fatalf("Await after the run ended = %q, %v", got.Status, err)
	}

	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome)
	go func() {
		result, err := runner.Await(ctx, "late")
		done <- outcome{result, err}
	}()
	select {
	case o := <-done:
		t.Fatalf("Await returned before the run ended: %+v", o)
	case <-time.After(20 * time.Millisecond):
	}
	runner.retain("late", runner.begin("late"), Result{Status: StatusFailed})
	if o := <-done; o.err != nil || o.result.Status != StatusFailed {
		t.Fatalf("Await = %q, %v; want failed", o.result.Status, o.err)
	}
}

func TestAwaitEndsWithItsContext(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.Await(ctx, "never"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Await = %v, want context.Canceled", err)
	}
}

func TestAwaitWhoseContextEndsLeavesNoWaiterBehind(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.Await(ctx, "unknown"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Await = %v, want context.Canceled", err)
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.waiting) != 0 {
		t.Fatalf("waiting = %v, want empty", runner.waiting)
	}
}

func TestAwaitWhoseContextEndsLeavesTheOtherWaitersOnTheRun(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	cancelled, cancel := context.WithCancel(context.Background())

	type outcome struct {
		result Result
		err    error
	}
	gone := make(chan error)
	stays := make(chan outcome)
	go func() {
		_, err := runner.Await(cancelled, "run")
		gone <- err
	}()
	go func() {
		result, err := runner.Await(context.Background(), "run")
		stays <- outcome{result, err}
	}()
	for deadline := time.Now().Add(time.Second); ; {
		runner.mu.Lock()
		wait := runner.waiting["run"]
		held := wait != nil && wait.waiters == 2
		runner.mu.Unlock()
		if held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("both Await calls never waited on the run")
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Await = %v, want context.Canceled", err)
	}
	runner.retain("run", runner.begin("run"), Result{Status: StatusSucceeded})
	if o := <-stays; o.err != nil || o.result.Status != StatusSucceeded {
		t.Fatalf("Await = %q, %v; want succeeded", o.result.Status, o.err)
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.waiting) != 0 {
		t.Fatalf("waiting = %v, want empty", runner.waiting)
	}
}

func TestAwaitKeepsOnlyTheMostRecentResults(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithAwaitRetention(2))
	for _, id := range []string{"a", "b", "c"} {
		runner.retain(id, runner.begin(id), Result{Status: StatusSucceeded})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := runner.Await(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await of an evicted run = %v, want the deadline", err)
	}
	for _, id := range []string{"b", "c"} {
		if _, err := runner.Await(context.Background(), id); err != nil {
			t.Fatalf("Await(%q) = %v", id, err)
		}
	}
}

func TestAwaitKeepsARunThatEndsAgainAsTheNewest(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithAwaitRetention(2))
	for _, id := range []string{"a", "b", "a", "c"} {
		runner.retain(id, runner.begin(id), Result{Status: StatusSucceeded})
	}
	if !retained(runner, "a") || !retained(runner, "c") {
		t.Fatal("the two runs that ended last are not both kept")
	}
	if retained(runner, "b") {
		t.Fatal("the run that ended least recently is kept beyond the retention")
	}
}

// awaitsNothing fails the test unless Await of runID on runner is still waiting
// after a moment.
func awaitsNothing(t *testing.T, runner *Runner, runID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if result, err := runner.Await(ctx, runID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await(%q) = %q, %v; want it waiting", runID, result.Status, err)
	}
}

func TestAwaitOfAResumedRunWaitsForItsRetry(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	var calls atomic.Int64
	retrying, release := make(chan struct{}), make(chan struct{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("down")
		}
		close(retrying)
		<-release
		return nil, nil
	}
	runner := newStoreRunner(t, NewMemoryStore(), handlers, WithSchedulerClock((&manualClock{}).clock()))
	serve(t, runner)
	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("resumed"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("run = %q, want failed", result.Status)
	}
	if err := runner.Resume(context.Background(), runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	<-retrying
	awaitsNothing(t, runner, runID)
	close(release)
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("resumed run = %q, want succeeded", result.Status)
	}
}

func TestAwaitOfARunIdSubmittedAgainWaitsForTheNewRun(t *testing.T) {
	store := NewMemoryStore()
	handlers := standardHandlers(&recorder{})
	var failing atomic.Bool
	failing.Store(true)
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		if failing.Load() {
			return nil, errors.New("down")
		}
		return nil, nil
	}
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock((&manualClock{}).clock()))
	stop := serve(t, runner)
	def := loadDefinition(t, flowDefinition)
	runID, err := runner.Submit(context.Background(), def, runInput("reused"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("first run = %q, want failed", result.Status)
	}
	stop()
	if err := store.Forget(runID); err != nil {
		t.Fatalf("Forget: %v", err)
	}

	failing.Store(false)
	if _, err := runner.Submit(context.Background(), def, runInput(runID)); err != nil {
		t.Fatalf("second Submit: %v", err)
	}
	awaitsNothing(t, runner, runID)
	serve(t, runner)
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("second run = %q, want succeeded", result.Status)
	}
}

func TestAResultRetainedAfterTheRunIsQueuedAgainIsDiscarded(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("down")
	}
	runner := newStoreRunner(t, NewMemoryStore(), handlers, WithSchedulerClock((&manualClock{}).clock()))
	stop := serve(t, runner)
	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("stale"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("run = %q, want failed", result.Status)
	}
	stop()

	stale := runner.begin(runID)
	if err := runner.Resume(context.Background(), runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	runner.retain(runID, stale, Result{Status: StatusFailed})
	if retained(runner, runID) {
		t.Fatal("a walk begun before the Resume kept its Result")
	}
	awaitsNothing(t, runner, runID)
}

// Only the latest walk of a run keeps a Result: one begun before a forget is
// overtaken by the walk begun after it, and settling the overtaken walk leaves
// the current one's mark in place.
func TestOnlyTheLatestWalkOfARunKeepsItsResult(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	stale := runner.begin("run")
	runner.forget("run")
	current := runner.begin("run")
	if stale == current {
		t.Fatalf("two walks drew the same mark %d", stale)
	}
	runner.abandon("run", stale)
	runner.retain("run", stale, Result{Status: StatusFailed})
	runner.retain("run", current, Result{Status: StatusSucceeded})
	if result := awaitRun(t, "run", runner); result.Status != StatusSucceeded {
		t.Fatalf("Await = %q, want the current walk's success", result.Status)
	}
}

// A walk is settled once, by keeping its Result or abandoning it: a Result
// offered for it afterwards is discarded, and the Runner holds no mark for it.
func TestASettledWalkKeepsNoLaterResultAndLeavesNoMark(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	kept := runner.begin("kept")
	runner.retain("kept", kept, Result{Status: StatusSucceeded})
	runner.retain("kept", kept, Result{Status: StatusFailed})
	if result := awaitRun(t, "kept", runner); result.Status != StatusSucceeded {
		t.Fatalf("Await = %q, want the Result kept first", result.Status)
	}

	abandoned := runner.begin("abandoned")
	runner.abandon("abandoned", abandoned)
	runner.retain("abandoned", abandoned, Result{Status: StatusSucceeded})
	if retained(runner, "abandoned") {
		t.Fatal("an abandoned walk kept a Result")
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.marks) != 0 {
		t.Fatalf("marks = %v, want none once every walk is settled", runner.marks)
	}
}

// Forgetting one run leaves the others' places in the retention order, so the
// oldest of them is still the first evicted.
func TestForgettingARunKeepsTheOthersInTheRetentionOrder(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithAwaitRetention(2))
	for _, id := range []string{"a", "b"} {
		runner.retain(id, runner.begin(id), Result{Status: StatusSucceeded})
	}
	runner.forget("a")
	for _, id := range []string{"c", "d"} {
		runner.retain(id, runner.begin(id), Result{Status: StatusSucceeded})
	}
	if retained(runner, "b") || !retained(runner, "c") || !retained(runner, "d") {
		t.Fatalf("results = %v, want c and d, the two runs that ended last", slices.Sorted(maps.Keys(runner.results)))
	}
}

// newStoreRunner returns a Runner over store, with the engine tests'
// manifests, the Handlers handlers and a Session ttl of testTTL.
func newStoreRunner(t *testing.T, store Store, handlers map[string]Handler, opts ...RunnerOption) *Runner {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	opts = append([]RunnerOption{WithRunContext(engineContextKeys), WithSessionTTL(testTTL)}, opts...)
	runner, err := NewRunner(reg, loadEngineManifests(t), store, opts...)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner
}

// serve runs runner.Serve until the returned stop is called, or the test ends.
// stop returns once Serve has, and fails the test unless Serve returned the
// cancellation.
func serve(t *testing.T, runner *Runner) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runner.Serve(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Serve = %v, want context.Canceled", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

// awaitRun returns the Result of runID from the first of runners to end it.
func awaitRun(t *testing.T, runID string, runners ...*Runner) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	results := make(chan Result, len(runners))
	for _, r := range runners {
		go func() {
			if result, err := r.Await(ctx, runID); err == nil {
				results <- result
			}
		}()
	}
	select {
	case result := <-results:
		return result
	case <-ctx.Done():
		t.Fatalf("Await(%q): no runner ended the run", runID)
		return Result{}
	}
}

// retained reports whether runner keeps a Result for runID.
func retained(runner *Runner, runID string) bool {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	_, ok := runner.results[runID]
	return ok
}

// eventually fails the test unless cond holds within a few seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// manualClock is a Runner Clock whose timers fire only when fire is called, so
// a Serve on it polls only when it starts, when it is woken and when fire runs.
type manualClock struct {
	mu     sync.Mutex
	timers []*manualTimer
}

type manualTimer struct {
	f    func()
	done bool
}

func (c *manualClock) clock() Clock {
	return Clock{
		Now: func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
		AfterFunc: func(_ time.Duration, f func()) func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			timer := &manualTimer{f: f}
			c.timers = append(c.timers, timer)
			return func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				stopped := !timer.done
				timer.done = true
				return stopped
			}
		},
	}
}

// pending returns the timers armed and neither fired nor stopped.
func (c *manualClock) pending() []*manualTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var armed []*manualTimer
	for _, timer := range c.timers {
		if !timer.done {
			armed = append(armed, timer)
		}
	}
	return armed
}

// fire waits for a timer to be armed and fires every armed one.
func (c *manualClock) fire(t *testing.T) {
	t.Helper()
	eventually(t, "an armed timer", func() bool { return len(c.pending()) > 0 })
	c.mu.Lock()
	var due []func()
	for _, timer := range c.timers {
		if !timer.done {
			timer.done = true
			due = append(due, timer.f)
		}
	}
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

// countingStore is a Store that counts its StartSession calls.
type countingStore struct {
	Store
	sessions atomic.Int64
}

func (s *countingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	s.sessions.Add(1)
	return s.Store.StartSession(ctx, runID, ttl)
}

// keyCounter counts the Handler calls of each idempotency key.
type keyCounter struct {
	mu    sync.Mutex
	calls map[string]int
}

func (k *keyCounter) handlers() map[string]Handler {
	count := func(ctx context.Context) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.calls == nil {
			k.calls = map[string]int{}
		}
		k.calls[IdempotencyKey(ctx)]++
	}
	handlers := standardHandlers(&recorder{})
	for verb, h := range handlers {
		handlers[verb] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
			count(ctx)
			return h(ctx, fields)
		}
	}
	return handlers
}

func (k *keyCounter) snapshot() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.calls)
}

func runInput(runID string) RunInput {
	in := startInput()
	in.RunID = runID
	return in
}

func TestTwoRunnersOnOneStoreNeverDuplicateAStep(t *testing.T) {
	store := NewMemoryStore()
	counter := &keyCounter{}
	hook := WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) })
	first := newStoreRunner(t, store, counter.handlers(), WithMaxConcurrentRuns(3), hook)
	second := newStoreRunner(t, store, counter.handlers(), WithMaxConcurrentRuns(3), hook)
	const runs = 20
	ids := make([]string, runs)
	for i := range ids {
		id, err := first.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(fmt.Sprintf("run_%02d", i)))
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		ids[i] = id
	}

	stopFirst, stopSecond := serve(t, first), serve(t, second)
	for _, id := range ids {
		if result := awaitRun(t, id, first, second); result.Status != StatusSucceeded {
			t.Fatalf("run %q = %q, %v; want succeeded", id, result.Status, result.Err)
		}
	}
	stopFirst()
	stopSecond()

	calls := counter.snapshot()
	if len(calls) != 2*runs {
		t.Fatalf("idempotency keys called = %d, want %d", len(calls), 2*runs)
	}
	for key, n := range calls {
		if n != 1 {
			t.Errorf("key %q called %d times, want once", key, n)
		}
	}
	if due, _ := store.Due(context.Background(), time.Now(), runs); len(due) != 0 {
		t.Fatalf("Due = %v, want every run stopped", due)
	}
}

func TestServeShutdownLeavesARunRunningAndARestartCarriesItOn(t *testing.T) {
	store := &spyStore{inner: NewMemoryStore()}
	entered := make(chan struct{})
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	first := newStoreRunner(t, store, handlers, WithSchedulerClock((&manualClock{}).clock()))
	runID, err := first.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	stop := serve(t, first)
	<-entered
	if err := first.Serve(context.Background()); !errors.Is(err, ErrServing) {
		t.Fatalf("second Serve = %v, want ErrServing", err)
	}
	stop()

	commits := store.accepted()
	for _, c := range commits {
		if c.schedule == ScheduleFailed || c.schedule == ScheduleSucceeded {
			t.Fatalf("a commit stopped the run as %q on shutdown", c.schedule)
		}
	}
	if last := commits[len(commits)-1]; last.schedule != ScheduleRunning {
		t.Fatalf("last commit schedule = %q, want running", last.schedule)
	}
	if due, _ := store.Due(context.Background(), time.Now(), 10); !reflect.DeepEqual(due, []string{runID}) {
		t.Fatalf("Due = %v, want %s released and due", due, runID)
	}
	if retained(first, runID) {
		t.Fatal("the shut-down Runner kept a Result for a run that did not end")
	}

	counter := &keyCounter{}
	restarted := newStoreRunner(t, store, counter.handlers(), WithSchedulerClock((&manualClock{}).clock()))
	serve(t, restarted)
	if result := awaitRun(t, runID, restarted); result.Status != StatusSucceeded {
		t.Fatalf("restarted run = %q, %v; want succeeded", result.Status, result.Err)
	}
	if got := len(counter.snapshot()); got != 1 {
		t.Fatalf("restart called %d Steps, want only the mail Step the shutdown cut short", got)
	}
}

func TestAFailedRunNeverComesBackFromDue(t *testing.T) {
	store := &countingStore{Store: NewMemoryStore()}
	var mails atomic.Int64
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		mails.Add(1)
		return nil, errors.New("down")
	}
	clock := &manualClock{}
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock(clock.clock()))
	stop := serve(t, runner)
	failed, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("failed"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, failed, runner); result.Status != StatusFailed {
		t.Fatalf("run = %q, want failed", result.Status)
	}
	if due, _ := store.Due(context.Background(), time.Now(), 10); len(due) != 0 {
		t.Fatalf("Due = %v, want the failed run stopped", due)
	}

	sessions := store.sessions.Load()
	for range 3 {
		clock.fire(t)
	}
	stop()
	if got := mails.Load(); got != 1 {
		t.Fatalf("mail calls = %d, want 1", got)
	}
	if got := store.sessions.Load(); got != sessions {
		t.Fatalf("sessions started after the run failed = %d, want none", got-sessions)
	}
}

// A Submit or Resume wakes Serve only once its own Session is closed: a poll
// that lands while it is live skips the run, and on a clock that never fires
// nothing polls again.
func TestSubmitAndResumeWakeServeOnlyOnceTheRunIsDue(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	var failing atomic.Bool
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		if failing.Load() {
			return nil, errors.New("down")
		}
		return nil, nil
	}
	runner := newStoreRunner(t, NewMemoryStore(), handlers, WithSchedulerClock((&manualClock{}).clock()))
	serve(t, runner)
	for i := range 20 {
		runID := fmt.Sprintf("woken-%d", i)
		failing.Store(true)
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
			t.Fatalf("run = %q, want failed", result.Status)
		}
		failing.Store(false)
		if err := runner.Resume(context.Background(), runID); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
			t.Fatalf("resumed run = %q, want succeeded", result.Status)
		}
	}
}

func TestALostSessionIsCarriedOnByAnotherRunner(t *testing.T) {
	store, storeClock := newTestStore()
	entered, release := make(chan struct{}), make(chan struct{})
	var mails atomic.Int64
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		mails.Add(1)
		return map[string]any{"sent": "yes"}, nil
	}
	stalled := maps.Clone(handlers)
	stalled["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		close(entered)
		<-release
		return map[string]any{"customer": "late"}, nil
	}
	first := newStoreRunner(t, store, stalled, WithSchedulerClock((&manualClock{}).clock()))
	runID, err := first.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	stopFirst := serve(t, first)
	<-entered
	storeClock.Advance(testTTL + time.Second)

	second := newStoreRunner(t, store, handlers, WithSchedulerClock((&manualClock{}).clock()))
	serve(t, second)
	if result := awaitRun(t, runID, second); result.Status != StatusSucceeded {
		t.Fatalf("carried-on run = %q, %v; want succeeded", result.Status, result.Err)
	}
	close(release)
	stopFirst()

	if retained(first, runID) {
		t.Fatal("the Runner that lost the Session kept a Result for the run")
	}
	if got := mails.Load(); got != 1 {
		t.Fatalf("mail calls = %d, want 1", got)
	}
	if due, _ := store.Due(context.Background(), time.Now(), 10); len(due) != 0 {
		t.Fatalf("Due = %v, want the run stopped", due)
	}
}

func TestServeRunsAtMostMaxConcurrentRuns(t *testing.T) {
	store := NewMemoryStore()
	release := make(chan struct{})
	var active, most atomic.Int64
	handlers := standardHandlers(&recorder{})
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		<-release
		return lookup(ctx, fields)
	}
	runner := newStoreRunner(t, store, handlers, WithMaxConcurrentRuns(2), WithSchedulerClock((&manualClock{}).clock()))
	var ids []string
	for i := range 5 {
		id, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(fmt.Sprintf("run_%d", i)))
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		ids = append(ids, id)
	}

	serve(t, runner)
	eventually(t, "two runs executing", func() bool { return active.Load() == 2 })
	time.Sleep(20 * time.Millisecond)
	if got := most.Load(); got != 2 {
		t.Fatalf("runs executing at once = %d, want 2", got)
	}
	close(release)
	for _, id := range ids {
		if result := awaitRun(t, id, runner); result.Status != StatusSucceeded {
			t.Fatalf("run %q = %q, want succeeded", id, result.Status)
		}
	}
	if got := most.Load(); got != 2 {
		t.Fatalf("runs executing at once = %d, want at most 2", got)
	}
}

func TestServeReportsAResumeRefusalOncePerRun(t *testing.T) {
	store := &countingStore{Store: NewMemoryStore()}
	submitter := newStoreRunner(t, store, standardHandlers(&recorder{}))
	runID, err := submitter.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	var mu sync.Mutex
	var reported []error
	handlers := standardHandlers(&recorder{})
	delete(handlers, "component.mail.send@1")
	clock := &manualClock{}
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock(clock.clock()), WithErrorHook(func(id string, err error) {
		mu.Lock()
		defer mu.Unlock()
		if id != runID {
			t.Errorf("hook run = %q, want %q", id, runID)
		}
		reported = append(reported, err)
	}))
	// A poll that lands while the last attempt is still in flight skips the run,
	// so the timer fires until three polls after the first have each retried it.
	stop := serve(t, runner)
	eventually(t, "the run retried at each poll", func() bool {
		if store.sessions.Load() >= 5 {
			return true
		}
		clock.fire(t)
		return false
	})
	stop()

	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 1 {
		t.Fatalf("refusals reported = %d, want 1", len(reported))
	}
	var missing *MissingHandlersError
	if !errors.As(reported[0], &missing) {
		t.Fatalf("refusal = %v, want *MissingHandlersError", reported[0])
	}
	if due, _ := store.Due(context.Background(), time.Now(), 10); !reflect.DeepEqual(due, []string{runID}) {
		t.Fatalf("Due = %v, want the refused run still due", due)
	}
}

// downStore is a Store whose StartSession of runID fails, as a backend outage
// does, while down is set.
type downStore struct {
	Store
	runID    string
	down     atomic.Bool
	sessions atomic.Int64
}

func (s *downStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	if runID != s.runID {
		return s.Store.StartSession(ctx, runID, ttl)
	}
	s.sessions.Add(1)
	if s.down.Load() {
		return nil, errStoreBackend
	}
	return s.Store.StartSession(ctx, runID, ttl)
}

// Wakes arriving faster than the poll interval leave the retry timer armed, so
// a refused run is retried once the interval passes however busy Submit keeps
// the Runner.
func TestARefusedRunIsRetriedAtThePollIntervalWhileWakesKeepArriving(t *testing.T) {
	store := &downStore{Store: NewMemoryStore(), runID: "refused"}
	reported := make(chan struct{}, 1)
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()), WithErrorHook(func(string, error) {
		signal(reported)
	}))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("refused")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	store.down.Store(true)
	serve(t, runner)
	<-reported
	store.down.Store(false)

	armed := clock.pending()
	if len(armed) != 1 {
		t.Fatalf("armed timers = %d, want 1", len(armed))
	}
	for i := range 5 {
		runID := fmt.Sprintf("woken-%d", i)
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
			t.Fatalf("run %q = %q, want succeeded", runID, result.Status)
		}
	}
	if pending := clock.pending(); len(pending) != 1 || pending[0] != armed[0] {
		t.Fatal("a wake moved the retry timer")
	}
	clock.fire(t)
	if result := awaitRun(t, "refused", runner); result.Status != StatusSucceeded {
		t.Fatalf("refused run = %q, %v; want succeeded", result.Status, result.Err)
	}
}

// advancing returns clock's Clock with a Now that adds the returned offset, in
// nanoseconds, to its fixed instant, so a test moves Now by adding a duration.
func advancing(clock *manualClock) (Clock, *atomic.Int64) {
	var offset atomic.Int64
	c := clock.clock()
	base := c.Now()
	c.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	return c, &offset
}

// limitStore is a Store that records the limit of each Due call.
type limitStore struct {
	Store
	mu     sync.Mutex
	limits []int
}

func (s *limitStore) Due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	s.mu.Lock()
	s.limits = append(s.limits, limit)
	s.mu.Unlock()
	return s.Store.Due(ctx, now, limit)
}

func (s *limitStore) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.limits)
}

func (s *limitStore) last() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limits[len(s.limits)-1]
}

// Every run in flight or refused widens the limit asked of Due by one beyond
// WithMaxConcurrentRuns, so the limit says how many refusals Serve still holds.
func TestARefusedRunAnotherRunnerFinishesIsForgottenOnceDueNoLongerListsIt(t *testing.T) {
	store := &limitStore{Store: NewMemoryStore()}
	submitter := newStoreRunner(t, store, standardHandlers(&recorder{}))
	runID, err := submitter.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	reported := make(chan struct{}, 1)
	handlers := standardHandlers(&recorder{})
	delete(handlers, "component.mail.send@1")
	clock := &manualClock{}
	refusingClock, offset := advancing(clock)
	refusing := newStoreRunner(t, store, handlers, WithSchedulerClock(refusingClock), WithErrorHook(func(string, error) {
		signal(reported)
	}))
	serve(t, refusing)
	<-reported
	eventually(t, "the refusal counted in the Due limit", func() bool {
		if store.last() == DefaultMaxConcurrentRuns+1 {
			return true
		}
		clock.fire(t)
		return false
	})

	finishing := newStoreRunner(t, store.Store, standardHandlers(&recorder{}), WithSchedulerClock((&manualClock{}).clock()))
	stopFinishing := serve(t, finishing)
	if result := awaitRun(t, runID, finishing); result.Status != StatusSucceeded {
		t.Fatalf("run = %q, %v; want succeeded", result.Status, result.Err)
	}
	stopFinishing()

	// Absence from Due is told from another Session's hold by outlasting a TTL.
	polls := store.calls()
	eventually(t, "a poll that finds the run absent", func() bool {
		if store.calls() > polls {
			return true
		}
		clock.fire(t)
		return false
	})
	offset.Add(int64(testTTL + time.Second))
	eventually(t, "the Due limit back to WithMaxConcurrentRuns", func() bool {
		if store.last() == DefaultMaxConcurrentRuns {
			return true
		}
		clock.fire(t)
		return false
	})
}

// A refused run that another Session holds is omitted from Due without having
// left it, so its entry survives until the run has been absent for longer than
// a Session TTL.
func TestARefusedRunHeldAwhileElsewhereIsReportedOnceAndOneAbsentLongerThanTheTTLAgain(t *testing.T) {
	counting := &countingStore{Store: NewMemoryStore()}
	store := &limitStore{Store: counting}
	submitter := newStoreRunner(t, store, standardHandlers(&recorder{}))
	runID, err := submitter.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	var reportsA, reportsB atomic.Int64
	handlers := standardHandlers(&recorder{})
	delete(handlers, "component.mail.send@1")
	clockA := &manualClock{}
	timeA, offset := advancing(clockA)
	clockB := &manualClock{}
	runnerA := newStoreRunner(t, store, handlers, WithSchedulerClock(timeA), WithErrorHook(func(string, error) { reportsA.Add(1) }))
	runnerB := newStoreRunner(t, store, handlers, WithSchedulerClock(clockB.clock()), WithErrorHook(func(string, error) { reportsB.Add(1) }))
	serve(t, runnerA)
	serve(t, runnerB)
	eventually(t, "both Runners refusing the run", func() bool {
		if reportsA.Load() >= 1 && reportsB.Load() >= 1 {
			return true
		}
		clockA.fire(t)
		clockB.fire(t)
		return false
	})

	// poll fires one poll of runnerA and waits for its Due call.
	poll := func() {
		t.Helper()
		before := store.calls()
		clockA.fire(t)
		eventually(t, "a poll", func() bool { return store.calls() > before })
	}
	// hold takes the run's Session as another worker does, until release.
	hold := func() (release func()) {
		t.Helper()
		var session Session
		eventually(t, "the run's Session free", func() bool {
			var err error
			session, err = store.StartSession(context.Background(), runID, time.Hour)
			return err == nil
		})
		return func() { _ = session.Close(context.Background()) }
	}
	// retried fires polls until runnerA has taken the run twice more: the second
	// Session starts only once the worker of the first has ended, hook included.
	retried := func() {
		t.Helper()
		start := counting.sessions.Load()
		eventually(t, "the run retried twice", func() bool {
			if counting.sessions.Load() >= start+2 {
				return true
			}
			clockA.fire(t)
			return false
		})
	}

	release := hold()
	poll()
	poll()
	if got := store.last(); got != DefaultMaxConcurrentRuns+1 {
		t.Fatalf("Due limit while the run is held = %d, want %d: the refusal was forgotten", got, DefaultMaxConcurrentRuns+1)
	}
	release()
	retried()
	if got := reportsA.Load(); got != 1 {
		t.Fatalf("refusals reported by the Runner = %d, want 1", got)
	}

	release = hold()
	poll()
	offset.Add(int64(testTTL + time.Second))
	poll()
	poll()
	if got := store.last(); got != DefaultMaxConcurrentRuns {
		t.Fatalf("Due limit after the run was absent longer than the TTL = %d, want %d", got, DefaultMaxConcurrentRuns)
	}
	release()
	eventually(t, "the refusal reported again", func() bool {
		if reportsA.Load() == 2 {
			return true
		}
		clockA.fire(t)
		return false
	})
}

// fullDueStore is a Store whose Due, while full is set, lists runID as many
// times as the limit asks for: a batch cut at its limit.
type fullDueStore struct {
	Store
	runID string
	full  atomic.Bool
	polls atomic.Int64
}

func (s *fullDueStore) Due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	defer s.polls.Add(1)
	if s.full.Load() {
		due := make([]string, limit)
		for i := range due {
			due[i] = s.runID
		}
		return due, nil
	}
	return s.Store.Due(ctx, now, limit)
}

// A full Due batch lists the refused run for longer than a Session TTL, so a
// short batch that omits it afterwards starts its absence afresh rather than
// finding it already past the TTL.
func TestARefusedRunListedByFullBatchesRestartsItsAbsence(t *testing.T) {
	counting := &countingStore{Store: NewMemoryStore()}
	limited := &limitStore{Store: counting}
	store := &fullDueStore{Store: limited}
	submitter := newStoreRunner(t, store, standardHandlers(&recorder{}))
	runID, err := submitter.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	store.runID = runID

	var reports atomic.Int64
	handlers := standardHandlers(&recorder{})
	delete(handlers, "component.mail.send@1")
	clock := &manualClock{}
	timed, offset := advancing(clock)
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock(timed), WithErrorHook(func(string, error) { reports.Add(1) }))
	serve(t, runner)
	eventually(t, "the run refused", func() bool {
		if reports.Load() >= 1 {
			return true
		}
		clock.fire(t)
		return false
	})

	poll := func() {
		t.Helper()
		before := store.polls.Load()
		clock.fire(t)
		eventually(t, "a poll", func() bool { return store.polls.Load() > before })
	}
	var session Session
	eventually(t, "the run's Session free", func() bool {
		var err error
		session, err = limited.StartSession(context.Background(), runID, time.Hour)
		return err == nil
	})
	poll()
	store.full.Store(true)
	offset.Add(int64(testTTL + time.Second))
	poll()
	poll()
	store.full.Store(false)
	poll()
	poll()
	if got := limited.last(); got != DefaultMaxConcurrentRuns+1 {
		t.Fatalf("Due limit after a short batch omitted the run = %d, want %d: the refusal was forgotten", got, DefaultMaxConcurrentRuns+1)
	}
	_ = session.Close(context.Background())
	start := counting.sessions.Load()
	eventually(t, "the run retried", func() bool {
		if counting.sessions.Load() >= start+2 {
			return true
		}
		clock.fire(t)
		return false
	})
	if got := reports.Load(); got != 1 {
		t.Fatalf("refusals reported by the Runner = %d, want 1", got)
	}
}

// lateLosingStore is a Store whose Sessions each accept their first Commit and
// refuse every later one as lost: a backend that takes a run's running commit
// and then fails, while still answering Due.
type lateLosingStore struct {
	Store
	sessions atomic.Int64
}

func (s *lateLosingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	s.sessions.Add(1)
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &lateLosingSession{Session: session}, nil
}

type lateLosingSession struct {
	Session
	commits atomic.Int64
}

func (s *lateLosingSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if s.commits.Add(1) > 1 {
		return &SessionLostError{Err: errStoreBackend}
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

// A walk that ends on its own lost Session frees its slot with the run due
// again; the Runner takes it again only at the poll interval, and tells the
// error hook nothing.
func TestARunWhoseWalkLostItsSessionIsRetriedOnlyAtThePollInterval(t *testing.T) {
	losing := &lateLosingStore{Store: NewMemoryStore()}
	store := &limitStore{Store: losing}
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(1), WithSchedulerClock(clock.clock()),
		WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) }))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	start := losing.sessions.Load()
	serve(t, runner)

	// The first poll fills the only slot, so the walk's end polls at once.
	eventually(t, "the poll after the walk ended", func() bool { return store.calls() >= 2 })
	time.Sleep(20 * time.Millisecond)
	if got := losing.sessions.Load() - start; got != 1 {
		t.Fatalf("Sessions started before the poll interval passed = %d, want 1", got)
	}
	clock.fire(t)
	eventually(t, "the run taken again at the poll interval", func() bool { return losing.sessions.Load()-start >= 2 })
}

// staleDueStore is a Store whose Due lists the runs due as it was built,
// whatever their Schedule is now: the answer a Runner that called Due before
// another Runner stopped those runs still holds.
type staleDueStore struct {
	Store
	due []string
}

func (s *staleDueStore) Due(context.Context, time.Time, int) ([]string, error) {
	return s.due, nil
}

func TestAStaleDueNeverWalksAFailedRunAgainAndResumeStillRetriesIt(t *testing.T) {
	store := NewMemoryStore()
	var mails atomic.Int64
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		if mails.Add(1) == 1 {
			return nil, errors.New("down")
		}
		return send(ctx, fields)
	}
	hook := WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) })
	first := newStoreRunner(t, store, handlers, WithSchedulerClock((&manualClock{}).clock()), hook)
	runID, err := first.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	stopFirst := serve(t, first)
	if result := awaitRun(t, runID, first); result.Status != StatusFailed {
		t.Fatalf("run = %q, %v; want failed", result.Status, result.Err)
	}
	stopFirst()

	stale := &countingStore{Store: store}
	clock := &manualClock{}
	second := newStoreRunner(t, &staleDueStore{Store: stale, due: []string{runID}}, handlers, WithSchedulerClock(clock.clock()), hook)
	// A run is in flight until its worker ends, so a third Session started on it
	// means at least two workers took it and ended without being cancelled.
	stopSecond := serve(t, second)
	eventually(t, "the failed run taken at each poll", func() bool {
		if stale.sessions.Load() >= 3 {
			return true
		}
		clock.fire(t)
		return false
	})
	stopSecond()
	if got := mails.Load(); got != 1 {
		t.Fatalf("mail calls = %d, want 1: a stale Due walked the failed run again", got)
	}
	if retained(second, runID) {
		t.Fatal("the Runner holding a stale Due kept a Result for a run it did not end")
	}

	retrying := newStoreRunner(t, store, handlers, WithSchedulerClock((&manualClock{}).clock()), hook)
	if err := retrying.Resume(context.Background(), runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	serve(t, retrying)
	if result := awaitRun(t, runID, retrying); result.Status != StatusSucceeded {
		t.Fatalf("resumed run = %q, %v; want succeeded", result.Status, result.Err)
	}
	if got := mails.Load(); got != 2 {
		t.Fatalf("mail calls = %d, want 2", got)
	}
}

func TestAwaitReturnsEachCallerItsOwnCopyOfTheResult(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()
	kept := Result{
		Status:  StatusSucceeded,
		Outcome: map[string]any{"k": "v"},
		Vars:    map[string]any{"n": 1.0},
		Steps:   []StepResult{{ID: "a", Output: map[string]any{"o": "x"}}},
		Execution: hatua.Execution{
			Trigger: &hatua.TriggerFired{ID: "t", Payload: map[string]any{"p": "secret"}},
			Steps:   []hatua.StepRun{{ID: "a", Output: map[string]any{"o": "x"}}},
			Log:     []hatua.LogEntry{{Step: "a", Message: "m"}},
		},
	}
	runner.retain("run", runner.begin("run"), kept)

	first, err := runner.Await(ctx, "run")
	if err != nil {
		t.Fatalf("Await: %v", err)
	}
	first.Outcome["k"] = "changed"
	first.Vars["n"] = 2.0
	first.Steps[0].Output["o"] = "changed"
	first.Execution.Trigger.Payload["p"] = "[redacted]"
	first.Execution.Trigger.ID = "other"
	first.Execution.Steps[0].Output.(map[string]any)["o"] = "changed"
	first.Execution.Log[0].Message = "changed"

	second, err := runner.Await(ctx, "run")
	if err != nil {
		t.Fatalf("Await: %v", err)
	}
	if second.Outcome["k"] != "v" || second.Vars["n"] != 1.0 || second.Steps[0].Output["o"] != "x" ||
		second.Execution.Trigger.Payload["p"] != "secret" || second.Execution.Trigger.ID != "t" ||
		second.Execution.Steps[0].Output.(map[string]any)["o"] != "x" || second.Execution.Log[0].Message != "m" {
		t.Fatalf("a second Await saw the first caller's changes: %+v", second)
	}
}

func TestAwaitWaitersEachGetTheirOwnCopyOfTheResult(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()
	got := make(chan Result, 2)
	for range 2 {
		go func() {
			result, _ := runner.Await(ctx, "late")
			got <- result
		}()
	}
	// Both calls wait on the run before it is retained, so neither takes a
	// Result retained before the call.
	eventually(t, "both Awaits waiting", func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		wait := runner.waiting["late"]
		return wait != nil && wait.waiters == 2
	})
	runner.retain("late", runner.begin("late"), Result{Outcome: map[string]any{"k": "v"}})
	first, second := <-got, <-got
	first.Outcome["k"] = "changed"
	if second.Outcome["k"] != "v" {
		t.Fatalf("second waiter's Outcome = %v, want the retained value", second.Outcome)
	}
	if again, _ := runner.Await(ctx, "late"); again.Outcome["k"] != "v" {
		t.Fatalf("Outcome = %v, want the retained value", again.Outcome)
	}
}

// A Due that lists a run whose Schedule is parked by the time a worker takes
// its Session walks nothing: Store.Due lists a parked run only once its Park
// is ready, and this one waits for a Signal nobody delivers.
func TestAStaleDueNeverWalksAParkedRun(t *testing.T) {
	store := NewMemoryStore()
	var mails atomic.Int64
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		mails.Add(1)
		return send(ctx, fields)
	}
	hook := WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) })
	submitter := newStoreRunner(t, store, handlers, hook)
	runID, err := submitter.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	ctx := context.Background()
	session, err := store.StartSession(ctx, runID, testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	state, _, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	expected := state.Version
	state.Version++
	if err := session.Commit(ctx, expected, state, Change{Schedule: ScheduleParked, Park: Park{Signal: "approval"}}, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	stale := &countingStore{Store: store}
	clock := &manualClock{}
	worker := newStoreRunner(t, &staleDueStore{Store: stale, due: []string{runID}}, handlers, WithSchedulerClock(clock.clock()), hook)
	stop := serve(t, worker)
	eventually(t, "the parked run taken at each poll", func() bool {
		if stale.sessions.Load() >= 2 {
			return true
		}
		clock.fire(t)
		return false
	})
	stop()
	if got := mails.Load(); got != 0 {
		t.Fatalf("mail calls = %d, want 0: a parked run was walked", got)
	}
	if got := scheduleOf(t, store, runID); got != ScheduleParked {
		t.Fatalf("schedule = %q, want parked", got)
	}
}

// blockingDueStore is a Store whose first Due call blocks until its context
// ends and returns the context's error.
type blockingDueStore struct {
	Store
	calls atomic.Int64
}

func (s *blockingDueStore) Due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	if s.calls.Add(1) == 1 {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	return s.Store.Due(ctx, now, limit)
}

// A Due that blocks until its context ends does not stall Serve: each call is
// bounded by a Session ttl, and the next poll asks again.
func TestAServeWhoseDueBlocksPollsAgainOnceTheCallTimesOut(t *testing.T) {
	store := &blockingDueStore{Store: NewMemoryStore()}
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()), WithSessionTTL(50*time.Millisecond))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	serve(t, runner)

	clock.fire(t)
	if result := awaitRun(t, "run_1", runner); result.Status != StatusSucceeded {
		t.Fatalf("run = %q, %v; want succeeded", result.Status, result.Err)
	}
	if got := store.calls.Load(); got < 2 {
		t.Fatalf("Due calls = %d, want at least 2", got)
	}
}

// steppingClock is a Runner Clock whose time moves only when advance is
// called, and which fires each timer whose time advance reaches.
type steppingClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*steppingTimer
}

type steppingTimer struct {
	at   time.Time
	f    func()
	done bool
}

func newSteppingClock() *steppingClock {
	return &steppingClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *steppingClock) clock() Clock {
	return Clock{
		Now: func() time.Time {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.now
		},
		AfterFunc: func(d time.Duration, f func()) func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			timer := &steppingTimer{at: c.now.Add(d), f: f}
			c.timers = append(c.timers, timer)
			return func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				was := !timer.done
				timer.done = true
				return was
			}
		},
	}
}

func (c *steppingClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var fire []func()
	for _, timer := range c.timers {
		if !timer.done && !timer.at.After(c.now) {
			timer.done = true
			fire = append(fire, timer.f)
		}
	}
	c.mu.Unlock()
	for _, f := range fire {
		f()
	}
}

const signalPark = `
  - { id: approve, use: core.signal@1, with: { name: approval } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.approve.payload.by}}" } }`

// parkedRun is the Schedule, the Park and the inbox a MemoryStore holds for a
// run, read without taking its Session.
type parkedRun struct {
	schedule Schedule
	park     Park
	inbox    []SignalEntry
}

func storedPark(store *MemoryStore, runID string) parkedRun {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runID]
	if run == nil {
		return parkedRun{}
	}
	return parkedRun{run.schedule, run.park, slices.Clone(run.inbox)}
}

func scheduleReaches(t *testing.T, store *MemoryStore, runID string, want Schedule) {
	t.Helper()
	eventually(t, "the run to be "+string(want), func() bool {
		return storedPark(store, runID).schedule == want
	})
}

func TestASignalCarriesOnAParkedRunAServeHolds(t *testing.T) {
	store := NewMemoryStore()
	rec := &recorder{}
	clock := newSteppingClock()
	runner := newStoreRunner(t, store, standardHandlers(rec), WithSchedulerClock(clock.clock()))
	serve(t, runner)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, parkDefinition(signalPark)), runInput("run_s")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run_s", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s, want waiting", result.Status)
	}

	if err := runner.Signal(context.Background(), "run_s", "approval", map[string]any{"by": "Grace"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	scheduleReaches(t, store, "run_s", ScheduleSucceeded)
}

func TestATimedWaitResumesWhenTheClockReachesItsWakeTime(t *testing.T) {
	store := NewMemoryStore()
	clock := newSteppingClock()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	serve(t, runner)
	def := parkDefinition(`
  - { id: pause, use: core.wait@1, with: { for: 60000 } }
  - { id: notify, use: component.mail.send@1, with: { to: after } }`)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run_t")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run_t", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s, want waiting", result.Status)
	}

	clock.advance(30 * time.Second)
	time.Sleep(20 * time.Millisecond)
	if got := storedPark(store, "run_t").schedule; got != ScheduleParked {
		t.Fatalf("schedule before the wake time = %s, want parked", got)
	}
	clock.advance(30 * time.Second)
	scheduleReaches(t, store, "run_t", ScheduleSucceeded)
}

func TestAFreshRunnerCarriesOnTheRunsAStoreHoldsParked(t *testing.T) {
	store := NewMemoryStore()
	clock := newSteppingClock()
	first := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	stop := serve(t, first)
	def := parkDefinition(`
  - { id: pause, use: core.wait@1, with: { for: 60000 } }
  - { id: approve, use: core.signal@1, with: { name: approval } }`)
	if _, err := first.Submit(context.Background(), loadDefinition(t, def), runInput("run_f")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	awaitRun(t, "run_f", first)
	stop()

	clock.advance(time.Minute)
	second := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	serve(t, second)
	// The wait is over, so the second Runner parks the run on the signal.
	eventually(t, "the run to park on the signal", func() bool {
		return storedPark(store, "run_f").park.Signal == "approval"
	})
	if err := second.Signal(context.Background(), "run_f", "approval", nil); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	scheduleReaches(t, store, "run_f", ScheduleSucceeded)
}

func TestSignalRefusesWhatStoreDeliverRefuses(t *testing.T) {
	store := NewMemoryStore()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(newSteppingClock().clock()))
	ctx := context.Background()
	if err := runner.Signal(ctx, "", "approval", nil); !errors.Is(err, ErrNoRunID) {
		t.Errorf("Signal with no run id = %v, want ErrNoRunID", err)
	}
	if err := runner.Signal(ctx, "nobody", "approval", nil); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("Signal to an unknown run = %v, want ErrRunNotFound", err)
	}
	serve(t, runner)
	if _, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("run_done")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	scheduleReaches(t, store, "run_done", ScheduleSucceeded)
	if err := runner.Signal(ctx, "run_done", "approval", nil); !errors.Is(err, ErrRunFinished) {
		t.Errorf("Signal to a finished run = %v, want ErrRunFinished", err)
	}
}

func TestASignalToAFailedRunIsKeptForItsResume(t *testing.T) {
	store := NewMemoryStore()
	var down atomic.Bool
	down.Store(true)
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		if down.Load() {
			return nil, errors.New("down")
		}
		return send(ctx, fields)
	}
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock(newSteppingClock().clock()))
	serve(t, runner)
	def := parkDefinition(`
  - { id: notify, use: component.mail.send@1, with: { to: first } }
  - { id: approve, use: core.signal@1, with: { name: approval } }`)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run_x")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	scheduleReaches(t, store, "run_x", ScheduleFailed)

	if err := runner.Signal(context.Background(), "run_x", "approval", nil); err != nil {
		t.Fatalf("Signal to a failed run: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := storedPark(store, "run_x"); got.schedule != ScheduleFailed || len(got.inbox) != 1 {
		t.Fatalf("stored = %s with %d signals, want failed holding the signal", got.schedule, len(got.inbox))
	}

	down.Store(false)
	if err := runner.Resume(context.Background(), "run_x"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	scheduleReaches(t, store, "run_x", ScheduleSucceeded)
}

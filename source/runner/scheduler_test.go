package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	hatua "hatua.dev/go"
)

// panickingLookup returns standardHandlers whose CRM lookup panics while
// panics is set.
func panickingLookup(panics *atomic.Bool) map[string]Handler {
	handlers := standardHandlers(&recorder{})
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		if panics.Load() {
			panic("the handler broke")
		}
		return lookup(ctx, fields)
	}
	return handlers
}

// loggedPanic reports whether rec holds a record msg naming the type of a
// string panic.
func loggedPanic(rec *logtest.Recorder, msg string) bool {
	for _, r := range rec.Records() {
		if r.Message == msg && r.Attrs["panic_type"] == "string" {
			return true
		}
	}
	return false
}

// scheduleOf returns the Schedule store holds for the run runID.
func scheduleOf(t *testing.T, store Store, runID string) Schedule {
	t.Helper()
	ctx := context.Background()
	session, err := store.StartSession(ctx, runID, testTTL)
	if err != nil {
		t.Fatalf("StartSession(%q): %v", runID, err)
	}
	defer func() { _ = session.Close(ctx) }()
	_, schedule, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load(%q): %v", runID, err)
	}
	return schedule
}

func TestAHandlerPanicUnderServeFailsTheRunAndFreesItsSlot(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	store := NewMemoryStore()
	reported := make(chan error, 4)
	rec := logtest.New()
	runner := newStoreRunner(t, store, panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
		WithLogger(logging.Wrap(rec, logging.HandlerOptions{})),
		WithErrorHook(func(_ string, err error) { reported <- err }))
	serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("panicked"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	result := awaitRun(t, runID, runner)
	if result.Status != StatusFailed || !errors.Is(result.Err, errPanicked) {
		t.Fatalf("run = %s, %v; want failed with errPanicked", result.Status, result.Err)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, errPanicked) {
			t.Fatalf("error hook = %v, want errPanicked", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the error hook was not told of the panic")
	}
	if got := scheduleOf(t, store, runID); got != ScheduleFailed {
		t.Fatalf("Schedule = %q, want %q", got, ScheduleFailed)
	}
	if !loggedPanic(rec, "run panicked") {
		t.Fatalf("records = %v, want the panic logged by its type", rec.Records())
	}

	panics.Store(false)
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("second"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, second, runner); result.Status != StatusSucceeded {
		t.Fatalf("second run = %s, %v; want succeeded on the freed slot", result.Status, result.Err)
	}
	if err := runner.Resume(context.Background(), runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("resumed run = %s, %v; want succeeded", result.Status, result.Err)
	}
}

func TestAPanickingErrorHookLeavesTheProcessAndTheSlot(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	var calls atomic.Int64
	rec := logtest.New()
	runner := newStoreRunner(t, NewMemoryStore(), panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
		WithLogger(logging.Wrap(rec, logging.HandlerOptions{})),
		WithErrorHook(func(string, error) {
			calls.Add(1)
			panic("the hook broke")
		}))
	serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("panicked"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("run = %s, want failed", result.Status)
	}
	eventually(t, "the error hook called", func() bool { return calls.Load() == 1 })
	eventually(t, "the hook's panic logged", func() bool { return loggedPanic(rec, "error hook panicked") })

	panics.Store(false)
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("second"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, second, runner); result.Status != StatusSucceeded {
		t.Fatalf("second run = %s, %v; want succeeded", result.Status, result.Err)
	}
}

func TestABlockedErrorHookHoldsNeitherTheSlotNorServesReturn(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	entered, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	runner := newStoreRunner(t, NewMemoryStore(), panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
		WithErrorHook(func(string, error) {
			close(entered)
			<-unblock
		}))
	stop := serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("panicked"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
		t.Fatalf("run = %s, want failed", result.Status)
	}
	<-entered

	panics.Store(false)
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("second"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, second, runner); result.Status != StatusSucceeded {
		t.Fatalf("second run = %s, %v; want succeeded while the hook is blocked", result.Status, result.Err)
	}

	returned := make(chan struct{})
	go func() {
		stop()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return while the error hook is blocked")
	}
}

// A queued Run State holding no definition is refused by every worker alike, so
// the worker stops the run and Await returns the refusal as its failure.
func TestARunStateWithoutADefinitionEndsFailedAndAwaitReturnsTheRefusal(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	session, err := store.StartSession(ctx, "empty", testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	state := RunState{RunID: "empty", Trigger: "start"}
	if err := session.Commit(ctx, NoRunStateVersion, state, Change{Schedule: ScheduleQueued}, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reported := make(chan error, 1)
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock((&manualClock{}).clock()),
		WithErrorHook(func(_ string, err error) { reported <- err }))
	serve(t, runner)

	result := awaitRun(t, "empty", runner)
	var invalid *InvalidRunStateError
	if result.Status != StatusFailed || !errors.As(result.Err, &invalid) {
		t.Fatalf("result = %q, %v; want failed with an *InvalidRunStateError", result.Status, result.Err)
	}
	if err := <-reported; !errors.As(err, &invalid) {
		t.Fatalf("error hook = %v, want an *InvalidRunStateError", err)
	}
	if got := scheduleOf(t, store, "empty"); got != ScheduleFailed {
		t.Fatalf("schedule = %q, want failed", got)
	}
}

// downRunsStore is a Store whose StartSession fails, as a backend outage does,
// for each run id down holds. refused holds each run id it has failed a
// StartSession for.
type downRunsStore struct {
	Store
	mu      sync.Mutex
	down    map[string]bool
	refused map[string]bool
}

func (s *downRunsStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	s.mu.Lock()
	down := s.down[runID]
	if down {
		if s.refused == nil {
			s.refused = map[string]bool{}
		}
		s.refused[runID] = true
	}
	s.mu.Unlock()
	if down {
		return nil, errStoreBackend
	}
	return s.Store.StartSession(ctx, runID, ttl)
}

// wasRefused reports whether s has failed a StartSession for the run runID.
func (s *downRunsStore) wasRefused(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[runID]
}

func (s *downRunsStore) recover(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.down, runID)
}

// Due lists the older of two refused runs first at every poll, so with one
// slot the retry polls take turns between them rather than giving the slot to
// the older run each time: the newer run is carried on once it recovers,
// although the older one never does.
func TestRetryPollsTakeTurnsAmongRefusedRunsSoNoneHoldsTheOnlySlot(t *testing.T) {
	store := &downRunsStore{Store: NewMemoryStore()}
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(1),
		WithSchedulerClock(clock.clock()))
	for _, runID := range []string{"older", "newer"} {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	store.down = map[string]bool{"older": true, "newer": true}
	serve(t, runner)
	// Neither run has been refused when Serve starts, so the freed slot after
	// the older run's refusal takes the newer one without a tick. A tick firing
	// meanwhile would hand the slot back to the refused older run. The refusals
	// are read off the Store, not the error hook: with one slot the Runner
	// holds one hook call at a time, and drops the newer run's report while the
	// older run's call has not returned.
	eventually(t, "both runs refused", func() bool {
		return store.wasRefused("older") && store.wasRefused("newer")
	})

	store.recover("newer")
	eventually(t, "the newer run carried on", func() bool {
		if retained(runner, "newer") {
			return true
		}
		clock.fire(t)
		return false
	})
	if result := awaitRun(t, "newer", runner); result.Status != StatusSucceeded {
		t.Fatalf("newer run = %q, %v; want succeeded", result.Status, result.Err)
	}
}

// A Store that rejects the commit failing a panicked run leaves it running, so
// the run keeps no Result and is retried only at a poll interval: a wake that
// starts another run passes it over, and the next retry poll carries it on.
func TestAPanickedRunWhoseFailedCommitIsRejectedKeepsNoResultAndWaitsForTheRetryPoll(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	store := &stopRefusingStore{MemoryStore: NewMemoryStore(), err: errStoreBackend}
	clock := &manualClock{}
	reported := make(chan error, 4)
	runner := newStoreRunner(t, store, panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock(clock.clock()),
		WithErrorHook(func(_ string, err error) { reported <- err }))
	serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("panicked"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, errPanicked) {
			t.Fatalf("error hook = %v, want errPanicked", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the error hook was not told of the panic")
	}
	if got := scheduleOf(t, store, runID); got != ScheduleRunning {
		t.Fatalf("Schedule = %q, want %q", got, ScheduleRunning)
	}

	panics.Store(false)
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("second"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, second, runner); result.Status != StatusSucceeded {
		t.Fatalf("second run = %s, %v; want succeeded", result.Status, result.Err)
	}
	if retained(runner, runID) {
		t.Fatal("the panicked run keeps a Result its Store does not hold, or was retaken at a wake")
	}

	clock.fire(t)
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("retried run = %s, %v; want succeeded at the retry poll", result.Status, result.Err)
	}
	select {
	case err := <-reported:
		t.Fatalf("error hook told again: %v", err)
	default:
	}
}

// A recorder panicking on the succeeded record runs after the final commit
// stored the run succeeded, so Await reports the run succeeded and the panic
// goes to the error hook alone.
func TestARecorderPanicAfterTheSucceededCommitLeavesAwaitReportingSuccess(t *testing.T) {
	store := NewMemoryStore()
	reported := make(chan error, 4)
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}),
		WithSchedulerClock((&manualClock{}).clock()),
		WithRecorder(func(x hatua.Execution) {
			if x.Status == hatua.RunSucceeded {
				panic("the recorder broke")
			}
		}),
		WithErrorHook(func(_ string, err error) { reported <- err }))
	serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("recorded"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded || result.Err != nil {
		t.Fatalf("run = %s, %v; want succeeded", result.Status, result.Err)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, errPanicked) {
			t.Fatalf("error hook = %v, want errPanicked", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the error hook was not told of the panic")
	}
	if got := scheduleOf(t, store, runID); got != ScheduleSucceeded {
		t.Fatalf("Schedule = %q, want %q", got, ScheduleSucceeded)
	}
}

// A panic after the run's parking commit leaves the run parked, so its wake
// timer is armed as for any other park.
func TestARecorderPanicAfterTheParkingCommitArmsTheRunsWakeTimer(t *testing.T) {
	store := NewMemoryStore()
	clock := newSteppingClock()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}),
		WithSchedulerClock(clock.clock()),
		WithRecorder(func(x hatua.Execution) {
			if x.Status == hatua.RunWaiting {
				panic("the recorder broke")
			}
		}))
	serve(t, runner)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 60000 } }`)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s (%v), want waiting", result.Status, result.Err)
	}
	wake := storedPark(store, "run").park.Wake
	if !slices.ContainsFunc(armedClockTimers(clock), func(timer *steppingTimer) bool { return timer.at.Equal(wake) }) {
		t.Fatalf("no timer is armed for the wake time %s", wake)
	}
}

// panickingOpenSealer is a Sealer whose Open panics for the run panicRun.
type panickingOpenSealer struct {
	Sealer
	panicRun string
	opens    atomic.Int64
}

func (s *panickingOpenSealer) Open(ctx context.Context, scope SecretScope, sealed []byte) ([]byte, error) {
	if scope.RunID == s.panicRun {
		s.opens.Add(1)
		panic("the sealer broke")
	}
	return s.Sealer.Open(ctx, scope, sealed)
}

// A panic before the running commit leaves the run queued as the oldest due
// run, so with one slot it would be started again at every freed slot. It is
// refused instead, and the healthy run queued after it runs on that slot.
func TestARunPanickingBeforeItsRunningCommitDoesNotHoldTheOnlySlot(t *testing.T) {
	vault, err := hatua.LoadManifests([]byte(vaultManifest))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	reg := NewRegistry()
	if err := reg.Register("component.vault.call@1", func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	sealer := &panickingOpenSealer{Sealer: newSecretsSealer(t), panicRun: "a_broken"}
	var reports atomic.Int64
	runner, err := NewRunner(reg, append(loadEngineManifests(t), vault...), NewMemoryStore(),
		WithRunContext(engineContextKeys), WithSessionTTL(testTTL), WithSealer(sealer),
		WithMaxConcurrentRuns(1), WithSchedulerClock((&manualClock{}).clock()),
		WithErrorHook(func(string, error) { reports.Add(1) }))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	for _, runID := range []string{"a_broken", "b_healthy"} {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, sealedRunDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	serve(t, runner)

	if result := awaitRun(t, "b_healthy", runner); result.Status != StatusSucceeded {
		t.Fatalf("healthy run = %s, %v; want succeeded", result.Status, result.Err)
	}
	if got := sealer.opens.Load(); got != 1 {
		t.Errorf("the broken run was started %d times without a retry poll, want 1", got)
	}
	if retained(runner, "a_broken") {
		t.Error("the broken run keeps a Result, want none: its Store still holds it queued")
	}
	eventually(t, "the panic reported", func() bool { return reports.Load() == 1 })
}

// hookedStore is a Store whose Sessions call afterCommit once a Commit the
// Store accepted returns, and afterClose once Close returns, when either is set.
type hookedStore struct {
	Store
	afterCommit func(state RunState, change Change)
	afterClose  func(runID string)
}

func (s *hookedStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &hookedSession{Session: session, store: s, runID: runID}, nil
}

type hookedSession struct {
	Session
	store *hookedStore
	runID string
}

func (s *hookedSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if err := s.Session.Commit(ctx, expected, state, change, entries); err != nil {
		return err
	}
	if s.store.afterCommit != nil {
		s.store.afterCommit(state, change)
	}
	return nil
}

func (s *hookedSession) Close(ctx context.Context) error {
	err := s.Session.Close(ctx)
	if s.store.afterClose != nil {
		s.store.afterClose(s.runID)
	}
	return err
}

// queueEmptyRun commits a queued Run State holding no definition for runID.
func queueEmptyRun(t *testing.T, store Store, runID string) {
	t.Helper()
	ctx := context.Background()
	session, err := store.StartSession(ctx, runID, testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	state := RunState{RunID: runID, Trigger: "start"}
	if err := session.Commit(ctx, NoRunStateVersion, state, Change{Schedule: ScheduleQueued}, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// A run the Host forgets and submits again under the same id, once a worker has
// stopped it as unresumable and released its Session but before the worker
// keeps the refusal, has the replacement's Result: the refusal belongs to the
// run that was forgotten.
func TestAReplacementSubmittedAsAStoppedRunsSessionClosesDoesNotAwaitTheRefusal(t *testing.T) {
	inner := NewMemoryStore()
	queueEmptyRun(t, inner, "empty")
	store := &hookedStore{Store: inner}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithPollInterval(10*time.Millisecond))
	// stopped is set by the Commit that stops the empty run, and taken by the
	// Close of its Session that follows, so the replacement's own Sessions pass.
	var stopped atomic.Bool
	replaced := make(chan error, 1)
	store.afterCommit = func(state RunState, change Change) {
		if state.RunID == "empty" && change.Schedule == ScheduleFailed {
			stopped.Store(true)
		}
	}
	store.afterClose = func(runID string) {
		if runID != "empty" || !stopped.Swap(false) {
			return
		}
		if err := inner.Forget("empty"); err != nil {
			replaced <- err
			return
		}
		_, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("empty"))
		replaced <- err
	}
	serve(t, runner)

	result := awaitRun(t, "empty", runner)
	if err := <-replaced; err != nil {
		t.Fatalf("replacement: %v", err)
	}
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %q, %v; want the replacement's success", result.Status, result.Err)
	}
}

// A run stopped as unresumable while Serve shuts down keeps its failed Result:
// the stop is committed whatever Serve's context, so an Await on a live context
// returns it.
func TestAStoppedRefusalCommittedAsServeShutsDownIsAwaited(t *testing.T) {
	inner := NewMemoryStore()
	queueEmptyRun(t, inner, "empty")
	store := &hookedStore{Store: inner}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock((&manualClock{}).clock()))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.afterCommit = func(state RunState, change Change) {
		if state.RunID == "empty" && change.Schedule == ScheduleFailed {
			cancel()
		}
	}
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx) }()
	if err := <-served; !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve = %v, want context.Canceled", err)
	}

	result := awaitRun(t, "empty", runner)
	var invalid *InvalidRunStateError
	if result.Status != StatusFailed || !errors.As(result.Err, &invalid) {
		t.Fatalf("result = %q, %v; want failed with an *InvalidRunStateError", result.Status, result.Err)
	}
}

// With one slot kept busy by a steady stream of fresh runs, every tick lands
// while the slot is held, and every freed slot has a fresh run to take. The
// retry waits for the freed slot, and the refused run takes it first, so a run
// whose backend recovers is carried on within a few intervals.
func TestARefusedRunIsRetriedUnderASteadyStreamOfFreshRuns(t *testing.T) {
	store := &downRunsStore{Store: NewMemoryStore()}
	clock := &manualClock{}
	started, release := make(chan string, 16), make(chan struct{})
	handlers := standardHandlers(&recorder{})
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		if runID, _ := runIDKey.Get(ctx); strings.HasPrefix(runID, "fresh") {
			started <- runID
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return lookup(ctx, fields)
	}
	reported := make(chan string, 4)
	runner := newStoreRunner(t, store, handlers, WithMaxConcurrentRuns(1),
		WithSchedulerClock(clock.clock()),
		WithErrorHook(func(runID string, _ error) { reported <- runID }))
	submit := func(runID string) {
		t.Helper()
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	submit("stuck")
	store.down = map[string]bool{"stuck": true}
	serve(t, runner)
	select {
	case runID := <-reported:
		if runID != "stuck" {
			t.Fatalf("error hook told of %q, want stuck", runID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the refusal was not reported")
	}

	store.recover("stuck")
	submit("fresh_0")
	<-started
	for i := 1; i <= 4 && !retained(runner, "stuck"); i++ {
		submit(fmt.Sprintf("fresh_%d", i))
		clock.fire(t)
		release <- struct{}{}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("interval %d: the next fresh run did not start", i)
		}
	}
	if !retained(runner, "stuck") {
		t.Fatal("the recovered run was not carried on within four intervals of fresh runs")
	}
	if result := awaitRun(t, "stuck", runner); result.Status != StatusSucceeded {
		t.Fatalf("recovered run = %q, %v; want succeeded", result.Status, result.Err)
	}
}

// A hook that never returns holds its call's slot, so with one slot every
// later report is dropped and logged by run and error type, rather than each
// starting a goroutine that piles up behind the stalled hook.
func TestErrorHookCallsAreBoundedAndAReportOverTheBoundIsLoggedAndDropped(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	var calls atomic.Int64
	rec := logtest.New()
	runner := newStoreRunner(t, NewMemoryStore(), panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
		WithLogger(logging.Wrap(rec, logging.HandlerOptions{})),
		WithErrorHook(func(string, error) {
			calls.Add(1)
			<-unblock
		}))
	serve(t, runner)

	runIDs := []string{"panic_0", "panic_1", "panic_2", "panic_3"}
	for _, runID := range runIDs {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	for _, runID := range runIDs {
		if result := awaitRun(t, runID, runner); result.Status != StatusFailed {
			t.Fatalf("run %q = %s, want failed", runID, result.Status)
		}
	}
	dropped := func() map[any]bool {
		runs := map[any]bool{}
		for _, r := range rec.Records() {
			if r.Message != "error hook report dropped" {
				continue
			}
			if r.Attrs["error_type"] == "" || r.Attrs["error_type"] == nil {
				t.Errorf("dropped report logged without its error type: %v", r.Attrs)
			}
			for key, value := range r.Attrs {
				if strings.Contains(fmt.Sprint(value), errPanicked.Error()) {
					t.Errorf("dropped report logs the error's text in %s: %v", key, value)
				}
			}
			runs[r.Attrs["run_id"]] = true
		}
		return runs
	}
	eventually(t, "three reports dropped", func() bool { return len(dropped()) == len(runIDs)-1 })
	if got := calls.Load(); got != 1 {
		t.Fatalf("error hook called %d times while its one slot is held, want 1", got)
	}
}

// Each error-hook call frees its slot as the hook returns, so reports made one
// after another, more of them than the hooks have slots, all reach the hook.
func TestEachErrorHookCallFreesItsSlotAsTheHookReturns(t *testing.T) {
	var panics atomic.Bool
	panics.Store(true)
	var calls atomic.Int64
	runner := newStoreRunner(t, NewMemoryStore(), panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
		WithErrorHook(func(string, error) { calls.Add(1) }))
	serve(t, runner)

	for i := range 3 {
		runID := fmt.Sprintf("panic_%d", i)
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
		eventually(t, fmt.Sprintf("the report of %s", runID), func() bool { return calls.Load() == int64(i+1) })
	}
	eventually(t, "every hook slot freed", func() bool { return len(runner.hooks) == 0 })
}

// stallingStore is a Store whose StartSession of the run stalled waits for its
// ctx to end, as one waiting on an unreachable backend does, while stall is
// set.
type stallingStore struct {
	Store
	stall atomic.Bool
}

func (s *stallingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	if runID == "stalled" && s.stall.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Store.StartSession(ctx, runID, ttl)
}

// A worker's StartSession is bounded by a Session ttl, so a backend that
// stalls it frees the only slot within the ttl rather than when Serve ends.
func TestAStalledStartSessionFreesTheWorkersSlotWithinASessionTTL(t *testing.T) {
	store := &stallingStore{Store: NewMemoryStore()}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(1),
		WithSessionTTL(500*time.Millisecond), WithSchedulerClock((&manualClock{}).clock()))
	for _, runID := range []string{"stalled", "healthy"} {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	store.stall.Store(true)
	serve(t, runner)

	if result := awaitRun(t, "healthy", runner); result.Status != StatusSucceeded {
		t.Fatalf("healthy run = %q, %v; want succeeded once the stalled worker frees its slot", result.Status, result.Err)
	}
}

// scriptedDueStore is a Store whose Due returns due, or fails with err when it
// is set, whatever the limit.
type scriptedDueStore struct {
	Store
	due []string
	err error
}

func (s *scriptedDueStore) Due(context.Context, time.Time, int) ([]string, error) {
	return s.due, s.err
}

// pollScheduler returns the scheduler of a Serve on a Runner over a
// scriptedDueStore listing due, each of whose runs another Session holds, so a
// worker poll starts ends at once without touching the scheduler's state.
func pollScheduler(t *testing.T, maxRuns int, due []string, opts ...RunnerOption) (*scheduler, *scriptedDueStore) {
	t.Helper()
	inner := NewMemoryStore()
	for _, runID := range due {
		if _, err := inner.StartSession(context.Background(), runID, testTTL); err != nil {
			t.Fatalf("StartSession(%q): %v", runID, err)
		}
	}
	store := &scriptedDueStore{Store: inner, due: due}
	opts = append([]RunnerOption{WithMaxConcurrentRuns(maxRuns), WithSchedulerClock((&manualClock{}).clock())}, opts...)
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), opts...)
	return &scheduler{runner: runner, inFlight: map[string]bool{}, refused: map[string]refusal{}, ended: make(chan string, maxRuns)}, store
}

// drain waits for every worker s has started to end.
func (s *scheduler) drain() {
	for range s.attempts {
		<-s.ended
	}
}

func TestAPollStartsNoMoreWorkersThanItHasFreeSlots(t *testing.T) {
	s, _ := pollScheduler(t, 1, []string{"a", "b"})

	full, served := s.poll(context.Background(), false)
	s.drain()
	if !full || !served {
		t.Fatalf("poll = full %v, served %v; want both", full, served)
	}
	if s.attempts != 1 || !s.inFlight["a"] || s.inFlight["b"] {
		t.Fatalf("poll started %d workers, in flight %v; want one, for a", s.attempts, s.inFlight)
	}
}

// A batch shorter than the limit asked of Due lists every due run, so a poll
// with a slot still free has left nothing behind.
func TestAShortDueBatchWithASlotStillFreeIsNotFull(t *testing.T) {
	s, _ := pollScheduler(t, 2, []string{"a"})

	full, served := s.poll(context.Background(), false)
	s.drain()
	if full || !served {
		t.Fatalf("poll = full %v, served %v; want not full and served", full, served)
	}
}

// A batch as long as the limit asked of Due may be cut at the limit, so a poll
// reports it full even when the runs it skips leave a slot free.
func TestADueBatchAsLongAsTheLimitIsFullWithASlotStillFree(t *testing.T) {
	s, store := pollScheduler(t, 2, []string{"a"})
	store.due = []string{"a", "a"}

	full, served := s.poll(context.Background(), false)
	s.drain()
	if !full || !served {
		t.Fatalf("poll = full %v, served %v; want both", full, served)
	}
	if s.attempts != 1 {
		t.Fatalf("poll started %d workers, want one, leaving a slot free", s.attempts)
	}
}

func TestARetryPollRecordsTheWorkerItStartsForARefusedRun(t *testing.T) {
	s, _ := pollScheduler(t, 1, []string{"refused"})
	s.refused["refused"] = refusal{reported: true}

	s.poll(context.Background(), true)
	s.drain()
	if got := s.refused["refused"]; got.attempted != 1 || !got.reported {
		t.Fatalf("refused entry = %+v, want it reported and attempted by worker 1", got)
	}
}

// A batch as long as the limit asked of Due may be cut at the limit, so a
// refused run it omits keeps its entry however long it has been absent.
func TestAFullDueBatchKeepsARefusedRunItOmits(t *testing.T) {
	s, _ := pollScheduler(t, 1, []string{"a", "b"})
	now := s.runner.clock.Now()
	s.refused["gone"] = refusal{missingSince: now.Add(-testTTL - time.Second)}

	s.poll(context.Background(), false)
	s.drain()
	if _, ok := s.refused["gone"]; !ok {
		t.Fatal("a full batch dropped the refused run it omits")
	}
}

// A Due that fails is logged by its error type, and the poll reports it had a
// free slot and left nothing behind, so neither a pending retry nor a freed
// slot polls again before the next wake or interval.
func TestAPollWhoseDueFailsLogsItAndLeavesNothingBehind(t *testing.T) {
	rec := logtest.New()
	s, store := pollScheduler(t, 1, nil, WithLogger(logging.Wrap(rec, logging.HandlerOptions{})))
	store.err = errStoreBackend

	full, served := s.poll(context.Background(), true)
	if full || !served {
		t.Fatalf("poll = full %v, served %v; want not full and served", full, served)
	}
	var logged bool
	for _, r := range rec.Records() {
		if r.Message == "due runs not listed" {
			logged = r.Attrs["error_type"] == fmt.Sprintf("%T", errStoreBackend)
		}
	}
	if !logged {
		t.Fatalf("records = %v, want the failed Due logged with its error type", rec.Records())
	}
}

// refusedThenEnded refuses the run "refused" once, through a Store whose
// StartSession of it fails, then lets the retry poll carry it on with handlers
// and returns the Runner's Store, its clock and the run's Result once it is
// kept. queue puts the run on the Store before Serve starts.
func refusedThenEnded(t *testing.T, handlers map[string]Handler, queue func(*Runner, Store)) (*limitStore, *manualClock, Result) {
	t.Helper()
	inner := NewMemoryStore()
	down := &downStore{Store: inner, runID: "refused"}
	store := &limitStore{Store: down}
	clock := &manualClock{}
	reported := make(chan struct{}, 1)
	runner := newStoreRunner(t, store, handlers, WithSchedulerClock(clock.clock()),
		WithErrorHook(func(string, error) { signal(reported) }))
	queue(runner, inner)
	down.down.Store(true)
	serve(t, runner)
	<-reported
	down.down.Store(false)
	clock.fire(t)
	return store, clock, awaitRun(t, "refused", runner)
}

// A refused run whose retry ends it — succeeded, failed by a panic, or stopped
// as unresumable — leaves the refusals Serve holds, so the limit asked of Due
// falls back to WithMaxConcurrentRuns rather than counting it while it stays
// absent.
func TestARefusedRunThatEndsLeavesTheRefusals(t *testing.T) {
	submit := func(runner *Runner, _ Store) {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput("refused")); err != nil {
			t.Fatalf("Submit: %v", err)
		}
	}
	var panics atomic.Bool
	panics.Store(true)
	for _, tt := range []struct {
		name     string
		handlers map[string]Handler
		queue    func(*Runner, Store)
		want     Status
	}{
		{"succeeded", standardHandlers(&recorder{}), submit, StatusSucceeded},
		{"panicked", panickingLookup(&panics), submit, StatusFailed},
		{"stopped", standardHandlers(&recorder{}), func(_ *Runner, store Store) { queueEmptyRun(t, store, "refused") }, StatusFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store, clock, result := refusedThenEnded(t, tt.handlers, tt.queue)
			if result.Status != tt.want {
				t.Fatalf("run = %q, %v; want %q", result.Status, result.Err, tt.want)
			}
			eventually(t, "the Due limit back to WithMaxConcurrentRuns", func() bool {
				if store.last() == DefaultMaxConcurrentRuns {
					return true
				}
				clock.fire(t)
				return false
			})
		})
	}
}

// A walk cut short by Serve's shutdown keeps no Result and leaves the Runner
// holding no mark for it.
func TestAWalkCutShortByShutdownLeavesNoMark(t *testing.T) {
	entered := make(chan struct{})
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	runner := newStoreRunner(t, NewMemoryStore(), handlers, WithSchedulerClock((&manualClock{}).clock()))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	stop := serve(t, runner)
	<-entered
	stop()

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.marks) != 0 || len(runner.results) != 0 {
		t.Fatalf("marks = %v, results = %v; want neither for a walk that did not end", runner.marks, runner.results)
	}
}

// holdingStore is a Store whose Sessions block each Commit that moves a run
// named in hold to its Schedule there, after the Store has taken it and until
// the channel is closed, so the run stays in flight past a chosen commit. dues
// counts its Due calls, the polls Serve made.
type holdingStore struct {
	Store
	hold map[string]holdAt
	dues atomic.Int64
}

func (s *holdingStore) Due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	s.dues.Add(1)
	return s.Store.Due(ctx, now, limit)
}

type holdAt struct {
	schedule Schedule
	release  chan struct{}
}

func (s *holdingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &holdingSession{Session: session, hold: s.hold[runID]}, nil
}

type holdingSession struct {
	Session
	hold holdAt
}

func (s *holdingSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	err := s.Session.Commit(ctx, expected, state, change, entries)
	if s.hold.release != nil && change.Schedule == s.hold.schedule {
		<-s.hold.release
	}
	return err
}

func TestASignalledRunEndingAfterAnotherIsCarriedOnWithoutAPollInterval(t *testing.T) {
	memory := NewMemoryStore()
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	relA := sync.OnceFunc(func() { close(releaseA) })
	relB := sync.OnceFunc(func() { close(releaseB) })
	store := &holdingStore{Store: memory, hold: map[string]holdAt{
		"run_a": {ScheduleParked, releaseA},
		"run_b": {ScheduleSucceeded, releaseB},
	}}
	// The manual clock fires no poll interval, so only a wake or a freed slot
	// polls.
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(2),
		WithSchedulerClock((&manualClock{}).clock()))
	serve(t, runner)
	// Cleanups run last in first, so a failing test frees both workers before
	// Serve's cleanup waits for them.
	t.Cleanup(func() { relA(); relB() })
	ctx := context.Background()

	if _, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("run_b")); err != nil {
		t.Fatalf("Submit(run_b): %v", err)
	}
	scheduleReaches(t, memory, "run_b", ScheduleSucceeded)
	if _, err := runner.Submit(ctx, loadDefinition(t, parkDefinition(signalPark)), runInput("run_a")); err != nil {
		t.Fatalf("Submit(run_a): %v", err)
	}
	scheduleReaches(t, memory, "run_a", ScheduleParked)

	// Both runs are in flight, each held past its last commit, as the Signal
	// wakes Serve.
	if err := runner.Signal(ctx, "run_a", "approval", map[string]any{"by": "Grace"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	eventually(t, "the signal's wake to be read", func() bool { return len(wokenRuns(runner)) == 0 })
	dues := store.dues.Load()
	relB()
	if result := awaitRun(t, "run_b", runner); result.Status != StatusSucceeded {
		t.Fatalf("run_b = %s, want succeeded", result.Status)
	}
	// A worker keeps its Result before it reports its end, so run_a is held
	// until Serve has polled for run_b's freed slot: run_b's end is handled
	// first, and must leave run_a's missed wake in place.
	eventually(t, "the poll at run_b's end", func() bool { return store.dues.Load() > dues })
	relA()
	scheduleReaches(t, memory, "run_a", ScheduleSucceeded)
}

// wokenRuns returns the run ids woken since Serve last read the wake.
func wokenRuns(r *Runner) []string {
	r.wokenMu.Lock()
	defer r.wokenMu.Unlock()
	return slices.Sorted(maps.Keys(r.woken))
}

func TestASignalledRunEndingBesideASpareSlotIsCarriedOnAndAnotherRunsEndDoesNotPoll(t *testing.T) {
	memory := NewMemoryStore()
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	relA := sync.OnceFunc(func() { close(releaseA) })
	relB := sync.OnceFunc(func() { close(releaseB) })
	store := &holdingStore{Store: memory, hold: map[string]holdAt{
		"run_a": {ScheduleParked, releaseA},
		"run_b": {ScheduleSucceeded, releaseB},
	}}
	// A spare slot, so no poll finds every slot busy: only a wake, or the end
	// of a run a wake found in flight, polls. The manual clock fires no poll
	// interval.
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(3),
		WithSchedulerClock((&manualClock{}).clock()))
	type endOf struct {
		runID  string
		polled bool
	}
	ends := make(chan endOf, 3)
	runner.endHandled = func(runID string, polled bool) { ends <- endOf{runID, polled} }
	serve(t, runner)
	t.Cleanup(func() { relA(); relB() })
	ctx := context.Background()

	if _, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("run_b")); err != nil {
		t.Fatalf("Submit(run_b): %v", err)
	}
	scheduleReaches(t, memory, "run_b", ScheduleSucceeded)
	if _, err := runner.Submit(ctx, loadDefinition(t, parkDefinition(signalPark)), runInput("run_a")); err != nil {
		t.Fatalf("Submit(run_a): %v", err)
	}
	scheduleReaches(t, memory, "run_a", ScheduleParked)

	before := store.dues.Load()
	if err := runner.Signal(ctx, "run_a", "approval", map[string]any{"by": "Grace"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	eventually(t, "the signal's wake to be read and polled", func() bool {
		return len(wokenRuns(runner)) == 0 && store.dues.Load() > before
	})
	dues := store.dues.Load()
	relB()
	if result := awaitRun(t, "run_b", runner); result.Status != StatusSucceeded {
		t.Fatalf("run_b = %s, want succeeded", result.Status)
	}
	// run_b's worker reports its end after it keeps its Result, so Await
	// returning does not mean Serve has handled that end; the seam does.
	if end := <-ends; end.runID != "run_b" || end.polled {
		t.Fatalf("end handled = %+v, want run_b's, with no poll: the wake named run_a alone", end)
	}
	if got := store.dues.Load(); got != dues {
		t.Fatalf("Due called %d times at run_b's end, want none: the wake named run_a alone", got-dues)
	}
	relA()
	if end := <-ends; end.runID != "run_a" || !end.polled {
		t.Fatalf("end handled = %+v, want run_a's, with the poll its wake left", end)
	}
	// The seam is called before the poll it decided on, so the count is read
	// at the end of the worker that poll started, which no poll follows.
	if end := <-ends; end.runID != "run_a" || end.polled {
		t.Fatalf("end handled = %+v, want the carried-on run_a's, with no poll", end)
	}
	if got := store.dues.Load(); got != dues+1 {
		t.Fatalf("Due called %d times at run_a's end, want exactly the one poll its wake left", got-dues)
	}
	scheduleReaches(t, memory, "run_a", ScheduleSucceeded)
}

func TestServeReturningLeavesNoWokenRun(t *testing.T) {
	memory := NewMemoryStore()
	release := make(chan struct{})
	rel := sync.OnceFunc(func() { close(release) })
	store := &holdingStore{Store: memory, hold: map[string]holdAt{"run_a": {ScheduleParked, release}}}
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	stop := serve(t, runner)
	t.Cleanup(rel)
	ctx := context.Background()

	if _, err := runner.Submit(ctx, loadDefinition(t, parkDefinition(signalPark)), runInput("run_a")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	scheduleReaches(t, memory, "run_a", ScheduleParked)
	// The poll timer is the only timer: a signal-only park arms none. Serve
	// stops it only as it enters its shutdown, so its stopping says Serve is
	// draining.
	eventually(t, "the poll timer to be armed", func() bool { return len(clock.pending()) == 1 })

	// run_a's worker is held, so Serve's shutdown waits for it and reads no
	// wake meanwhile.
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	eventually(t, "Serve to enter its shutdown", func() bool { return len(clock.pending()) == 0 })
	if err := runner.Signal(ctx, "run_a", "approval", nil, WithSignalID("sig_1")); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	if got := wokenRuns(runner); len(got) != 0 {
		t.Fatalf("woken runs while Serve drains = %v, want none", got)
	}
	rel()
	<-stopped
	if got := wokenRuns(runner); len(got) != 0 {
		t.Fatalf("woken runs after Serve returned = %v, want none", got)
	}
}

func TestAResumeOfARunStillInFlightIsCarriedOnWithoutAPollInterval(t *testing.T) {
	memory := NewMemoryStore()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = failingLookup(errors.New("busy"))
	// The recorder holds the worker after its failed run let its Session go,
	// so the run is free to resume and still in flight.
	held, release := make(chan struct{}), make(chan struct{})
	rel := sync.OnceFunc(func() { close(release) })
	var hold sync.Once
	runner := newStoreRunner(t, memory, handlers, WithSchedulerClock((&manualClock{}).clock()),
		WithRecorder(func(x hatua.Execution) {
			if x.Status == hatua.RunFailed {
				hold.Do(func() { close(held); <-release })
			}
		}))
	serve(t, runner)
	t.Cleanup(rel)
	ctx := context.Background()

	if _, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("run_c")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	<-held
	if err := runner.Resume(ctx, "run_c"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	eventually(t, "the resume's wake to be read", func() bool { return len(wokenRuns(runner)) == 0 })
	rel()
	scheduleReaches(t, memory, "run_c", ScheduleSucceeded)
}

// heldOnceStore is a Store whose first StartSession reports ErrSessionHeld.
type heldOnceStore struct {
	Store
	held atomic.Bool
}

func (s *heldOnceStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	if s.held.CompareAndSwap(false, true) {
		return nil, ErrSessionHeld
	}
	return s.Store.StartSession(ctx, runID, ttl)
}

func TestAWorkerThatFindsTheSessionHeldKeepsTheRunsWakeTimer(t *testing.T) {
	store := NewMemoryStore()
	clock := newSteppingClock()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	stop := serve(t, runner)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 60000 } }`)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s, want waiting", result.Status)
	}
	stop()
	if got := armedClockTimers(clock); len(got) != 0 {
		t.Errorf("armed timers after Serve returned = %d, want none", len(got))
	}
	park := storedPark(store, "run").park
	if park.Wake.IsZero() {
		t.Fatalf("stored park = %+v, want a wake time", park)
	}

	held := newStoreRunner(t, &heldOnceStore{Store: store}, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	s := &scheduler{runner: held, inFlight: map[string]bool{}, refused: map[string]refusal{},
		ended: make(chan string, 1), timers: map[string]wakeTimer{}}
	s.arm("run", park)
	s.work(context.Background(), "run", 1)
	<-s.ended
	if got := armedTimers(s); !slices.Equal(got, []string{"run"}) {
		t.Fatalf("timers after a worker found the Session held = %q, want [run]", got)
	}
}

// armedTimers returns the run ids the scheduler holds a wake timer for.
func armedTimers(s *scheduler) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.timers))
}

func TestARunAnsweredBeforeItsSignalTimeoutStopsItsTimer(t *testing.T) {
	store := NewMemoryStore()
	clock := newSteppingClock()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	serve(t, runner)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 60000 } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.approve.payload.by}}" } }`)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run_d")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run_d", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s, want waiting", result.Status)
	}
	// The poll interval's timer and the signal's deadline.
	if got := len(armedClockTimers(clock)); got != 2 {
		t.Fatalf("armed timers while parked = %d, want 2", got)
	}

	if err := runner.Signal(context.Background(), "run_d", "approval", map[string]any{"by": "Grace"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	scheduleReaches(t, store, "run_d", ScheduleSucceeded)
	eventually(t, "the deadline's timer to stop", func() bool { return len(armedClockTimers(clock)) == 1 })
}

// armedClockTimers returns the timers clock holds neither fired nor stopped.
func armedClockTimers(c *steppingClock) []*steppingTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var armed []*steppingTimer
	for _, timer := range c.timers {
		if !timer.done {
			armed = append(armed, timer)
		}
	}
	return armed
}

func TestArmReplacesAndClearsARunsWakeTimer(t *testing.T) {
	clock := &manualClock{}
	runner := newStoreRunner(t, NewMemoryStore(), standardHandlers(&recorder{}), WithSchedulerClock(clock.clock()))
	s := &scheduler{runner: runner, timers: map[string]wakeTimer{}}
	wake := Park{Wake: clock.clock().Now().Add(time.Minute)}

	s.arm("run", wake)
	first := clock.pending()[0]
	s.arm("run", wake)
	if got := len(clock.pending()); got != 1 {
		t.Fatalf("armed timers after re-arming = %d, want the replacement alone", got)
	}
	// A timer already firing as it is replaced leaves the replacement armed.
	first.f()
	<-runner.wake
	if got := armedTimers(s); !slices.Equal(got, []string{"run"}) {
		t.Fatalf("timers after the replaced one fired = %q, want [run]", got)
	}

	s.arm("run", Park{Signal: "approval"})
	if got := armedTimers(s); len(got) != 0 || len(clock.pending()) != 0 {
		t.Fatalf("timers after a park with no wake time = %q, %d armed; want none", got, len(clock.pending()))
	}

	s.arm("run", wake)
	s.disarm("run")
	if got := armedTimers(s); len(got) != 0 || len(clock.pending()) != 0 {
		t.Fatalf("timers after disarm = %q, %d armed; want none", got, len(clock.pending()))
	}

	s.arm("run", wake)
	clock.fire(t)
	if got := armedTimers(s); len(got) != 0 {
		t.Fatalf("timers after the armed one fired = %q, want none", got)
	}
}

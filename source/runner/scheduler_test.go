package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	runner := newStoreRunner(t, store, panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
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
	runner := newStoreRunner(t, NewMemoryStore(), panickingLookup(&panics), WithMaxConcurrentRuns(1),
		WithSchedulerClock((&manualClock{}).clock()),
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
// for each run id down holds.
type downRunsStore struct {
	Store
	mu   sync.Mutex
	down map[string]bool
}

func (s *downRunsStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	s.mu.Lock()
	down := s.down[runID]
	s.mu.Unlock()
	if down {
		return nil, errStoreBackend
	}
	return s.Store.StartSession(ctx, runID, ttl)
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
	var reports sync.Map
	clock := &manualClock{}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithMaxConcurrentRuns(1),
		WithSchedulerClock(clock.clock()),
		WithErrorHook(func(runID string, _ error) { reports.Store(runID, true) }))
	for _, runID := range []string{"older", "newer"} {
		if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), runInput(runID)); err != nil {
			t.Fatalf("Submit(%q): %v", runID, err)
		}
	}
	store.down = map[string]bool{"older": true, "newer": true}
	serve(t, runner)
	eventually(t, "both runs refused", func() bool {
		_, older := reports.Load("older")
		_, newer := reports.Load("newer")
		if older && newer {
			return true
		}
		clock.fire(t)
		return false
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

package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

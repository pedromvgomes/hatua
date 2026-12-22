package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// doneWatchContext is a context whose first Done call closes waiting. A Submit
// that finds a Submit of the same run id in flight on its Runner calls Done
// first as it starts waiting on that one, so a test holding the first Submit
// can tell when the second is committed to waiting for it.
type doneWatchContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func newDoneWatchContext() *doneWatchContext {
	return &doneWatchContext{Context: context.Background(), waiting: make(chan struct{})}
}

func (c *doneWatchContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

// submitRetriedDuringTheFirst submits order-7 on first and then on retry, the
// second while the first is inside its Commit, which store holds until the
// second has returned — on another Runner — or is waiting for the first — on
// the same Runner — and then lets end. It returns the error of the first and
// the outcome of the second.
func submitRetriedDuringTheFirst(t *testing.T, first, retry *Runner, store *spyStore, end error) (firstErr error, retryID string, retryErr error) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	store.mu.Lock()
	store.refuse = func(n int) error {
		if n == 1 {
			close(entered)
			<-release
		}
		return end
	}
	store.mu.Unlock()

	in := startInput()
	in.RunID = "order-7"
	ctx := context.Background()

	firstDone := make(chan error, 1)
	go func() {
		_, err := first.Submit(ctx, loadDefinition(t, flowDefinition), in)
		firstDone <- err
	}()
	<-entered

	type outcome struct {
		id  string
		err error
	}
	retryCtx := newDoneWatchContext()
	retryDone := make(chan outcome, 1)
	go func() {
		id, err := retry.Submit(retryCtx, loadDefinition(t, flowDefinition), in)
		retryDone <- outcome{id, err}
	}()

	var got outcome
	if retry == first {
		<-retryCtx.waiting
		close(release)
		got = <-retryDone
	} else {
		got = <-retryDone
		close(release)
	}
	return <-firstDone, got.id, got.err
}

// storedRunState loads the Run State of runID straight from store's MemoryStore.
func storedRunState(t *testing.T, store *spyStore, runID string) error {
	t.Helper()
	ctx := context.Background()
	session, err := store.inner.StartSession(ctx, runID, time.Minute)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer session.Close(ctx)
	_, _, err = session.Load(ctx)
	return err
}

// A Submit retried while the first Submit of the same RunID holds the run's
// Session returns what the first returns: when the first fails, a caller told
// its run was queued would have no Run State to Await. The id comes with the
// error because the first's Commit may have stored the run.
func TestSubmitRetriedWhileTheFirstFailsReturnsTheFirstsError(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	refused := errors.New("store refuses the commit")

	firstErr, retryID, retryErr := submitRetriedDuringTheFirst(t, runner, runner, store, refused)

	if !errors.Is(firstErr, refused) {
		t.Fatalf("first Submit = %v, want the store's refusal", firstErr)
	}
	if !errors.Is(retryErr, refused) || retryID != "order-7" {
		t.Fatalf("retried Submit = %q, %v; want the store's refusal and the run id", retryID, retryErr)
	}
	if err := storedRunState(t, store, "order-7"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load = %v, want ErrNoRunState", err)
	}
}

func TestSubmitRetriedWhileTheFirstSucceedsReturnsTheSameRunCommittedOnce(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))

	firstErr, retryID, retryErr := submitRetriedDuringTheFirst(t, runner, runner, store, nil)

	if firstErr != nil {
		t.Fatalf("first Submit: %v", firstErr)
	}
	if retryErr != nil || retryID != "order-7" {
		t.Fatalf("retried Submit = %q, %v; want order-7 and no error", retryID, retryErr)
	}
	if got := len(store.accepted()); got != 1 {
		t.Fatalf("commits = %d, want 1", got)
	}
	if err := storedRunState(t, store, "order-7"); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

// twoRunners returns two Runners queueing on one spyStore, as two processes
// sharing a Host's Store do.
func twoRunners(t *testing.T) (a, b *Runner, store *spyStore) {
	t.Helper()
	store = &spyStore{inner: NewMemoryStore()}
	return newStoreRunner(t, store, standardHandlers(&recorder{})),
		newStoreRunner(t, store, standardHandlers(&recorder{})), store
}

// A Submit retried on a second Runner while the first Runner's Submit holds the
// run's Session and has not committed cannot tell whether the run will exist, so
// it returns ErrSubmitContended with the run id: acknowledging the run leaves a
// caller to Await one that is never stored when the first Submit fails.
func TestSubmitOnAnotherRunnerWhileTheFirstFailsIsContendedAndStoresNothing(t *testing.T) {
	a, b, store := twoRunners(t)
	refused := errors.New("store refuses the commit")

	firstErr, retryID, retryErr := submitRetriedDuringTheFirst(t, a, b, store, refused)

	if !errors.Is(firstErr, refused) {
		t.Fatalf("first Submit = %v, want the store's refusal", firstErr)
	}
	if !errors.Is(retryErr, ErrSubmitContended) || !errors.Is(retryErr, ErrSessionHeld) || retryID != "order-7" {
		t.Fatalf("retried Submit = %q, %v; want ErrSubmitContended matching ErrSessionHeld and the run id", retryID, retryErr)
	}
	if want := ErrSubmitContended.Error() + `: run "order-7"`; retryErr.Error() != want {
		t.Fatalf("retried Submit error = %q, want %q", retryErr.Error(), want)
	}
	if err := storedRunState(t, store, "order-7"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load = %v, want ErrNoRunState", err)
	}
}

func TestSubmitOnAnotherRunnerWhileTheFirstSucceedsIsContendedAndARetryReturnsTheRun(t *testing.T) {
	a, b, store := twoRunners(t)

	firstErr, retryID, retryErr := submitRetriedDuringTheFirst(t, a, b, store, nil)

	if firstErr != nil {
		t.Fatalf("first Submit: %v", firstErr)
	}
	if !errors.Is(retryErr, ErrSubmitContended) || retryID != "order-7" {
		t.Fatalf("retried Submit = %q, %v; want ErrSubmitContended and the run id", retryID, retryErr)
	}
	in := startInput()
	in.RunID = "order-7"
	if id, err := b.Submit(context.Background(), loadDefinition(t, flowDefinition), in); err != nil || id != "order-7" {
		t.Fatalf("Submit once the first ended = %q, %v; want order-7 and no error", id, err)
	}
	if got := len(store.accepted()); got != 1 {
		t.Fatalf("commits = %d, want 1", got)
	}
}

// storingFailureStore is a Store whose Sessions store the first Commit they are
// given and then fail it, as a backend that loses the acknowledgement does.
type storingFailureStore struct {
	Store
}

func (s *storingFailureStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &storingFailureSession{Session: session}, nil
}

type storingFailureSession struct {
	Session
	failed bool
}

func (s *storingFailureSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if err := s.Session.Commit(ctx, expected, state, change, entries); err != nil || s.failed {
		return err
	}
	s.failed = true
	return errStoreBackend
}

// A Submit whose creating Commit fails returns the run id generated for it, since
// the run may be stored, and a retry with that id returns the run without
// creating a second one.
func TestSubmitWhoseCommitFailsReturnsTheGeneratedIDAndARetryReturnsTheRun(t *testing.T) {
	inner := NewMemoryStore()
	runner := newStoreRunner(t, &storingFailureStore{Store: inner}, standardHandlers(&recorder{}))
	in := startInput()
	in.RunID = ""
	ctx := context.Background()

	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), in)
	if !errors.Is(err, errStoreBackend) || runID == "" {
		t.Fatalf("Submit = %q, %v; want the generated id and the store's error", runID, err)
	}

	in.RunID = runID
	again, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), in)
	if err != nil || again != runID {
		t.Fatalf("retried Submit = %q, %v; want %q", again, err, runID)
	}
	due, err := inner.Due(ctx, time.Now(), 10)
	if err != nil || len(due) != 1 || due[0] != runID {
		t.Fatalf("Due = %v, %v; want the one run", due, err)
	}
}

// A Submit that reuses the id of a run this Runner kept a Result for, whose Run
// State was then removed, drops that Result before its creating Commit: when
// the Commit lands and reports an error, and the retry finds the new run
// stored, Await still waits for the new run rather than returning the earlier
// one's Result.
func TestARetriedSubmitOfAReusedIDAwaitsTheNewRunWhenItsCommitLandedAndFailed(t *testing.T) {
	inner := NewMemoryStore()
	runner := newStoreRunner(t, &storingFailureStore{Store: inner}, standardHandlers(&recorder{}))
	runner.retain("order-7", runner.begin("order-7"), Result{Status: StatusFailed, Err: errors.New("the earlier run")})
	if err := inner.Forget("order-7"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	ctx := context.Background()

	if _, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("order-7")); !errors.Is(err, errStoreBackend) {
		t.Fatalf("Submit = %v, want the store's error", err)
	}
	if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("order-7")); err != nil || id != "order-7" {
		t.Fatalf("retried Submit = %q, %v; want order-7 and no error", id, err)
	}
	awaitsNothing(t, runner, "order-7")
}

// A Submit that waits on a Submit of the same id whose create panics is told the
// Submit is contended, not that the run was queued: nothing was stored for it
// to Await.
func TestASubmitWaitingOnOneThatPanicsIsContended(t *testing.T) {
	var armed atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	clock := func() time.Time {
		if armed.Swap(false) {
			close(entered)
			<-release
			panic("clock failed")
		}
		return time.Now()
	}
	runner := newStoreRunner(t, NewMemoryStore(), standardHandlers(&recorder{}), WithClock(clock))
	ctx := context.Background()
	armed.Store(true)

	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_, _ = runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("order-7"))
	}()
	<-entered

	type outcome struct {
		id  string
		err error
	}
	waitCtx := newDoneWatchContext()
	waited := make(chan outcome, 1)
	go func() {
		id, err := runner.Submit(waitCtx, loadDefinition(t, flowDefinition), runInput("order-7"))
		waited <- outcome{id, err}
	}()
	<-waitCtx.waiting
	close(release)

	if p := <-recovered; p == nil {
		t.Fatal("the first Submit returned instead of panicking")
	}
	got := <-waited
	if !errors.Is(got.err, ErrSubmitContended) || got.id != "order-7" {
		t.Fatalf("waiting Submit = %q, %v; want ErrSubmitContended and the run id", got.id, got.err)
	}
}

// faultyStore is a Store whose calls fail as a backend's do: StartSession with
// startErr, after waiting for startGate when it is set, Lookup with lookupErr,
// a Session's Load with loadErr, and a Session's Commit with commitErr, after
// storing the Commit when commitLands is set, and its Inbox with inboxErr. Each is left to the Store it
// wraps while unset. A Load names the run loadRunID in the Run State it
// returns, when that is set. starts counts the StartSession calls.
type faultyStore struct {
	Store
	startGate   chan struct{}
	startErr    error
	lookupErr   error
	loadErr     error
	commitErr   error
	commitLands bool
	inboxErr    error
	loadRunID   string
	starts      atomic.Int64
}

func (s *faultyStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	if s.starts.Add(1) == 1 && s.startGate != nil {
		<-s.startGate
	}
	if s.startErr != nil {
		return nil, s.startErr
	}
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &faultySession{Session: session, store: s}, nil
}

func (s *faultyStore) Lookup(ctx context.Context, runID string) (Schedule, bool, error) {
	if s.lookupErr != nil {
		return "", false, s.lookupErr
	}
	return s.Store.Lookup(ctx, runID)
}

type faultySession struct {
	Session
	store *faultyStore
}

func (s *faultySession) Load(ctx context.Context) (RunState, Schedule, error) {
	if s.store.loadErr != nil {
		return RunState{}, "", s.store.loadErr
	}
	state, schedule, err := s.Session.Load(ctx)
	if s.store.loadRunID != "" {
		state.RunID = s.store.loadRunID
	}
	return state, schedule, err
}

func (s *faultySession) Inbox(ctx context.Context) ([]SignalEntry, error) {
	if s.store.inboxErr != nil {
		return nil, s.store.inboxErr
	}
	return s.Session.Inbox(ctx)
}

func (s *faultySession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if s.store.commitErr == nil {
		return s.Session.Commit(ctx, expected, state, change, entries)
	}
	if s.store.commitLands {
		if err := s.Session.Commit(ctx, expected, state, change, entries); err != nil {
			return err
		}
	}
	return s.store.commitErr
}

// A Submit refused before its creating Commit certainly stored nothing, so it
// returns no run id, whatever refused it.
func TestASubmitRefusedBeforeItsCommitReturnsNoRunID(t *testing.T) {
	ctx := context.Background()
	t.Run("start session", func(t *testing.T) {
		runner := newStoreRunner(t, &faultyStore{Store: NewMemoryStore(), startErr: errStoreBackend}, standardHandlers(&recorder{}))
		if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, errStoreBackend) || id != "" {
			t.Fatalf("Submit = %q, %v; want no id and the store's error", id, err)
		}
	})
	t.Run("lookup of a held run", func(t *testing.T) {
		inner := NewMemoryStore()
		if _, err := inner.StartSession(ctx, "run_1", testTTL); err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		runner := newStoreRunner(t, &faultyStore{Store: inner, lookupErr: errStoreBackend}, standardHandlers(&recorder{}))
		if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, errStoreBackend) || id != "" {
			t.Fatalf("Submit = %q, %v; want no id and the store's error", id, err)
		}
	})
	t.Run("load", func(t *testing.T) {
		runner := newStoreRunner(t, &faultyStore{Store: NewMemoryStore(), loadErr: errStoreBackend}, standardHandlers(&recorder{}))
		if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, errStoreBackend) || id != "" {
			t.Fatalf("Submit = %q, %v; want no id and the store's error", id, err)
		}
	})
	t.Run("unsealable secret", func(t *testing.T) {
		var tokens []any
		runner := sealedRunEngine(t, NewMemoryStore(), &tokens).runner
		if id, err := runner.Submit(ctx, loadDefinition(t, sealedRunDefinition), startInput()); !errors.Is(err, errNoSealer) || id != "" {
			t.Fatalf("Submit = %q, %v; want no id and errNoSealer", id, err)
		}
	})
}

// A creating Commit refused as a version conflict means another writer
// committed the run meanwhile: Submit returns the run when a Load finds it,
// and otherwise the run id with the conflict, since the run may yet be stored.
func TestASubmitWhoseCommitConflictsReturnsTheRunOnlyWhenALoadFindsIt(t *testing.T) {
	ctx := context.Background()
	t.Run("stored", func(t *testing.T) {
		store := &faultyStore{Store: NewMemoryStore(), commitErr: ErrVersionConflict, commitLands: true}
		runner := newStoreRunner(t, store, standardHandlers(&recorder{}))
		if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); err != nil || id != "run_1" {
			t.Fatalf("Submit = %q, %v; want run_1 and no error", id, err)
		}
	})
	t.Run("not stored", func(t *testing.T) {
		store := &faultyStore{Store: NewMemoryStore(), commitErr: ErrVersionConflict}
		runner := newStoreRunner(t, store, standardHandlers(&recorder{}))
		if id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, ErrVersionConflict) || id != "run_1" {
			t.Fatalf("Submit = %q, %v; want run_1 and the conflict", id, err)
		}
	})
}

// A Submit waiting on one of the same id that fails before its Commit returns
// that failure without a run id, and makes no call of its own; one whose
// context ends first returns the context's error.
func TestASubmitWaitingOnOneRefusedBeforeItsCommitReturnsNoRunID(t *testing.T) {
	store := &faultyStore{Store: NewMemoryStore(), startGate: make(chan struct{}), startErr: errStoreBackend}
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}))
	ctx := context.Background()

	type outcome struct {
		id  string
		err error
	}
	first := make(chan outcome, 1)
	go func() {
		id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
		first <- outcome{id, err}
	}()
	eventually(t, "the first Submit inside StartSession", func() bool { return store.starts.Load() == 1 })

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if id, err := runner.Submit(cancelled, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, context.Canceled) || id != "" {
		t.Fatalf("Submit on an ended context = %q, %v; want no id and context.Canceled", id, err)
	}

	waitCtx := newDoneWatchContext()
	waited := make(chan outcome, 1)
	go func() {
		id, err := runner.Submit(waitCtx, loadDefinition(t, flowDefinition), startInput())
		waited <- outcome{id, err}
	}()
	<-waitCtx.waiting
	close(store.startGate)

	if got := <-first; !errors.Is(got.err, errStoreBackend) || got.id != "" {
		t.Fatalf("first Submit = %q, %v; want no id and the store's error", got.id, got.err)
	}
	if got := <-waited; !errors.Is(got.err, errStoreBackend) || got.id != "" {
		t.Fatalf("waiting Submit = %q, %v; want no id and the first's error", got.id, got.err)
	}
	if got := store.starts.Load(); got != 1 {
		t.Fatalf("StartSession called %d times, want once: the waiting Submit makes no call of its own", got)
	}
}

package runner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// submitRetriedDuringTheFirst submits order-7 on first and then on retry, the
// second while the first is inside its Commit, which store holds until the
// second has either returned or had time to start waiting, and then lets end. It
// returns the error of the first and the outcome of the second.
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
	retryDone := make(chan outcome, 1)
	go func() {
		id, err := retry.Submit(ctx, loadDefinition(t, flowDefinition), in)
		retryDone <- outcome{id, err}
	}()

	var got outcome
	select {
	case got = <-retryDone:
		close(release)
	case <-time.After(50 * time.Millisecond):
		close(release)
		got = <-retryDone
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
	waited := make(chan outcome, 1)
	go func() {
		id, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), runInput("order-7"))
		waited <- outcome{id, err}
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)

	if p := <-recovered; p == nil {
		t.Fatal("the first Submit returned instead of panicking")
	}
	got := <-waited
	if !errors.Is(got.err, ErrSubmitContended) || got.id != "order-7" {
		t.Fatalf("waiting Submit = %q, %v; want ErrSubmitContended and the run id", got.id, got.err)
	}
}

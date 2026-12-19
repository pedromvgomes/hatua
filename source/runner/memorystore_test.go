package runner

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	hatua "hatua.dev/go"
)

// fakeClock is a manually advanced clock for a MemoryStore.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

const testTTL = 30 * time.Second

func newTestStore() (*MemoryStore, *fakeClock) {
	clock := newFakeClock()
	return NewMemoryStore(WithMemoryStoreClock(clock.Now)), clock
}

func startSession(t *testing.T, store *MemoryStore, runID string) Session {
	t.Helper()
	session, err := store.StartSession(context.Background(), runID, testTTL)
	if err != nil {
		t.Fatalf("StartSession(%q): %v", runID, err)
	}
	return session
}

func testState(version int64) RunState {
	return RunState{
		Version: version,
		RunID:   "run-1",
		Vars:    map[string]any{"n": float64(version)},
	}
}

func succeeded(path Path) JournalEntry {
	return JournalEntry{Path: path, StepID: string(path), Use: "core.set@1", Status: hatua.StepSucceeded}
}

func failed(path Path) JournalEntry {
	return JournalEntry{Path: path, StepID: string(path), Use: "core.set@1", Status: hatua.StepFailed}
}

func journalOf(store *MemoryStore, runID string) []JournalEntry {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runID]
	if run == nil {
		return nil
	}
	return append([]JournalEntry(nil), run.journal...)
}

func TestMemoryStoreLoadWithoutCommitIsNoRunState(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if _, err := session.Load(context.Background()); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load = %v, want ErrNoRunState", err)
	}
}

func TestMemoryStoreCommitThenLoad(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")

	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("a"), failed("b")}); err != nil {
		t.Fatalf("first Commit: %v", err)
	}
	if err := session.Commit(ctx, 0, testState(1), []JournalEntry{succeeded("c")}); err != nil {
		t.Fatalf("second Commit: %v", err)
	}
	got, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Version != 1 || got.Vars["n"] != float64(1) {
		t.Fatalf("Load = %+v, want the second commit's state", got)
	}
	journal := journalOf(store, "run-1")
	if len(journal) != 3 || journal[0].Path != "a" || journal[1].Path != "b" || journal[2].Path != "c" {
		t.Fatalf("journal = %+v, want a, b, c in order", journal)
	}
}

func TestMemoryStoreCopiesWhatItStoresAndReturns(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")

	state := testState(0)
	entry := succeeded("a")
	entry.Output = map[string]any{"k": "v"}
	if err := session.Commit(ctx, NoRunStateVersion, state, []JournalEntry{entry}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	state.Vars["n"] = "mutated after commit"
	entry.Output["k"] = "mutated after commit"

	loaded, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Vars["n"] != float64(0) {
		t.Fatalf("stored state changed with the caller's: %v", loaded.Vars)
	}
	loaded.Vars["n"] = "mutated after load"
	again, _ := session.Load(ctx)
	if again.Vars["n"] != float64(0) {
		t.Fatalf("stored state changed with a loaded copy: %v", again.Vars)
	}
	if got := journalOf(store, "run-1")[0].Output["k"]; got != "v" {
		t.Fatalf("stored journal output changed with the caller's: %v", got)
	}
}

func TestMemoryStoreCommitVersionConflict(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// A stale expected version, and NoRunStateVersion once a state exists.
	if err := session.Commit(ctx, 5, testState(6), nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale version = %v, want ErrVersionConflict", err)
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("create over existing = %v, want ErrVersionConflict", err)
	}
	// A state expected to exist where none does.
	other := startSession(t, store, "run-2")
	absent := testState(1)
	absent.RunID = "run-2"
	if err := other.Commit(ctx, 0, absent, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("update of absent state = %v, want ErrVersionConflict", err)
	}
}

func TestMemoryStoreCommitRefusesAStateVersionThatIsNotExpectedPlusOne(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	err := session.Commit(ctx, NoRunStateVersion, testState(3), nil)
	if err == nil || errors.Is(err, ErrVersionConflict) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Commit = %v, want a plain refusal", err)
	}
	if _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after refused commit = %v, want ErrNoRunState", err)
	}
}

func TestMemoryStoreFailedCommitChangesNothing(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("a")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.SaveCheckpoint(ctx, "b", []byte("keep")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	err := session.Commit(ctx, 7, testState(8), []JournalEntry{succeeded("b"), succeeded("c")})
	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("Commit = %v, want ErrVersionConflict", err)
	}

	got, _ := session.Load(ctx)
	if got.Version != 0 {
		t.Fatalf("state version = %d, want 0", got.Version)
	}
	if journal := journalOf(store, "run-1"); len(journal) != 1 {
		t.Fatalf("journal = %+v, want only the first commit's entry", journal)
	}
	data, found, _ := session.LoadCheckpoint(ctx, "b")
	if !found || string(data) != "keep" {
		t.Fatalf("checkpoint b = %q, %v; want it kept", data, found)
	}
}

func TestMemoryStoreCheckpointSaveLoadReplace(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")

	if _, found, err := session.LoadCheckpoint(ctx, "a"); err != nil || found {
		t.Fatalf("LoadCheckpoint before save = %v, %v; want not found", found, err)
	}
	data := []byte("one")
	if err := session.SaveCheckpoint(ctx, "a", data); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	data[0] = 'X'
	got, found, err := session.LoadCheckpoint(ctx, "a")
	if err != nil || !found || string(got) != "one" {
		t.Fatalf("LoadCheckpoint = %q, %v, %v; want the bytes as saved", got, found, err)
	}
	got[0] = 'Y'
	if again, _, _ := session.LoadCheckpoint(ctx, "a"); string(again) != "one" {
		t.Fatalf("stored checkpoint changed with a loaded copy: %q", again)
	}
	if err := session.SaveCheckpoint(ctx, "a", []byte("two")); err != nil {
		t.Fatalf("SaveCheckpoint replace: %v", err)
	}
	if got, _, _ := session.LoadCheckpoint(ctx, "a"); string(got) != "two" {
		t.Fatalf("checkpoint = %q, want it replaced", got)
	}
}

func TestMemoryStoreCommitDeletesCheckpointsOfSucceededEntriesOnly(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	for _, path := range []Path{"ok", "bad", "pending"} {
		if err := session.SaveCheckpoint(ctx, path, []byte("x")); err != nil {
			t.Fatalf("SaveCheckpoint(%q): %v", path, err)
		}
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("ok"), failed("bad")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	for path, want := range map[Path]bool{"ok": false, "bad": true, "pending": true} {
		if _, found, _ := session.LoadCheckpoint(ctx, path); found != want {
			t.Errorf("checkpoint %q found = %v, want %v", path, found, want)
		}
	}
}

func TestMemoryStoreCheckpointsSurviveASession(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	first := startSession(t, store, "run-1")
	if err := first.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	second := startSession(t, store, "run-1")
	if _, found, _ := second.LoadCheckpoint(ctx, "a"); !found {
		t.Fatal("checkpoint gone after Close; Close leaves Checkpoints as they are")
	}
}

func TestMemoryStoreStartSessionFailsWhileHeld(t *testing.T) {
	store, clock := newTestStore()
	startSession(t, store, "run-1")

	if _, err := store.StartSession(context.Background(), "run-1", testTTL); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("StartSession = %v, want ErrSessionHeld", err)
	}
	// Another run is not held.
	startSession(t, store, "run-2")

	clock.Advance(testTTL - time.Nanosecond)
	if _, err := store.StartSession(context.Background(), "run-1", testTTL); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("StartSession just before expiry = %v, want ErrSessionHeld", err)
	}
}

func TestMemoryStoreStartSessionRejectsNonPositiveTTL(t *testing.T) {
	store, _ := newTestStore()
	for _, ttl := range []time.Duration{0, -time.Second} {
		if _, err := store.StartSession(context.Background(), "run-1", ttl); err == nil {
			t.Errorf("StartSession(ttl=%s) succeeded, want an error", ttl)
		}
	}
}

func TestMemoryStoreSessionExpires(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")
	clock.Advance(testTTL)

	assertSessionLost(t, session)
	// An expired session's write leaves nothing behind.
	if _, found, _ := startSession(t, store, "run-1").LoadCheckpoint(ctx, "a"); found {
		t.Fatal("an expired session's write was stored")
	}
}

func TestMemoryStoreRenewExtendsTheHoldFromTheCall(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")

	clock.Advance(testTTL - time.Second)
	if err := session.Renew(ctx); err != nil {
		t.Fatalf("Renew: %v", err)
	}
	clock.Advance(testTTL - time.Second)
	if err := session.SaveCheckpoint(ctx, "a", nil); err != nil {
		t.Fatalf("SaveCheckpoint after renewal: %v", err)
	}
	if _, err := store.StartSession(ctx, "run-1", testTTL); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("StartSession on a renewed run = %v, want ErrSessionHeld", err)
	}
	clock.Advance(time.Second)
	if err := session.Renew(ctx); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("Renew after lapse = %v, want ErrSessionLost", err)
	}
}

func TestMemoryStoreLapsedSessionIsNeverRevived(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")
	clock.Advance(2 * testTTL)
	if err := session.Renew(ctx); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("Renew = %v, want ErrSessionLost", err)
	}
	// No session took over, and the lapsed one still cannot write.
	if err := session.SaveCheckpoint(ctx, "a", nil); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("SaveCheckpoint = %v, want ErrSessionLost", err)
	}
}

func TestMemoryStoreTakeoverAfterExpiry(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	old := startSession(t, store, "run-1")
	if err := old.Commit(ctx, NoRunStateVersion, testState(0), nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	clock.Advance(testTTL)

	next := startSession(t, store, "run-1")
	got, err := next.Load(ctx)
	if err != nil || got.Version != 0 {
		t.Fatalf("takeover Load = %+v, %v; want the committed state", got, err)
	}
	assertSessionLost(t, old)
	if err := next.Renew(ctx); err != nil {
		t.Fatalf("new session Renew: %v", err)
	}
}

func TestMemoryStoreTakenOverSessionStaysLostEvenWithinItsTTL(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	old := startSession(t, store, "run-1")
	if err := old.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	startSession(t, store, "run-1")
	assertSessionLost(t, old)
	// Closing the replaced session again does not release the new hold.
	if err := old.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := store.StartSession(ctx, "run-1", testTTL); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("StartSession = %v, want ErrSessionHeld", err)
	}
}

func TestMemoryStoreClosedSession(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close is idempotent, got %v", err)
	}
	assertSessionLost(t, session)
	// Close frees the run at once, without waiting out the ttl.
	startSession(t, store, "run-1")
}

func TestMemoryStoreCloseKeepsRunState(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("a")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	session.Close(ctx)
	next := startSession(t, store, "run-1")
	if got, err := next.Load(ctx); err != nil || got.Version != 0 {
		t.Fatalf("Load = %+v, %v; want the state Close left", got, err)
	}
	if len(journalOf(store, "run-1")) != 1 {
		t.Fatal("Close changed the journal")
	}
}

// storedRuns is the number of runs store holds data or a holder for.
func storedRuns(store *MemoryStore) (runs, holders int) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return len(store.runs), len(store.holders)
}

func TestMemoryStoreASessionThatWritesNothingLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load = %v, want ErrNoRunState", err)
	}
	if _, found, err := session.LoadCheckpoint(ctx, "a"); found || err != nil {
		t.Fatalf("LoadCheckpoint = %v, %v; want not found", found, err)
	}
	if err := session.Commit(ctx, 3, testState(4), nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("Commit = %v, want ErrVersionConflict", err)
	}
	if runs, _ := storedRuns(store); runs != 0 {
		t.Fatalf("%d runs stored while the session wrote nothing, want 0", runs)
	}
	session.Close(ctx)
	if runs, holders := storedRuns(store); runs != 0 || holders != 0 {
		t.Fatalf("after Close: %d runs, %d holders; want nothing", runs, holders)
	}
}

func TestMemoryStoreCommitRefusesAStateNamingAnotherRun(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-2")
	err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("a")})
	if err == nil || errors.Is(err, ErrVersionConflict) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Commit of run-1's state = %v, want a plain refusal", err)
	}
	if _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after refused commit = %v, want ErrNoRunState", err)
	}
	if runs, _ := storedRuns(store); runs != 0 || journalOf(store, "run-2") != nil {
		t.Fatalf("%d runs stored after a refused commit, want nothing written", runs)
	}
}

func TestMemoryStoreCreatesARunOnItsFirstWrite(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	checkpointed := startSession(t, store, "run-1")
	if err := checkpointed.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if _, err := checkpointed.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after only a Checkpoint = %v, want ErrNoRunState", err)
	}
	committed := startSession(t, store, "run-2")
	created := testState(0)
	created.RunID = "run-2"
	if err := committed.Commit(ctx, NoRunStateVersion, created, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if runs, _ := storedRuns(store); runs != 2 {
		t.Fatalf("%d runs stored, want 2", runs)
	}
}

func TestMemoryStoreForgetRemovesARun(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{failed("a")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	session.Close(ctx)

	if err := store.Forget("run-1"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if runs, holders := storedRuns(store); runs != 0 || holders != 0 {
		t.Fatalf("after Forget: %d runs, %d holders; want nothing", runs, holders)
	}
	next := startSession(t, store, "run-1")
	if _, err := next.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after Forget = %v, want ErrNoRunState", err)
	}
	if _, found, _ := next.LoadCheckpoint(ctx, "a"); found {
		t.Fatal("the checkpoint outlived Forget")
	}
	if err := store.Forget("never-stored"); err != nil {
		t.Fatalf("Forget of an unknown run = %v, want nil", err)
	}
}

func TestMemoryStoreForgetIsRefusedWhileASessionHoldsTheRun(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := store.Forget("run-1"); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Forget while held = %v, want ErrSessionHeld", err)
	}
	if got, err := session.Load(ctx); err != nil || got.Version != 0 {
		t.Fatalf("Load after a refused Forget = %+v, %v; want the state intact", got, err)
	}

	clock.Advance(testTTL)
	if err := store.Forget("run-1"); err != nil {
		t.Fatalf("Forget after the session lapsed: %v", err)
	}
	assertSessionLost(t, session)
	if runs, _ := storedRuns(store); runs != 0 {
		t.Fatalf("%d runs stored after Forget, want 0: a lapsed session wrote", runs)
	}
}

func TestMemoryStoreCancelledContext(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := session.SaveCheckpoint(ctx, "a", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("SaveCheckpoint = %v, want context.Canceled", err)
	}
	if _, err := store.StartSession(ctx, "run-2", testTTL); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartSession = %v, want context.Canceled", err)
	}
}

// assertSessionLost fails unless every method but Close refuses session with
// ErrSessionLost and writes nothing.
func assertSessionLost(t *testing.T, session Session) {
	t.Helper()
	ctx := context.Background()
	if _, err := session.Load(ctx); !errors.Is(err, ErrSessionLost) {
		t.Errorf("Load = %v, want ErrSessionLost", err)
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{succeeded("lost")}); !errors.Is(err, ErrSessionLost) {
		t.Errorf("Commit = %v, want ErrSessionLost", err)
	}
	if err := session.SaveCheckpoint(ctx, "lost", []byte("x")); !errors.Is(err, ErrSessionLost) {
		t.Errorf("SaveCheckpoint = %v, want ErrSessionLost", err)
	}
	if _, _, err := session.LoadCheckpoint(ctx, "lost"); !errors.Is(err, ErrSessionLost) {
		t.Errorf("LoadCheckpoint = %v, want ErrSessionLost", err)
	}
	if err := session.Renew(ctx); !errors.Is(err, ErrSessionLost) {
		t.Errorf("Renew = %v, want ErrSessionLost", err)
	}
}

func TestMemoryStoreConcurrentCommitsAdmitExactlyOneWriterPerVersion(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	session, err := store.StartSession(ctx, "run-1", time.Hour)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	const writers = 32
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		succeeded int
		conflicts int
	)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := Path(fmt.Sprintf("step%d", i))
			err := session.Commit(ctx, NoRunStateVersion, testState(0), []JournalEntry{
				{Path: path, Status: hatua.StepSucceeded},
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, ErrVersionConflict):
				conflicts++
			default:
				t.Errorf("Commit = %v", err)
			}
		}()
	}
	// Renew, checkpoints and loads race the commits.
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := Path(fmt.Sprintf("cp%d", i))
			if err := session.Renew(ctx); err != nil {
				t.Errorf("Renew: %v", err)
			}
			if err := session.SaveCheckpoint(ctx, path, []byte("x")); err != nil {
				t.Errorf("SaveCheckpoint: %v", err)
			}
			if _, _, err := session.LoadCheckpoint(ctx, path); err != nil {
				t.Errorf("LoadCheckpoint: %v", err)
			}
			if _, err := session.Load(ctx); err != nil && !errors.Is(err, ErrNoRunState) {
				t.Errorf("Load: %v", err)
			}
		}()
	}
	wg.Wait()

	if succeeded != 1 || conflicts != writers-1 {
		t.Fatalf("succeeded = %d, conflicts = %d; want 1 and %d", succeeded, conflicts, writers-1)
	}
	if got := len(journalOf(store, "run-1")); got != 1 {
		t.Fatalf("journal has %d entries, want the one winner's", got)
	}
}

func TestMemoryStoreConcurrentStartSessionAdmitsOneHolder(t *testing.T) {
	store, _ := newTestStore()
	const workers = 32
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		holders int
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.StartSession(context.Background(), "run-1", testTTL)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				holders++
			case errors.Is(err, ErrSessionHeld):
			default:
				t.Errorf("StartSession = %v", err)
			}
		}()
	}
	wg.Wait()
	if holders != 1 {
		t.Fatalf("%d sessions started on one run, want 1", holders)
	}
}

func TestMemoryStoreForgetOfALapsedRunKeepsNoHolder(t *testing.T) {
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(context.Background(), NoRunStateVersion, testState(0), nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	clock.Advance(testTTL)
	if err := store.Forget("run-1"); err != nil {
		t.Fatalf("Forget after the session lapsed: %v", err)
	}
	if runs, holders := storedRuns(store); runs != 0 || holders != 0 {
		t.Fatalf("after Forget: %d runs, %d holders; want nothing", runs, holders)
	}
}

func TestMemoryStoreLoadCheckpointOnALostSessionFindsNothing(t *testing.T) {
	ctx := context.Background()
	store, clock := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	clock.Advance(testTTL)
	data, found, err := session.LoadCheckpoint(ctx, "a")
	if !errors.Is(err, ErrSessionLost) || found || data != nil {
		t.Fatalf("LoadCheckpoint = %q, %t, %v; want nothing, not found, ErrSessionLost", data, found, err)
	}
}

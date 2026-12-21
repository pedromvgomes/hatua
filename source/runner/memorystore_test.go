package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

var running = Change{Schedule: ScheduleRunning}

// changeTo is a Change to schedule; a parked one waits for a Signal named
// "approval", which keeps it out of Due until one is delivered.
func changeTo(schedule Schedule) Change {
	if schedule == ScheduleParked {
		return Change{Schedule: schedule, Park: Park{Signal: "approval"}}
	}
	return Change{Schedule: schedule}
}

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
	if _, schedule, err := session.Load(context.Background()); !errors.Is(err, ErrNoRunState) || schedule != "" {
		t.Fatalf("Load = %q, %v; want no Schedule and ErrNoRunState", schedule, err)
	}
}

func TestMemoryStoreCommitThenLoad(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")

	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("a"), failed("b")}); err != nil {
		t.Fatalf("first Commit: %v", err)
	}
	if err := session.Commit(ctx, 0, testState(1), Change{Schedule: ScheduleFailed}, []JournalEntry{succeeded("c")}); err != nil {
		t.Fatalf("second Commit: %v", err)
	}
	got, schedule, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Version != 1 || got.Vars["n"] != float64(1) {
		t.Fatalf("Load = %+v, want the second commit's state", got)
	}
	if schedule != ScheduleFailed {
		t.Fatalf("Load schedule = %q, want the second commit's %q", schedule, ScheduleFailed)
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
	if err := session.Commit(ctx, NoRunStateVersion, state, running, []JournalEntry{entry}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	state.Vars["n"] = "mutated after commit"
	entry.Output["k"] = "mutated after commit"

	loaded, _, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Vars["n"] != float64(0) {
		t.Fatalf("stored state changed with the caller's: %v", loaded.Vars)
	}
	loaded.Vars["n"] = "mutated after load"
	again, _, _ := session.Load(ctx)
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
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// A stale expected version, and NoRunStateVersion once a state exists.
	if err := session.Commit(ctx, 5, testState(6), running, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale version = %v, want ErrVersionConflict", err)
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("create over existing = %v, want ErrVersionConflict", err)
	}
	// A state expected to exist where none does.
	other := startSession(t, store, "run-2")
	absent := testState(1)
	absent.RunID = "run-2"
	if err := other.Commit(ctx, 0, absent, running, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("update of absent state = %v, want ErrVersionConflict", err)
	}
}

func TestMemoryStoreCommitRefusesAStateVersionThatIsNotExpectedPlusOne(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	err := session.Commit(ctx, NoRunStateVersion, testState(3), running, nil)
	if err == nil || errors.Is(err, ErrVersionConflict) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Commit = %v, want a plain refusal", err)
	}
	if _, _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after refused commit = %v, want ErrNoRunState", err)
	}
}

func TestMemoryStoreFailedCommitChangesNothing(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("a")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := session.SaveCheckpoint(ctx, "b", []byte("keep")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	err := session.Commit(ctx, 7, testState(8), running, []JournalEntry{succeeded("b"), succeeded("c")})
	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("Commit = %v, want ErrVersionConflict", err)
	}

	got, _, _ := session.Load(ctx)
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
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("ok"), failed("bad")}); err != nil {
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

// Lookup reads a run through the Session that holds it and leaves it held: a
// run with a Session and no Commit is not found, and one with a Commit reports
// the Schedule it stored.
func TestMemoryStoreLookupReadsWithoutASessionAndLeavesTheHoldInPlace(t *testing.T) {
	store, _ := newTestStore()
	ctx := context.Background()
	session := startSession(t, store, "run-1")

	if schedule, found, err := store.Lookup(ctx, "run-1"); err != nil || found || schedule != "" {
		t.Fatalf("Lookup of a held run never committed = %q, %v, %v; want nothing found", schedule, found, err)
	}
	if err := session.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if _, found, _ := store.Lookup(ctx, "run-1"); found {
		t.Fatal("Lookup found a run with a Checkpoint and no Run State")
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), changeTo(ScheduleParked), nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if schedule, found, err := store.Lookup(ctx, "run-1"); err != nil || !found || schedule != ScheduleParked {
		t.Fatalf("Lookup of a committed run = %q, %v, %v; want parked", schedule, found, err)
	}
	if err := session.Renew(ctx); err != nil {
		t.Fatalf("Renew after Lookup = %v, want the Session still held", err)
	}
	if _, found, err := store.Lookup(ctx, "run-2"); err != nil || found {
		t.Fatalf("Lookup of an unknown run = %v, %v; want nothing found", found, err)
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
	if err := old.Commit(ctx, NoRunStateVersion, testState(0), running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	clock.Advance(testTTL)

	next := startSession(t, store, "run-1")
	got, _, err := next.Load(ctx)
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
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("a")}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	session.Close(ctx)
	next := startSession(t, store, "run-1")
	if got, _, err := next.Load(ctx); err != nil || got.Version != 0 {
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
	if _, _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load = %v, want ErrNoRunState", err)
	}
	if _, found, err := session.LoadCheckpoint(ctx, "a"); found || err != nil {
		t.Fatalf("LoadCheckpoint = %v, %v; want not found", found, err)
	}
	if err := session.Commit(ctx, 3, testState(4), running, nil); !errors.Is(err, ErrVersionConflict) {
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
	err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("a")})
	if err == nil || errors.Is(err, ErrVersionConflict) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Commit of run-1's state = %v, want a plain refusal", err)
	}
	if _, _, err := session.Load(ctx); !errors.Is(err, ErrNoRunState) {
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
	if _, _, err := checkpointed.Load(ctx); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Load after only a Checkpoint = %v, want ErrNoRunState", err)
	}
	committed := startSession(t, store, "run-2")
	created := testState(0)
	created.RunID = "run-2"
	if err := committed.Commit(ctx, NoRunStateVersion, created, running, nil); err != nil {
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
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{failed("a")}); err != nil {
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
	if _, _, err := next.Load(ctx); !errors.Is(err, ErrNoRunState) {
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
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := store.Forget("run-1"); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Forget while held = %v, want ErrSessionHeld", err)
	}
	if got, _, err := session.Load(ctx); err != nil || got.Version != 0 {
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
	if schedule, found, err := store.Lookup(ctx, "run-1"); !errors.Is(err, context.Canceled) || found || schedule != "" {
		t.Fatalf("Lookup = %q, %v, %v; want nothing found and context.Canceled", schedule, found, err)
	}
	commitSchedule(t, store, "queued", ScheduleQueued, true)
	if ids, err := store.Due(ctx, time.Time{}, 10); !errors.Is(err, context.Canceled) || ids != nil {
		t.Fatalf("Due = %v, %v; want no runs and context.Canceled", ids, err)
	}
	if err := store.Deliver(ctx, "queued", signalEntry("s1", "approval")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Deliver = %v, want context.Canceled", err)
	}
	if inbox := inboxOf(t, store, "queued"); len(inbox) != 0 {
		t.Fatalf("inbox after a cancelled Deliver = %v, want empty", inbox)
	}
}

// assertSessionLost fails unless every method but Close refuses session with
// ErrSessionLost and writes nothing.
func assertSessionLost(t *testing.T, session Session) {
	t.Helper()
	ctx := context.Background()
	if _, schedule, err := session.Load(ctx); !errors.Is(err, ErrSessionLost) || schedule != "" {
		t.Errorf("Load = %q, %v; want no Schedule and ErrSessionLost", schedule, err)
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{succeeded("lost")}); !errors.Is(err, ErrSessionLost) {
		t.Errorf("Commit = %v, want ErrSessionLost", err)
	}
	if err := session.SaveCheckpoint(ctx, "lost", []byte("x")); !errors.Is(err, ErrSessionLost) {
		t.Errorf("SaveCheckpoint = %v, want ErrSessionLost", err)
	}
	if _, _, err := session.LoadCheckpoint(ctx, "lost"); !errors.Is(err, ErrSessionLost) {
		t.Errorf("LoadCheckpoint = %v, want ErrSessionLost", err)
	}
	if _, err := session.Inbox(ctx); !errors.Is(err, ErrSessionLost) {
		t.Errorf("Inbox = %v, want ErrSessionLost", err)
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
			err := session.Commit(ctx, NoRunStateVersion, testState(0), running, []JournalEntry{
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
			if _, _, err := session.Load(ctx); err != nil && !errors.Is(err, ErrNoRunState) {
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
	if err := session.Commit(context.Background(), NoRunStateVersion, testState(0), running, nil); err != nil {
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

// commitSchedule commits a first Run State for runID with schedule, then lets
// the run's session go when closeAfter is set.
func commitSchedule(t *testing.T, store *MemoryStore, runID string, schedule Schedule, closeAfter bool) {
	t.Helper()
	session := startSession(t, store, runID)
	state := testState(0)
	state.RunID = runID
	if err := session.Commit(context.Background(), NoRunStateVersion, state, changeTo(schedule), nil); err != nil {
		t.Fatalf("Commit(%q): %v", runID, err)
	}
	if closeAfter {
		if err := session.Close(context.Background()); err != nil {
			t.Fatalf("Close(%q): %v", runID, err)
		}
	}
}

func due(t *testing.T, store *MemoryStore, limit int) []string {
	t.Helper()
	ids, err := store.Due(context.Background(), time.Time{}, limit)
	if err != nil {
		t.Fatalf("Due: %v", err)
	}
	return ids
}

func TestMemoryStoreDueNeedsNoLiveSession(t *testing.T) {
	store, clock := newTestStore()
	commitSchedule(t, store, "closed", ScheduleRunning, true)
	commitSchedule(t, store, "expired", ScheduleRunning, false)
	commitSchedule(t, store, "live", ScheduleRunning, false)
	// Renew only "live": "expired" lapses on the store's clock.
	clock.Advance(testTTL - time.Second)
	store.mu.Lock()
	store.holders["live"].expiresAt = clock.Now().Add(testTTL)
	store.mu.Unlock()
	clock.Advance(2 * time.Second)

	if got := due(t, store, 10); !slices.Equal(got, []string{"closed", "expired"}) {
		t.Fatalf("Due = %v, want [closed expired]", got)
	}
}

func TestMemoryStoreDueIgnoresTheRunnersNow(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "live", ScheduleRunning, false)
	ids, err := store.Due(context.Background(), time.Now().Add(24*time.Hour), 10)
	if err != nil || len(ids) != 0 {
		t.Fatalf("Due = %v, %v; want none for a run with a live session", ids, err)
	}
}

func TestMemoryStoreDueNeverReturnsAStoppedRun(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "failed", ScheduleFailed, true)
	commitSchedule(t, store, "succeeded", ScheduleSucceeded, true)
	commitSchedule(t, store, "queued", ScheduleQueued, true)
	if got := due(t, store, 10); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("Due = %v, want [queued]", got)
	}
}

func TestMemoryStoreDueOldestScheduleChangeFirstAndLimited(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore()
	commitSchedule(t, store, "b", ScheduleQueued, true)
	commitSchedule(t, store, "a", ScheduleQueued, true)
	commitSchedule(t, store, "c", ScheduleQueued, true)

	// A commit that leaves the Schedule as it is does not move the run.
	session := startSession(t, store, "b")
	state := testState(1)
	state.RunID = "b"
	if err := session.Commit(ctx, 0, state, Change{Schedule: ScheduleQueued}, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	session.Close(ctx)

	if got := due(t, store, 10); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("Due = %v, want [b a c]", got)
	}
	if got := due(t, store, 2); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("Due limit 2 = %v, want [b a]", got)
	}
	if got := due(t, store, 0); len(got) != 0 {
		t.Fatalf("Due limit 0 = %v, want none", got)
	}

	// Changing a Schedule moves the run behind the others.
	session = startSession(t, store, "b")
	state.Version = 2
	if err := session.Commit(ctx, 1, state, running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	session.Close(ctx)
	if got := due(t, store, 10); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Fatalf("Due = %v, want [a c b]", got)
	}
}

// moveSchedule commits the next Run State of runID with schedule through a
// session it closes afterwards.
func moveSchedule(t *testing.T, store *MemoryStore, runID string, schedule Schedule) {
	t.Helper()
	ctx := context.Background()
	session := startSession(t, store, runID)
	stored, _, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load(%q): %v", runID, err)
	}
	next := stored
	next.Version++
	if err := session.Commit(ctx, stored.Version, next, changeTo(schedule), nil); err != nil {
		t.Fatalf("Commit(%q, %s): %v", runID, schedule, err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatalf("Close(%q): %v", runID, err)
	}
}

func TestMemoryStoreDueFollowsEveryScheduleChangeAndForget(t *testing.T) {
	store, _ := newTestStore()
	for _, id := range []string{"a", "b", "c", "d"} {
		commitSchedule(t, store, id, ScheduleQueued, true)
	}
	steps := []struct {
		runID    string
		schedule Schedule
		want     []string
	}{
		{"a", ScheduleRunning, []string{"b", "c", "d", "a"}},
		{"b", ScheduleParked, []string{"c", "d", "a"}},
		{"c", ScheduleRunning, []string{"d", "a", "c"}},
		{"a", ScheduleSucceeded, []string{"d", "c"}},
		{"b", ScheduleQueued, []string{"d", "c", "b"}},
		{"c", ScheduleFailed, []string{"d", "b"}},
	}
	for _, step := range steps {
		moveSchedule(t, store, step.runID, step.schedule)
		if got := due(t, store, 10); !slices.Equal(got, step.want) {
			t.Fatalf("after %s -> %s: Due = %v, want %v", step.runID, step.schedule, got, step.want)
		}
		if got := due(t, store, 1); !slices.Equal(got, step.want[:1]) {
			t.Fatalf("after %s -> %s: Due limit 1 = %v, want %v", step.runID, step.schedule, got, step.want[:1])
		}
	}

	if err := store.Forget("d"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if got := due(t, store, 10); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("after Forget: Due = %v, want [b]", got)
	}
	// A run committed again under a forgotten id joins the back of the queue.
	commitSchedule(t, store, "d", ScheduleQueued, true)
	if got := due(t, store, 10); !slices.Equal(got, []string{"b", "d"}) {
		t.Fatalf("after recommit: Due = %v, want [b d]", got)
	}
}

func TestMemoryStoreDueSkipsALiveHolderAndKeepsFillingTheLimit(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "held", ScheduleRunning, false)
	commitSchedule(t, store, "a", ScheduleQueued, true)
	commitSchedule(t, store, "b", ScheduleQueued, true)
	if got := due(t, store, 2); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Due limit 2 = %v, want [a b]", got)
	}
}

func TestMemoryStoreDueDrainsAQueueWithoutVisitingFinishedRuns(t *testing.T) {
	const runs, limit = 5000, 4
	store, _ := newTestStore()
	for i := range runs {
		commitSchedule(t, store, fmt.Sprintf("run-%05d", i), ScheduleQueued, true)
	}
	drained := 0
	for {
		store.mu.Lock()
		before := store.dueVisits
		store.mu.Unlock()
		ids := due(t, store, limit)
		store.mu.Lock()
		visits := store.dueVisits - before
		store.mu.Unlock()
		if visits > limit || visits < len(ids) {
			t.Fatalf("Due visited %d runs with %d finished and returned %d; want at least as many as it returned and at most %d", visits, drained, len(ids), limit)
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if want := fmt.Sprintf("run-%05d", drained); id != want {
				t.Fatalf("Due returned %q, want %q", id, want)
			}
			moveSchedule(t, store, id, ScheduleSucceeded)
			drained++
		}
	}
	if drained != runs {
		t.Fatalf("drained %d runs, want %d", drained, runs)
	}
}

func TestMemoryStoreCommitRefusesUnknownSchedule(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.Commit(context.Background(), NoRunStateVersion, testState(0), Change{}, nil); err == nil {
		t.Fatal("Commit with no Schedule succeeded")
	}
}

func TestMemoryStoreDueLimitBelowTheEligibleCountReturnsTheOldest(t *testing.T) {
	store, _ := newTestStore()
	ids := []string{"e", "c", "g", "a", "f", "b", "d"}
	for _, id := range ids {
		commitSchedule(t, store, id, ScheduleQueued, true)
	}
	for limit := 1; limit <= len(ids); limit++ {
		if got := due(t, store, limit); !slices.Equal(got, ids[:limit]) {
			t.Fatalf("Due limit %d = %v, want %v", limit, got, ids[:limit])
		}
	}
	if got := due(t, store, -1); len(got) != 0 {
		t.Fatalf("Due limit -1 = %v, want none", got)
	}
}

func signalEntry(id, name string) SignalEntry {
	return SignalEntry{ID: id, Name: name, Payload: map[string]any{"id": id}}
}

// inboxOf reads runID's inbox through a fresh Session it closes afterwards.
func inboxOf(t *testing.T, store *MemoryStore, runID string) []SignalEntry {
	t.Helper()
	session := startSession(t, store, runID)
	defer session.Close(context.Background())
	inbox, err := session.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox(%q): %v", runID, err)
	}
	return inbox
}

// storedInbox returns a copy of runID's inbox read under the store's mutex, nil
// when the run is not stored or holds none.
func storedInbox(store *MemoryStore, runID string) []SignalEntry {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runID]
	if run == nil || len(run.inbox) == 0 {
		return nil
	}
	out := make([]SignalEntry, len(run.inbox))
	for i, entry := range run.inbox {
		out[i] = entry.clone()
	}
	return out
}

func entryIDs(entries []SignalEntry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = entry.ID
	}
	return out
}

func deliver(t *testing.T, store *MemoryStore, runID string, entry SignalEntry) {
	t.Helper()
	if err := store.Deliver(context.Background(), runID, entry); err != nil {
		t.Fatalf("Deliver(%q, %q): %v", runID, entry.ID, err)
	}
}

// commitNext commits the next Run State of the run session holds, as loaded,
// with change.
func commitNext(t *testing.T, session Session, change Change) error {
	t.Helper()
	ctx := context.Background()
	stored, _, err := session.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	next := stored
	next.Version++
	return session.Commit(ctx, stored.Version, next, change, nil)
}

func TestMemoryStoreCommitRefusesAParkThatDisagreesWithTheSchedule(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	ctx := context.Background()
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), Change{Schedule: ScheduleParked}, nil); err == nil {
		t.Fatal("Commit parked with no Park succeeded")
	}
	if err := session.Commit(ctx, NoRunStateVersion, testState(0), Change{Schedule: ScheduleRunning, Park: Park{Signal: "approval"}}, nil); err == nil {
		t.Fatal("Commit running with a Park succeeded")
	}
	if _, found, _ := store.Lookup(ctx, "run-1"); found {
		t.Fatal("a refused Commit stored a Run State")
	}
}

func TestMemoryStoreDueReturnsAParkedRunOnceItIsReady(t *testing.T) {
	store, _ := newTestStore()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	parks := map[string]Park{
		"timer":    {Wake: at},
		"signal":   {Signal: "approval"},
		"deadline": {Wake: at, Signal: "approval"},
		"other":    {Signal: "other"},
	}
	for _, id := range []string{"timer", "signal", "deadline", "other"} {
		commitSchedule(t, store, id, ScheduleRunning, true)
		session := startSession(t, store, id)
		if err := commitNext(t, session, Change{Schedule: ScheduleParked, Park: parks[id]}); err != nil {
			t.Fatalf("park %q: %v", id, err)
		}
		session.Close(context.Background())
	}
	dueAt := func(now time.Time) []string {
		t.Helper()
		got, err := store.Due(context.Background(), now, 10)
		if err != nil {
			t.Fatalf("Due: %v", err)
		}
		return got
	}

	if got := dueAt(at.Add(-time.Second)); len(got) != 0 {
		t.Fatalf("Due before the wake time = %v, want none", got)
	}
	if got := dueAt(at); !slices.Equal(got, []string{"timer", "deadline"}) {
		t.Fatalf("Due at the wake time = %v, want [timer deadline]", got)
	}
	deliver(t, store, "signal", signalEntry("s1", "approval"))
	deliver(t, store, "deadline", signalEntry("s2", "approval"))
	deliver(t, store, "other", signalEntry("s3", "approval"))
	if got := dueAt(at.Add(-time.Second)); !slices.Equal(got, []string{"signal", "deadline"}) {
		t.Fatalf("Due with matching Signals = %v, want [signal deadline]", got)
	}
}

func TestMemoryStoreDeliverRefusesWhatHasNoInbox(t *testing.T) {
	store, _ := newTestStore()
	ctx := context.Background()
	if err := store.Deliver(ctx, "unknown", signalEntry("s1", "approval")); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("Deliver to an unknown run = %v, want ErrRunNotFound", err)
	}
	session := startSession(t, store, "checkpointed")
	if err := session.SaveCheckpoint(ctx, "a", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := store.Deliver(ctx, "checkpointed", signalEntry("s1", "approval")); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("Deliver to a run with no Run State = %v, want ErrRunNotFound", err)
	}
	commitSchedule(t, store, "run-1", ScheduleQueued, true)
	for _, entry := range []SignalEntry{{Name: "approval"}, {ID: "s1"}} {
		if err := store.Deliver(ctx, "run-1", entry); err == nil {
			t.Fatalf("Deliver of %+v succeeded, want it refused", entry)
		}
	}
}

func TestMemoryStoreASucceededRunDropsItsInboxAndRefusesDelivery(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	moveSchedule(t, store, "run-1", ScheduleSucceeded)
	store.mu.Lock()
	run := store.runs["run-1"]
	kept, delivered := len(run.inbox), len(run.delivered)
	store.mu.Unlock()
	if kept != 0 || delivered != 0 {
		t.Fatalf("succeeded run keeps %d entries and %d delivered ids, want none", kept, delivered)
	}
	if err := store.Deliver(context.Background(), "run-1", signalEntry("s2", "approval")); !errors.Is(err, ErrRunFinished) {
		t.Fatalf("Deliver to a succeeded run = %v, want ErrRunFinished", err)
	}
}

func TestMemoryStoreAFailedRunKeepsWhatIsDeliveredForAResume(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleFailed, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	moveSchedule(t, store, "run-1", ScheduleQueued)
	if got := entryIDs(inboxOf(t, store, "run-1")); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("inbox after re-queueing = %v, want [s1]", got)
	}
}

func TestMemoryStoreInboxIsInDeliveryOrderAndANewSlice(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	if got := inboxOf(t, store, "run-1"); got != nil {
		t.Fatalf("inbox of a run with nothing delivered = %v, want none", got)
	}
	entry := signalEntry("s2", "approval")
	deliver(t, store, "run-1", entry)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	deliver(t, store, "run-1", signalEntry("s3", "other"))
	entry.Payload["id"] = "changed"

	inbox := inboxOf(t, store, "run-1")
	if got := entryIDs(inbox); !slices.Equal(got, []string{"s2", "s1", "s3"}) {
		t.Fatalf("inbox = %v, want delivery order [s2 s1 s3]", got)
	}
	inbox[0] = SignalEntry{}
	if got := entryIDs(inboxOf(t, store, "run-1")); !slices.Equal(got, []string{"s2", "s1", "s3"}) {
		t.Fatalf("inbox after changing a returned slice = %v, want it unchanged", got)
	}
	if got := inboxOf(t, store, "run-1")[0].Payload["id"]; got != "s2" {
		t.Fatalf("stored payload = %v, want s2: the store shares a map with the sender", got)
	}
}

func TestMemoryStoreADeliveryIDIsScopedToTheStoredRun(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	if got := entryIDs(inboxOf(t, store, "run-1")); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("inbox = %v, want s1 once within one life", got)
	}
	if err := store.Forget("run-1"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	if got := entryIDs(inboxOf(t, store, "run-1")); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("inbox = %v, want s1 accepted by the run stored again", got)
	}
}

func TestMemoryStoreDeliverIgnoresARepeatedIDBeforeAndAfterItIsConsumed(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	deliver(t, store, "run-1", SignalEntry{ID: "s1", Name: "approval", Payload: map[string]any{"id": "again"}})
	inbox := inboxOf(t, store, "run-1")
	if got := entryIDs(inbox); !slices.Equal(got, []string{"s1"}) || inbox[0].Payload["id"] != "s1" {
		t.Fatalf("inbox = %v, want the first delivery of s1 alone", inbox)
	}

	session := startSession(t, store, "run-1")
	if err := commitNext(t, session, Change{Schedule: ScheduleRunning, Consumed: []string{"s1"}}); err != nil {
		t.Fatalf("Commit consuming s1: %v", err)
	}
	session.Close(context.Background())
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	if got := inboxOf(t, store, "run-1"); len(got) != 0 {
		t.Fatalf("inbox after redelivering a consumed id = %v, want empty", got)
	}
}

func TestMemoryStoreCommitConsumesOnlyWhatItNamesAndOnlyWhenItIsStored(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	for _, id := range []string{"s1", "s2", "s3"} {
		deliver(t, store, "run-1", signalEntry(id, "approval"))
	}
	session := startSession(t, store, "run-1")
	defer session.Close(context.Background())
	ctx := context.Background()

	for _, consumed := range [][]string{{"s1", "unknown"}, {"s2", "s2"}} {
		if err := commitNext(t, session, Change{Schedule: ScheduleRunning, Consumed: consumed}); err == nil {
			t.Fatalf("Commit consuming %v succeeded", consumed)
		}
	}
	state, _, _ := session.Load(ctx)
	if err := session.Commit(ctx, state.Version-1, state, Change{Schedule: ScheduleRunning, Consumed: []string{"s1"}}, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale Commit = %v, want ErrVersionConflict", err)
	}
	if got, _ := session.Inbox(ctx); !slices.Equal(entryIDs(got), []string{"s1", "s2", "s3"}) {
		t.Fatalf("inbox after refused Commits = %v, want all three", entryIDs(got))
	}

	if err := commitNext(t, session, Change{Schedule: ScheduleRunning, Consumed: []string{"s2"}}); err != nil {
		t.Fatalf("Commit consuming s2: %v", err)
	}
	if got, _ := session.Inbox(ctx); !slices.Equal(entryIDs(got), []string{"s1", "s3"}) {
		t.Fatalf("inbox = %v, want [s1 s3]", entryIDs(got))
	}
}

func TestMemoryStoreASessionTakenOverCannotConsumeASignalTwice(t *testing.T) {
	store, clock := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	ctx := context.Background()

	stale := startSession(t, store, "run-1")
	staleState, _, _ := stale.Load(ctx)
	if got, _ := stale.Inbox(ctx); !slices.Equal(entryIDs(got), []string{"s1"}) {
		t.Fatalf("stale inbox = %v, want [s1]", entryIDs(got))
	}
	clock.Advance(testTTL)

	fresh := startSession(t, store, "run-1")
	if err := commitNext(t, fresh, Change{Schedule: ScheduleRunning, Consumed: []string{"s1"}}); err != nil {
		t.Fatalf("fresh Commit: %v", err)
	}
	fresh.Close(ctx)
	next := staleState
	next.Version++
	if err := stale.Commit(ctx, staleState.Version, next, Change{Schedule: ScheduleRunning, Consumed: []string{"s1"}}, nil); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("stale Commit = %v, want ErrSessionLost", err)
	}

	// The same holds when the stale writer's fence is late: the version
	// compare-and-set refuses it.
	late := startSession(t, store, "run-1")
	defer late.Close(ctx)
	if err := late.Commit(ctx, staleState.Version, next, Change{Schedule: ScheduleRunning, Consumed: []string{"s1"}}, nil); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("late Commit = %v, want ErrVersionConflict", err)
	}
}

func TestMemoryStoreASignalDeliveredBetweenTheInboxCheckAndTheParkIsDue(t *testing.T) {
	store, _ := newTestStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	ctx := context.Background()

	session := startSession(t, store, "run-1")
	if inbox, err := session.Inbox(ctx); err != nil || len(inbox) != 0 {
		t.Fatalf("Inbox = %v, %v; want empty", inbox, err)
	}
	deliver(t, store, "run-1", signalEntry("s1", "approval"))
	if err := commitNext(t, session, Change{Schedule: ScheduleParked, Park: Park{Signal: "approval"}}); err != nil {
		t.Fatalf("park: %v", err)
	}
	if got := due(t, store, 10); len(got) != 0 {
		t.Fatalf("Due while the parking Session is live = %v, want none", got)
	}
	session.Close(ctx)
	if got := due(t, store, 10); !slices.Equal(got, []string{"run-1"}) {
		t.Fatalf("Due = %v, want the parked run whose Signal arrived as it parked", got)
	}
	if got := entryIDs(inboxOf(t, store, "run-1")); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("inbox = %v, want [s1] kept", got)
	}
}

// A consumer that takes the oldest entry of each Inbox read in its own Commit,
// racing deliverers that send every id twice, consumes each id exactly once
// and in the order the inbox held them.
func TestMemoryStoreConsumesRacingDeliveriesExactlyOnceInOrder(t *testing.T) {
	const deliverers, perDeliverer = 8, 50
	ctx := context.Background()
	store := NewMemoryStore()
	commitSchedule(t, store, "run-1", ScheduleRunning, true)
	session, err := store.StartSession(ctx, "run-1", time.Hour)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer session.Close(ctx)

	var wg sync.WaitGroup
	for d := range deliverers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perDeliverer {
				entry := signalEntry(fmt.Sprintf("d%d-%03d", d, i), "approval")
				for range 2 {
					if err := store.Deliver(ctx, "run-1", entry); err != nil {
						t.Errorf("Deliver: %v", err)
					}
				}
			}
		}()
	}

	var consumed []string
	for len(consumed) < deliverers*perDeliverer {
		inbox, err := session.Inbox(ctx)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(inbox) == 0 {
			continue
		}
		if err := commitNext(t, session, Change{Schedule: ScheduleRunning, Consumed: []string{inbox[0].ID}}); err != nil {
			t.Fatalf("Commit consuming %q: %v", inbox[0].ID, err)
		}
		consumed = append(consumed, inbox[0].ID)
	}
	wg.Wait()

	if inbox, _ := session.Inbox(ctx); len(inbox) != 0 {
		t.Fatalf("inbox after consuming every id = %v, want empty", entryIDs(inbox))
	}
	seen := map[string]bool{}
	next := map[int]int{}
	for _, id := range consumed {
		if seen[id] {
			t.Fatalf("%q consumed twice", id)
		}
		seen[id] = true
		var d, i int
		fmt.Sscanf(id, "d%d-%d", &d, &i)
		if i != next[d] {
			t.Fatalf("%q consumed out of its deliverer's order", id)
		}
		next[d]++
	}
}

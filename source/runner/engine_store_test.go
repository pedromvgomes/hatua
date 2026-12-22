package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"

	"go.vipengele.org/commons/logging"
)

// spyStore is a MemoryStore whose Sessions record every Commit that succeeds,
// and can be made to refuse one.
type spyStore struct {
	inner *MemoryStore

	mu      sync.Mutex
	commits []spyCommit
	// calls counts the Commit calls made, refused ones included.
	calls int
	// refuse, when set, is asked before each Commit with its 1-based number
	// among the calls; an error it returns is what the Commit fails with.
	refuse func(n int) error
}

// spyCommit is one Commit the store accepted.
type spyCommit struct {
	expected int64
	state    RunState
	schedule Schedule
	entries  []JournalEntry
}

func (s *spyStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.inner.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &spySession{Session: session, store: s}, nil
}

func (s *spyStore) Due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	return s.inner.Due(ctx, now, limit)
}

func (s *spyStore) Lookup(ctx context.Context, runID string) (Schedule, bool, error) {
	return s.inner.Lookup(ctx, runID)
}

func (s *spyStore) Deliver(ctx context.Context, runID string, signal SignalEntry) error {
	return s.inner.Deliver(ctx, runID, signal)
}

// accepted returns a copy of the Commits accepted so far.
func (s *spyStore) accepted() []spyCommit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commits)
}

type spySession struct {
	Session
	store *spyStore
}

func (s *spySession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	s.store.mu.Lock()
	s.store.calls++
	n, refuse := s.store.calls, s.store.refuse
	s.store.mu.Unlock()
	if refuse != nil {
		if err := refuse(n); err != nil {
			return err
		}
	}
	if err := s.Session.Commit(ctx, expected, state, change, entries); err != nil {
		return err
	}
	cloned := make([]JournalEntry, len(entries))
	for i, entry := range entries {
		cloned[i] = entry.clone()
	}
	s.store.mu.Lock()
	s.store.commits = append(s.store.commits, spyCommit{expected: expected, state: state.clone(), schedule: change.Schedule, entries: cloned})
	s.store.mu.Unlock()
	return nil
}

// newSpyStore returns a spyStore over a MemoryStore on a fake clock.
func newSpyStore() (*spyStore, *fakeClock) {
	inner, clock := newTestStore()
	return &spyStore{inner: inner}, clock
}

// storeEngine is a served Runner running handlers, queueing and persisting
// through store, or a MemoryStore when it is nil, with testTTL, its keepalive
// ticking on the returned clock.
func storeEngine(t *testing.T, handlers map[string]Handler, store Store, opts ...Option) (*served, *tickerClock) {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	clock := &tickerClock{}
	if store == nil {
		store = NewMemoryStore()
	}
	base := []Option{WithRunContext(engineContextKeys), WithSessionTTL(testTTL), withSessionClock(clock)}
	engine := newServed(t, reg, loadEngineManifests(t), store, append(base, opts...)...)
	return engine, clock
}

// loadStored loads the Run State stored for runID through a fresh Session,
// which only starts when the run's own Session has been closed.
func loadStored(t *testing.T, store Store, runID string) RunState {
	t.Helper()
	session, err := store.StartSession(context.Background(), runID, testTTL)
	if err != nil {
		t.Fatalf("StartSession after the run: %v", err)
	}
	defer session.Close(context.Background())
	state, _, err := session.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return state
}

// checkpointOf reports whether a Checkpoint is stored for runID at path.
func checkpointOf(store *MemoryStore, runID string, path Path) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runID]
	if run == nil {
		return false
	}
	_, ok := run.checkpoints[path]
	return ok
}

// commitWith is the accepted Commit that appended an entry at path with
// status, or fails the test.
func commitWith(t *testing.T, commits []spyCommit, path Path, status hatua.StepStatus) spyCommit {
	t.Helper()
	for _, c := range commits {
		for _, entry := range c.entries {
			if entry.Path == path && entry.Status == status {
				return c
			}
		}
	}
	t.Fatalf("no commit appended a %s entry at %q", status, path)
	return spyCommit{}
}

// journalPaths is the Path of each entry in journal, with a "!" after one
// that failed.
func journalPaths(journal []JournalEntry) []string {
	out := []string{}
	for _, entry := range journal {
		path := string(entry.Path)
		if entry.Status == hatua.StepFailed {
			path += "!"
		}
		out = append(out, path)
	}
	return out
}

// checkSeq fails the test unless journal's Seq runs 1, 2, 3… without a gap.
func checkSeq(t *testing.T, journal []JournalEntry) {
	t.Helper()
	for i, entry := range journal {
		if entry.Seq != int64(i+1) {
			t.Fatalf("journal[%d].Seq = %d, want %d", i, entry.Seq, i+1)
		}
	}
}

// everyKindDefinition holds one Step of each kind the engine persists: a Host
// leaf, a `core.set_var`, a `core.map`, a `core.fork`, a `core.repeat`, a
// `core.for_each`, a `core.try` and a Block call.
const everyKindDefinition = `
id: wf_store
name: Store
version: 3
status: published
triggers:
  - id: start
    use: core.manual@1
    with:
      inputs:
        - { k: name, label: Name, t: text }
        - { k: vip, label: VIP, t: boolean }
        - { k: items, label: Items, t: list }
vars:
  - { key: count, t: number, value: 0 }
blocks:
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: line, label: Line, t: text }
    vars:
      - { key: seen, t: text, value: none }
    steps:
      - id: note
        use: core.set_var@1
        with: { key: seen, value: "{{params.who}}" }
      - id: send
        use: component.mail.send@1
        with: { to: "{{var.seen}}" }
      - id: ret
        use: core.return@1
        with: { line: "{{steps.send.sent}}" }
steps:
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: bump
    use: core.set_var@1
    with: { key: count, value: "{{var.count + 1}}" }
  - id: shape
    use: core.map@1
    with:
      entries:
        - { key: who, value: "{{steps.lookup.customer}}", type: text }
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: VIP
        when: "{{triggers.start.vip}}"
        steps:
          - id: vip
            use: component.mail.send@1
            with: { to: vip }
      - label: Otherwise
        when: "{{!triggers.start.vip}}"
        steps:
          - id: other
            use: component.mail.send@1
            with: { to: other }
  - id: loop
    use: core.repeat@1
    until: "{{var.count >= 3}}"
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
  - id: each
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: item
        use: component.mail.send@1
        with: { to: "{{steps.each.item}}" }
  - id: guard
    use: core.try@1
    steps:
      - id: inside
        use: component.mail.send@1
        with: { to: inside }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: warn }
  - id: hello
    use: block.greet
    with: { who: "{{steps.shape.who}}" }
`

func everyKindInput() RunInput {
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "vip": true, "items": []any{"a", "b"}}
	return in
}

func TestRunWithAStoreCreatesTheRunStateAndCommitsEachStepKind(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	in := everyKindInput()

	result, err := engine.Run(context.Background(), loadDefinition(t, everyKindDefinition), in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != StatusSucceeded {
		t.Fatalf("status = %s, want succeeded", result.Status)
	}

	commits := store.accepted()
	created := commits[0]
	want := RunState{
		Version:    0,
		RunID:      in.RunID,
		Definition: created.state.Definition,
		Trigger:    "start",
		Payload:    map[string]any{"name": "Ada", "vip": true, "items": []any{"a", "b"}},
		Run:        map[string]any{"tenant": "acme"},
		Now:        in.Now,
		Vars:       map[string]any{"count": float64(0)},
	}
	if snapshot, err := hatua.LoadDefinition([]byte(created.state.Definition)); err != nil || snapshot.ID != "wf_store" || snapshot.Version != 3 {
		t.Fatalf("created run state holds a definition that loads as %+v, %v; want wf_store version 3", snapshot, err)
	}
	if !created.state.StartedAt.IsZero() {
		t.Errorf("created run state starts at %s, want no start until a walk begins", created.state.StartedAt)
	}
	if commits[1].state.StartedAt.IsZero() {
		t.Error("the first walk's commit holds no start time")
	}
	if created.expected != NoRunStateVersion || len(created.entries) != 0 || !reflect.DeepEqual(created.state, want) {
		t.Fatalf("first commit = expected %d, %d entries, state\n%#v\nwant expected %d, no entries, state\n%#v",
			created.expected, len(created.entries), created.state, NoRunStateVersion, want)
	}
	for i, c := range commits {
		if c.expected != int64(i)-1 || c.state.Version != int64(i) {
			t.Fatalf("commit %d: expected %d, version %d; want %d and %d", i, c.expected, c.state.Version, i-1, i)
		}
	}

	fork := commitWith(t, commits, "split.vip", hatua.StepSucceeded).state.Forks["split"]
	wantFork := ForkState{Branches: []int{0}, Base: map[string]any{"count": float64(1)}, Vars: map[string]any{"count": float64(1)}}
	if !reflect.DeepEqual(fork, wantFork) {
		t.Errorf("fork progress while its Branch ran = %#v, want %#v", fork, wantFork)
	}
	if got := commitWith(t, commits, "loop#1.again", hatua.StepSucceeded).state.Loops["loop"]; got.Next != 1 {
		t.Errorf("repeat progress in its second pass = %+v, want Next 1", got)
	}
	second := commitWith(t, commits, "each#1.item", hatua.StepSucceeded).state
	progress := second.Loops["each"]
	if progress.Next != 1 || !reflect.DeepEqual(progress.Items, []any{"a", "b"}) {
		t.Errorf("for_each progress in its second pass = %+v, want Next 1 over [a b]", progress)
	}
	if record := progress.Record; len(record) != 1 || record[0].Status != hatua.StepRunning || len(record[0].Passes) != 0 {
		t.Errorf("for_each record in its second pass = %+v, want its own account running, without its passes", record)
	}
	if _, kept := second.Outputs["each#0.item"]; kept {
		t.Errorf("the first pass's output is kept into the second pass")
	}
	frame := commitWith(t, commits, "hello.greet/send", hatua.StepSucceeded).state.Frames["hello"]
	wantFrame := Frame{Block: "greet", Params: map[string]any{"who": "cust-Ada"}, Vars: map[string]any{"seen": "cust-Ada"}}
	if !reflect.DeepEqual(frame, wantFrame) {
		t.Errorf("Block call frame = %#v, want %#v", frame, wantFrame)
	}

	final := loadStored(t, store, in.RunID)
	if final.Status != StatusSucceeded || final.Version != int64(len(commits)-1) {
		t.Errorf("stored status %q at version %d, want succeeded at %d", final.Status, final.Version, len(commits)-1)
	}
	wantOutputs := map[Path]map[string]any{
		"lookup": {"customer": "cust-Ada"},
		"bump":   nil,
		"shape":  {"who": "cust-Ada"},
		"split":  nil,
		"loop":   nil,
		"each":   nil,
		"guard":  nil,
		"hello":  {"line": "to cust-Ada"},
	}
	if !reflect.DeepEqual(final.Outputs, wantOutputs) {
		t.Errorf("stored outputs =\n%#v\nwant\n%#v", final.Outputs, wantOutputs)
	}
	if len(final.Forks)+len(final.Loops)+len(final.Tries)+len(final.Frames) != 0 {
		t.Errorf("a finished run keeps decisions: forks %v, loops %v, tries %v, frames %v", final.Forks, final.Loops, final.Tries, final.Frames)
	}
	if want := map[Path]int{"lookup": 1}; !reflect.DeepEqual(final.Attempts, want) {
		t.Errorf("stored attempts = %v, want %v", final.Attempts, want)
	}
	if want := map[string]any{"count": float64(3)}; !reflect.DeepEqual(final.Vars, want) {
		t.Errorf("stored vars = %v, want %v", final.Vars, want)
	}

	journal := journalOf(store.inner, in.RunID)
	checkSeq(t, journal)
	wantJournal := []string{
		"lookup", "bump", "shape", "split.vip", "split",
		"loop#0.again", "loop#1.again", "loop",
		"each#0.item", "each#1.item", "each",
		"guard.inside", "guard",
		"hello.greet/note", "hello.greet/send", "hello.greet/ret", "hello",
	}
	if got := journalPaths(journal); !slices.Equal(got, wantJournal) {
		t.Errorf("journal = %v, want %v", got, wantJournal)
	}
	if final.JournalSeq != int64(len(journal)) {
		t.Errorf("stored JournalSeq = %d, want %d", final.JournalSeq, len(journal))
	}
	if entry := journal[0]; entry.StepID != "lookup" || entry.Use != "component.crm.lookup@1" ||
		!reflect.DeepEqual(entry.Output, map[string]any{"customer": "cust-Ada"}) || entry.StartedAt.IsZero() || entry.FinishedAt.Before(entry.StartedAt) {
		t.Errorf("journal[0] = %+v, want lookup's success with its output and times", entry)
	}
}

// retryDefinition retries lookup once.
const retryDefinition = `
id: wf_retry
name: Retry
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: warn }
`

func TestRunHandsEachAttemptItsKeyNumberAndCheckpoint(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	handlers := standardHandlers(rec)
	type seen struct {
		key        string
		attempt    int
		checkpoint int
		found      bool
	}
	var calls []seen
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		got, found, err := LoadCheckpoint[int](ctx)
		if err != nil {
			return nil, err
		}
		calls = append(calls, seen{key: IdempotencyKey(ctx), attempt: Attempt(ctx), checkpoint: got, found: found})
		if Attempt(ctx) == 1 {
			if err := SaveCheckpoint(ctx, 7); err != nil {
				return nil, err
			}
			return nil, errors.New("busy")
		}
		if !checkpointOf(store.inner, "run_1", "guard.lookup") {
			return nil, errors.New("the checkpoint is gone before the step succeeded")
		}
		return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
	}
	engine, _ := storeEngine(t, handlers, store)
	if _, err := engine.Run(context.Background(), loadDefinition(t, retryDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	key := idempotencyKey("run_1", "guard.lookup")
	want := []seen{{key: key, attempt: 1}, {key: key, attempt: 2, checkpoint: 7, found: true}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("handler saw %+v, want %+v", calls, want)
	}
	if checkpointOf(store.inner, "run_1", "guard.lookup") {
		t.Errorf("the checkpoint is kept after the step succeeded")
	}

	journal := journalOf(store.inner, "run_1")
	checkSeq(t, journal)
	if want := []string{"guard.lookup!", "guard.lookup", "guard"}; !slices.Equal(journalPaths(journal), want) {
		t.Errorf("journal = %v, want %v", journalPaths(journal), want)
	}
}

func TestRunWithAStoreKeepsTheCheckpointAndJournalOfAFailedStep(t *testing.T) {
	store, _ := newSpyStore()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		if err := SaveCheckpoint(ctx, "halfway"); err != nil {
			return nil, err
		}
		return nil, errors.New("crm is down")
	}
	engine, _ := storeEngine(t, handlers, store)

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err == nil || result.Status != StatusFailed {
		t.Fatalf("Run = %v, status %s; want failed", err, result.Status)
	}
	if !checkpointOf(store.inner, "run_1", "lookup") {
		t.Errorf("the checkpoint of the failed step is gone")
	}
	journal := journalOf(store.inner, "run_1")
	checkSeq(t, journal)
	if want := []string{"lookup!"}; !slices.Equal(journalPaths(journal), want) {
		t.Errorf("journal = %v, want %v", journalPaths(journal), want)
	}
	if state := loadStored(t, store, "run_1"); state.Status != "" || state.Attempts["lookup"] != 1 {
		t.Errorf("stored status %q, attempts %v; want unfinished with lookup at 1", state.Status, state.Attempts)
	}
}

func TestARunCommitsRunningBeforeItsWalkAndItsEndAfter(t *testing.T) {
	fails := func(context.Context, map[string]any) (map[string]any, error) { return nil, errors.New("crm is down") }
	cancel := func() {}
	cancelled := func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for name, tc := range map[string]struct {
		lookup Handler
		want   Schedule
	}{
		"succeeded": {nil, ScheduleSucceeded},
		"failed":    {fails, ScheduleFailed},
		"cancelled": {cancelled, ScheduleRunning},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newSpyStore()
			handlers := standardHandlers(&recorder{})
			if tc.lookup != nil {
				handlers["component.crm.lookup@1"] = tc.lookup
			}
			engine, _ := storeEngine(t, handlers, store)
			halted := make(chan struct{})
			cancel = func() {
				engine.halt()
				close(halted)
			}
			if tc.want == ScheduleRunning {
				if _, err := engine.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
					t.Fatalf("Submit: %v", err)
				}
				<-halted
				engine.stop()
			} else {
				engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
			}

			commits := store.accepted()
			if len(commits) < 2 || commits[0].expected != NoRunStateVersion || commits[0].schedule != ScheduleQueued || commits[1].schedule != ScheduleRunning {
				t.Fatalf("first commits = %+v, want the new Run State scheduled queued, then running", commits)
			}
			if got := commits[len(commits)-1].schedule; got != tc.want {
				t.Errorf("final schedule = %q, want %q", got, tc.want)
			}
		})
	}
}

// guardedLookupDefinition holds a lookup inside a try that would retry it and
// handle its failure, then mails.
const guardedLookupDefinition = `
id: wf_guarded
name: Guarded
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: guard
    use: core.try@1
    with: { attempts: 3 }
    steps:
      - id: slow
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: warn }
  - id: after
    use: component.mail.send@1
    with: { to: after }
`

func TestALostSessionCancelsTheHandlerAndFailsTheRunUncaught(t *testing.T) {
	store, storeClock := newSpyStore()
	rec := &recorder{}
	handlers := standardHandlers(rec)
	var clock *tickerClock
	var cause error
	handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		<-ctx.Done()
		cause = context.Cause(ctx)
		return nil, ctx.Err()
	})
	engine, c := storeEngine(t, handlers, store)
	clock = c

	result, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
	var lost *SessionLostError
	if !errors.As(cause, &lost) {
		t.Fatalf("handler's context cause = %v, want a *SessionLostError", cause)
	}
	if !errors.As(err, &lost) || !errors.Is(err, ErrSessionLost) || result.Err != err {
		t.Fatalf("err = %v, want a *SessionLostError", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "slow" {
		t.Fatalf("result = %+v, want failed at slow", result)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only the lookup: no retry, no handler, nothing after", got)
	}
	if got := clock.ticker(t).interval; got != testTTL/3 {
		t.Errorf("keepalive interval = %s, want %s", got, testTTL/3)
	}
	x := result.Execution
	if x.Status != hatua.RunFailed {
		t.Errorf("record status = %s, want failed", x.Status)
	}
	for _, id := range []string{"guard", "slow"} {
		if run := stepRun(t, x.Steps, id); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
			t.Errorf("record of %s = %+v, want code %s", id, run.Error, ErrorCodeSessionLost)
		}
	}
	if journal := journalOf(store.inner, "run_1"); len(journal) != 0 {
		t.Errorf("journal = %v, want nothing: the interrupted step did not fail", journalPaths(journal))
	}
}

func TestACommitRefusedForAVersionConflictEndsTheRunAsALostSession(t *testing.T) {
	store, _ := newSpyStore()
	// The first commit creates the Run State, the second starts slow's
	// attempt and the third records its success.
	store.refuse = func(n int) error {
		if n == 3 {
			return fmt.Errorf("%w: another worker committed", ErrVersionConflict)
		}
		return nil
	}
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)

	result, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
	var lost *SessionLostError
	if !errors.As(err, &lost) || !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("err = %v, want a *SessionLostError wrapping ErrVersionConflict", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "slow" || len(result.Steps) != 0 {
		t.Fatalf("result = %+v, want failed at slow with nothing completed", result)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only the lookup", got)
	}
	if run := stepRun(t, result.Execution.Steps, "slow"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
		t.Errorf("record of slow = %+v, want code %s", run.Error, ErrorCodeSessionLost)
	}
	if got := len(store.accepted()); got != 2 {
		t.Errorf("accepted commits = %d, want 2: nothing is written after the refusal", got)
	}
}

// A Submit that finds the run's Session held vouches only for a stored Run
// State: a holder with none may be a Submit elsewhere that is yet to fail.
func TestSubmitOfAHeldRunIsContendedUntilItsRunStateExistsAndThenReturnsIt(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	def := loadDefinition(t, flowDefinition)

	held, err := store.StartSession(context.Background(), "run_1", testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if _, err := engine.Submit(context.Background(), def, startInput()); !errors.Is(err, ErrSubmitContended) || !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Submit while held with no run state = %v, want ErrSubmitContended matching ErrSessionHeld", err)
	}
	if got := len(store.accepted()); got != 0 {
		t.Fatalf("commits while held = %d, want none", got)
	}
	held.Close(context.Background())

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	commits := len(store.accepted())
	held, err = store.StartSession(context.Background(), "run_1", testTTL)
	if err != nil {
		t.Fatalf("StartSession on the existing run: %v", err)
	}
	if runID, err := engine.Submit(context.Background(), def, startInput()); err != nil || runID != "run_1" {
		t.Fatalf("Submit of the existing run while held = %q, %v; want run_1 and no error", runID, err)
	}
	held.Close(context.Background())
	if runID, err := engine.Submit(context.Background(), def, startInput()); err != nil || runID != "run_1" {
		t.Fatalf("second Submit = %q, %v; want run_1 and no error", runID, err)
	}
	if got := len(store.accepted()); got != commits {
		t.Fatalf("commits = %d, want %d: a Submit of an existing run writes nothing", got, commits)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1", "component.mail.send@1"}) {
		t.Fatalf("handlers called = %v, want only the first run's", got)
	}
	loadStored(t, store, "run_1")
}

func TestWithResourcesReachesAHandlerThroughUse(t *testing.T) {
	resources := NewResources()
	if err := Register(resources, testResource, PassThroughGuard("the client")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	handlers := standardHandlers(&recorder{})
	var got string
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		err := Use(ctx, testResource, func(_ context.Context, client string) error {
			got = client
			return nil
		})
		return map[string]any{"customer": "x"}, err
	}
	engine, _ := storeEngine(t, handlers, nil, WithResources(resources))

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got != "the client" {
		t.Fatalf("Use gave %q, want the registered resource", got)
	}
}

func TestNewRunnerRefusesASessionTTLBelowOne(t *testing.T) {
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithSessionTTL(0)); !errors.Is(err, ErrSessionTTL) {
		t.Fatalf("NewRunner = %v, want ErrSessionTTL", err)
	}
}

// ownLoss reports whether err carries the loss of runID's own Session: the
// runLoss its persister raised, marked with runID's owner.
func ownLoss(err error, runID string) bool {
	var loss *runLoss
	return errors.As(err, &loss) && loss.owner.runID == runID
}

// refuseLast makes store refuse every Commit from the one numbered after
// accepted, so a run whose earlier commits are accepted has its final one
// refused.
func refuseLast(store *spyStore, accepted int) {
	store.refuse = func(n int) error {
		if n > accepted {
			return errors.New("the backend is unreachable")
		}
		return nil
	}
}

func TestAFailedFinalCommitFailsARunThatFailedAsALostSession(t *testing.T) {
	store, _ := newSpyStore()
	// The first commit creates the Run State and the second starts lookup's
	// attempt; the third is the final one.
	refuseLast(store, 2)
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("crm is down")
	}
	engine, _ := storeEngine(t, handlers, store)

	result, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput())
	var lost *SessionLostError
	if !errors.As(err, &lost) || !errors.Is(err, ErrSessionLost) || result.Err != err {
		t.Fatalf("err = %v, want a *SessionLostError", err)
	}
	if code := recordedCode(err, ownLoss(err, "run_1"), nil); code != ErrorCodeSessionLost {
		t.Errorf("error code = %q, want %q", code, ErrorCodeSessionLost)
	}
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "lookup" {
		t.Errorf("err = %v, want it to carry lookup's own failure too", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "lookup" {
		t.Fatalf("result = %+v, want failed at lookup", result)
	}
	if got := len(store.accepted()); got != 2 {
		t.Errorf("accepted commits = %d, want 2: the final one was refused", got)
	}
}

func TestAFailedFinalCommitFailsARunThatWasCancelledAsALostSession(t *testing.T) {
	store, _ := newSpyStore()
	refuseLast(store, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		return nil, ctx.Err()
	}
	engine, _ := storeEngine(t, handlers, store)

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, ErrSessionLost) || result.Err != err {
		t.Fatalf("err = %v, want one matching ErrSessionLost", err)
	}
	if code := recordedCode(err, ownLoss(err, "run_1"), nil); code != ErrorCodeSessionLost {
		t.Errorf("error code = %q, want %q", code, ErrorCodeSessionLost)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to carry the cancellation too", err)
	}
	if result.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", result.Status)
	}
}

// unsafeIDCases are definitions each holding one id with a Path separator,
// built in Go as a Host might, past the loader that would refuse them.
func unsafeIDCases(t *testing.T) map[string]struct {
	def  hatua.Definition
	want UnsafeIDError
} {
	t.Helper()
	rootStep := loadDefinition(t, flowDefinition)
	rootStep.Steps[2].ID = "do.ne"

	trigger := loadDefinition(t, flowDefinition)
	trigger.Triggers = append(trigger.Triggers, hatua.Trigger{ID: "other#1", Use: "core.manual@1"})

	nested := loadDefinition(t, resumeDefinition)
	loop := slices.IndexFunc(nested.Steps, func(s hatua.Step) bool { return s.ID == "loop" })
	nested.Steps[loop].Steps[0].ID = "again#0"

	blockStep := loadDefinition(t, resumeDefinition)
	blockStep.Blocks[0].Steps[0].ID = "no.te"

	return map[string]struct {
		def  hatua.Definition
		want UnsafeIDError
	}{
		"a root step":     {rootStep, UnsafeIDError{Kind: "step", ID: "do.ne"}},
		"a trigger":       {trigger, UnsafeIDError{Kind: "trigger", ID: "other#1"}},
		"a nested step":   {nested, UnsafeIDError{Kind: "step", ID: "again#0"}},
		"a step in block": {blockStep, UnsafeIDError{Kind: "step", ID: "no.te", Board: "greet"}},
	}
}

func TestRunRefusesAnIDHoldingAPathSeparator(t *testing.T) {
	for name, c := range unsafeIDCases(t) {
		for _, withStore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, store %t", name, withStore), func(t *testing.T) {
				rec := &recorder{}
				var store Store
				if withStore {
					store = NewMemoryStore()
				}
				engine, _ := storeEngine(t, standardHandlers(rec), store)
				result, err := engine.Run(context.Background(), c.def, startInput())
				var unsafe *UnsafeIDError
				if !errors.As(err, &unsafe) || !errors.Is(err, ErrUnsafeID) || !reflect.DeepEqual(result, Result{}) {
					t.Fatalf("Run = %+v, %v; want the zero Result and an *UnsafeIDError", result, err)
				}
				if *unsafe != c.want {
					t.Errorf("refused %+v, want %+v", *unsafe, c.want)
				}
				if got := rec.verbs(); len(got) != 0 {
					t.Errorf("handlers called = %v, want none", got)
				}
			})
		}
	}
}

// A Block is reached only by a call naming its id, so a Block id holding a
// Path separator is refused by the validator, as a call it cannot parse,
// before any id is checked.
func TestRunRefusesABlockIDHoldingAPathSeparatorAsAMalformedCall(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	def.Blocks[0].ID = "gr/eet"
	hello := slices.IndexFunc(def.Steps, func(s hatua.Step) bool { return s.ID == "hello" })
	def.Steps[hello].Use = "block.gr/eet"

	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), nil)
	_, err := engine.Run(context.Background(), def, startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) || errors.Is(err, ErrUnsafeID) {
		t.Fatalf("err = %v, want an *InvalidDefinitionError and no *UnsafeIDError", err)
	}
	malformed := slices.ContainsFunc(invalid.Diagnostics, func(d hatua.Diagnostic) bool {
		return d.Code == hatua.CodeComponentMalformed && d.StepID == "hello"
	})
	if !malformed {
		t.Errorf("diagnostics = %+v, want COMPONENT_MALFORMED on hello", invalid.Diagnostics)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Errorf("handlers called = %v, want none", got)
	}
}

func TestAnotherRunsLostSessionFromAHandlerIsAnOrdinaryStepFailure(t *testing.T) {
	cases := map[string]error{
		"unmarked": &SessionLostError{RunID: "other", Err: errors.New("the child's backend")},
		"marked by its own run": &runLoss{
			lost:  &SessionLostError{RunID: "other"},
			owner: &runOwner{runID: "other"},
		},
	}
	for name, foreign := range cases {
		t.Run(name, func(t *testing.T) {
			store, _ := newSpyStore()
			rec := &recorder{}
			handlers := standardHandlers(rec)
			handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(context.Context, map[string]any) (map[string]any, error) {
				return nil, fmt.Errorf("child run: %w", foreign)
			})
			engine, _ := storeEngine(t, handlers, store)

			result, err := engine.Run(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Run = %v, status %s; want the try to handle the failure and the run to succeed", err, result.Status)
			}
			want := []string{"component.crm.lookup@1", "component.crm.lookup@1", "component.crm.lookup@1", "component.mail.send@1", "component.mail.send@1"}
			if got := rec.verbs(); !slices.Equal(got, want) {
				t.Fatalf("handlers called = %v, want %v: every attempt, the handler, then after", got, want)
			}
			journal := journalOf(store.inner, "run_1")
			checkSeq(t, journal)
			wantJournal := []string{"guard.slow!", "guard.slow!", "guard.slow!", "guard.warn", "guard", "after"}
			if got := journalPaths(journal); !slices.Equal(got, wantJournal) {
				t.Errorf("journal = %v, want %v", got, wantJournal)
			}
			run := stepRun(t, result.Execution.Steps, "slow")
			if run.Error == nil || run.Error.Code == ErrorCodeSessionLost || run.Error.Code != ErrorTypeError {
				t.Errorf("record of slow = %+v, want code %q", run.Error, ErrorTypeError)
			}
			if state := loadStored(t, store, "run_1"); state.Status != StatusSucceeded {
				t.Errorf("stored status = %q, want the final commit made", state.Status)
			}
		})
	}
}

// renewCountingStore is a Store whose Sessions count their Renew calls.
type renewCountingStore struct {
	Store
	renews atomic.Int32
}

func (s *renewCountingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &renewCountingSession{Session: session, store: s}, nil
}

type renewCountingSession struct {
	Session
	store *renewCountingStore
}

func (s *renewCountingSession) Renew(ctx context.Context) error {
	s.store.renews.Add(1)
	return s.Session.Renew(ctx)
}

func TestACancelledRunKeepsRenewingItsSessionUntilItsWalkEnds(t *testing.T) {
	inner, storeClock := newSpyStore()
	store := &renewCountingStore{Store: inner}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const ticks = 4
	var clock *tickerClock
	handlers := standardHandlers(&recorder{})
	// The handler ignores its context and runs a whole ttl past the caller's
	// cancel. Without a renewal on each tick the Session lapses before the
	// handler returns, and committing its success fails.
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		cancel()
		ticker := clock.ticker(t)
		for i := range ticks {
			storeClock.Advance(testTTL / ticks)
			select {
			case ticker.ticks <- time.Time{}:
			case <-time.After(5 * time.Second):
				t.Errorf("tick %d: the keepalive stopped once the run was cancelled", i+1)
				return map[string]any{"customer": "x"}, nil
			}
		}
		return map[string]any{"customer": "x"}, nil
	}
	engine, c := storeEngine(t, handlers, store)
	clock = c

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Run = %v, status %s; want cancelled with the Session held throughout", err, result.Status)
	}
	if got := store.renews.Load(); got != ticks {
		t.Errorf("Renew calls = %d, want %d: one per tick until the walk ended", got, ticks)
	}
	if journal := journalOf(inner.inner, "run_1"); !slices.Equal(journalPaths(journal), []string{"lookup"}) {
		t.Errorf("journal = %v, want lookup's success committed", journalPaths(journal))
	}
}

// runErrors is every error the record holds in steps, at any depth.
func runErrors(steps []hatua.StepRun) []*hatua.RunError {
	var out []*hatua.RunError
	for _, step := range steps {
		if step.Error != nil {
			out = append(out, step.Error)
		}
		for _, pass := range step.Iterations {
			if pass.Error != nil {
				out = append(out, pass.Error)
			}
			out = append(out, runErrors(pass.Steps)...)
		}
	}
	return out
}

func TestTheRecordOfALostSessionCarriesNoneOfTheStoresErrorText(t *testing.T) {
	const detail = "db.internal.test:5432"
	backendErr := fmt.Errorf("dial tcp %s: password authentication failed for user %q", detail, "runner")
	store, _ := newSpyStore()
	// The first commit creates the Run State, the second starts slow's
	// attempt and the third records its success.
	store.refuse = func(n int) error {
		if n == 3 {
			return backendErr
		}
		return nil
	}
	var emitted []hatua.Execution
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithRecorder(func(x hatua.Execution) {
		emitted = append(emitted, x)
	}))

	result, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
	if !errors.Is(result.Err, backendErr) || !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want the loss to wrap the Store's error", err)
	}
	slow := stepRun(t, result.Execution.Steps, "slow")
	if slow.Error == nil || slow.Error.Message != sessionLostMessage || slow.Error.Code != ErrorCodeSessionLost {
		t.Errorf("record of slow = %+v, want %q with code %s", slow.Error, sessionLostMessage, ErrorCodeSessionLost)
	}
	for _, x := range append(emitted, result.Execution) {
		for _, runErr := range runErrors(x.Steps) {
			if strings.Contains(runErr.Message, detail) {
				t.Fatalf("record error %+v carries the Store's error text", runErr)
			}
		}
	}
}

// renewSession is a Session whose Renew runs renew; it supports nothing else.
type renewSession struct {
	Session
	renew func(ctx context.Context) error
}

func (s *renewSession) Renew(ctx context.Context) error { return s.renew(ctx) }

func TestKeepAliveRenewsASessionWhoseTTLIsBelowThreeAtItsTTL(t *testing.T) {
	for _, ttl := range []time.Duration{1, 2} {
		clock := &tickerClock{}
		stop := keepAlive(context.Background(), clock, &renewSession{renew: func(context.Context) error { return nil }}, ttl, func(error) {})
		stop()
		if got := clock.ticker(t).interval; got != ttl {
			t.Errorf("ttl %s: keepalive interval = %s, want %s", ttl, got, ttl)
		}
	}
}

func TestKeepAliveStopWaitsForARenewInFlightAndStopsItsTicker(t *testing.T) {
	clock := &tickerClock{}
	started := make(chan struct{})
	var finished atomic.Bool
	var lost atomic.Bool
	session := &renewSession{renew: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		// The Renew outlives its cancellation a little, as one waiting on a
		// network round trip does.
		time.Sleep(10 * time.Millisecond)
		finished.Store(true)
		return ctx.Err()
	}}
	stop := keepAlive(context.Background(), clock, session, testTTL, func(error) { lost.Store(true) })
	ticker := clock.ticker(t)
	ticker.tick()
	<-started
	stop()
	if !finished.Load() {
		t.Error("stop returned while a Renew was still running")
	}
	if !ticker.stopped.Load() {
		t.Error("the keepalive's ticker was not stopped")
	}
	if lost.Load() {
		t.Error("a Renew cut short by stop lost the Session")
	}
}

func TestRunStopsItsSessionKeepaliveBeforeItReturns(t *testing.T) {
	store, _ := newSpyStore()
	engine, clock := storeEngine(t, standardHandlers(&recorder{}), store)
	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ticker := clock.ticker(t)
	if !ticker.stopped.Load() {
		t.Error("the keepalive's ticker was not stopped")
	}
	// The tick channel is unbuffered, so a send succeeds only if a keepalive
	// is still receiving on it.
	select {
	case ticker.ticks <- time.Time{}:
		t.Error("the keepalive still receives ticks after Run returned")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestAForEachCommitsNoPassBoundaryAfterItsLastPass(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	if _, err := engine.Run(context.Background(), loadDefinition(t, everyKindDefinition), everyKindInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var boundaries []int
	for _, c := range store.accepted() {
		if loop, ok := c.state.Loops["each"]; ok && (len(boundaries) == 0 || boundaries[len(boundaries)-1] != loop.Next) {
			boundaries = append(boundaries, loop.Next)
		}
	}
	if want := []int{0, 1}; !slices.Equal(boundaries, want) {
		t.Errorf("for_each progress committed = %v, want %v: none after the last of its 2 passes", boundaries, want)
	}
}

// retryLoopDefinition retries a try whose body completes a loop around a
// lookup, then fails.
const retryLoopDefinition = `
id: wf_retry_loop
name: Retry loop
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: done, t: boolean, value: true }
steps:
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - id: loop
        use: core.repeat@1
        until: "{{var.done}}"
        steps:
          - id: lookup
            use: component.crm.lookup@1
            with: { name: "{{triggers.start.name}}" }
      - id: boom
        use: component.mail.send@1
        with: { to: boom }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: warn }
`

func TestAContainerCompletingInsideATryBodyKeepsItsChildrensAttemptNumbersForTheRetry(t *testing.T) {
	store, _ := newSpyStore()
	attempts := map[string][]int{}
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		attempts["lookup"] = append(attempts["lookup"], Attempt(ctx))
		return map[string]any{"customer": "x"}, nil
	}
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if f["to"] == "boom" {
			attempts["boom"] = append(attempts["boom"], Attempt(ctx))
			return nil, errors.New("smtp is down")
		}
		return map[string]any{"sent": "to " + f["to"].(string)}, nil
	}
	engine, _ := storeEngine(t, handlers, store)
	result, err := engine.Run(context.Background(), loadDefinition(t, retryLoopDefinition), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the handler to succeed", result.Status, err)
	}
	want := map[string][]int{"lookup": {1, 2}, "boom": {1, 2}}
	if !reflect.DeepEqual(attempts, want) {
		t.Errorf("attempt numbers = %v, want %v: each retry numbers on", attempts, want)
	}
}

func TestAHandledTryLeavesNothingOfItsBodyOrItsHandlingInTheRunState(t *testing.T) {
	store, _ := newSpyStore()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("crm is down")
	}
	engine, _ := storeEngine(t, handlers, store)
	result, err := engine.Run(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the handler to succeed", result.Status, err)
	}

	var handling *spyCommit
	for _, c := range store.accepted() {
		if try, ok := c.state.Tries["guard"]; ok && try.Handling {
			handling = &c
			break
		}
	}
	if handling == nil {
		t.Fatal("no commit entered the try as handling")
	}
	if want := map[Path]int{"guard.warn": 1}; !reflect.DeepEqual(handling.state.Attempts, want) {
		t.Errorf("attempts as the handler starts = %v, want %v: the body's are dropped", handling.state.Attempts, want)
	}

	final := loadStored(t, store, "run_1")
	if len(final.Tries) != 0 {
		t.Errorf("stored tries = %v, want none once the try completed", final.Tries)
	}
	if want := map[Path]int{"after": 1}; !reflect.DeepEqual(final.Attempts, want) {
		t.Errorf("stored attempts = %v, want %v: nothing beneath the completed try", final.Attempts, want)
	}
}

// passDefinitions are a `core.repeat` and a `core.for_each` whose bodies only
// write a variable, so their third commit, after the Run State's creation and
// the first pass's Step, is the first pass boundary.
var passDefinitions = map[string]string{
	"repeat": `
id: wf_spin_vars
name: Spin vars
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: count, t: number, value: 0 }
steps:
  - id: loop
    use: core.repeat@1
    until: "{{var.count >= 3}}"
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
`,
	"for_each": `
id: wf_each_vars
name: Each vars
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: count, t: number, value: 0 }
  - { key: items, t: list, value: [a, b] }
steps:
  - id: loop
    use: core.for_each@1
    with: { list: "{{var.items}}" }
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
`,
}

func TestARefusedPassBoundaryCommitFailsTheLoopAsALostSession(t *testing.T) {
	for name, yaml := range passDefinitions {
		t.Run(name, func(t *testing.T) {
			store, _ := newSpyStore()
			store.refuse = func(n int) error {
				if n == 3 {
					return errors.New("the backend is unreachable")
				}
				return nil
			}
			engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
			result, err := engine.walkRun(context.Background(), loadDefinition(t, yaml), startInput())
			if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "loop" {
				t.Fatalf("Run = %s at %q, %v; want failed at loop with a lost Session", result.Status, result.FailedStep, err)
			}
			if result.Vars["count"] != float64(1) {
				t.Errorf("vars = %v, want the loop stopped after its first pass", result.Vars)
			}
			if run := stepRun(t, result.Execution.Steps, "loop"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
				t.Errorf("record of loop = %+v, want code %s", run.Error, ErrorCodeSessionLost)
			}
		})
	}
}

func TestARefusedAttemptCommitFailsTheStepBeforeItsHandlerRuns(t *testing.T) {
	store, _ := newSpyStore()
	// The first commit creates the Run State; the second starts lookup's
	// attempt.
	store.refuse = func(n int) error {
		if n == 2 {
			return errors.New("the backend is unreachable")
		}
		return nil
	}
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	result, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "lookup" {
		t.Fatalf("Run = %s at %q, %v; want failed at lookup with a lost Session", result.Status, result.FailedStep, err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Errorf("handlers called = %v, want none: the attempt was never committed", got)
	}
}

func TestACheckpointCallRefusedAsLostEndsTheRun(t *testing.T) {
	for name, call := range map[string]func(ctx context.Context) error{
		"save": func(ctx context.Context) error { return SaveCheckpoint(ctx, 1) },
		"load": func(ctx context.Context) error { _, _, err := LoadCheckpoint[int](ctx); return err },
	} {
		t.Run(name, func(t *testing.T) {
			store, storeClock := newSpyStore()
			rec := &recorder{}
			handlers := standardHandlers(rec)
			var callErr, cause error
			handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
				storeClock.Advance(testTTL + 1)
				callErr = call(ctx)
				cause = context.Cause(ctx)
				return nil, callErr
			})
			engine, _ := storeEngine(t, handlers, store)

			result, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
			if !errors.Is(callErr, ErrSessionLost) {
				t.Fatalf("checkpoint call = %v, want ErrSessionLost", callErr)
			}
			var lost *SessionLostError
			if !errors.As(cause, &lost) {
				t.Errorf("handler's context cause = %v, want the lost Session", cause)
			}
			if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "slow" {
				t.Fatalf("Run = %s at %q, %v; want failed at slow with a lost Session", result.Status, result.FailedStep, err)
			}
			if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
				t.Errorf("handlers called = %v, want only the lookup: the try neither retries nor handles", got)
			}
			if run := stepRun(t, result.Execution.Steps, "slow"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
				t.Errorf("record of slow = %+v, want code %s", run.Error, ErrorCodeSessionLost)
			}
		})
	}
}

// recovered runs run and returns what it panicked with, nil when it returned.
func recovered(run func()) (value any) {
	defer func() { value = recover() }()
	run()
	return nil
}

// checkKeepaliveStopped fails the test unless the keepalive ticking on ticker
// has stopped its ticker and receives no tick.
func checkKeepaliveStopped(t *testing.T, ticker *manualTicker) {
	t.Helper()
	if !ticker.stopped.Load() {
		t.Error("the keepalive's ticker was not stopped")
	}
	// The tick channel is unbuffered, so a send succeeds only if a keepalive
	// is still receiving on it.
	select {
	case ticker.ticks <- time.Time{}:
		t.Error("the keepalive still receives ticks after the panic")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestAHandlerPanicReleasesTheRunsSessionAsItUnwinds(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	for name, start := range map[string]func(t *testing.T, engine *served, fail *atomic.Bool) func(){
		"Run": func(t *testing.T, engine *served, _ *atomic.Bool) func() {
			return func() { _, _ = engine.walkRun(context.Background(), def, startInput()) }
		},
		"Resume": func(t *testing.T, engine *served, fail *atomic.Bool) func() {
			fail.Store(true)
			if _, err := engine.walkRun(context.Background(), def, startInput()); err == nil {
				t.Fatal("Run with a failing lookup succeeded")
			}
			fail.Store(false)
			return func() { _, _ = engine.walkResume(context.Background(), "run_1") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			var fail, panics atomic.Bool
			handlers := standardHandlers(&recorder{})
			lookup := handlers["component.crm.lookup@1"]
			handlers["component.crm.lookup@1"] = func(ctx context.Context, fields map[string]any) (map[string]any, error) {
				if fail.Load() {
					return nil, errors.New("crm is down")
				}
				if panics.Load() {
					panic("the handler broke")
				}
				return lookup(ctx, fields)
			}
			store, _ := newTestStore()
			engine, clock := storeEngine(t, handlers, store)

			run := start(t, engine, &fail)
			panics.Store(true)
			if got := recovered(run); got != "the handler broke" {
				t.Fatalf("%s panicked with %v, want the Handler's panic", name, got)
			}
			panics.Store(false)

			clock.mu.Lock()
			last := clock.tickers[len(clock.tickers)-1]
			clock.mu.Unlock()
			checkKeepaliveStopped(t, last)

			result, err := engine.walkResume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume after the panic = %s, %v; want succeeded", result.Status, err)
			}
		})
	}
}

// panicOnStart is a log handler that panics on the "run started" record.
type panicOnStart struct{ slog.Handler }

func (h panicOnStart) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Message == "run started" {
		panic("the log handler broke")
	}
	return h.Handler.Handle(ctx, rec)
}

func TestALogHandlerPanicOnRunStartedReleasesTheRunsSession(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, _ := newTestStore()
	logger := logging.Wrap(panicOnStart{slog.NewTextHandler(io.Discard, nil)}, logging.HandlerOptions{})
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithLogger(logger))

	run := func() { _, _ = engine.walkRun(context.Background(), def, startInput()) }
	if got := recovered(run); got != "the log handler broke" {
		t.Fatalf("Run panicked with %v, want the log handler's panic", got)
	}
	// The Resume reaches the same handler and panics again; it is refused as
	// held only when the first run left its Session open.
	var err error
	got := recovered(func() { _, err = engine.walkResume(context.Background(), "run_1") })
	if errors.Is(err, ErrSessionHeld) || got != "the log handler broke" {
		t.Fatalf("Resume after the panic = %v, panic %v; want the Session released", err, got)
	}
}

func TestARecorderPanicOnTheFirstSnapshotReleasesTheRunsSession(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, _ := newTestStore()
	var panics atomic.Bool
	panics.Store(true)
	engine, clock := storeEngine(t, standardHandlers(&recorder{}), store, WithRecorder(func(hatua.Execution) {
		if panics.Load() {
			panic("the recorder broke")
		}
	}))

	run := func() { _, _ = engine.walkRun(context.Background(), def, startInput()) }
	if got := recovered(run); got != "the recorder broke" {
		t.Fatalf("Run panicked with %v, want the recorder's panic", got)
	}
	clock.mu.Lock()
	last := clock.tickers[len(clock.tickers)-1]
	clock.mu.Unlock()
	checkKeepaliveStopped(t, last)

	panics.Store(false)
	result, err := engine.walkResume(context.Background(), "run_1")
	if errors.Is(err, ErrSessionHeld) || err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume after the panic = %s, %v; want succeeded with the Session released", result.Status, err)
	}
}

// boundStore is a MemoryStore whose Sessions record the context each Commit,
// Renew and Close is made on, and stall the Commit numbered stall until its
// context is done.
type boundStore struct {
	*MemoryStore
	stall int
	// renewed, when set, receives once each Renew has returned.
	renewed chan struct{}

	mu      sync.Mutex
	commits int
	calls   []boundCall
}

// boundCall is one Session call: its method, whether its context was already
// done, and how long its context had left when it was made, zero for none.
type boundCall struct {
	method string
	done   bool
	left   time.Duration
}

func (s *boundStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.MemoryStore.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &boundSession{Session: session, store: s}, nil
}

// observe records a call to method on ctx.
func (s *boundStore) observe(ctx context.Context, method string) {
	call := boundCall{method: method, done: ctx.Err() != nil}
	if deadline, ok := ctx.Deadline(); ok {
		call.left = time.Until(deadline)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

// recorded returns a copy of the calls made so far.
func (s *boundStore) recorded() []boundCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

type boundSession struct {
	Session
	store *boundStore
}

func (s *boundSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	s.store.observe(ctx, "Commit")
	s.store.mu.Lock()
	s.store.commits++
	n := s.store.commits
	s.store.mu.Unlock()
	if n == s.store.stall {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

func (s *boundSession) Renew(ctx context.Context) error {
	s.store.observe(ctx, "Renew")
	err := s.Session.Renew(ctx)
	if s.store.renewed != nil {
		s.store.renewed <- struct{}{}
	}
	return err
}

func (s *boundSession) Close(ctx context.Context) error {
	s.store.observe(ctx, "Close")
	return s.Session.Close(ctx)
}

func TestACommitStalledPastTheSessionTTLEndsTheRunAsALostSession(t *testing.T) {
	// The bound is real time; the Store's own clock never moves, so the
	// Session itself never lapses and only the bound ends the stall.
	const ttl = 50 * time.Millisecond
	inner, _ := newTestStore()
	// The first commit creates the Run State and the second starts lookup's
	// attempt; the third records its success.
	store := &boundStore{MemoryStore: inner, stall: 3}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithSessionTTL(ttl))

	type outcome struct {
		result Result
		err    error
	}
	ran := make(chan outcome, 1)
	go func() {
		result, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput())
		ran <- outcome{result, err}
	}()
	var got outcome
	select {
	case got = <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Run is still blocked on a stalled Commit long after the session ttl")
	}

	if !errors.Is(got.err, ErrSessionLost) || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a lost Session wrapping the Commit's deadline", got.err)
	}
	if got.result.Status != StatusFailed || got.result.FailedStep != "lookup" {
		t.Fatalf("result = %s at %q, want failed at lookup", got.result.Status, got.result.FailedStep)
	}
	if len(got.result.Steps) != 0 {
		t.Errorf("steps completed = %+v, want none: lookup's success was never committed", got.result.Steps)
	}
	if run := stepRun(t, got.result.Execution.Steps, "lookup"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
		t.Errorf("record of lookup = %+v, want code %s", run.Error, ErrorCodeSessionLost)
	}
	if journal := journalOf(inner, "run_1"); len(journal) != 0 {
		t.Errorf("journal = %v, want nothing recorded", journalPaths(journal))
	}
}

func TestStoreCallsOutliveTheCallersCancellationWithinTheSessionTTL(t *testing.T) {
	inner, _ := newTestStore()
	store := &boundStore{MemoryStore: inner, renewed: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var clock *tickerClock
	handlers := standardHandlers(&recorder{})
	// The handler succeeds after the caller cancels, with a keepalive tick in
	// between: its success, the renewal and the release all happen on
	// contexts the cancel does not reach.
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		cancel()
		clock.ticker(t).tick()
		<-store.renewed
		return map[string]any{"customer": "x"}, nil
	}
	engine, c := storeEngine(t, handlers, store)
	clock = c

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) || errors.Is(err, ErrSessionLost) {
		t.Fatalf("Run = %v, status %s; want cancelled with every commit made", err, result.Status)
	}
	if journal := journalOf(inner, "run_1"); !slices.Equal(journalPaths(journal), []string{"lookup"}) {
		t.Errorf("journal = %v, want lookup's success committed", journalPaths(journal))
	}
	seen := map[string]bool{}
	for _, call := range store.recorded() {
		seen[call.method] = true
		if call.done {
			t.Errorf("%s was made on a context already done", call.method)
		}
		if call.left <= 0 || call.left > testTTL {
			t.Errorf("%s had %s left on its context, want a bound within the session ttl %s", call.method, call.left, testTTL)
		}
	}
	for _, method := range []string{"Commit", "Renew", "Close"} {
		if !seen[method] {
			t.Errorf("no %s call was made", method)
		}
	}
}

func TestTheRunsSessionIsReleasedBeforeItsFinalRecordIsEmitted(t *testing.T) {
	store, _ := newTestStore()
	var clock *tickerClock
	var final []error
	var keepaliveStopped []bool
	engine, c := storeEngine(t, standardHandlers(&recorder{}), store, WithRecorder(func(x hatua.Execution) {
		if x.Status == hatua.RunRunning {
			return
		}
		// A Host reading the finished record may hand the run on at once:
		// its Session must already be closed and no longer renewed.
		session, err := store.StartSession(context.Background(), "run_1", testTTL)
		if err == nil {
			_ = session.Close(context.Background())
		}
		final = append(final, err)
		keepaliveStopped = append(keepaliveStopped, clock.ticker(t).stopped.Load())
	}))
	clock = c

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(final) != 1 {
		t.Fatalf("finished records emitted = %d, want 1", len(final))
	}
	if final[0] != nil {
		t.Errorf("StartSession from the final record = %v, want the run's Session already closed", final[0])
	}
	if !keepaliveStopped[0] {
		t.Error("the keepalive was still running when the final record was emitted")
	}
}

func TestARunWithoutAStoreIteratesTheListItResolvedAndCallsABlockWithItsParams(t *testing.T) {
	rec := &recorder{}
	result, err := newTestEngine(t, standardHandlers(rec)).Run(context.Background(), loadDefinition(t, resumeDefinition), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded", result.Status, err)
	}
	var sent []string
	for _, c := range rec.calls {
		if c.verb == "component.mail.send@1" {
			sent = append(sent, c.fields["to"].(string))
		}
	}
	// each's body replaces the list it iterates, and the Block's variable is
	// written from its params.
	if want := []string{"cust-Ada", "ping 1", "ping 2", "ping 3", "a", "b", "inside", "cust-Ada!"}; !slices.Equal(sent, want) {
		t.Errorf("mail.send called with %v, want %v", sent, want)
	}
}

// completionRefusingStore is a Store whose Sessions refuse, while refusing is
// set, every Commit whose Run State records an output at path: the run stops
// as a worker crashing just before the Step there completes would.
type completionRefusingStore struct {
	Store
	path      Path
	refusing  atomic.Bool
	refusedAt atomic.Int32
}

func (s *completionRefusingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &completionRefusingSession{Session: session, store: s}, nil
}

type completionRefusingSession struct {
	Session
	store *completionRefusingStore
}

func (s *completionRefusingSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if _, completes := state.Outputs[s.store.path]; completes && s.store.refusing.Load() {
		s.store.refusedAt.Add(1)
		return errors.New("the backend is unreachable")
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

// settledFunctions declares ops.settled, which holds on its first call and
// never again, counting its calls into calls.
func settledFunctions(t *testing.T, calls *atomic.Int32) expressions.Registry {
	t.Helper()
	host, err := expressions.HostFunctions(
		[]expressions.FunctionSpec{{
			Namespace: "ops",
			Name:      "settled",
			Qualified: "ops.settled",
			Returns:   expressions.TypeBoolean,
		}},
		map[string]expressions.FunctionImpl{
			"ops.settled": func([]expressions.Value, expressions.Context) expressions.Value {
				return calls.Add(1) == 1
			},
		},
	)
	if err != nil {
		t.Fatalf("HostFunctions: %v", err)
	}
	return host
}

func TestAResumedRepeatWhoseUntilHeldCompletesWithoutAnotherPass(t *testing.T) {
	def := loadDefinition(t, `
id: wf_settle
name: Settle
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: loop
    use: core.repeat@1
    until: "{{ ops.settled() }}"
    steps:
      - id: ping
        use: component.mail.send@1
        with: { to: ops }
`)
	spy, _ := newSpyStore()
	store := &completionRefusingStore{Store: spy, path: "loop"}
	store.refusing.Store(true)
	h := newResumeHarness("")
	var until atomic.Int32
	engine, _ := storeEngine(t, h.handlers(), store, WithFunctions(settledFunctions(t, &until)))

	_, err := engine.walkRun(context.Background(), def, startInput())
	if !errors.Is(err, ErrSessionLost) || store.refusedAt.Load() != 1 {
		t.Fatalf("Run = %v after %d refused commits, want a lost Session at loop's completion", err, store.refusedAt.Load())
	}
	if until.Load() != 1 {
		t.Fatalf("until evaluated %d times before the stop, want 1", until.Load())
	}

	store.refusing.Store(false)
	result, err := engine.walkResume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if until.Load() != 1 {
		t.Errorf("until evaluated %d times across the resume, want 1: the held outcome is read back", until.Load())
	}
	want := map[Path]int{"loop#0.ping": 1}
	if !reflect.DeepEqual(h.calls, want) {
		t.Errorf("handler calls by path = %v, want %v: no pass runs after until held", h.calls, want)
	}
}

// untilRefusingStore is a Store whose Sessions refuse every Commit whose Run
// State records the repeat at path as having held its until.
type untilRefusingStore struct {
	Store
	path Path
}

func (s *untilRefusingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.Store.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &untilRefusingSession{Session: session, store: s}, nil
}

type untilRefusingSession struct {
	Session
	store *untilRefusingStore
}

func (s *untilRefusingSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if state.Loops[s.store.path].Done {
		return errors.New("the backend is unreachable")
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

func TestARefusedUntilHeldCommitFailsTheRepeatAsALostSession(t *testing.T) {
	spy, _ := newSpyStore()
	store := &untilRefusingStore{Store: spy, path: "loop"}
	var until atomic.Int32
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithFunctions(settledFunctions(t, &until)))
	def := loadDefinition(t, `
id: wf_settle
name: Settle
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: loop
    use: core.repeat@1
    until: "{{ ops.settled() }}"
    steps:
      - id: ping
        use: core.set_var@1
        with: { key: count, value: 1 }
vars:
  - { key: count, t: number, value: 0 }
`)
	result, err := engine.walkRun(context.Background(), def, startInput())
	if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "loop" {
		t.Fatalf("Run = %s at %q, %v; want failed at loop with a lost Session", result.Status, result.FailedStep, err)
	}
	if run := stepRun(t, result.Execution.Steps, "loop"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
		t.Errorf("record of loop = %+v, want code %s", run.Error, ErrorCodeSessionLost)
	}
}

func TestRunWithAStoreRefusesADefinitionTheSDKCannotReload(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	def := loadDefinition(t, flowDefinition)
	def.Name = ""

	if _, err := engine.Run(context.Background(), def, startInput()); err == nil {
		t.Fatal("Run accepted a definition Resume could not reload")
	}
	if n := len(store.accepted()); n != 0 {
		t.Errorf("%d commits, want none", n)
	}
	if len(rec.calls) != 0 {
		t.Errorf("handlers ran: %v", rec.calls)
	}
}

// nullYAML is a Go value the definition holds as itself but writes as null.
type nullYAML string

func (nullYAML) MarshalYAML() (any, error) { return nil, nil }

var errUnwritable = errors.New("this value has no YAML form")

// unwritableYAML is a Go value yaml.Marshal refuses to write.
type unwritableYAML string

func (unwritableYAML) MarshalYAML() (any, error) { return nil, errUnwritable }

func TestRunWithAStoreChecksTheDefinitionItReloads(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	def := loadDefinition(t, flowDefinition)
	def.Steps[0].With["name"] = nullYAML("Ada")
	if _, err := engine.check(def, false); err != nil {
		t.Fatalf("check of the definition as given = %v, want it accepted", err)
	}

	_, err := engine.Run(context.Background(), def, startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("Run = %v, want an *InvalidDefinitionError for the required field the reload holds as null", err)
	}
	if n := len(store.accepted()); n != 0 {
		t.Errorf("%d commits, want none", n)
	}
	if len(rec.calls) != 0 {
		t.Errorf("handlers ran: %v", rec.calls)
	}
}

func TestRunWithAStoreRefusesADefinitionThatCannotBeWrittenAsYAML(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	def := loadDefinition(t, flowDefinition)
	def.Steps[0].With["name"] = unwritableYAML("Ada")

	_, err := engine.Run(context.Background(), def, startInput())
	if !errors.Is(err, errUnwritable) {
		t.Fatalf("Run = %v, want the error writing the definition", err)
	}
	if n := len(store.accepted()); n != 0 {
		t.Errorf("%d commits, want none", n)
	}
	if len(rec.calls) != 0 {
		t.Errorf("handlers ran: %v", rec.calls)
	}
}

// A walk refuses before it runs a Step, returning the refusal: a run with no
// id, a definition the engine refuses, a secret it cannot seal, and a Store
// that refuses the run's Session or its first Commit.
func TestAWalkRefusedBeforeItsFirstStepReturnsTheRefusal(t *testing.T) {
	ctx := context.Background()
	t.Run("no run id", func(t *testing.T) {
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), nil)
		if _, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), RunInput{Trigger: "start"}); !errors.Is(err, ErrNoRunID) {
			t.Fatalf("walkRun = %v, want ErrNoRunID", err)
		}
		if _, err := engine.walkResume(ctx, ""); !errors.Is(err, ErrNoRunID) {
			t.Fatalf("walkResume = %v, want ErrNoRunID", err)
		}
	})
	t.Run("invalid definition", func(t *testing.T) {
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), nil)
		def := loadDefinition(t, flowDefinition)
		def.Steps[1].With = nil
		var invalid *InvalidDefinitionError
		if _, err := engine.walkRun(ctx, def, startInput()); !errors.As(err, &invalid) {
			t.Fatalf("walkRun = %v, want an *InvalidDefinitionError", err)
		}
	})
	t.Run("unsealable secret", func(t *testing.T) {
		var tokens []any
		engine := sealedRunEngine(t, NewMemoryStore(), &tokens)
		if _, err := engine.walkRun(ctx, loadDefinition(t, sealedRunDefinition), startInput()); !errors.Is(err, errNoSealer) {
			t.Fatalf("walkRun = %v, want errNoSealer", err)
		}
	})
	t.Run("start session", func(t *testing.T) {
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), &faultyStore{Store: NewMemoryStore(), startErr: errStoreBackend})
		if _, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, errStoreBackend) {
			t.Fatalf("walkRun = %v, want the store's error", err)
		}
	})
	t.Run("first commit", func(t *testing.T) {
		inner := NewMemoryStore()
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), &faultyStore{Store: inner, commitErr: errStoreBackend})
		if _, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, errStoreBackend) {
			t.Fatalf("walkRun = %v, want the store's error", err)
		}
		// The Session started for the Run State it could not create is closed.
		session, err := inner.StartSession(ctx, "run_1", testTTL)
		if err != nil {
			t.Fatalf("StartSession after the refused walk: %v", err)
		}
		_ = session.Close(ctx)
	})
}

// A resume refuses a Run State naming another run, and returns the error of a
// Store that refuses the Commit scheduling the run, running no Step.
func TestAResumeRefusedBeforeItsFirstStepReturnsTheRefusal(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		fault func(*faultyStore)
		check func(error) bool
	}{
		{"run id mismatch", func(s *faultyStore) { s.loadRunID = "another" }, func(err error) bool {
			var mismatch *RunIDMismatchError
			return errors.As(err, &mismatch) && mismatch.Stored == "another"
		}},
		{"schedule commit", func(s *faultyStore) { s.commitErr = errStoreBackend }, func(err error) bool {
			return errors.Is(err, errStoreBackend)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			store := &faultyStore{Store: NewMemoryStore()}
			engine, _ := storeEngine(t, standardHandlers(rec), store)
			if _, err := engine.runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); err != nil {
				t.Fatalf("Submit: %v", err)
			}
			tt.fault(store)
			if _, err := engine.walkResume(ctx, "run_1"); !tt.check(err) {
				t.Fatalf("walkResume = %v", err)
			}
			if calls := rec.verbs(); len(calls) != 0 {
				t.Fatalf("Handlers called = %v, want none", calls)
			}
		})
	}
}

func TestResumeOfATryHoldingABudgetAboveTheMostAttemptsRunsAtMostTheMostAttempts(t *testing.T) {
	def := loadDefinition(t, `
id: wf_try_budget
name: Try budget
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - { id: lookup, use: component.crm.lookup@1, with: { name: fail } }
    handler:
      - { id: warn, use: component.mail.send@1, with: { to: warn } }
`)
	store := NewMemoryStore()
	storeRunState(t, store, def, RunState{
		RunID: "run_1", Trigger: "start",
		Payload: startInput().Payload, Run: startInput().Run, Now: startInput().Now,
		Tries: map[Path]TryState{"guard": {Attempt: 1, Attempts: 1 << 40, Input: map[string]any{}}},
	})
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded through the handler", result.Status, err)
	}
	if got := h.calls["guard.lookup"]; got != maxTryAttempts {
		t.Errorf("lookup called %d times, want %d: the stored budget is held to the most attempts", got, maxTryAttempts)
	}
	if got := h.calls["guard.warn"]; got != 1 {
		t.Errorf("handler calls by path = %v, want the handler run once", h.calls)
	}
}

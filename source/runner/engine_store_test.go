package runner

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	hatua "hatua.dev/go"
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
	entries  []JournalEntry
}

func (s *spyStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.inner.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &spySession{Session: session, store: s}, nil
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

func (s *spySession) Commit(ctx context.Context, expected int64, state RunState, entries []JournalEntry) error {
	s.store.mu.Lock()
	s.store.calls++
	n, refuse := s.store.calls, s.store.refuse
	s.store.mu.Unlock()
	if refuse != nil {
		if err := refuse(n); err != nil {
			return err
		}
	}
	if err := s.Session.Commit(ctx, expected, state, entries); err != nil {
		return err
	}
	cloned := make([]JournalEntry, len(entries))
	for i, entry := range entries {
		cloned[i] = entry.clone()
	}
	s.store.mu.Lock()
	s.store.commits = append(s.store.commits, spyCommit{expected: expected, state: state.clone(), entries: cloned})
	s.store.mu.Unlock()
	return nil
}

// newSpyStore returns a spyStore over a MemoryStore on a fake clock.
func newSpyStore() (*spyStore, *fakeClock) {
	inner, clock := newTestStore()
	return &spyStore{inner: inner}, clock
}

// storeEngine is an Engine running handlers, persisting through store with
// testTTL, its keepalive ticking on the returned clock.
func storeEngine(t *testing.T, handlers map[string]Handler, store Store, opts ...Option) (*Engine, *tickerClock) {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	clock := &tickerClock{}
	base := []Option{WithRunContext(engineContextKeys), WithSessionTTL(testTTL), withSessionClock(clock)}
	if store != nil {
		base = append(base, WithStore(store))
	}
	engine, err := NewEngine(reg, loadEngineManifests(t), append(base, opts...)...)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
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
	state, err := session.Load(context.Background())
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
// leaf, a `core.set_var`, a `core.map`, a condition fork, a `core.repeat`, a
// `core.for_each`, a `core.try` and a Block call.
const everyKindDefinition = `
id: wf_store
name: Store
version: 3
status: published
triggers:
  - id: start
    use: core.manual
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
        use: core.set_var
        with: { key: seen, value: "{{params.who}}" }
      - id: send
        use: mail.send
        with: { to: "{{var.seen}}" }
      - id: ret
        use: core.return
        with: { line: "{{steps.send.sent}}" }
steps:
  - id: lookup
    use: crm.lookup
    with: { name: "{{triggers.start.name}}" }
  - id: bump
    use: core.set_var
    with: { key: count, value: "{{var.count + 1}}" }
  - id: shape
    use: core.map
    with:
      entries:
        - { key: who, value: "{{steps.lookup.customer}}", type: text }
  - id: split
    use: core.fork
    branches:
      - label: VIP
        when: "{{triggers.start.vip}}"
        steps:
          - id: vip
            use: mail.send
            with: { to: vip }
      - label: Otherwise
        steps:
          - id: other
            use: mail.send
            with: { to: other }
  - id: loop
    use: core.repeat
    until: "{{var.count >= 3}}"
    steps:
      - id: again
        use: core.set_var
        with: { key: count, value: "{{var.count + 1}}" }
  - id: each
    use: core.for_each
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: item
        use: mail.send
        with: { to: "{{steps.each.item}}" }
  - id: guard
    use: core.try
    steps:
      - id: inside
        use: mail.send
        with: { to: inside }
    handler:
      - id: warn
        use: mail.send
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
		Version:         0,
		RunID:           in.RunID,
		WorkflowID:      "wf_store",
		WorkflowVersion: 3,
		Trigger:         "start",
		Payload:         map[string]any{"name": "Ada", "vip": true, "items": []any{"a", "b"}},
		Run:             map[string]any{"tenant": "acme"},
		Now:             in.Now,
		Vars:            map[string]any{"count": float64(0)},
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

	if got := commitWith(t, commits, "split.vip", hatua.StepSucceeded).state.Forks["split"]; got != 0 {
		t.Errorf("fork decision while its Branch ran = %d, want 0", got)
	}
	if got := commitWith(t, commits, "loop#1.again", hatua.StepSucceeded).state.Loops["loop"]; got.Next != 1 {
		t.Errorf("repeat progress in its second pass = %+v, want Next 1", got)
	}
	second := commitWith(t, commits, "each#1.item", hatua.StepSucceeded).state
	if got, want := second.Loops["each"], (LoopState{Next: 1, Items: []any{"a", "b"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("for_each progress in its second pass = %+v, want %+v", got, want)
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
	if entry := journal[0]; entry.StepID != "lookup" || entry.Use != "crm.lookup" ||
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
    use: core.manual
steps:
  - id: guard
    use: core.try
    with: { attempts: 2 }
    steps:
      - id: lookup
        use: crm.lookup
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: mail.send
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
	handlers["crm.lookup"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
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
	handlers["crm.lookup"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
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

// guardedLookupDefinition holds a lookup inside a try that would retry it and
// handle its failure, then mails.
const guardedLookupDefinition = `
id: wf_guarded
name: Guarded
version: 1
status: published
triggers:
  - id: start
    use: core.manual
steps:
  - id: guard
    use: core.try
    with: { attempts: 3 }
    steps:
      - id: slow
        use: crm.lookup
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: mail.send
        with: { to: warn }
  - id: after
    use: mail.send
    with: { to: after }
`

func TestALostSessionCancelsTheHandlerAndFailsTheRunUncaught(t *testing.T) {
	store, storeClock := newSpyStore()
	rec := &recorder{}
	handlers := standardHandlers(rec)
	var clock *tickerClock
	var cause error
	handlers["crm.lookup"] = rec.handler("crm.lookup", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		<-ctx.Done()
		cause = context.Cause(ctx)
		return nil, ctx.Err()
	})
	engine, c := storeEngine(t, handlers, store)
	clock = c

	result, err := engine.Run(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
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
	if got := rec.verbs(); !slices.Equal(got, []string{"crm.lookup"}) {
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

	result, err := engine.Run(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput())
	var lost *SessionLostError
	if !errors.As(err, &lost) || !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("err = %v, want a *SessionLostError wrapping ErrVersionConflict", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "slow" || len(result.Steps) != 0 {
		t.Fatalf("result = %+v, want failed at slow with nothing completed", result)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"crm.lookup"}) {
		t.Fatalf("handlers called = %v, want only the lookup", got)
	}
	if run := stepRun(t, result.Execution.Steps, "slow"); run.Error == nil || run.Error.Code != ErrorCodeSessionLost {
		t.Errorf("record of slow = %+v, want code %s", run.Error, ErrorCodeSessionLost)
	}
	if got := len(store.accepted()); got != 2 {
		t.Errorf("accepted commits = %d, want 2: nothing is written after the refusal", got)
	}
}

func TestRunRefusesARunWhoseSessionIsHeldOrWhoseRunStateExists(t *testing.T) {
	store, _ := newSpyStore()
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)
	def := loadDefinition(t, flowDefinition)

	held, err := store.StartSession(context.Background(), "run_1", testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if _, err := engine.Run(context.Background(), def, startInput()); !errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Run while held = %v, want ErrSessionHeld", err)
	}
	held.Close(context.Background())

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	result, err := engine.Run(context.Background(), def, startInput())
	if !errors.Is(err, ErrVersionConflict) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("second Run = %+v, %v; want the zero Result and ErrVersionConflict", result, err)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"crm.lookup", "mail.send"}) {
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
	handlers["crm.lookup"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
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

func TestRunWithoutAStoreNumbersAttemptsAndHasNowhereToCheckpoint(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	var key string
	var attempt int
	var saveErr, useErr error
	handlers["crm.lookup"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		key, attempt = IdempotencyKey(ctx), Attempt(ctx)
		saveErr = SaveCheckpoint(ctx, 1)
		useErr = Use(ctx, testResource, func(context.Context, string) error { return nil })
		return map[string]any{"customer": "x"}, nil
	}
	engine, _ := storeEngine(t, handlers, nil)

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if key != idempotencyKey("run_1", "lookup") || attempt != 1 {
		t.Errorf("handler saw key %q attempt %d, want %q and 1", key, attempt, idempotencyKey("run_1", "lookup"))
	}
	if !errors.Is(saveErr, ErrNoStore) || !errors.Is(useErr, ErrNoResources) {
		t.Errorf("SaveCheckpoint = %v, Use = %v; want ErrNoStore and ErrNoResources", saveErr, useErr)
	}
}

func TestNewEngineRefusesASessionTTLBelowOne(t *testing.T) {
	if _, err := NewEngine(NewRegistry(), nil, WithSessionTTL(0)); !errors.Is(err, ErrSessionTTL) {
		t.Fatalf("NewEngine = %v, want ErrSessionTTL", err)
	}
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
	handlers["crm.lookup"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("crm is down")
	}
	engine, _ := storeEngine(t, handlers, store)

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	var lost *SessionLostError
	if !errors.As(err, &lost) || !errors.Is(err, ErrSessionLost) || result.Err != err {
		t.Fatalf("err = %v, want a *SessionLostError", err)
	}
	if code := errorCode(err); code != ErrorCodeSessionLost {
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
	handlers["crm.lookup"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		return nil, ctx.Err()
	}
	engine, _ := storeEngine(t, handlers, store)

	result, err := engine.Run(ctx, loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, ErrSessionLost) || result.Err != err {
		t.Fatalf("err = %v, want one matching ErrSessionLost", err)
	}
	if code := errorCode(err); code != ErrorCodeSessionLost {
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
	trigger.Triggers = append(trigger.Triggers, hatua.Trigger{ID: "other#1", Use: "core.manual"})

	nested := loadDefinition(t, resumeDefinition)
	loop := slices.IndexFunc(nested.Steps, func(s hatua.Step) bool { return s.ID == "loop" })
	nested.Steps[loop].Steps[0].ID = "again#0"

	block := loadDefinition(t, resumeDefinition)
	block.Blocks[0].ID = "gr/eet"
	hello := slices.IndexFunc(block.Steps, func(s hatua.Step) bool { return s.ID == "hello" })
	block.Steps[hello].Use = "block.gr/eet"

	blockStep := loadDefinition(t, resumeDefinition)
	blockStep.Blocks[0].Steps[0].ID = "no.te"

	return map[string]struct {
		def  hatua.Definition
		want UnsafeIDError
	}{
		"a root step":     {rootStep, UnsafeIDError{Kind: "step", ID: "do.ne"}},
		"a trigger":       {trigger, UnsafeIDError{Kind: "trigger", ID: "other#1"}},
		"a nested step":   {nested, UnsafeIDError{Kind: "step", ID: "again#0"}},
		"a block":         {block, UnsafeIDError{Kind: "block", ID: "gr/eet"}},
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

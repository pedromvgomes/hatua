package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// resumeHarness counts the Handler calls made at each Path, and stops the run
// at one of them: the first call there saves a Checkpoint, cancels the run's
// context and returns the cancellation, as a Handler interrupted mid-call
// does.
type resumeHarness struct {
	mu       sync.Mutex
	calls    map[Path]int
	attempts map[Path][]int
	keys     map[Path][]string
	// stopAt is the Path whose first call stops the run, and stop the
	// cancellation it calls.
	stopAt  Path
	stop    context.CancelFunc
	stopped bool
	// resumedCheckpoint is what the call at stopAt after the stop loaded.
	resumedCheckpoint string
	checkpointFound   bool
}

func newResumeHarness(stopAt Path) *resumeHarness {
	return &resumeHarness{calls: map[Path]int{}, attempts: map[Path][]int{}, keys: map[Path][]string{}, stopAt: stopAt}
}

// handlerPath is the Path of the Step a Handler's context was built for, read
// back from its idempotency key.
func handlerPath(ctx context.Context) Path {
	_, path, _ := strings.Cut(IdempotencyKey(ctx), "/")
	return Path(path)
}

// handlers are crm.lookup, which refuses the name "fail", and mail.send, each
// counted and stoppable.
func (h *resumeHarness) handlers() map[string]Handler {
	return map[string]Handler{
		"component.crm.lookup@1": h.wrap(func(_ context.Context, f map[string]any) (map[string]any, error) {
			if f["name"] == "fail" {
				return nil, errors.New("crm refused")
			}
			return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
		}),
		"component.mail.send@1": h.wrap(func(_ context.Context, f map[string]any) (map[string]any, error) {
			return map[string]any{"sent": "to " + f["to"].(string)}, nil
		}),
	}
}

func (h *resumeHarness) wrap(run Handler) Handler {
	return func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		path := handlerPath(ctx)
		h.mu.Lock()
		h.calls[path]++
		h.attempts[path] = append(h.attempts[path], Attempt(ctx))
		h.keys[path] = append(h.keys[path], IdempotencyKey(ctx))
		stopping := path == h.stopAt && !h.stopped
		resuming := path == h.stopAt && h.stopped
		if stopping {
			h.stopped = true
		}
		h.mu.Unlock()

		if stopping {
			if err := SaveCheckpoint(ctx, "halfway"); err != nil {
				return nil, err
			}
			h.stop()
			return nil, ctx.Err()
		}
		if resuming {
			got, found, err := LoadCheckpoint[string](ctx)
			if err != nil {
				return nil, err
			}
			h.mu.Lock()
			h.resumedCheckpoint, h.checkpointFound = got, found
			h.mu.Unlock()
		}
		return run(ctx, fields)
	}
}

// resumeDefinition holds every kind of Step a resume re-enters. Each
// container makes a decision a re-walk could make differently if it read the
// wrong variables: the fork's Branch unsets the flag it is chosen by, in its
// own copy until it finishes, the for_each's body replaces the list it
// iterates, and the Block's variable is written from its params.
const resumeDefinition = `
id: wf_resume
name: Resume
version: 2
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: count, t: number, value: 0 }
  - { key: trail, t: text, value: "" }
  - { key: flag, t: boolean, value: true }
  - { key: items, t: list, value: [a, b] }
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
        with: { key: seen, value: "{{params.who}}!" }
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
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: Flagged
        when: "{{var.flag}}"
        steps:
          - id: unflag
            use: core.set_var@1
            with: { key: flag, value: false }
          - id: vip
            use: component.mail.send@1
            with: { to: "{{steps.lookup.customer}}" }
          - id: mark
            use: core.set_var@1
            with: { key: trail, value: "{{var.trail}}|{{steps.vip.sent}}" }
      - label: Unflagged
        when: "{{!var.flag}}"
        steps:
          - id: other
            use: component.mail.send@1
            with: { to: other }
          - id: mark_other
            use: core.set_var@1
            with: { key: trail, value: "{{var.trail}}|{{steps.other.sent}}" }
  - id: loop
    use: core.repeat@1
    until: "{{var.count >= 3}}"
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
      - id: ping
        use: component.mail.send@1
        with: { to: "ping {{var.count}}" }
      - id: log
        use: core.set_var@1
        with: { key: trail, value: "{{var.trail}}|{{steps.ping.sent}}" }
  - id: each
    use: core.for_each@1
    with: { list: "{{var.items}}" }
    steps:
      - id: swap
        use: core.set_var@1
        with: { key: items, value: [x, y, z] }
      - id: item
        use: component.mail.send@1
        with: { to: "{{steps.each.item}}" }
      - id: tally
        use: core.set_var@1
        with: { key: trail, value: "{{var.trail}}|{{steps.item.sent}}" }
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - id: inside
        use: component.mail.send@1
        with: { to: inside }
      - id: risky
        use: component.crm.lookup@1
        with: { name: fail }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.message}}" }
      - id: noted
        use: core.set_var@1
        with: { key: trail, value: "{{var.trail}}|{{steps.warn.sent}}" }
  - id: hello
    use: block.greet
    with: { who: "{{steps.lookup.customer}}" }
  - id: final
    use: core.set_var@1
    with: { key: trail, value: "{{var.trail}}|{{steps.hello.line}}" }
`

// reference runs def uninterrupted, without a Store, and returns its Result
// and the Handler calls it made at each Path.
func reference(t *testing.T, def hatua.Definition, opts ...Option) (Result, map[Path]int) {
	t.Helper()
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), nil, opts...)
	result, _ := engine.Run(context.Background(), def, startInput())
	return result, h.calls
}

// interrupt runs def on a fresh spyStore, stopped by h at h.stopAt, and fails
// the test unless the run was cancelled there. It returns the Runner, whose
// Resume carries the run on.
func interrupt(t *testing.T, h *resumeHarness, def hatua.Definition, opts ...Option) (*served, *spyStore) {
	t.Helper()
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, h.handlers(), store, opts...)
	h.stop = engine.halt
	if _, err := engine.interrupted(context.Background(), def, startInput()); err != nil {
		t.Fatalf("interrupted run: %v", err)
	}
	if !h.stopped {
		t.Fatalf("the run never reached %q", h.stopAt)
	}
	return engine, store
}

// checkResumed fails the test unless h's calls are want's with one more at
// h.stopAt, whose second call ran as attempt 2 under the same idempotency key
// and found the Checkpoint the first saved.
func checkResumed(t *testing.T, h *resumeHarness, want map[Path]int) {
	t.Helper()
	want = maps.Clone(want)
	want[h.stopAt]++
	if !reflect.DeepEqual(h.calls, want) {
		t.Errorf("handler calls by path =\n%v\nwant\n%v", h.calls, want)
	}
	if got := h.attempts[h.stopAt]; len(got) < 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("attempts at %s = %v, want 1 then 2", h.stopAt, got)
	}
	if keys := h.keys[h.stopAt]; len(keys) < 2 || keys[0] != keys[1] {
		t.Errorf("idempotency keys at %s = %v, want the same on both calls", h.stopAt, keys)
	}
	if !h.checkpointFound || h.resumedCheckpoint != "halfway" {
		t.Errorf("resumed call loaded checkpoint %q (found %v), want %q", h.resumedCheckpoint, h.checkpointFound, "halfway")
	}
}

// checkCommits fails the test unless every accepted commit continues from the
// one before it and the journal is numbered without a gap.
func checkCommits(t *testing.T, store *spyStore, runID string) {
	t.Helper()
	for i, c := range store.accepted() {
		if c.expected != int64(i)-1 || c.state.Version != int64(i) {
			t.Fatalf("commit %d: expected %d, version %d; want %d and %d", i, c.expected, c.state.Version, i-1, i)
		}
	}
	checkSeq(t, journalOf(store.inner, runID))
}

func TestResumeCarriesOnARunInterruptedAtEachStepKind(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	want, wantCalls := reference(t, def)
	if want.Status != StatusSucceeded {
		t.Fatalf("reference run = %s, %v", want.Status, want.Err)
	}
	if wantVars := map[string]any{
		"count": float64(3),
		"flag":  false,
		"items": []any{"x", "y", "z"},
		"trail": "|to cust-Ada|to ping 1|to ping 2|to ping 3|to a|to b|to crm refused|to cust-Ada!",
	}; !reflect.DeepEqual(want.Vars, wantVars) {
		t.Fatalf("reference vars =\n%#v\nwant\n%#v", want.Vars, wantVars)
	}

	cases := []struct {
		name   string
		stopAt Path
	}{
		{"a leaf", "lookup"},
		{"a fork's Branch", "split.vip"},
		{"mid repeat", "loop#1.ping"},
		{"mid for_each", "each#1.item"},
		{"mid try body", "guard.risky"},
		{"a try's handler", "guard.warn"},
		{"a Block call", "hello.greet/send"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness(tc.stopAt)
			engine, store := interrupt(t, h, def)

			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
			if !reflect.DeepEqual(result.Vars, want.Vars) {
				t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
			}
			checkResumed(t, h, wantCalls)
			checkCommits(t, store, "run_1")
			if state := loadStored(t, store, "run_1"); state.Status != StatusSucceeded {
				t.Errorf("stored status = %q, want succeeded", state.Status)
			}
			if result.Execution.Status != hatua.RunSucceeded {
				t.Errorf("record status = %s, want succeeded", result.Execution.Status)
			}
		})
	}
}

func TestResumeRetriesAStepWhoseSuccessWasNotCommitted(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	want, wantCalls := reference(t, def)

	h := newResumeHarness("")
	store, _ := newSpyStore()
	// The first commit creates the Run State, the second starts lookup's
	// attempt and the third records its success.
	store.refuse = func(n int) error {
		if n == 3 {
			return errors.New("the database went away")
		}
		return nil
	}
	engine, _ := storeEngine(t, h.handlers(), store)
	first, err := engine.walkRun(context.Background(), def, startInput())
	if !errors.Is(err, ErrSessionLost) || first.Status != StatusFailed {
		t.Fatalf("Run = %s, %v; want failed with a lost session", first.Status, err)
	}

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	wantCalls = maps.Clone(wantCalls)
	wantCalls["lookup"]++
	if !reflect.DeepEqual(h.calls, wantCalls) {
		t.Errorf("handler calls by path =\n%v\nwant\n%v", h.calls, wantCalls)
	}
	if got := h.attempts["lookup"]; !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("lookup attempts = %v, want [1 2]", got)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant\n%#v", result.Vars, want.Vars)
	}
	checkCommits(t, store, "run_1")
}

func TestResumeReplaysCommittedStepsIntoTheRecord(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	h := newResumeHarness("guard.warn")
	var emitted []hatua.Execution
	engine, _ := interrupt(t, h, def, WithRecorder(func(x hatua.Execution) { emitted = append(emitted, x) }))
	emitted = nil

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(emitted) < 2 || emitted[0].Status != hatua.RunRunning || emitted[len(emitted)-1].Status != hatua.RunSucceeded {
		t.Fatalf("emitted %d records, want the resumed run's from running to succeeded", len(emitted))
	}
	x := result.Execution
	if x.RunID != "run_1" || x.Workflow != (hatua.WorkflowRef{ID: "wf_resume", Version: 2}) || x.Trigger == nil || x.Trigger.ID != "start" {
		t.Errorf("record names run %q, workflow %+v, trigger %+v", x.RunID, x.Workflow, x.Trigger)
	}
	lookup := stepRun(t, x.Steps, "lookup")
	if lookup.Status != hatua.StepSucceeded || !reflect.DeepEqual(lookup.ResolvedInput, map[string]any{"name": "Ada"}) ||
		!reflect.DeepEqual(lookup.Output, map[string]any{"customer": "cust-Ada"}) {
		t.Errorf("replayed lookup = %+v, want succeeded with the input it resolved and its output", lookup)
	}
	if split := stepRun(t, x.Steps, "split"); split.Status != hatua.StepSucceeded {
		t.Errorf("replayed fork = %s, want succeeded", split.Status)
	}
	if vip := stepRun(t, x.Steps, "vip"); vip.Status != hatua.StepSucceeded || !reflect.DeepEqual(vip.ResolvedInput, map[string]any{"to": "cust-Ada"}) {
		t.Errorf("a Step inside a container replayed whole = %+v, want succeeded with the input it resolved", vip)
	}
	if passes := stepRun(t, x.Steps, "loop").Iterations; len(passes) != 3 {
		t.Errorf("replayed repeat lists %d passes, want the 3 it ran", len(passes))
	}
	for id, status := range map[string]hatua.StepStatus{"inside": hatua.StepSucceeded, "risky": hatua.StepFailed, "warn": hatua.StepSucceeded, "guard": hatua.StepSucceeded} {
		if got := stepRun(t, x.Steps, id).Status; got != status {
			t.Errorf("%s = %s, want %s, as the try's last attempt left it", id, got, status)
		}
	}
	ids := []string{}
	for _, step := range result.Steps {
		ids = append(ids, step.ID)
	}
	if want := "lookup split loop each warn noted guard note send ret hello final"; strings.Join(ids, " ") != want {
		t.Errorf("Result.Steps = %v, want %s", ids, want)
	}
}

// spinDefinition loops until a count it never reaches.
const spinDefinition = `
id: wf_spin
name: Spin
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: count, t: number, value: 0 }
steps:
  - id: spin
    use: core.repeat@1
    until: "{{var.count >= 100}}"
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
      - id: ping
        use: component.mail.send@1
        with: { to: spin }
`

func TestResumeHoldsARepeatToTheCeilingItStartedCounting(t *testing.T) {
	def := loadDefinition(t, spinDefinition)
	ceiling := WithRepeatCeiling(3)
	want, wantCalls := reference(t, def, ceiling)
	var ceilingErr *RepeatCeilingError
	if !errors.As(want.Err, &ceilingErr) || want.Vars["count"] != float64(3) {
		t.Fatalf("reference run = %v with vars %v, want the ceiling after 3 passes", want.Err, want.Vars)
	}

	h := newResumeHarness("spin#1.ping")
	engine, _ := interrupt(t, h, def, ceiling)
	result, err := engine.Resume(context.Background(), "run_1")
	if !errors.As(err, &ceilingErr) || result.FailedStep != "spin" {
		t.Fatalf("Resume = %v at %q, want the repeat ceiling at spin", err, result.FailedStep)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars = %v, want %v: the ceiling counts the passes before the resume", result.Vars, want.Vars)
	}
	checkResumed(t, h, wantCalls)

	// A run stopped by the ceiling is unfinished, and resuming it reaches the
	// ceiling again without running another pass.
	again, err := engine.Resume(context.Background(), "run_1")
	if !errors.As(err, &ceilingErr) || !reflect.DeepEqual(again.Vars, want.Vars) {
		t.Fatalf("second Resume = %v with vars %v, want the ceiling at once", err, again.Vars)
	}
	if got := h.calls["spin#2.ping"]; got != 1 {
		t.Errorf("last pass's ping ran %d times, want 1", got)
	}
}

func TestResumeRefusesARunItCannotCarryOn(t *testing.T) {
	def := loadDefinition(t, flowDefinition)

	t.Run("no run id", func(t *testing.T) {
		store, _ := newSpyStore()
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
		if _, err := engine.Resume(context.Background(), ""); !errors.Is(err, ErrNoRunID) {
			t.Fatalf("Resume = %v, want ErrNoRunID", err)
		}
	})

	t.Run("no run state", func(t *testing.T) {
		store, _ := newSpyStore()
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
		result, err := engine.Resume(context.Background(), "run_1")
		if !errors.Is(err, ErrNoRunState) || !reflect.DeepEqual(result, Result{}) {
			t.Fatalf("Resume = %+v, %v; want the zero Result and ErrNoRunState", result, err)
		}
		session, err := store.StartSession(context.Background(), "run_1", testTTL)
		if err != nil {
			t.Fatalf("StartSession after the refusal = %v, want the session closed", err)
		}
		session.Close(context.Background())
	})

	for name, c := range map[string]struct {
		definition      string
		reason          string
		workerDependent bool
	}{
		"no definition":                {"", "is empty", false},
		"a definition that won't load": {"id: wf_flow\nsteps: oops\n", "does not load", true},
	} {
		t.Run(name, func(t *testing.T) {
			store := NewMemoryStore()
			commitRunState(t, store, RunState{RunID: "run_1", Definition: c.definition, Trigger: "start", Now: startInput().Now})
			rec := &recorder{}
			engine, clock := storeEngine(t, standardHandlers(rec), store)
			result, err := engine.Resume(context.Background(), "run_1")
			var invalid *InvalidRunStateError
			if !errors.As(err, &invalid) || !errors.Is(err, ErrInvalidRunState) || !reflect.DeepEqual(result, Result{}) {
				t.Fatalf("Resume = %+v, %v; want the zero Result and an *InvalidRunStateError", result, err)
			}
			if invalid.Field != "definition" || invalid.Path != "" || !strings.HasPrefix(invalid.Reason, c.reason) {
				t.Errorf("refused with %+v, want the definition refused as %q", *invalid, c.reason)
			}
			if invalid.WorkerDependent != c.workerDependent {
				t.Errorf("WorkerDependent = %v, want %v", invalid.WorkerDependent, c.workerDependent)
			}
			if got := rec.verbs(); len(got) != 0 {
				t.Errorf("handlers called = %v, want none", got)
			}
			if ticker := clock.ticker(t); !ticker.stopped.Load() {
				t.Error("the refused resume's keepalive is still running after it returned")
			}
			loadStored(t, store, "run_1")
		})
	}

	t.Run("a finished run", func(t *testing.T) {
		store, _ := newSpyStore()
		rec := &recorder{}
		engine, _ := storeEngine(t, standardHandlers(rec), store)
		if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if _, err := engine.Resume(context.Background(), "run_1"); !errors.Is(err, ErrRunFinished) {
			t.Fatalf("Resume = %v, want ErrRunFinished", err)
		}
		if got := len(rec.verbs()); got != 2 {
			t.Errorf("handlers called %d times, want only the run's 2", got)
		}
		loadStored(t, store, "run_1")
	})

	t.Run("a held session", func(t *testing.T) {
		h := newResumeHarness("notify")
		engine, store := interrupt(t, h, def)
		held, err := store.StartSession(context.Background(), "run_1", testTTL)
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		defer held.Close(context.Background())
		if _, err := engine.Resume(context.Background(), "run_1"); !errors.Is(err, ErrSessionHeld) {
			t.Fatalf("Resume = %v, want ErrSessionHeld", err)
		}
	})

	t.Run("another run's state", func(t *testing.T) {
		inner := NewMemoryStore()
		storeRunState(t, inner, def, RunState{
			RunID: "run_2", Trigger: "start", Now: startInput().Now,
		})
		rec := &recorder{}
		engine, _ := storeEngine(t, standardHandlers(rec), misKeyedStore{Store: inner, run: "run_2"})
		result, err := engine.Resume(context.Background(), "run_1")
		var mismatch *RunIDMismatchError
		if !errors.As(err, &mismatch) || !errors.Is(err, ErrRunIDMismatch) || !reflect.DeepEqual(result, Result{}) {
			t.Fatalf("Resume = %+v, %v; want the zero Result and a *RunIDMismatchError", result, err)
		}
		if want := (RunIDMismatchError{RunID: "run_1", Stored: "run_2"}); *mismatch != want {
			t.Errorf("mismatch = %+v, want %+v", *mismatch, want)
		}
		if msg := err.Error(); !strings.Contains(msg, `"run_1"`) || !strings.Contains(msg, `"run_2"`) {
			t.Errorf("Error() = %q, want it to name both runs", msg)
		}
		if got := rec.verbs(); len(got) != 0 {
			t.Errorf("handlers called = %v, want none", got)
		}
		loadStored(t, inner, "run_2")
	})

	t.Run("a definition the engine refuses", func(t *testing.T) {
		store := NewMemoryStore()
		broken := loadDefinition(t, flowDefinition)
		broken.Steps[0].Use = "component.crm.unknown@1"
		storeRunState(t, store, broken, RunState{RunID: "run_1", Trigger: "start", Now: startInput().Now})
		engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
		var invalid *InvalidDefinitionError
		if _, err := engine.Resume(context.Background(), "run_1"); !errors.As(err, &invalid) {
			t.Fatalf("Resume = %v, want an *InvalidDefinitionError", err)
		}
		loadStored(t, store, "run_1")
	})
}

func TestResumeCarriesOnARunWhoseScheduleRunRefuses(t *testing.T) {
	for name, with := range map[string]map[string]any{
		"an unreadable cron":   {"cron": "@daily"},
		"no cron":              {},
		"an unknown time zone": {"cron": "0 7 * * *", "timezone": "Nowhere/Town"},
	} {
		t.Run(name, func(t *testing.T) {
			def := loadDefinition(t, flowDefinition)
			def.Triggers = append(def.Triggers, hatua.Trigger{ID: "nightly", Use: hatua.ScheduleVerb, With: with})
			rec := &recorder{}
			store := NewMemoryStore()
			engine, _ := storeEngine(t, standardHandlers(rec), store)
			var invalid *InvalidDefinitionError
			if _, err := engine.Run(context.Background(), def, startInput()); !errors.As(err, &invalid) {
				t.Fatalf("Run = %v, want an *InvalidDefinitionError", err)
			}

			in := startInput()
			storeRunState(t, store, def, RunState{RunID: in.RunID, Trigger: in.Trigger, Payload: in.Payload, Run: in.Run, Now: in.Now})
			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
		})
	}
}

func TestResumeOfARunThatFailedRunsTheFailedStepAgain(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, _ := newSpyStore()
	fail := true
	var attempts []int
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		attempts = append(attempts, Attempt(ctx))
		if fail {
			return nil, fmt.Errorf("smtp is down")
		}
		return map[string]any{"sent": "to " + f["to"].(string)}, nil
	}
	engine, _ := storeEngine(t, handlers, store)
	if result, _ := engine.Run(context.Background(), def, startInput()); result.Status != StatusFailed {
		t.Fatalf("Run = %s, want failed", result.Status)
	}
	fail = false
	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || !result.Ended {
		t.Fatalf("Resume = %+v, %v; want succeeded at the end", result, err)
	}
	if !reflect.DeepEqual(attempts, []int{1, 2}) {
		t.Errorf("notify attempts = %v, want [1 2]", attempts)
	}
	journal := journalOf(store.inner, "run_1")
	checkSeq(t, journal)
	if got, want := journalPaths(journal), []string{"lookup", "notify!", "notify", "done"}; !reflect.DeepEqual(got, want) {
		t.Errorf("journal = %v, want %v", got, want)
	}
}

func TestResumeRefusesAnIDHoldingAPathSeparator(t *testing.T) {
	h := newResumeHarness("")
	store := NewMemoryStore()
	unsafe := loadDefinition(t, flowDefinition)
	unsafe.Steps[2].ID = "do.ne"
	storeRunState(t, store, unsafe, RunState{RunID: "run_1", Trigger: "start", Now: startInput().Now})
	engine, _ := storeEngine(t, h.handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	var refused *InvalidRunStateError
	if !errors.As(err, &refused) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("Resume = %+v, %v; want the zero Result and an *InvalidRunStateError", result, err)
	}
	if refused.Field != "definition" || !strings.Contains(refused.Reason, `"do.ne"`) {
		t.Errorf("refused %+v, want the definition refused for do.ne", *refused)
	}
	if len(h.calls) != 0 {
		t.Errorf("handler calls = %v, want none", h.calls)
	}
	loadStored(t, store, "run_1")
}

func TestResumeOfAnUnknownRunLeavesNothingInAMemoryStore(t *testing.T) {
	store := NewMemoryStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	if _, err := engine.Resume(context.Background(), "run_1"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Resume = %v, want ErrNoRunState", err)
	}
	if runs, holders := storedRuns(store); runs != 0 || holders != 0 {
		t.Fatalf("after the refused Resume: %d runs, %d holders; want nothing", runs, holders)
	}
}

func TestResumeRestoresAReplayedStepAsItRanAndNeverMarksItRunning(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	h := newResumeHarness("notify")
	var emitted emissions
	engine, _ := interrupt(t, h, def, WithClock(tickingClock()), WithRecorder(emitted.emit))
	before := stepRun(t, emitted.got[len(emitted.got)-1].Steps, "lookup")
	emitted.got = nil

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if lookup := stepRun(t, result.Execution.Steps, "lookup"); !reflect.DeepEqual(lookup, before) {
		t.Errorf("replayed lookup = %+v, want it as the interrupted run recorded it: %+v", lookup, before)
	}
	outlines := emitted.outlines()
	if slices.ContainsFunc(outlines, func(o string) bool { return strings.Contains(o, "lookup=running") }) {
		t.Errorf("emitted %v, want lookup never running again", outlines)
	}
	if want := "running: lookup=succeeded notify=pending done=pending"; !slices.Contains(outlines, want) {
		t.Errorf("emitted %v, want %q as lookup is restored, before notify starts", outlines, want)
	}
}

// replayDefinition records a `core.map` and a Block call's outputs, then reads
// both in a Host Step.
const replayDefinition = `
id: wf_replay
name: Replay
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
blocks:
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: line, label: Line, t: text }
    steps:
      - id: ret
        use: core.return@1
        with: { line: "hi {{params.who}}" }
steps:
  - id: shape
    use: core.map@1
    with:
      entries:
        - { key: who, value: "{{triggers.start.name}}", type: text }
  - id: hello
    use: block.greet
    with: { who: "{{steps.shape.who}}" }
  - id: notify
    use: component.mail.send@1
    with: { to: "{{steps.shape.who}}: {{steps.hello.line}}" }
`

func TestResumeReplaysTheOutputsOfACoreMapAndABlockCallIntoTheScope(t *testing.T) {
	def := loadDefinition(t, replayDefinition)
	h := newResumeHarness("notify")
	engine, _ := interrupt(t, h, def)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	notify := stepRun(t, result.Execution.Steps, "notify")
	if want := map[string]any{"to": "Ada: hi Ada"}; !reflect.DeepEqual(notify.ResolvedInput, want) {
		t.Errorf("notify resolved %v, want %v read from the replayed outputs", notify.ResolvedInput, want)
	}
}

func TestResumeRecordsTheInputAContainerInProgressStored(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	for _, c := range []struct {
		stopAt Path
		step   string
		want   map[string]any
	}{
		{"each#1.item", "each", map[string]any{hatua.ForEachListField: []any{"a", "b"}}},
		{"hello.greet/send", "hello", map[string]any{"who": "cust-Ada"}},
	} {
		t.Run(c.step, func(t *testing.T) {
			h := newResumeHarness(c.stopAt)
			engine, _ := interrupt(t, h, def)
			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if got := stepRun(t, result.Execution.Steps, c.step).ResolvedInput; !reflect.DeepEqual(got, c.want) {
				t.Errorf("record of %s resolved %#v, want the stored %#v", c.step, got, c.want)
			}
		})
	}
}

// forkDefinition forks on a variable, then mails.
const forkDefinition = `
id: wf_fork
name: Fork
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: flag, t: boolean, value: true }
steps:
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: Flagged
        when: "{{var.flag}}"
        steps:
          - id: flagged
            use: component.mail.send@1
            with: { to: flagged }
      - label: Unflagged
        when: "{{!var.flag}}"
        steps:
          - id: other
            use: component.mail.send@1
            with: { to: other }
  - id: after
    use: component.mail.send@1
    with: { to: after }
`

// misKeyedStore starts every Session on run, whichever run it is asked for,
// as a Store reading the wrong row would.
type misKeyedStore struct {
	Store
	run string
}

func (s misKeyedStore) StartSession(ctx context.Context, _ string, ttl time.Duration) (Session, error) {
	return s.Store.StartSession(ctx, s.run, ttl)
}

// storeRunState commits state, holding def as its definition, as the Run State
// of state.RunID in store, as a worker that stopped after its first commit
// leaves it.
func storeRunState(t *testing.T, store Store, def hatua.Definition, state RunState) {
	t.Helper()
	source, err := yaml.Marshal(def)
	if err != nil {
		t.Fatalf("write the definition: %v", err)
	}
	state.Definition = string(source)
	commitRunState(t, store, state)
}

// commitRunState commits state as the Run State of state.RunID in store,
// whatever definition it holds.
func commitRunState(t *testing.T, store Store, state RunState) {
	t.Helper()
	ctx := context.Background()
	session, err := store.StartSession(ctx, state.RunID, testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer session.Close(ctx)
	if err := session.Commit(ctx, NoRunStateVersion, state, running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

func TestResumeOfAForkWhoseStoredBranchIsNoneOfItsBranchesRunsNone(t *testing.T) {
	def := loadDefinition(t, forkDefinition)
	for _, taken := range []int{-1, 2} {
		t.Run(fmt.Sprint(taken), func(t *testing.T) {
			store := NewMemoryStore()
			storeRunState(t, store, def, RunState{
				RunID: "run_1", Trigger: "start",
				Now: startInput().Now, Vars: map[string]any{"flag": true}, Forks: map[Path]ForkState{"split": {Branches: []int{taken}}},
			})
			rec := &recorder{}
			engine, _ := storeEngine(t, standardHandlers(rec), store)

			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
			if got := rec.verbs(); !slices.Equal(got, []string{"component.mail.send@1"}) {
				t.Errorf("handlers called = %v, want only after's", got)
			}
			for id, want := range map[string]hatua.StepStatus{"split": hatua.StepSucceeded, "flagged": hatua.StepSkipped, "other": hatua.StepSkipped, "after": hatua.StepSucceeded} {
				if got := stepRun(t, result.Execution.Steps, id).Status; got != want {
					t.Errorf("%s = %s, want %s", id, got, want)
				}
			}
		})
	}
}

// branchesDefinition runs two Branches of one fork, both selected. Each writes
// `last` and the second reads it, so a resume that runs the first Branch again,
// loses what it wrote, or starts the second from it shows in `seen`, `last`
// and the mail after the fork.
const branchesDefinition = `
id: wf_branches
name: Branches
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: last, t: text, value: start }
  - { key: seen, t: text, value: "" }
  - { key: first, t: text, value: "" }
steps:
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: One
        when: "{{true}}"
        steps:
          - id: one
            use: component.mail.send@1
            with: { to: one }
          - id: first_wrote
            use: core.set_var@1
            with: { key: last, value: "{{steps.one.sent}}" }
          - id: first_mark
            use: core.set_var@1
            with: { key: first, value: done }
      - label: Two
        steps:
          - id: saw
            use: core.set_var@1
            with: { key: seen, value: "{{var.last}}" }
          - id: two
            use: component.mail.send@1
            with: { to: two }
          - id: second_wrote
            use: core.set_var@1
            with: { key: last, value: "{{steps.two.sent}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "{{var.first}}|{{var.seen}}|{{var.last}}" }
`

func TestResumeOfAForkCarriesOnFromTheBranchThatWasRunning(t *testing.T) {
	def := loadDefinition(t, branchesDefinition)
	want, wantCalls := reference(t, def)
	wantVars := map[string]any{"first": "done", "seen": "start", "last": "to two"}
	if want.Status != StatusSucceeded || !reflect.DeepEqual(want.Vars, wantVars) {
		t.Fatalf("reference run = %s, %v, vars %v; want succeeded with %v", want.Status, want.Err, want.Vars, wantVars)
	}

	for _, stopAt := range []Path{"split.one", "split.two", "after"} {
		t.Run(string(stopAt), func(t *testing.T) {
			h := newResumeHarness(stopAt)
			engine, store := interrupt(t, h, def)

			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
			if !reflect.DeepEqual(result.Vars, want.Vars) {
				t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
			}
			checkResumed(t, h, wantCalls)
			checkCommits(t, store, "run_1")
		})
	}
}

func TestRunCommitsAFinishedBranchWithTheBoardVariablesAndTheRecordItLeft(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, newResumeHarness("").handlers(), store)
	if _, err := engine.Run(context.Background(), loadDefinition(t, branchesDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var between *RunState
	for _, c := range store.accepted() {
		if fork, ok := c.state.Forks["split"]; ok && fork.Next == 1 {
			between = &c.state
			break
		}
	}
	if between == nil {
		t.Fatal("no commit records the first Branch finished")
	}
	fork := between.Forks["split"]
	statuses := map[string]hatua.StepStatus{}
	for _, account := range fork.Record {
		statuses[account.ID] = account.Status
	}
	wantStatuses := map[string]hatua.StepStatus{
		"split": hatua.StepRunning, "one": hatua.StepSucceeded, "first_wrote": hatua.StepSucceeded, "first_mark": hatua.StepSucceeded,
		"saw": hatua.StepPending, "two": hatua.StepPending, "second_wrote": hatua.StepPending,
	}
	if !reflect.DeepEqual(statuses, wantStatuses) {
		t.Errorf("fork record = %v, want %v", statuses, wantStatuses)
	}
	fork.Record = nil
	wantFork := ForkState{Branches: []int{0, 1}, Next: 1, Base: map[string]any{"last": "start", "seen": "", "first": ""}}
	if !reflect.DeepEqual(fork, wantFork) {
		t.Errorf("fork progress =\n%#v\nwant\n%#v", fork, wantFork)
	}
	if want := map[string]any{"last": "to one", "seen": "", "first": "done"}; !reflect.DeepEqual(between.Vars, want) {
		t.Errorf("Board variables = %v, want the first Branch's writes merged: %v", between.Vars, want)
	}
	for path := range between.Outputs {
		if path.within("split") {
			t.Errorf("output %s of the finished Branch is kept", path)
		}
	}
}

func TestARefusedCommitBetweenBranchesFailsTheForkAsALostSession(t *testing.T) {
	def := loadDefinition(t, branchesDefinition)
	probe, _ := newSpyStore()
	engine, _ := storeEngine(t, newResumeHarness("").handlers(), probe)
	if _, err := engine.walkRun(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	between := 0
	for i, c := range probe.accepted() {
		if fork, ok := c.state.Forks["split"]; ok && fork.Next == 1 {
			between = i + 1
			break
		}
	}
	if between == 0 {
		t.Fatal("no commit records the first Branch finished")
	}

	store, _ := newSpyStore()
	store.refuse = func(n int) error {
		if n == between {
			return errors.New("the backend is unreachable")
		}
		return nil
	}
	engine, _ = storeEngine(t, newResumeHarness("").handlers(), store)
	result, err := engine.walkRun(context.Background(), def, startInput())
	if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "split" {
		t.Fatalf("Run = %s at %q, %v; want failed at split with a lost Session", result.Status, result.FailedStep, err)
	}
	if got := forkProgress(store, "split"); slices.Contains(got, 2) {
		t.Errorf("fork progress = %v, want the second Branch never started", got)
	}
}

// forkProgress is every Next the commits store records for the fork at path,
// in the order they were committed, one entry per change.
func forkProgress(store *spyStore, path Path) []int {
	var nexts []int
	for _, c := range store.accepted() {
		fork, ok := c.state.Forks[path]
		if ok && (len(nexts) == 0 || nexts[len(nexts)-1] != fork.Next) {
			nexts = append(nexts, fork.Next)
		}
	}
	return nexts
}

func TestAForkCommitsBetweenItsSelectedBranchesAndNeverAfterTheLast(t *testing.T) {
	for _, tc := range []struct {
		name string
		def  string
		want []int
	}{
		{"two selected", branchesDefinition, []int{0, 1}},
		{"one selected", strings.Replace(branchesDefinition, "- label: Two\n", "- label: Two\n        when: \"{{false}}\"\n", 1), []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := newSpyStore()
			engine, _ := storeEngine(t, newResumeHarness("").handlers(), store)
			if _, err := engine.Run(context.Background(), loadDefinition(t, tc.def), startInput()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := forkProgress(store, "split"); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("committed fork progress = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResumeTimesAForkInProgressFromTheResumeAndKeepsTheDurationsStored(t *testing.T) {
	def := loadDefinition(t, branchesDefinition)
	ticks, read := tickingClock(), 0
	clock := func() time.Time {
		read++
		return ticks()
	}
	var emitted emissions
	engine, _ := interrupt(t, newResumeHarness("split.two"), def, WithClock(clock), WithRecorder(emitted.emit))
	stored := stepRun(t, emitted.got[len(emitted.got)-1].Steps, "one")
	if stored.Status != hatua.StepSucceeded || stored.DurationMS <= 0 {
		t.Fatalf("the Step finished before the stop = %s after %vms, want succeeded after a duration", stored.Status, stored.DurationMS)
	}

	readBeforeResume := read
	got, err := engine.Resume(context.Background(), "run_1")
	if err != nil || got.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", got.Status, err)
	}
	if one := stepRun(t, got.Execution.Steps, "one"); one.DurationMS != stored.DurationMS {
		t.Errorf("the Step finished before the resume took %vms, want the %vms stored", one.DurationMS, stored.DurationMS)
	}
	// Every read of the clock is one millisecond, so a fork timed from before
	// the resume would count the reads of the interrupted run as well.
	fork := stepRun(t, got.Execution.Steps, "split")
	if resumed := float64(read - readBeforeResume); fork.DurationMS <= 0 || fork.DurationMS > resumed {
		t.Errorf("the fork in progress at the resume took %vms, want within the %vms the resumed run read the clock for", fork.DurationMS, resumed)
	}
}

func TestResumeBetweenBranchesRunsOnlyTheBranchesNotFinished(t *testing.T) {
	def := loadDefinition(t, branchesDefinition)
	store := NewMemoryStore()
	storeRunState(t, store, def, RunState{
		RunID: "run_1", Trigger: "start", Now: startInput().Now,
		Vars: map[string]any{"last": "to one", "seen": "", "first": "done"},
		Forks: map[Path]ForkState{"split": {
			Branches: []int{0, 1}, Next: 1,
			Base: map[string]any{"last": "start", "seen": "", "first": ""},
		}},
	})
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if want := map[Path]int{"split.two": 1, "after": 1}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("handler calls = %v, want %v", h.calls, want)
	}
	if want := map[string]any{"first": "done", "seen": "start", "last": "to two"}; !reflect.DeepEqual(result.Vars, want) {
		t.Errorf("vars = %v, want %v", result.Vars, want)
	}
}

// contextDefinition reads the Run Context and the run's instant.
const contextDefinition = `
id: wf_context
name: Context
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    with:
      name: "{{triggers.start.name}}"
      tenant: "{{run.tenant}}"
  - id: notify
    use: component.mail.send@1
    with: { to: "{{dt.now()}}" }
`

func TestResumeReadsTheRunContextAndInstantTheRunStartedWith(t *testing.T) {
	def := loadDefinition(t, contextDefinition)
	want, _ := reference(t, def)
	if want.Status != StatusSucceeded {
		t.Fatalf("reference run = %s, %v", want.Status, want.Err)
	}

	h := newResumeHarness("lookup")
	engine, _ := interrupt(t, h, def)
	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	for _, id := range []string{"lookup", "notify"} {
		got := stepRun(t, result.Execution.Steps, id).ResolvedInput
		if wantInput := stepRun(t, want.Execution.Steps, id).ResolvedInput; !reflect.DeepEqual(got, wantInput) {
			t.Errorf("resumed %s resolved %v, want the uninterrupted run's %v", id, got, wantInput)
		}
	}
}

func TestResumeHandsAHandlerTheLiteralTheRunHandedIt(t *testing.T) {
	def := loadDefinition(t, contextDefinition)
	def.Steps[1].With = hatua.With{"to": "{{dt.now()}}", "weight": float32(1.5)}

	h := newResumeHarness("notify")
	handlers := h.handlers()
	var mu sync.Mutex
	var weights []any
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		mu.Lock()
		weights = append(weights, f["weight"])
		mu.Unlock()
		return send(ctx, f)
	}
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, handlers, store)
	h.stop = engine.halt
	if _, err := engine.interrupted(context.Background(), def, startInput()); err != nil {
		t.Fatalf("interrupted run: %v", err)
	}
	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if len(weights) != 2 || !reflect.DeepEqual(weights[0], weights[1]) {
		t.Errorf("weights handed on the run and the resume = %#v, want the same value twice", weights)
	}
}

func TestResumeEndsAsALostSessionWhenItsKeepaliveCannotRenew(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, storeClock := newSpyStore()
	var engine *served
	var clock *tickerClock
	calls := 0
	var cause error
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		calls++
		if calls == 1 {
			engine.halt()
			return nil, ctx.Err()
		}
		storeClock.Advance(testTTL + 1)
		clock.mu.Lock()
		resumed := clock.tickers[len(clock.tickers)-1]
		clock.mu.Unlock()
		resumed.tick()
		<-ctx.Done()
		cause = context.Cause(ctx)
		return nil, ctx.Err()
	}
	engine, clock = storeEngine(t, handlers, store)
	if _, err := engine.interrupted(context.Background(), def, startInput()); err != nil {
		t.Fatalf("interrupted run: %v", err)
	}

	result, err := engine.walkResume(context.Background(), "run_1")
	var lost *SessionLostError
	if !errors.As(cause, &lost) {
		t.Fatalf("handler's context cause = %v, want a *SessionLostError", cause)
	}
	if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed || result.FailedStep != "notify" {
		t.Fatalf("Resume = %s at %q, %v; want failed at notify with a lost Session", result.Status, result.FailedStep, err)
	}
}

// loopsDefinition holds a `core.for_each` and a `core.repeat` on the root
// Board, a `core.for_each` in a Block, and a Host Step after them.
const loopsDefinition = `
id: wf_loops
name: Loops
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: items, t: list, value: [a, b] }
  - { key: done, t: boolean, value: true }
blocks:
  - id: walk
    name: Walk
    vars:
      - { key: items, t: list, value: [c] }
    steps:
      - id: each
        use: core.for_each@1
        with: { list: "{{var.items}}" }
        steps:
          - id: send
            use: component.mail.send@1
            with: { to: "{{steps.each.item}}" }
steps:
  - id: each
    use: core.for_each@1
    with: { list: "{{var.items}}" }
    steps:
      - id: item
        use: component.mail.send@1
        with: { to: "{{steps.each.item}}" }
  - id: again
    use: core.repeat@1
    until: "{{var.done}}"
    steps:
      - id: ping
        use: component.mail.send@1
        with: { to: ping }
  - id: call
    use: block.walk
  - id: after
    use: component.mail.send@1
    with: { to: after }
`

// loopsState is a Run State of loopsDefinition holding loops, as a Store
// returns it.
func loopsState(loops map[Path]LoopState) RunState {
	return RunState{
		RunID: "run_1", Trigger: "start", Now: startInput().Now,
		Vars: map[string]any{"items": []any{"a", "b"}, "done": true}, Loops: loops,
	}
}

func TestResumeRefusesLoopProgressNoWalkCanContinueFrom(t *testing.T) {
	def := loadDefinition(t, loopsDefinition)
	for _, c := range []struct {
		name  string
		loops map[Path]LoopState
		want  InvalidRunStateError
	}{
		{
			"a for_each below its first pass",
			map[Path]LoopState{"each": {Next: -1, Items: []any{"a"}}},
			InvalidRunStateError{RunID: "run_1", Path: "each", Field: "loops.next", Value: -1, Reason: "is below 0"},
		},
		{
			"a for_each past the end of its list",
			map[Path]LoopState{"each": {Next: 3, Items: []any{"a", "b"}}},
			InvalidRunStateError{RunID: "run_1", Path: "each", Field: "loops.next", Value: 3, Reason: "is past the end of the list of 2 stored"},
		},
		{
			"a for_each past the end of a list stored empty",
			map[Path]LoopState{"each": {Next: 1}},
			InvalidRunStateError{RunID: "run_1", Path: "each", Field: "loops.next", Value: 1, Reason: "is past the end of the list of 0 stored"},
		},
		{
			"a repeat below its first pass",
			map[Path]LoopState{"again": {Next: -1}},
			InvalidRunStateError{RunID: "run_1", Path: "again", Field: "loops.next", Value: -1, Reason: "is below 0"},
		},
		{
			"a completed repeat above the passes it is restored with",
			map[Path]LoopState{"again": {Next: maxRestoredPasses + 1, Done: true, Record: []StepRecord{{ID: "again", Status: hatua.StepSucceeded}}}},
			InvalidRunStateError{RunID: "run_1", Path: "again", Field: "loops.next", Value: maxRestoredPasses + 1, Reason: "is above the 1048576 passes a completed repeat is restored with"},
		},
		{
			"a completed repeat whose passes would not fit in memory",
			map[Path]LoopState{"again": {Next: 1 << 40, Done: true, Record: []StepRecord{{ID: "again", Status: hatua.StepSucceeded}}}},
			InvalidRunStateError{RunID: "run_1", Path: "again", Field: "loops.next", Value: 1 << 40, Reason: "is above the 1048576 passes a completed repeat is restored with"},
		},
		{
			"a for_each in a Block past the end of its list",
			map[Path]LoopState{"call.walk/each": {Next: 2, Items: []any{"c"}}},
			InvalidRunStateError{RunID: "run_1", Path: "call.walk/each", Field: "loops.next", Value: 2, Reason: "is past the end of the list of 1 stored"},
		},
		{
			"the first of several in Path order",
			map[Path]LoopState{"each": {Next: -2}, "again": {Next: -1}},
			InvalidRunStateError{RunID: "run_1", Path: "again", Field: "loops.next", Value: -1, Reason: "is below 0"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := NewMemoryStore()
			storeRunState(t, store, def, loopsState(c.loops))
			rec := &recorder{}
			engine, _ := storeEngine(t, standardHandlers(rec), store)

			result, err := engine.Resume(context.Background(), "run_1")
			var invalid *InvalidRunStateError
			if !errors.As(err, &invalid) || !errors.Is(err, ErrInvalidRunState) || !reflect.DeepEqual(result, Result{}) {
				t.Fatalf("Resume = %+v, %v; want the zero Result and an *InvalidRunStateError", result, err)
			}
			if *invalid != c.want {
				t.Errorf("refused with %+v, want %+v", *invalid, c.want)
			}
			if msg := err.Error(); !strings.Contains(msg, `"run_1"`) || !strings.Contains(msg, fmt.Sprintf("%q", c.want.Path)) {
				t.Errorf("Error() = %q, want it to name the run and the Path", msg)
			}
			if got := rec.verbs(); len(got) != 0 {
				t.Errorf("handlers called = %v, want none", got)
			}
			loadStored(t, store, "run_1")
		})
	}
}

func TestResumeCarriesOnAForEachWhoseStoredProgressIsTheEndOfItsList(t *testing.T) {
	def := loadDefinition(t, loopsDefinition)
	store := NewMemoryStore()
	storeRunState(t, store, def, loopsState(map[Path]LoopState{
		"each":  {Next: 2, Items: []any{"a", "b"}},
		"again": {Next: 1},
	}))
	rec := &recorder{}
	engine, _ := storeEngine(t, standardHandlers(rec), store)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	var sent []string
	for _, c := range rec.calls {
		sent = append(sent, c.fields["to"].(string))
	}
	if want := []string{"ping", "c", "after"}; !slices.Equal(sent, want) {
		t.Errorf("mail.send called with %v, want no pass of each and the rest of the run", sent)
	}
	if got := stepRun(t, result.Execution.Steps, "each").Status; got != hatua.StepSucceeded {
		t.Errorf("each = %s, want succeeded", got)
	}
	if state := loadStored(t, store, "run_1"); state.Status != StatusSucceeded {
		t.Errorf("stored status = %q, want succeeded", state.Status)
	}
}

func TestResumeRunsALoopFromItsFirstPassWhenStoredProgressIsZero(t *testing.T) {
	def := loadDefinition(t, loopsDefinition)
	for _, c := range []struct {
		name  string
		loops map[Path]LoopState
		want  []string
	}{
		{
			"a for_each with a stored list",
			map[Path]LoopState{"each": {Next: 0, Items: []any{"a", "b"}}},
			[]string{"a", "b", "ping", "c", "after"},
		},
		{
			"a repeat",
			map[Path]LoopState{"again": {Next: 0}},
			[]string{"a", "b", "ping", "c", "after"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := NewMemoryStore()
			storeRunState(t, store, def, loopsState(c.loops))
			rec := &recorder{}
			engine, _ := storeEngine(t, standardHandlers(rec), store)

			result, err := engine.Resume(context.Background(), "run_1")
			var invalid *InvalidRunStateError
			if errors.As(err, &invalid) {
				t.Fatalf("Resume refused progress 0: %v", err)
			}
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
			var sent []string
			for _, call := range rec.calls {
				sent = append(sent, call.fields["to"].(string))
			}
			if !slices.Equal(sent, c.want) {
				t.Errorf("mail.send called with %v, want %v", sent, c.want)
			}
		})
	}
}

func TestResumeListsEveryPassOfACompletedRepeatPastALoweredCeiling(t *testing.T) {
	def := loadDefinition(t, loopsDefinition)
	store := NewMemoryStore()
	storeRunState(t, store, def, loopsState(map[Path]LoopState{
		"again": {Next: 50, Done: true, Record: []StepRecord{{ID: "again", Status: hatua.StepSucceeded}}},
	}))
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithRepeatCeiling(10))

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	passes := stepRun(t, result.Execution.Steps, "again").Iterations
	if len(passes) != 50 {
		t.Fatalf("completed repeat lists %d passes, want the 50 it ran", len(passes))
	}
	for i, pass := range passes {
		if pass.Index != i || pass.Status != hatua.StepSucceeded || len(pass.Steps) != 0 {
			t.Fatalf("pass %d = %+v, want index %d, succeeded, no steps", i, pass, i)
		}
	}
}

func TestResumeFailsARunningRepeatAboveALoweredCeilingAndEndsItsSchedule(t *testing.T) {
	def := loadDefinition(t, loopsDefinition)
	store := NewMemoryStore()
	storeRunState(t, store, def, loopsState(map[Path]LoopState{"again": {Next: 50}}))
	ctx := context.Background()
	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || !slices.Equal(ids, []string{"run_1"}) {
		t.Fatalf("Due before the resume = %v, %v; want [run_1]", ids, err)
	}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithRepeatCeiling(10))

	result, err := engine.Resume(ctx, "run_1")
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) {
		t.Fatalf("Resume = %s, %v; want a *RepeatCeilingError", result.Status, err)
	}
	if result.Status != StatusFailed {
		t.Errorf("status = %s, want failed", result.Status)
	}
	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || len(ids) != 0 {
		t.Errorf("Due after the resume = %v, %v; want none", ids, err)
	}
}

// outcomeDefinition ends the run with an outcome read from a variable, a Step
// output and a value a Step inside a loop wrote, so a resumed run reaches the
// same outcome only when it restores each.
const outcomeDefinition = `
id: wf_outcome
name: Outcome
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: trail, t: text, value: "" }
  - { key: items, t: list, value: [a, b] }
steps:
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: each
    use: core.for_each@1
    with: { list: "{{var.items}}" }
    steps:
      - id: item
        use: component.mail.send@1
        with: { to: "{{steps.each.item}}" }
      - id: tally
        use: core.set_var@1
        with: { key: trail, value: "{{var.trail}}|{{steps.item.sent}}" }
  - id: notify
    use: component.mail.send@1
    with: { to: "{{steps.lookup.customer}}" }
  - id: done
    use: core.end@1
    with:
      outcome:
        - { key: customer, value: "{{steps.lookup.customer}}", type: text }
        - { key: trail, value: "{{var.trail}}", type: text }
        - { key: sent, value: "{{steps.notify.sent}}", type: text }
`

func TestResumeEndsWithTheOutcomeOfAnUninterruptedRun(t *testing.T) {
	def := loadDefinition(t, outcomeDefinition)
	want, _ := reference(t, def)
	wantOutcome := map[string]any{"customer": "cust-Ada", "trail": "|to a|to b", "sent": "to cust-Ada"}
	if want.Status != StatusSucceeded || !reflect.DeepEqual(want.Outcome, wantOutcome) {
		t.Fatalf("reference run = %s with outcome %#v, want succeeded with %#v", want.Status, want.Outcome, wantOutcome)
	}

	for _, stopAt := range []Path{"lookup", "each#1.item", "notify"} {
		t.Run(string(stopAt), func(t *testing.T) {
			h := newResumeHarness(stopAt)
			engine, store := interrupt(t, h, def)
			if state := loadStored(t, store, "run_1"); state.Outcome != nil {
				t.Fatalf("interrupted run stored outcome %#v, want none", state.Outcome)
			}

			result, err := engine.Resume(context.Background(), "run_1")
			if err != nil || result.Status != StatusSucceeded || !result.Ended {
				t.Fatalf("Resume = %s, ended %t, %v; want succeeded at the end", result.Status, result.Ended, err)
			}
			if !reflect.DeepEqual(result.Outcome, want.Outcome) {
				t.Errorf("resumed outcome = %#v, want the uninterrupted run's %#v", result.Outcome, want.Outcome)
			}
			if !reflect.DeepEqual(result.Execution.Outcome, want.Outcome) {
				t.Errorf("resumed record outcome = %#v, want %#v", result.Execution.Outcome, want.Outcome)
			}
			state := loadStored(t, store, "run_1")
			if state.Status != StatusSucceeded || !reflect.DeepEqual(state.Outcome, want.Outcome) {
				t.Errorf("stored run state = %q with outcome %#v, want succeeded with %#v", state.Status, state.Outcome, want.Outcome)
			}
		})
	}
}

func TestAFinishedRunStoresItsOutcomeAndIsNotResumed(t *testing.T) {
	def := loadDefinition(t, outcomeDefinition)
	h := newResumeHarness("")
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, h.handlers(), store)
	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	state := loadStored(t, store, "run_1")
	if state.Status != StatusSucceeded || !reflect.DeepEqual(state.Outcome, result.Outcome) || state.Outcome == nil {
		t.Fatalf("stored run state = %q with outcome %#v, want succeeded with %#v", state.Status, state.Outcome, result.Outcome)
	}
	if _, err := engine.Resume(context.Background(), "run_1"); !errors.Is(err, ErrRunFinished) {
		t.Fatalf("Resume = %v, want ErrRunFinished", err)
	}
}

func TestAReWalkRunsACoreEndAgainWhereTheRunStateHoldsItsSuccess(t *testing.T) {
	engine := newTestEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: done
    use: core.end@1
    with:
      outcome:
        - { key: from, value: "{{var.root}}", type: text }`))
	scope := newScope(engine.functions)
	scope.SetVar("root", "restored")
	persist, _ := newPersister(context.Background(), engine.engine, def, startInput(), time.Now(), scope, func(error) {})
	persist.state.Outputs = map[Path]map[string]any{"done": nil}
	run := &boardRun{engine: engine.engine, def: def, board: hatua.RootBoard, handlers: map[string]Handler{}, trace: []StepResult{}, persist: persist}

	next, err := run.steps(context.Background(), scope, def.Steps)
	if err != nil || next != flowEnd {
		t.Fatalf("steps = %v, %v; want the end run again, stopping the run", next, err)
	}
	if got, want := persist.endedWith(), map[string]any{"from": "restored"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outcome = %#v, want %#v resolved from the restored variables", got, want)
	}
}

func TestTheTerminatorsAndReturnAlwaysRunOnAReWalk(t *testing.T) {
	for _, verb := range []string{EndVerb, hatua.FailVerb, hatua.StopVerb, hatua.ReturnVerb} {
		if !alwaysRuns[verb] {
			t.Errorf("%s is replayed from the Run State, want it run again", verb)
		}
	}
	for _, verb := range []string{hatua.MappingVerb, hatua.SetVarVerb, "component.mail.send@1", "block.greet"} {
		if alwaysRuns[verb] {
			t.Errorf("%s is run again, want it replayed from the Run State", verb)
		}
	}
}

func TestResumeOfARunACoreFailOrStopEndedRaisesTheSameErrorAgain(t *testing.T) {
	for verb, code := range map[string]string{hatua.FailVerb: ErrorTypeFail, hatua.StopVerb: ErrorCodeStop} {
		t.Run(verb, func(t *testing.T) {
			def := loadDefinition(t, failDefinition(verb))
			h := newResumeHarness("")
			store, _ := newSpyStore()
			engine, _ := storeEngine(t, h.handlers(), store)

			first, err := engine.Run(context.Background(), def, startInput())
			if err == nil || first.Status != StatusFailed || first.FailedStep != "halt" {
				t.Fatalf("Run = %s at %q, %v; want failed at halt", first.Status, first.FailedStep, err)
			}
			want := hatua.RunError{Message: "no account for cust-Ada", Code: code, Payload: failPayload}
			if first.Execution.Error == nil || !reflect.DeepEqual(*first.Execution.Error, want) {
				t.Fatalf("record error = %+v, want %+v", first.Execution.Error, want)
			}
			state := loadStored(t, store, "run_1")
			if state.Status != "" || state.Outcome != nil {
				t.Fatalf("stored run state = %q with outcome %#v, want unfinished with none", state.Status, state.Outcome)
			}
			if got, want := journalPaths(journalOf(store.inner, "run_1")), []string{"lookup", "halt!"}; !slices.Equal(got, want) {
				t.Fatalf("journal = %v, want %v", got, want)
			}

			resumed, err := engine.Resume(context.Background(), "run_1")
			if err == nil || resumed.Status != StatusFailed || resumed.FailedStep != "halt" {
				t.Fatalf("Resume = %s at %q, %v; want failed at halt again", resumed.Status, resumed.FailedStep, err)
			}
			if err.Error() != first.Err.Error() || recordedCode(err, false, raiserOf(err)) != code {
				t.Fatalf("Resume err = %v, want %v again", err, first.Err)
			}
			if resumed.Execution.Error == nil || !reflect.DeepEqual(*resumed.Execution.Error, want) {
				t.Fatalf("resumed record error = %+v, want %+v", resumed.Execution.Error, want)
			}
			if h.calls["lookup"] != 1 {
				t.Fatalf("lookup called %d times, want once: the resume replays it", h.calls["lookup"])
			}
			if state := loadStored(t, store, "run_1"); state.Status != "" {
				t.Fatalf("stored run state = %q after the resume, want unfinished", state.Status)
			}
			if got, want := journalPaths(journalOf(store.inner, "run_1")), []string{"lookup", "halt!", "halt!"}; !slices.Equal(got, want) {
				t.Fatalf("journal = %v, want %v", got, want)
			}
		})
	}
}

func TestAReWalkRaisesACoreFailAgainFromTheRestoredVariables(t *testing.T) {
	engine := newTestEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: refuse
    use: core.fail@1
    with:
      message: "refused in {{var.root}}"
      outcome:
        - { key: from, value: "{{var.root}}", type: text }`))
	scope := newScope(engine.functions)
	scope.SetVar("root", "restored")
	persist, _ := newPersister(context.Background(), engine.engine, def, startInput(), time.Now(), scope, func(error) {})
	persist.state.Outputs = map[Path]map[string]any{"refuse": nil}
	run := &boardRun{engine: engine.engine, def: def, board: hatua.RootBoard, handlers: map[string]Handler{}, trace: []StepResult{}, persist: persist}

	_, err := run.steps(context.Background(), scope, def.Steps)
	var failed *failError
	if !errors.As(err, &failed) || failed.message != "refused in restored" || !reflect.DeepEqual(failed.payload, map[string]any{"from": "restored"}) {
		t.Fatalf("steps = %v, want the fail raised again from the restored variables", err)
	}
}

func TestResumeMidRetryContinuesTheAttemptNumberWithAFreshBudget(t *testing.T) {
	var engine *served
	h := &policyHandler{answer: func(ctx context.Context, attempt int) (map[string]any, error) {
		switch {
		case attempt == 2:
			engine.halt()
			return blockUntilDone(ctx)
		case attempt < 5:
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "cust-Ada"}, nil
	}}
	rec := &recorder{}
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = h.handle
	store, _ := newTestStore()
	engine, _ = storeEngine(t, handlers, store)
	def := policyDefinition(t, "{ attempts: 3 }")
	if _, err := engine.interrupted(context.Background(), def, startInput()); err != nil {
		t.Fatalf("interrupted run: %v", err)
	}

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	attempts, keys := h.seen()
	if !reflect.DeepEqual(attempts, []int{1, 2, 3, 4, 5}) {
		t.Errorf("attempts = %v, want [1 2 3 4 5]: the resume runs a fresh budget of 3 from attempt 3", attempts)
	}
	for _, key := range keys {
		if key != keys[0] {
			t.Errorf("keys = %v, want the same on every attempt", keys)
			break
		}
	}
}

// concurrentDefinition runs a concurrent fork whose Branches each write a
// variable from itself, before and after a Host Step, and the second Branch
// mails what its first write left. A resume that loses a write, applies one
// twice or runs a finished Host Step again shows in x, y and the calls. branch
// is the first Branch's Steps.
func concurrentDefinition(branch string) string {
	return `
id: wf_concurrent
name: Concurrent
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: x, t: text, value: base }
  - { key: y, t: text, value: base }
blocks:
  - id: bump
    name: Bump
    vars:
      - { key: z, t: text, value: base }
    steps:
      - { id: grow, use: core.set_var@1, with: { key: z, value: "{{var.z}}+" } }
      - { id: ping, use: component.mail.send@1, with: { to: "{{var.z}}" } }
steps:
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: split
    use: core.fork@1
    branches:
      - label: First
        steps:` + branch + `
      - label: Second
        steps:
          - { id: mark_y, use: core.set_var@1, with: { key: y, value: "{{var.y}}+" } }
          - { id: two, use: component.mail.send@1, with: { to: "{{var.y}}" } }
          - { id: note_y, use: core.set_var@1, with: { key: y, value: "{{var.y}}|{{steps.two.sent}}" } }
  - id: after
    use: component.mail.send@1
    with: { to: "{{var.x}}/{{var.y}}" }
`
}

const firstBranch = `
          - { id: mark_x, use: core.set_var@1, with: { key: x, value: "{{var.x}}+" } }
          - { id: one, use: component.mail.send@1, with: { to: "{{steps.lookup.customer}}" } }
          - { id: note_x, use: core.set_var@1, with: { key: x, value: "{{var.x}}|{{steps.one.sent}}" } }`

func TestResumeOfAConcurrentForkEndsWithTheVariablesOfAnUninterruptedRun(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	want, wantCalls := reference(t, def)
	if wantVars := map[string]any{"x": "base+|to cust-Ada", "y": "base+|to base+"}; want.Status != StatusSucceeded || !reflect.DeepEqual(want.Vars, wantVars) {
		t.Fatalf("reference run = %s, %v, vars %v; want succeeded with %v", want.Status, want.Err, want.Vars, wantVars)
	}

	// One Branch at a time, so the first has finished, its writes and its Host
	// Step committed, when the second is stopped after its own first write.
	h := newResumeHarness("split.two")
	engine, store := interrupt(t, h, def, WithMaxConcurrentBranches(1))
	if _, ok := loadStored(t, store, "run_1").Outputs["split.mark_y"]; !ok {
		t.Fatal("the second Branch's first write was not committed before the stop")
	}

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
	}
	checkResumed(t, h, wantCalls)
	checkCommits(t, store, "run_1")
}

func TestResumeOfAConcurrentForkKeepsTheAccountOfAWriteItCommitted(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	var emitted emissions
	engine, _ := interrupt(t, newResumeHarness("split.two"), def, WithMaxConcurrentBranches(1), WithClock(tickingClock()), WithRecorder(emitted.emit))
	stored := stepRun(t, emitted.got[len(emitted.got)-1].Steps, "mark_y")
	if stored.Status != hatua.StepSucceeded || stored.DurationMS <= 0 || stored.ResolvedInput == nil {
		t.Fatalf("the write committed before the stop = %+v, want succeeded with a duration and its input", stored)
	}

	// A resumed run reads a clock that has moved on, so a write timed again
	// would not keep the duration stored.
	emitted.got = nil
	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if got := stepRun(t, result.Execution.Steps, "mark_y"); !reflect.DeepEqual(got, stored) {
		t.Errorf("reapplied write = %+v, want it as the interrupted run recorded it: %+v", got, stored)
	}
	if outlines := emitted.outlines(); slices.ContainsFunc(outlines, func(o string) bool { return strings.Contains(o, "mark_y=running") }) {
		t.Errorf("emitted %v, want mark_y never running again", outlines)
	}
}

// refusableFunctions declares ops.suffix, which returns "+" while refuse is
// unset and fails the Template calling it once refuse is set.
func refusableFunctions(t *testing.T, refuse *atomic.Bool) expressions.Registry {
	t.Helper()
	host, err := expressions.HostFunctions(
		[]expressions.FunctionSpec{{
			Namespace: "ops",
			Name:      "suffix",
			Qualified: "ops.suffix",
			Returns:   expressions.TypeText,
		}},
		map[string]expressions.FunctionImpl{
			"ops.suffix": func([]expressions.Value, expressions.Context) expressions.Value {
				if refuse.Load() {
					panic(&expressions.Error{Diagnostics: []expressions.Diagnostic{{Message: "ops.suffix refused"}}})
				}
				return "+"
			},
		},
	)
	if err != nil {
		t.Fatalf("HostFunctions: %v", err)
	}
	return host
}

func TestResumeOfAConcurrentForkTimesAFailedReapplyOfACommittedWriteFromItsOwnStart(t *testing.T) {
	def := loadDefinition(t, `
id: wf_refused_write
name: Refused write
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: y, t: text, value: base }
steps:
  - id: split
    use: core.fork@1
    branches:
      - label: First
        steps:
          - { id: mark_y, use: core.set_var@1, with: { key: y, value: "{{var.y}}{{ops.suffix()}}" } }
          - { id: two, use: component.mail.send@1, with: { to: "{{var.y}}" } }
      - label: Second
        steps:
          - { id: three, use: component.mail.send@1, with: { to: ops } }
`)
	var refuse atomic.Bool
	engine, _ := interrupt(t, newResumeHarness("split.two"), def, WithMaxConcurrentBranches(1), WithClock(tickingClock()), WithFunctions(refusableFunctions(t, &refuse)))

	refuse.Store(true)
	result, err := engine.Resume(context.Background(), "run_1")
	if err == nil || result.Status != StatusFailed {
		t.Fatalf("Resume = %s, %v; want failed on the refused write", result.Status, err)
	}
	// The write is started in the record again as it fails, so its duration
	// runs from the reapply, one tick of the clock, and it holds no input,
	// failing before it resolves one.
	got := stepRun(t, result.Execution.Steps, "mark_y")
	if got.Status != hatua.StepFailed || got.ResolvedInput != nil || got.DurationMS != 1 {
		t.Errorf("refused write = %+v, want failed with no input and a duration of 1ms", got)
	}
}

func TestResumeOfAConcurrentForkRederivesEveryBranchsVariablesFromBase(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	want, _ := reference(t, def)
	// The first Branch has committed every Step, and the second none: its
	// mark_y may have written y, but the Run State holds only the fork's Base.
	store := NewMemoryStore()
	storeRunState(t, store, def, RunState{
		RunID: "run_1", Trigger: "start",
		Payload: startInput().Payload, Now: startInput().Now,
		Vars: map[string]any{"x": "base", "y": "base"},
		Outputs: map[Path]map[string]any{
			"lookup":       {"customer": "cust-Ada"},
			"split.mark_x": nil,
			"split.one":    {"sent": "to cust-Ada"},
			"split.note_x": nil,
		},
		Forks: map[Path]ForkState{"split": {
			Branches: []int{0, 1}, Concurrent: true,
			Base: map[string]any{"x": "base", "y": "base"},
		}},
		Attempts: map[Path]int{"lookup": 1, "split.one": 1},
	})
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
	}
	if want := map[Path]int{"split.two": 1, "after": 1}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("handler calls = %v, want %v", h.calls, want)
	}
}

func TestResumeCarriesOnAConcurrentBranchLoopThatWritesNoVariable(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch+`
          - id: each
            use: core.for_each@1
            with: { list: [a, b] }
            steps:
              - { id: ping, use: component.mail.send@1, with: { to: "{{steps.each.item}}" } }`))
	want, wantCalls := reference(t, def)
	h := newResumeHarness("split.each#1.ping")
	engine, store := interrupt(t, h, def, WithMaxConcurrentBranches(1))

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
	}
	checkResumed(t, h, wantCalls)
	checkCommits(t, store, "run_1")
}

func TestResumeRefusesAConcurrentBranchWhoseWritesCannotBeRederived(t *testing.T) {
	grow := `{ id: grow, use: core.set_var@1, with: { key: x, value: "{{var.x}}+" } }`
	ping := `{ id: ping, use: component.mail.send@1, with: { to: ping } }`
	cases := []struct {
		name   string
		branch string
		stopAt Path
		want   Path
	}{
		{"a repeat", `
          - id: loop
            use: core.repeat@1
            until: "{{true}}"
            steps: [` + grow + `, ` + ping + `]`, "split.loop#0.ping", "split.loop"},
		{"a for_each", `
          - id: each
            use: core.for_each@1
            with: { list: [a, b] }
            steps: [` + grow + `, ` + ping + `]`, "split.each#1.ping", "split.each"},
		{"a try", `
          - id: guard
            use: core.try@1
            steps: [` + grow + `, ` + ping + `]
            handler: [{ id: warn, use: component.mail.send@1, with: { to: warn } }]`, "split.guard.ping", "split.guard"},
		{"a nested fork", `
          - id: inner
            use: core.fork@1
            concurrent: false
            branches:
              - label: Inner
                steps: [` + grow + `, ` + ping + `]
              - label: Other
                steps: [{ id: other, use: component.mail.send@1, with: { to: other } }]`, "split.inner.ping", "split.inner"},
		{"a Block call", `
          - { id: call, use: block.bump }`, "split.call.bump/ping", "split.call"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := loadDefinition(t, concurrentDefinition(tc.branch))
			h := newResumeHarness(tc.stopAt)
			engine, _ := interrupt(t, h, def, WithMaxConcurrentBranches(1))
			before := maps.Clone(h.calls)

			result, err := engine.Resume(context.Background(), "run_1")
			var unresumable *UnresumableBranchError
			if !errors.As(err, &unresumable) || !errors.Is(err, ErrUnresumableBranch) {
				t.Fatalf("Resume = %s, %v; want an *UnresumableBranchError", result.Status, err)
			}
			if unresumable.Fork != "split" || unresumable.Path != tc.want || unresumable.RunID != "run_1" {
				t.Errorf("refused %+v, want fork split and step %s", unresumable, tc.want)
			}
			if !reflect.DeepEqual(h.calls, before) {
				t.Errorf("handler calls = %v, want none beyond the interrupted run's %v", h.calls, before)
			}
		})
	}
}

// concurrentRunState is the Run State of wf_concurrent stopped inside its
// concurrent fork split, which selected branches, holding outputs.
func concurrentRunState(branches []int, outputs map[Path]map[string]any) RunState {
	return RunState{
		RunID: "run_1", Trigger: "start",
		Payload: startInput().Payload, Now: startInput().Now,
		Vars:    map[string]any{"x": "base", "y": "base"},
		Outputs: outputs,
		Forks: map[Path]ForkState{"split": {
			Branches: branches, Concurrent: true,
			Base: map[string]any{"x": "base", "y": "base"},
		}},
	}
}

func TestResumeRecordsAndTracesEveryRewrittenVariableOfAConcurrentBranch(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	store := NewMemoryStore()
	storeRunState(t, store, def, concurrentRunState([]int{0, 1}, map[Path]map[string]any{
		"lookup":       {"customer": "cust-Ada"},
		"split.mark_x": nil,
		"split.one":    {"sent": "to cust-Ada"},
		"split.note_x": nil,
	}))
	var emitted emissions
	// One Branch at a time, so the clock ticks only for the Branch running.
	engine, _ := storeEngine(t, newResumeHarness("").handlers(), store,
		WithClock(tickingClock()), WithRecorder(emitted.emit), WithMaxConcurrentBranches(1))

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	outlines := emitted.outlines()
	for _, id := range []string{"mark_x", "note_x"} {
		run := stepRun(t, result.Execution.Steps, id)
		if run.Status != hatua.StepSucceeded || run.DurationMS != 1 || run.Error != nil {
			t.Errorf("rewritten %s = %s after %vms (%+v), want succeeded after the 1ms between its start and its end", id, run.Status, run.DurationMS, run.Error)
		}
		if !slices.ContainsFunc(outlines, func(o string) bool { return strings.Contains(o, id+"=running") }) {
			t.Errorf("emitted %v, want %s marked running before it succeeded", outlines, id)
		}
	}
	if want := []string{"lookup", "mark_x", "one", "note_x", "mark_y", "two", "note_y", "split", "after"}; !slices.Equal(traceOf(result), want) {
		t.Errorf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestResumeTimesAndMarksSucceededAReplayedStepTheRunStateHoldsNoAccountOf(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store := NewMemoryStore()
	storeRunState(t, store, def, RunState{
		RunID: "run_1", Trigger: "start",
		Payload: startInput().Payload, Run: startInput().Run, Now: startInput().Now,
		Outputs: map[Path]map[string]any{"lookup": {"customer": "cust-Ada"}},
	})
	var emitted emissions
	engine, _ := storeEngine(t, newResumeHarness("").handlers(), store, WithClock(tickingClock()), WithRecorder(emitted.emit))

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if run := stepRun(t, result.Execution.Steps, "lookup"); run.Status != hatua.StepSucceeded || run.DurationMS != 1 {
		t.Errorf("replayed lookup = %s after %vms, want succeeded after the 1ms between its start and its end", run.Status, run.DurationMS)
	}
	if outlines := emitted.outlines(); !slices.ContainsFunc(outlines, func(o string) bool { return strings.Contains(o, "lookup=running") }) {
		t.Errorf("emitted %v, want lookup marked running before it succeeded", outlines)
	}
}

func TestResumeFailsTheForkAtARewrittenVariableThatNoLongerResolves(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	store := NewMemoryStore()
	// note_x reads steps.one.sent, which the output one committed lacks.
	storeRunState(t, store, def, concurrentRunState([]int{0}, map[Path]map[string]any{
		"lookup":       {"customer": "cust-Ada"},
		"split.mark_x": nil,
		"split.one":    {"other": "to cust-Ada"},
		"split.note_x": nil,
	}))
	engine, _ := storeEngine(t, newResumeHarness("").handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "note_x" || result.FailedStep != "note_x" {
		t.Fatalf("Resume = %s at %q, %v; want failed at note_x", result.Status, result.FailedStep, err)
	}
	if run := stepRun(t, result.Execution.Steps, "note_x"); run.Status != hatua.StepFailed || run.Error == nil {
		t.Errorf("record of note_x = %s %+v, want failed", run.Status, run.Error)
	}
	if want := []string{"lookup", "mark_x", "one"}; !slices.Equal(traceOf(result), want) {
		t.Errorf("trace = %v, want %v: a rewrite that fails is not traced", traceOf(result), want)
	}
}

func TestResumeRunsNothingForABranchIndexTheForkDoesNotHave(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(firstBranch))
	store := NewMemoryStore()
	storeRunState(t, store, def, concurrentRunState([]int{-1, 1, 2}, map[Path]map[string]any{
		"lookup": {"customer": "cust-Ada"},
	}))
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), store)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if want := map[Path]int{"split.two": 1, "after": 1}; !reflect.DeepEqual(h.calls, want) {
		t.Errorf("handler calls = %v, want only the second Branch's and after's", h.calls)
	}
	if want := []string{"lookup", "mark_y", "two", "note_y", "split", "after"}; !slices.Equal(traceOf(result), want) {
		t.Errorf("trace = %v, want %v", traceOf(result), want)
	}
}

// guardedFork is a concurrent fork id whose first Branch holds a `core.try`
// around a `core.repeat` that writes x, their ids suffixed with id so two of
// them fit on one Board.
func guardedFork(id string) string {
	return `
  - id: ` + id + `
    use: core.fork@1
    branches:
      - label: Guarded
        steps:
          - id: guard_` + id + `
            use: core.try@1
            steps:
              - id: loop_` + id + `
                use: core.repeat@1
                until: "{{true}}"
                steps:
                  - { id: grow_` + id + `, use: core.set_var@1, with: { key: x, value: "{{var.x}}+" } }
                  - { id: ping_` + id + `, use: component.mail.send@1, with: { to: ping } }
            handler: [{ id: warn_` + id + `, use: component.mail.send@1, with: { to: warn } }]
      - label: Plain
        steps: [{ id: plain_` + id + `, use: component.mail.send@1, with: { to: plain } }]`
}

// guardedForksRunState is a Run State of the twoVarDefinition of a guardedFork
// for each of forks, holding each fork in progress inside the first pass of its
// loop. Nothing is held at the `core.try` itself, so only the walk from the
// fork down to the loop reaches it.
func guardedForksRunState(forks ...string) RunState {
	state := RunState{
		RunID: "run_1", Trigger: "start",
		Payload: startInput().Payload, Now: startInput().Now,
		Vars:    map[string]any{"x": "base", "y": "base"},
		Outputs: map[Path]map[string]any{},
		Forks:   map[Path]ForkState{},
		Loops:   map[Path]LoopState{},
	}
	for _, fork := range forks {
		loop := Path(fork + ".guard_" + fork + ".loop_" + fork)
		state.Forks[Path(fork)] = ForkState{Branches: []int{0, 1}, Concurrent: true, Base: map[string]any{"x": "base", "y": "base"}}
		state.Loops[loop] = LoopState{Next: 0}
		state.Outputs[loop+"#0.grow_"+Path(fork)] = nil
	}
	return state
}

func TestResumeRefusesTheOutermostUnrederivableStepOfTheFirstFork(t *testing.T) {
	def := loadDefinition(t, twoVarDefinition(guardedFork("first")+guardedFork("second")))
	store := NewMemoryStore()
	state := guardedForksRunState("first", "second")
	// A position naming no Step of the definition refuses nothing.
	state.Outputs["first.a_ghost"] = nil
	storeRunState(t, store, def, state)
	h := newResumeHarness("")
	engine, _ := storeEngine(t, h.handlers(), store)

	// Each Resume reads the forks out of a map afresh, so repeating it shows
	// the refusal does not depend on the order the map yields them in.
	for range 32 {
		_, err := engine.Resume(context.Background(), "run_1")
		var unresumable *UnresumableBranchError
		if !errors.As(err, &unresumable) {
			t.Fatalf("Resume = %v; want an *UnresumableBranchError", err)
		}
		if unresumable.Fork != "first" || unresumable.Path != "first.guard_first" || unresumable.Use != hatua.TryVerb {
			t.Fatalf("refused %+v, want the core.try first.guard_first of fork first", unresumable)
		}
		for _, part := range []string{`"run_1"`, `"first.guard_first"`, `"first"`, hatua.TryVerb} {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("error %q does not name %s", err, part)
			}
		}
	}
	if len(h.calls) != 0 {
		t.Errorf("handler calls = %v, want none", h.calls)
	}
}

func TestResumeRefusesACoreTriggerVersionItDoesNotImplement(t *testing.T) {
	rec := &recorder{}
	store, _ := newSpyStore()
	engine, def := unsupportedTriggerEngine(t, rec, store)
	storeRunState(t, store, def, RunState{
		RunID: "run_1", Trigger: "start", Now: startInput().Now,
	})
	result, err := engine.Resume(context.Background(), "run_1")
	wantUnknownTriggerVersion(t, result, err, rec)
}

func TestResumeRefusesAVersionItCannotRunBeforeAnyStepRuns(t *testing.T) {
	for _, r := range versionRefusals {
		t.Run(r.name, func(t *testing.T) {
			rec := &recorder{}
			store, _ := newSpyStore()
			engine, def := r.versionEngine(t, rec, store)
			storeRunState(t, store, def, RunState{
				RunID: "run_1", Trigger: "start", Now: startInput().Now,
			})
			result, err := engine.Resume(context.Background(), "run_1")
			r.check(t, err)
			if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
				t.Fatalf("result = %+v, handlers = %v; want the zero Result and none called", result, rec.verbs())
			}
		})
	}
}

func TestAResumeAtEveryCommitOfEveryStepKindEndsWithTheRecordOfAnUninterruptedRun(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// Both clocks never move, so no duration is compared here: a container in
	// progress at the resume is timed from the resume, not from its start.
	engine := func(store Store, clock time.Time) *served {
		engine, _ := storeEngine(t, newResumeHarness("").handlers(), store, WithClock(func() time.Time { return clock }))
		return engine
	}
	counted := &boundaryStore{MemoryStore: NewMemoryStore(), at: -1}
	want, err := engine(counted, started).Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("reference run: %v", err)
	}
	for at := range counted.commits - 1 {
		store := &boundaryStore{MemoryStore: NewMemoryStore(), at: at}
		first := engine(store, started)
		store.stop = first.halt
		if _, err := first.interrupted(context.Background(), def, startInput()); err != nil {
			t.Fatalf("interrupted run at commit %d: %v", at, err)
		}
		// The commit before the last stores the final Step's success; the run
		// then ends without looking at its context again, so a cancel there
		// interrupts nothing.
		if at == counted.commits-2 {
			continue
		}
		if state := loadStored(t, store, "run_1"); state.Status != "" {
			t.Fatalf("a run cancelled at commit %d of %d ended %s, want it left running", at, counted.commits, state.Status)
		}
		restored := resumedState{loops: store.lastLoops, records: store.lastRecords}
		got, err := engine(store, started.Add(time.Hour)).Resume(context.Background(), "run_1")
		if err != nil {
			t.Fatalf("resume at commit %d: %v", at, err)
		}
		wanted := summarised(t, got.Execution, want.Execution, restored)
		// Commit 0 is Submit's, so no walk began before the resume, and the
		// run starts at the resume's.
		if at == 0 {
			wanted.StartedAt = stamp(started.Add(time.Hour))
		}
		if !reflect.DeepEqual(ended(got.Execution), ended(wanted)) {
			t.Errorf("record after a resume at commit %d =\n%#v\nwant the uninterrupted run's\n%#v", at, ended(got.Execution), ended(wanted))
		}
	}
}

// boundaryStore is a MemoryStore whose Sessions write every Run State they
// commit through encoding/json, as a Store serialising one does, and cancel
// the run with stop once the commit numbered at, counted from 0, is stored.
// lastLoops and lastRecords are the Loops and Records of the last Run State
// committed, which a resume restores its loops' passes from; they are read
// before the resume commits. lastAttempts is its Attempts.
type boundaryStore struct {
	*MemoryStore
	at   int
	stop context.CancelFunc

	mu           sync.Mutex
	commits      int
	lastLoops    map[Path]LoopState
	lastRecords  map[Path][]StepRecord
	lastAttempts map[Path]int
}

// attemptsUnder reports whether the last Run State committed holds attempts
// started at or beneath a `core.try` whose id is in tries.
func (s *boundaryStore) attemptsUnder(tries map[string]bool) bool {
	for path := range s.lastAttempts {
		for _, segment := range strings.FieldsFunc(string(path), func(r rune) bool { return r == '.' || r == '/' }) {
			if tries[strings.SplitN(segment, "#", 2)[0]] {
				return true
			}
		}
	}
	return false
}

// tryIDs is the id of every `core.try` in def, in its Blocks too.
func tryIDs(def hatua.Definition) map[string]bool {
	ids := map[string]bool{}
	var walk func(steps []hatua.Step)
	walk = func(steps []hatua.Step) {
		for _, step := range steps {
			if step.Use == hatua.TryVerb {
				ids[step.ID] = true
			}
			walk(step.Steps)
			walk(step.Handler)
			for _, branch := range step.Branches {
				walk(branch.Steps)
			}
		}
	}
	walk(def.Steps)
	for _, block := range def.Blocks {
		walk(block.Steps)
	}
	return ids
}

func (s *boundaryStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.MemoryStore.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &boundarySession{Session: session, store: s}, nil
}

type boundarySession struct {
	Session
	store *boundaryStore
}

func (s *boundarySession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	var decoded RunState
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return err
	}
	if err := s.Session.Commit(ctx, expected, decoded, change, entries); err != nil {
		return err
	}
	s.store.mu.Lock()
	n := s.store.commits
	s.store.commits++
	s.store.lastLoops = decoded.Loops
	s.store.lastRecords = decoded.Records
	s.store.lastAttempts = decoded.Attempts
	s.store.mu.Unlock()
	if n == s.store.at && s.store.stop != nil {
		s.store.stop()
	}
	return nil
}

// corpusRun is one run of a behaviour corpus case. Its Handlers answer from
// one script, so a run and its resume share it, as a Host's backends would.
type corpusRun struct {
	c         conformanceCase
	manifests []hatua.Manifest
	def       hatua.Definition
	script    *hostScript
}

func loadCorpusRun(t *testing.T, path string) *corpusRun {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c conformanceCase
	if err := yaml.Unmarshal(data, &c); err != nil {
		t.Fatalf("decode case: %v", err)
	}
	return &corpusRun{c: c, manifests: nodeManifests(t, c.Manifests), def: nodeDefinition(t, c.Workflow), script: &hostScript{results: c.Host, next: map[string]int{}}}
}

// engine is a served Runner running the case on store, whose clock always reads
// clock.
func (r *corpusRun) engine(t *testing.T, store Store, clock time.Time) *served {
	t.Helper()
	reg := NewRegistry()
	for verb := range r.c.Host {
		if err := reg.Register(verb, r.script.handler(verb)); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	opts := []Option{WithRunContext(r.c.Context), WithClock(func() time.Time { return clock })}
	if r.c.RepeatCeiling != nil {
		opts = append(opts, WithRepeatCeiling(*r.c.RepeatCeiling))
	}
	engine := newServed(t, reg, r.manifests, store, opts...)
	return engine
}

func (r *corpusRun) input() RunInput {
	return RunInput{RunID: "run_1", Trigger: r.c.Trigger, Payload: r.c.Payload, Run: r.c.Run, Now: startInput().Now}
}

func (r *corpusRun) run(ctx context.Context, engine *served) (Result, error) {
	return engine.Run(ctx, r.def, r.input())
}

// resumedState is the part of the Run State at the commit a run resumed from
// that decides how the resumed run's passes are recorded.
type resumedState struct {
	loops   map[Path]LoopState
	records map[Path][]StepRecord
}

// summarised is want with the passes of each loop that the resumed run
// restored summarised alike: a loop resumed mid-way keeps only the count of the
// passes it completed before the resume, not their duration or their body's
// accounts. state.loops is the Run State's Loops at the commit the run resumed
// from, whose Next for a loop is how many of its passes were restored; a loop
// with no entry restored none. The restored passes in got must be exactly the
// first Next, each succeeded with no Steps. The passes of a loop completed
// before the resume, whose stored account is in state.records, are accepted
// with no Steps; every other pass is compared whole. want is not modified.
func summarised(t *testing.T, got, want hatua.Execution, state resumedState) hatua.Execution {
	t.Helper()
	want.Steps = summarisedSteps(t, got.Steps, want.Steps, state, "")
	return want
}

// summarisedSteps is summarised for the Steps of the frame at prefix, the
// empty Path for the root Board's and a pass's Path inside a loop.
func summarisedSteps(t *testing.T, got, want []hatua.StepRun, state resumedState, prefix Path) []hatua.StepRun {
	t.Helper()
	if len(got) != len(want) {
		return want
	}
	out := slices.Clone(want)
	for i := range out {
		if got[i].ID != out[i].ID || len(got[i].Iterations) != len(out[i].Iterations) {
			continue
		}
		path, loop, found := pathAt(state.loops, prefix, out[i].ID)
		completedPath, _, completed := pathAt(state.records, prefix, out[i].ID)
		if !found {
			path = completedPath
		}
		passes := slices.Clone(out[i].Iterations)
		for j, pass := range got[i].Iterations {
			if j < loop.Next {
				if pass.Status != hatua.StepSucceeded || len(pass.Steps) != 0 {
					t.Errorf("pass %d of %s, restored by the resume, = %s with %d Steps, want succeeded with none", j, out[i].ID, pass.Status, len(pass.Steps))
				}
				passes[j].Steps, passes[j].DurationMS = pass.Steps, pass.DurationMS
				continue
			}
			if !found && completed && len(pass.Steps) == 0 {
				passes[j].Steps = pass.Steps
				continue
			}
			passes[j].Steps = summarisedSteps(t, pass.Steps, passes[j].Steps, state, path.pass(j))
		}
		out[i].Iterations = passes
	}
	return out
}

// pathAt is the entry of m for the Step id in the frame at prefix: the one
// whose Path is a descendant of prefix, through containers but no further loop
// pass, ending in id.
func pathAt[V any](m map[Path]V, prefix Path, id string) (Path, V, bool) {
	for path, v := range m {
		rest := string(path)
		if prefix != "" {
			var found bool
			if rest, found = strings.CutPrefix(rest, string(prefix)+"."); !found {
				continue
			}
		}
		if !strings.Contains(rest, "#") && (rest == id || strings.HasSuffix(rest, "."+id)) {
			return path, v, true
		}
	}
	var zero V
	return "", zero, false
}

// ended is x without when it finished and how long it took, which a resumed
// run's record reads from the clock of the worker that ended it.
func ended(x hatua.Execution) hatua.Execution {
	x.FinishedAt, x.DurationMS = "", 0
	return x
}

func TestAResumeAtEveryCommitOfACorpusCaseEndsWithTheRecordOfAnUninterruptedRun(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	resumed := started.Add(time.Hour)
	// Both clocks never move, so no duration is compared here: a container in
	// progress at the resume is timed from the resume, not from its start.
	paths, err := filepath.Glob(filepath.Join(corpusDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		t.Run(strings.TrimSuffix(filepath.Base(path), ".yaml"), func(t *testing.T) {
			reference := loadCorpusRun(t, path)
			counted := &boundaryStore{MemoryStore: NewMemoryStore(), at: -1}
			want, wantErr := reference.run(context.Background(), reference.engine(t, counted, started))
			// A refused run commits nothing, so there is no commit to resume at.
			if reference.c.Expect.Status == "refused" {
				if wantErr == nil || counted.commits != 0 {
					t.Fatalf("refused run = %v after %d commits, want an error and none", wantErr, counted.commits)
				}
				return
			}
			tries := tryIDs(reference.def)
			// The last commit ends the run, so there is nothing to resume after it.
			for at := range counted.commits - 1 {
				t.Run(fmt.Sprint(at), func(t *testing.T) {
					r := loadCorpusRun(t, path)
					store := &boundaryStore{MemoryStore: NewMemoryStore(), at: at}
					first := r.engine(t, store, started)
					store.stop = first.halt
					if _, err := first.interrupted(context.Background(), r.def, r.input()); err != nil {
						t.Fatalf("interrupted run at commit %d: %v", at, err)
					}
					// A run the cancel did not stop has nothing left to resume, so
					// its own record is the one compared.
					var restored resumedState
					var got Result
					if retained(first.runner, "run_1") {
						got, _ = first.Await(context.Background(), "run_1")
					} else {
						restored = resumedState{loops: store.lastLoops, records: store.lastRecords}
						inTry := store.attemptsUnder(tries)
						var err error
						got, err = r.engine(t, store, resumed).Resume(context.Background(), "run_1")
						// A `core.try` resumed with attempts started starts a fresh
						// budget of them, so its Handlers can be called more often
						// than an uninterrupted run calls them, and take another
						// path. Anywhere else the calls match exactly.
						if !reflect.DeepEqual(r.script.next, reference.script.next) || len(r.script.problems()) > 0 {
							if !inTry {
								t.Errorf("the resumed run called its Handlers %v times, the uninterrupted run %v, problems %v", r.script.next, reference.script.next, r.script.problems())
							}
							return
						}
						if (err == nil) != (wantErr == nil) {
							t.Fatalf("resume at commit %d returned %v, the uninterrupted run %v", at, err, wantErr)
						}
					}
					wanted := summarised(t, got.Execution, want.Execution, restored)
					// Commit 0 is Submit's, so a run interrupted there began no
					// walk before the resume, and starts at the resume's.
					if at == 0 && !retained(first.runner, "run_1") {
						wanted.StartedAt = stamp(resumed)
					}
					if !reflect.DeepEqual(ended(got.Execution), ended(wanted)) {
						t.Errorf("record after a resume at commit %d =\n%#v\n%#v\nwant the uninterrupted run's\n%#v\n%#v", at, ended(got.Execution), got.Execution.Trigger, ended(wanted), want.Execution.Trigger)
					}
				})
			}
		})
	}
}

func TestResumeOfARunStateNoWorkerCanResumeEndsItsScheduleAndKeepsItsBytes(t *testing.T) {
	store := NewMemoryStore()
	commitRunState(t, store, RunState{RunID: "run_1", Trigger: "start", Now: startInput().Now})
	ctx := context.Background()
	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || !slices.Equal(ids, []string{"run_1"}) {
		t.Fatalf("Due before the resume = %v, %v; want [run_1]", ids, err)
	}
	before := loadStored(t, store, "run_1")
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)

	if _, err := engine.Resume(ctx, "run_1"); !errors.Is(err, ErrInvalidRunState) {
		t.Fatalf("Resume = %v, want ErrInvalidRunState", err)
	}

	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || len(ids) != 0 {
		t.Errorf("Due after the refusal = %v, %v; want none", ids, err)
	}
	after := loadStored(t, store, "run_1")
	if after.Version != before.Version+2 {
		t.Errorf("Version = %d, want %d: one commit queues the run and one stops it", after.Version, before.Version+2)
	}
	after.Version = before.Version
	if !reflect.DeepEqual(after, before) {
		t.Errorf("stored Run State = %+v, want it unchanged but for its Version: %+v", after, before)
	}
}

type stopRefusingStore struct {
	*MemoryStore
	err error
}

func (s *stopRefusingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.MemoryStore.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &stopRefusingSession{Session: session, err: s.err}, nil
}

type stopRefusingSession struct {
	Session
	err error
}

func (s *stopRefusingSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	if change.Schedule == ScheduleFailed {
		return s.err
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

func TestResumeThatCannotStopAnUnresumableRunReportsBothFailures(t *testing.T) {
	memory := NewMemoryStore()
	commitRunState(t, memory, RunState{RunID: "run_1", Trigger: "start", Now: startInput().Now})
	ctx := context.Background()
	refused := errors.New("store unavailable")
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), &stopRefusingStore{MemoryStore: memory, err: refused})

	_, err := engine.Resume(ctx, "run_1")

	if !errors.Is(err, ErrInvalidRunState) || !errors.Is(err, refused) {
		t.Fatalf("Resume = %v, want ErrInvalidRunState joined with the stop failure", err)
	}
	if ids, dueErr := memory.Due(ctx, time.Time{}, 10); dueErr != nil || !slices.Equal(ids, []string{"run_1"}) {
		t.Errorf("Due after the failed stop = %v, %v; want [run_1]", ids, dueErr)
	}
}

func TestResumeOfADefinitionThisWorkersSDKDoesNotLoadLeavesTheRunDue(t *testing.T) {
	store := NewMemoryStore()
	commitRunState(t, store, RunState{RunID: "run_1", Definition: "id: wf_flow\nsteps: oops\n", Trigger: "start", Now: startInput().Now})
	ctx := context.Background()
	before := loadStored(t, store, "run_1")
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)

	if _, err := engine.Resume(ctx, "run_1"); !errors.Is(err, ErrInvalidRunState) {
		t.Fatalf("Resume = %v, want ErrInvalidRunState", err)
	}

	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || !slices.Equal(ids, []string{"run_1"}) {
		t.Errorf("Due after the refusal = %v, %v; want [run_1]", ids, err)
	}
	after := loadStored(t, store, "run_1")
	if after.Version != before.Version+1 {
		t.Errorf("Version = %d, want %d: the commit that queues the run", after.Version, before.Version+1)
	}
	after.Version = before.Version
	if !reflect.DeepEqual(after, before) {
		t.Errorf("stored Run State = %+v, want it unchanged but for its Version: %+v", after, before)
	}
}

func TestResumeOfAFinishedRunHoldingNoLoadableDefinitionIsRefusedAsFinished(t *testing.T) {
	for name, definition := range map[string]string{"empty": "", "unloadable": "id: wf_flow\nsteps: oops\n"} {
		t.Run(name, func(t *testing.T) {
			store := NewMemoryStore()
			ctx := context.Background()
			session, err := store.StartSession(ctx, "run_1", testTTL)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			state := RunState{RunID: "run_1", Definition: definition, Trigger: "start", Now: startInput().Now, Status: StatusSucceeded}
			if err := session.Commit(ctx, NoRunStateVersion, state, Change{Schedule: ScheduleSucceeded}, nil); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			session.Close(ctx)
			before := loadStored(t, store, "run_1")
			engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)

			if _, err := engine.Resume(ctx, "run_1"); !errors.Is(err, ErrRunFinished) {
				t.Fatalf("Resume = %v, want ErrRunFinished", err)
			}

			if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || len(ids) != 0 {
				t.Errorf("Due after the refusal = %v, %v; want none", ids, err)
			}
			if after := loadStored(t, store, "run_1"); !reflect.DeepEqual(after, before) {
				t.Errorf("stored Run State = %+v, want it unchanged: %+v", after, before)
			}
		})
	}
}

func TestResumeOfARunOnlyThisWorkerCannotOpenLeavesItDue(t *testing.T) {
	store, _ := newSpyStore()
	sealer := newSecretsSealer(t)
	var tokens []any
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Run(context.Background(), loadDefinition(t, sealedRunDefinition), startInput()); err == nil {
		t.Fatal("Run succeeded, want the vault's first call to fail it")
	}
	ctx := context.Background()
	stored := loadStored(t, store, "run_1")
	session, err := store.StartSession(ctx, "run_1", testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	next := stored
	next.Version++
	if err := session.Commit(ctx, stored.Version, next, running, nil); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	session.Close(ctx)

	if _, err := sealedRunEngine(t, store, &tokens).Resume(ctx, "run_1"); !errors.Is(err, ErrSecretUnopenable) {
		t.Fatalf("Resume = %v, want ErrSecretUnopenable", err)
	}

	if ids, err := store.Due(ctx, time.Time{}, 10); err != nil || !slices.Equal(ids, []string{"run_1"}) {
		t.Errorf("Due after the refusal = %v, %v; want [run_1]", ids, err)
	}
}

// slowSealer is a Sealer whose Open takes longer than the Execution Session's
// ttl on the store's clock, ticking the Session's keepalive, when one is
// running, partway through.
type slowSealer struct {
	Sealer
	store *fakeClock
	clock *tickerClock
}

func (s slowSealer) Open(ctx context.Context, scope SecretScope, sealed []byte) ([]byte, error) {
	s.store.Advance(testTTL * 2 / 3)
	s.clock.mu.Lock()
	tickers := slices.Clone(s.clock.tickers)
	s.clock.mu.Unlock()
	for _, ticker := range tickers {
		// The second tick is received only once the first one's Renew has
		// returned, so the Session is renewed before the clock moves on.
		ticker.tick()
		ticker.tick()
	}
	s.store.Advance(testTTL * 2 / 3)
	return s.Sealer.Open(ctx, scope, sealed)
}

func TestResumeRenewsItsSessionWhileTheRunStateIsOpened(t *testing.T) {
	store, storeClock := newSpyStore()
	sealer := newSecretsSealer(t)
	var tokens []any
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Run(context.Background(), loadDefinition(t, sealedRunDefinition), startInput()); err == nil {
		t.Fatal("Run succeeded, want the vault's first call to fail it")
	}

	clock := &tickerClock{}
	slow := slowSealer{Sealer: sealer, store: storeClock, clock: clock}
	engine := sealedRunEngine(t, store, &tokens, WithSealer(slow), WithSessionTTL(testTTL), withSessionClock(clock))
	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want it to succeed past a Sealer slower than the ttl", result.Status, err)
	}
	if len(tokens) != 2 {
		t.Errorf("Handler called %d times, want 2: once by the run and once by its resume", len(tokens))
	}
	if ticker := clock.ticker(t); !ticker.stopped.Load() {
		t.Error("the resume's keepalive is still running after it returned")
	}
}

func TestAnInputTheRunStateCannotEncodeFailsTheStepBeforeItsHandlerRuns(t *testing.T) {
	def := loadDefinition(t, `
id: wf_inf
name: Inf
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: send
    use: component.mail.send@1
    with: { to: a, extra: .inf }
`)
	harness := newResumeHarness("")
	engine, _ := storeEngine(t, harness.handlers(), &boundaryStore{MemoryStore: NewMemoryStore(), at: -1})
	result, err := engine.Run(context.Background(), def, startInput())
	if err == nil {
		t.Fatalf("Run error = nil, status %v; want the step to fail", result.Status)
	}
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "send" || !strings.Contains(err.Error(), "cannot be recorded") {
		t.Errorf("Run error = %v, want a *StepError of send saying its input cannot be recorded", err)
	}
	if n := len(harness.calls); n != 0 {
		t.Errorf("Handler calls = %v, want none", harness.calls)
	}
}

func TestATryWhoseBackoffTheRunStateCannotEncodeFailsBeforeItsBodyRuns(t *testing.T) {
	def := loadDefinition(t, `
id: wf_try_inf
name: Try inf
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: guard
    use: core.try@1
    with: { attempts: 2, backoff_ms: .inf }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: ada }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: a }
`)
	harness := newResumeHarness("")
	engine, _ := storeEngine(t, harness.handlers(), &boundaryStore{MemoryStore: NewMemoryStore(), at: -1})
	result, err := engine.Run(context.Background(), def, startInput())
	if err == nil {
		t.Fatalf("Run error = nil, status %v; want the try to fail", result.Status)
	}
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "guard" || !strings.Contains(err.Error(), "cannot be recorded") {
		t.Errorf("Run error = %v, want a *StepError of guard saying its input cannot be recorded", err)
	}
	if len(harness.calls) != 0 {
		t.Errorf("Handler calls = %v, want neither the body nor the handler run", harness.calls)
	}
}

func TestAResumeWhoseFirstCommitIsRefusedLeavesTheRunToTheNext(t *testing.T) {
	def := loadDefinition(t, resumeDefinition)
	want, _ := reference(t, def)
	h := newResumeHarness("lookup")
	engine, store := interrupt(t, h, def)
	stored := loadStored(t, store, "run_1")

	refusal := errors.New("the database went away")
	store.mu.Lock()
	first := store.calls + 1
	store.refuse = func(n int) error {
		if n == first {
			return refusal
		}
		return nil
	}
	store.mu.Unlock()
	_, err := engine.Resume(context.Background(), "run_1")
	if !errors.Is(err, refusal) || !strings.Contains(err.Error(), "queue run") {
		t.Fatalf("Resume = %v, want the refused commit queueing the run", err)
	}
	if got := loadStored(t, store, "run_1"); got.Version != stored.Version {
		t.Fatalf("Run State at Version %d after the refused commit, want %d", got.Version, stored.Version)
	}

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("second Resume = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant\n%#v", result.Vars, want.Vars)
	}
}

// branchLoopDefinition runs a loop in the first Branch of a sequential fork
// and a Step in the second, so a run stopped in the second resumes with the
// first Branch, its loop's passes included, in the fork's progress.
const branchLoopDefinition = `
id: wf_branch_loop
name: Branch loop
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: Looped
        when: "{{true}}"
        steps:
          - id: each
            use: core.for_each@1
            with: { list: [a, b] }
            steps:
              - id: item
                use: component.mail.send@1
                with: { to: "{{steps.each.item}}" }
      - label: Last
        when: "{{true}}"
        steps:
          - id: last
            use: component.mail.send@1
            with: { to: last }
`

func TestResumeRestoresTheLoopPassesOfAFinishedBranchIntoTheRecord(t *testing.T) {
	def := loadDefinition(t, branchLoopDefinition)
	h := newResumeHarness("split.last")
	engine, _ := interrupt(t, h, def)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	passes := stepRun(t, result.Execution.Steps, "each").Iterations
	if len(passes) != 2 {
		t.Fatalf("restored loop lists %d passes, want the 2 it ran", len(passes))
	}
	for i, to := range []string{"a", "b"} {
		item := stepRun(t, passes[i].Steps, "item")
		if item.Status != hatua.StepSucceeded || !reflect.DeepEqual(item.ResolvedInput, map[string]any{"to": to}) ||
			!reflect.DeepEqual(item.Output, map[string]any{"sent": "to " + to}) {
			t.Errorf("pass %d's item = %+v, want succeeded with the input and output it had", i, item)
		}
	}
	if calls := h.calls; calls["split.each#0.item"] != 1 || calls["split.each#1.item"] != 1 {
		t.Errorf("handler calls by path = %v, want each pass's item called once", calls)
	}
}

// blockForkDefinition calls a Block holding a sequential fork, whose record is
// the call's one entry: the fork's Branches commit with no account of their
// own.
const blockForkDefinition = `
id: wf_block_fork
name: Block fork
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: trail, t: text, value: "" }
blocks:
  - id: pair
    name: Pair
    outputs:
      - { k: line, label: Line, t: text }
    vars:
      - { key: first, t: text, value: "" }
      - { key: second, t: text, value: "" }
    steps:
      - id: split
        use: core.fork@1
        concurrent: false
        branches:
          - label: First
            when: "{{true}}"
            steps:
              - id: one
                use: component.mail.send@1
                with: { to: one }
              - id: mark_one
                use: core.set_var@1
                with: { key: first, value: "|{{steps.one.sent}}" }
          - label: Second
            when: "{{true}}"
            steps:
              - id: two
                use: component.mail.send@1
                with: { to: two }
              - id: mark_two
                use: core.set_var@1
                with: { key: second, value: "|{{steps.two.sent}}" }
      - id: ret
        use: core.return@1
        with: { line: "{{var.first}}{{var.second}}" }
steps:
  - id: call
    use: block.pair
  - id: final
    use: core.set_var@1
    with: { key: trail, value: "{{steps.call.line}}" }
`

func TestResumeCarriesOnAForkInsideABlockCallFromTheBranchItStoppedIn(t *testing.T) {
	def := loadDefinition(t, blockForkDefinition)
	want, wantCalls := reference(t, def)
	if want.Vars["trail"] != "|to one|to two" {
		t.Fatalf("reference trail = %v, want both Branches' sends", want.Vars["trail"])
	}
	h := newResumeHarness("call.pair/split.pair/two")
	engine, store := interrupt(t, h, def)

	result, err := engine.Resume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(result.Vars, want.Vars) {
		t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
	}
	checkResumed(t, h, wantCalls)
	checkCommits(t, store, "run_1")
}

func TestResumeCarriesOnATrysAttemptStoredWithoutItsBudget(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - { id: try, use: component.mail.send@1, with: { to: attempt } }
      - { id: first, use: core.wait@1, with: { for: 1000 } }
      - { id: second, use: core.wait@1, with: { for: 1000 } }
      - { id: boom, use: core.fail@1, with: { message: broke } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handled } }`)
	storeRunState(t, p.store, loadDefinition(t, def), RunState{
		RunID: "run_attempt", Trigger: "start",
		Payload: startInput().Payload, Run: startInput().Run, Now: startInput().Now,
		Vars:  map[string]any{"x": "base", "items": []any{"a", "b"}},
		Tries: map[Path]TryState{"guard": {Attempt: 2}},
	})

	wantWaiting(t, p.resume("run_attempt"), map[string]hatua.StepStatus{"first": hatua.StepWaiting})
	p.clock.advance(time.Second)
	wantWaiting(t, p.resume("run_attempt"), map[string]hatua.StepStatus{"first": hatua.StepSucceeded, "second": hatua.StepWaiting})
	p.clock.advance(time.Second)
	result := p.resume("run_attempt")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"attempt", "handled"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v: the try's second attempt is its last", got, want)
	}
}

func TestResumeOfAConcurrentBranchWhoseTryHoldsOnlyItsBudgetIsRefusedOnlyOnceTheTryHasProgress(t *testing.T) {
	def := loadDefinition(t, concurrentDefinition(`
          - id: guard
            use: core.try@1
            steps:
              - { id: grow, use: core.set_var@1, with: { key: x, value: "{{var.x}}+" } }
              - { id: ping, use: component.mail.send@1, with: { to: "{{var.x}}" } }
            handler: [{ id: warn, use: component.mail.send@1, with: { to: warn } }]`))
	want, wantCalls := reference(t, def)
	if want.Status != StatusSucceeded {
		t.Fatalf("reference run = %s, %v; want succeeded", want.Status, want.Err)
	}
	cases := []struct {
		name    string
		try     TryState
		refused bool
	}{
		{"its budget", TryState{Attempts: 1, Input: map[string]any{}}, false},
		{"its first attempt", TryState{Attempt: 1, Attempts: 1, Input: map[string]any{}}, false},
		{"a later attempt", TryState{Attempt: 2, Attempts: 2, Input: map[string]any{}}, true},
		{"its handler", TryState{Attempts: 1, Input: map[string]any{}, Handling: true, Error: map[string]any{"message": "broke"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The second Branch has committed its first write, and the first
			// has entered its try and committed nothing beneath it.
			state := concurrentRunState([]int{0, 1}, map[Path]map[string]any{
				"lookup":       {"customer": "cust-Ada"},
				"split.mark_y": nil,
			})
			state.Run = startInput().Run
			state.Tries = map[Path]TryState{"split.guard": tc.try}
			store := NewMemoryStore()
			storeRunState(t, store, def, state)
			h := newResumeHarness("")
			engine, _ := storeEngine(t, h.handlers(), store)

			result, err := engine.Resume(context.Background(), "run_1")
			if tc.refused {
				var unresumable *UnresumableBranchError
				if !errors.As(err, &unresumable) || unresumable.Path != "split.guard" {
					t.Fatalf("Resume = %s, %v; want an *UnresumableBranchError at split.guard", result.Status, err)
				}
				return
			}
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
			}
			if !reflect.DeepEqual(result.Vars, want.Vars) {
				t.Errorf("resumed vars =\n%#v\nwant the uninterrupted run's\n%#v", result.Vars, want.Vars)
			}
			calls := maps.Clone(wantCalls)
			delete(calls, "lookup")
			if !reflect.DeepEqual(h.calls, calls) {
				t.Errorf("handler calls by path =\n%v\nwant\n%v", h.calls, calls)
			}
		})
	}
}

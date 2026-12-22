package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	hatua "hatua.dev/go"
)

// emissions keeps every copy of the record a run hands out.
type emissions struct {
	got []hatua.Execution
}

func (e *emissions) emit(x hatua.Execution) { e.got = append(e.got, x) }

// outlines is each emission's outline, in order.
func (e *emissions) outlines() []string {
	out := make([]string, 0, len(e.got))
	for _, x := range e.got {
		out = append(out, string(x.Status)+": "+outline(x.Steps))
	}
	return out
}

// tickingClock starts at 2026-01-02T03:04:05Z and moves one millisecond
// forward on every read, so every instant and duration a record holds is
// known.
func tickingClock() func() time.Time {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return func() time.Time {
		at = at.Add(time.Millisecond)
		return at
	}
}

// outline writes steps as `id=status`, separated by spaces, each loop's
// passes after it in brackets as `index=status(steps)`.
func outline(steps []hatua.StepRun) string {
	parts := make([]string, 0, len(steps))
	for _, step := range steps {
		part := step.ID + "=" + string(step.Status)
		if len(step.Iterations) > 0 {
			passes := make([]string, 0, len(step.Iterations))
			for _, pass := range step.Iterations {
				passes = append(passes, fmt.Sprintf("%d=%s(%s)", pass.Index, pass.Status, outline(pass.Steps)))
			}
			part += "[" + strings.Join(passes, " ") + "]"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

// stepRun is the entry for id in steps, failing the test when there is none.
func stepRun(t *testing.T, steps []hatua.StepRun, id string) hatua.StepRun {
	t.Helper()
	for _, step := range steps {
		if step.ID == id {
			return step
		}
	}
	t.Fatalf("no step %q in %s", id, outline(steps))
	return hatua.StepRun{}
}

// recordEngine is an engine over handlers, with opts after the Run Context.
func recordEngine(t *testing.T, handlers map[string]Handler, opts ...Option) *served {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), append([]Option{WithRunContext(engineContextKeys)}, opts...)...)
	return engine
}

// endEarlyDefinition looks the customer up and ends the run before notifying
// them.
const endEarlyDefinition = `
id: wf_end
name: End early
version: 4
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    with:
      name: "{{triggers.start.name}}"
  - id: decide
    use: core.fork@1
    concurrent: false
    branches:
      - label: Found
        when: "{{steps.lookup.customer == 'cust-Ada'}}"
        steps:
          - id: stop
            use: core.end@1
      - label: Otherwise
        when: "{{steps.lookup.customer != 'cust-Ada'}}"
        steps: []
  - id: notify
    use: component.mail.send@1
    with:
      to: "{{steps.lookup.customer}}"
`

func TestRecordMarksEachStateChangeAsTheRunProceeds(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit), WithClock(tickingClock()))

	result, err := engine.Run(context.Background(), loadDefinition(t, endEarlyDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{
		"running: lookup=pending decide=pending stop=pending notify=pending",
		"running: lookup=running decide=pending stop=pending notify=pending",
		"running: lookup=succeeded decide=pending stop=pending notify=pending",
		"running: lookup=succeeded decide=running stop=pending notify=pending",
		"running: lookup=succeeded decide=running stop=running notify=pending",
		"running: lookup=succeeded decide=running stop=succeeded notify=pending",
		"running: lookup=succeeded decide=succeeded stop=succeeded notify=pending",
		"succeeded: lookup=succeeded decide=succeeded stop=succeeded notify=skipped",
	}
	if got := seen.outlines(); !slices.Equal(got, want) {
		t.Fatalf("emissions =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	final := result.Execution
	if !reflect.DeepEqual(final, seen.got[len(seen.got)-1]) {
		t.Fatalf("Result.Execution = %#v, want the last emission", final)
	}
	if final.RunID != "run_1" || final.Workflow != (hatua.WorkflowRef{ID: "wf_end", Version: 4}) {
		t.Fatalf("run %q of %+v, want run_1 of wf_end version 4", final.RunID, final.Workflow)
	}
	if want := (hatua.TriggerFired{ID: "start", Payload: map[string]any{"name": "Ada"}}); final.Trigger == nil || !reflect.DeepEqual(*final.Trigger, want) {
		t.Fatalf("trigger = %+v, want %+v", final.Trigger, want)
	}
	if final.StartedAt != "2026-01-02T03:04:05.002Z" || final.FinishedAt != "2026-01-02T03:04:05.012Z" || final.DurationMS != 10 {
		t.Fatalf("started %s, finished %s, took %vms; want 05.002, 05.012 and 10ms", final.StartedAt, final.FinishedAt, final.DurationMS)
	}
	if running := seen.got[0]; running.FinishedAt != "" || running.DurationMS != 0 {
		t.Fatalf("a running record finished at %q after %vms, want neither", running.FinishedAt, running.DurationMS)
	}
	lookup := stepRun(t, final.Steps, "lookup")
	if lookup.DurationMS != 2 {
		t.Fatalf("lookup took %vms, want 2", lookup.DurationMS)
	}
	if want := map[string]any{"name": "Ada"}; !reflect.DeepEqual(lookup.ResolvedInput, want) {
		t.Fatalf("lookup resolved_input = %#v, want %#v", lookup.ResolvedInput, want)
	}
	if want := map[string]any{"customer": "cust-Ada"}; !reflect.DeepEqual(lookup.Output, want) {
		t.Fatalf("lookup output = %#v, want %#v", lookup.Output, want)
	}
	if notify := stepRun(t, final.Steps, "notify"); notify.DurationMS != 0 || notify.ResolvedInput != nil || notify.Error != nil {
		t.Fatalf("skipped notify = %+v, want no duration, input or error", notify)
	}
}

func TestRecordIsBuiltWithoutARecorder(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))

	result, err := engine.Run(context.Background(), loadDefinition(t, endEarlyDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := outline(result.Execution.Steps), "lookup=succeeded decide=succeeded stop=succeeded notify=skipped"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	if result.Execution.Status != hatua.RunSucceeded || result.Execution.StartedAt == "" || result.Execution.FinishedAt == "" {
		t.Fatalf("record = %+v, want a finished, succeeded run", result.Execution)
	}
}

func TestRecordCarriesTheOutcomeOfTheCoreEndThatStoppedTheRun(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit))
	def := loadDefinition(t, strings.Replace(endEarlyDefinition, `
          - id: stop
            use: core.end@1`, `
          - id: stop
            use: core.end@1
            with:
              outcome:
                - { key: customer, value: "{{steps.lookup.customer}}", type: text }
                - { key: found, value: "{{true}}", type: boolean }`, 1))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{"customer": "cust-Ada", "found": true}
	final := seen.got[len(seen.got)-1]
	if !reflect.DeepEqual(final.Outcome, want) || !reflect.DeepEqual(result.Execution.Outcome, want) {
		t.Fatalf("record outcome = %#v, returned %#v; want %#v", final.Outcome, result.Execution.Outcome, want)
	}
	if stop := stepRun(t, final.Steps, "stop"); !reflect.DeepEqual(stop.ResolvedInput, map[string]any{"outcome": want}) {
		t.Fatalf("stop resolved_input = %#v, want its outcome %#v", stop.ResolvedInput, want)
	}
	for i, x := range seen.got[:len(seen.got)-1] {
		if x.Outcome != nil {
			t.Fatalf("emission %d (%s) carries outcome %#v, want none before the run ends", i, x.Status, x.Outcome)
		}
	}
	result.Execution.Outcome["customer"] = "changed"
	if final.Outcome["customer"] != "cust-Ada" {
		t.Fatalf("an emitted outcome changed with the returned one: %#v", final.Outcome)
	}

	text, err := yaml.Marshal(final)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var read struct {
		Outcome map[string]any `yaml:"outcome"`
	}
	if err := yaml.Unmarshal(text, &read); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(read.Outcome, want) {
		t.Fatalf("record writes outcome %#v, want %#v", read.Outcome, want)
	}
}

func TestRecordCarriesNoOutcomeForACoreEndDeclaringNone(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))

	result, err := engine.Run(context.Background(), loadDefinition(t, endEarlyDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Execution.Outcome != nil {
		t.Fatalf("record outcome = %#v, want none", result.Execution.Outcome)
	}
	text, err := yaml.Marshal(result.Execution)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(text), "\noutcome:") {
		t.Fatalf("record writes an outcome:\n%s", text)
	}
}

func TestRecordMarksAFailedStepWithItsErrorAndCode(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, &typedTestError{kind: "unavailable"}
	}
	engine := recordEngine(t, handlers)

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err == nil {
		t.Fatal("Run succeeded, want lookup to fail it")
	}
	x := result.Execution
	if got, want := outline(x.Steps), "lookup=failed notify=skipped done=skipped"; x.Status != hatua.RunFailed || got != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, got, want)
	}
	lookup := stepRun(t, x.Steps, "lookup")
	if want := (hatua.RunError{Message: err.Error(), Code: "unavailable"}); lookup.Error == nil || !reflect.DeepEqual(*lookup.Error, want) {
		t.Fatalf("lookup error = %+v, want %+v", lookup.Error, want)
	}
	if lookup.Output != nil {
		t.Fatalf("failed lookup output = %#v, want none", lookup.Output)
	}
}

func TestRecordListsAnUntakenBranchAsSkipped(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))

	result, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), controlInput(true))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "lookup=succeeded split=succeeded mark=succeeded priority=succeeded standard=skipped after=succeeded"
	if got := outline(result.Execution.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	mark := stepRun(t, result.Execution.Steps, "mark")
	if want := map[string]any{"key": "route", "value": "priority for cust-Ada"}; !reflect.DeepEqual(mark.ResolvedInput, want) {
		t.Fatalf("mark resolved_input = %#v, want %#v", mark.ResolvedInput, want)
	}
}

func TestRecordSkipsAnUntakenBranchAsTheForkCompletes(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit))

	if _, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), controlInput(true)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	forkDone := "running: lookup=succeeded split=succeeded mark=succeeded priority=succeeded standard=skipped after=pending"
	if !slices.Contains(seen.outlines(), forkDone) {
		t.Fatalf("emissions =\n%s\nwant one with the fork completed and its untaken Branch skipped:\n%s", strings.Join(seen.outlines(), "\n"), forkDone)
	}
}

// eachMailDefinition mails, then looks up, each item of the trigger's list.
const eachMailDefinition = `
id: wf_each
name: Each
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: each
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: send
        use: component.mail.send@1
        with: { to: "{{steps.each.item}}" }
      - id: find
        use: component.crm.lookup@1
        with: { name: "{{steps.each.item}}" }
  - id: after
    use: component.mail.send@1
    with: { to: done }
`

func TestRecordGivesEachLoopPassItsOwnIteration(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if f["to"] == "b" {
			return nil, errors.New("mailbox b is full")
		}
		return send(ctx, f)
	}
	engine := recordEngine(t, handlers)
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a", "b", "c"}}

	result, err := engine.Run(context.Background(), loadDefinition(t, eachMailDefinition), in)
	if err == nil {
		t.Fatal("Run succeeded, want the second pass to fail it")
	}
	x := result.Execution
	want := "each=failed[0=succeeded(send=succeeded find=succeeded) 1=failed(send=failed find=skipped)] after=skipped"
	if got := outline(x.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	each := stepRun(t, x.Steps, "each")
	if want := map[string]any{"list": []any{"a", "b", "c"}}; !reflect.DeepEqual(each.ResolvedInput, want) {
		t.Fatalf("each resolved_input = %#v, want %#v", each.ResolvedInput, want)
	}
	first, second := each.Iterations[0], each.Iterations[1]
	if got := stepRun(t, first.Steps, "find").Output; !reflect.DeepEqual(got, map[string]any{"customer": "cust-a"}) {
		t.Fatalf("pass 0 find output = %#v, want cust-a", got)
	}
	if got := stepRun(t, second.Steps, "send").ResolvedInput; !reflect.DeepEqual(got, map[string]any{"to": "b"}) {
		t.Fatalf("pass 1 send resolved_input = %#v, want to b", got)
	}
	if second.Error == nil || !strings.Contains(second.Error.Message, "mailbox b is full") || second.Error.Code != ErrorTypeError {
		t.Fatalf("pass 1 error = %+v, want the send's failure", second.Error)
	}
	if each.Error == nil || !reflect.DeepEqual(each.Error, second.Error) {
		t.Fatalf("each error = %+v, want the failing pass's %+v", each.Error, second.Error)
	}
}

func TestRecordEmitsEachLoopPassAsItStartsAndEnds(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if f["to"] == "b" {
			return nil, errors.New("mailbox b is full")
		}
		return send(ctx, f)
	}
	seen := &emissions{}
	engine := recordEngine(t, handlers, WithRecorder(seen.emit))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a", "b"}}

	if _, err := engine.Run(context.Background(), loadDefinition(t, eachMailDefinition), in); err == nil {
		t.Fatal("Run succeeded, want the second pass to fail it")
	}
	first := "0=succeeded(send=succeeded find=succeeded)"
	want := []string{
		"running: each=pending after=pending",
		"running: each=running after=pending",
		"running: each=running[0=running(send=pending find=pending)] after=pending",
		"running: each=running[0=running(send=running find=pending)] after=pending",
		"running: each=running[0=running(send=succeeded find=pending)] after=pending",
		"running: each=running[0=running(send=succeeded find=running)] after=pending",
		"running: each=running[0=running(send=succeeded find=succeeded)] after=pending",
		"running: each=running[" + first + "] after=pending",
		"running: each=running[" + first + " 1=running(send=pending find=pending)] after=pending",
		"running: each=running[" + first + " 1=running(send=running find=pending)] after=pending",
		"running: each=running[" + first + " 1=running(send=failed find=pending)] after=pending",
		"running: each=running[" + first + " 1=failed(send=failed find=skipped)] after=pending",
		"running: each=failed[" + first + " 1=failed(send=failed find=skipped)] after=pending",
		"failed: each=failed[" + first + " 1=failed(send=failed find=skipped)] after=skipped",
	}
	if got := seen.outlines(); !slices.Equal(got, want) {
		t.Fatalf("emissions =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRecordMarksARepeatPastItsCeiling(t *testing.T) {
	engine := loopEngine(t, &recorder{}, WithRepeatCeiling(2))

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{var.count >= 10}}")), startInput())
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) {
		t.Fatalf("err = %v, want a *RepeatCeilingError", err)
	}
	x := result.Execution
	want := "loop=failed[0=succeeded(bump=succeeded send=succeeded) 1=succeeded(bump=succeeded send=succeeded)] after=skipped"
	if got := outline(x.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	loop := stepRun(t, x.Steps, "loop")
	if loop.Error == nil || loop.Error.Code != ErrorCodeRepeatCeiling || loop.Error.Message != err.Error() {
		t.Fatalf("loop error = %+v, want code %q and the ceiling's text", loop.Error, ErrorCodeRepeatCeiling)
	}
	for i, pass := range loop.Iterations {
		bump := stepRun(t, pass.Steps, "bump")
		if want := map[string]any{"key": "count", "value": float64(i + 1)}; !reflect.DeepEqual(bump.ResolvedInput, want) {
			t.Fatalf("pass %d bump resolved_input = %#v, want %#v", i, bump.ResolvedInput, want)
		}
	}
}

func TestRecordMarksAPanickedLoopBodyFailedAtEveryLevel(t *testing.T) {
	loops := map[string]struct {
		definition, want string
	}{
		"repeat": {
			repeatDefinition("{{var.count >= 10}}"),
			"loop=failed[0=failed(bump=succeeded send=failed)] after=skipped",
		},
		"for_each": {
			eachMailDefinition,
			"each=failed[0=failed(send=failed find=skipped)] after=skipped",
		},
	}
	for name, tc := range loops {
		t.Run(name, func(t *testing.T) {
			handlers := standardHandlers(&recorder{})
			handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
				panic("boom")
			}
			seen := &emissions{}
			engine := recordEngine(t, handlers, WithRecorder(seen.emit))
			in := startInput()
			in.Payload = map[string]any{"items": []any{"a"}}

			if recovered(func() { engine.walkRun(context.Background(), loadDefinition(t, tc.definition), in) }) == nil {
				t.Fatal("Run returned, want the Handler's panic to unwind it")
			}
			if len(seen.got) == 0 {
				t.Fatal("no record emitted")
			}
			x := seen.got[len(seen.got)-1]
			if x.Status != hatua.RunFailed {
				t.Fatalf("status = %s, want failed", x.Status)
			}
			if got := outline(x.Steps); got != tc.want {
				t.Fatalf("steps = %s, want %s", got, tc.want)
			}
		})
	}
}

const nestedEachDefinition = `
id: wf_nested
name: Nested
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: outer
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: inner
        use: core.for_each@1
        with: { list: "{{triggers.start.items}}" }
        steps:
          - id: send
            use: component.mail.send@1
            with: { to: "{{steps.inner.item}}" }
`

// panicOnce is a recorder that keeps every record and panics on the first one
// whose outline contains marker.
func panicOnce(seen *emissions, marker string) func(hatua.Execution) {
	fired := false
	return func(x hatua.Execution) {
		seen.emit(x)
		if !fired && strings.Contains(outline(x.Steps), marker) {
			fired = true
			panic("recorder boom")
		}
	}
}

func TestRecordEndsALoopWhoseRecorderPanicsOnItsFirstSnapshotOfAnIteration(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(panicOnce(seen, "[0=running")))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a"}}

	if recovered(func() { engine.walkRun(context.Background(), loadDefinition(t, eachMailDefinition), in) }) == nil {
		t.Fatal("Run returned, want the recorder's panic to unwind it")
	}
	x := seen.got[len(seen.got)-1]
	want := "each=failed[0=failed(send=skipped find=skipped)] after=skipped"
	if x.Status != hatua.RunFailed || outline(x.Steps) != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, outline(x.Steps), want)
	}
}

func TestRecordKeepsAPassClosedWhenTheClockPanicsEndingIt(t *testing.T) {
	seen := &emissions{}
	tick := tickingClock()
	fired := false
	// The first clock read after the pass's last Step has succeeded is the one
	// endPass makes.
	clock := func() time.Time {
		if n := len(seen.got); !fired && n > 0 && strings.Contains(outline(seen.got[n-1].Steps), "[0=running(send=succeeded find=succeeded)]") {
			fired = true
			panic("clock boom")
		}
		return tick()
	}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit), WithClock(clock))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a"}}

	if recovered(func() { engine.walkRun(context.Background(), loadDefinition(t, eachMailDefinition), in) }) == nil {
		t.Fatal("Run returned, want the clock's panic to unwind it")
	}
	x := seen.got[len(seen.got)-1]
	if x.Status != hatua.RunFailed {
		t.Fatalf("status = %s, want failed", x.Status)
	}
	if got := outline(x.Steps); strings.Contains(got, "running") {
		t.Fatalf("steps = %s, want no Step left running", got)
	}
}

func TestRecordKeepsTheEnclosingPassWhenTheRecorderPanicsClosingAnInnerOne(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(panicOnce(seen, "inner=running[0=succeeded")))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a"}}

	if recovered(func() { engine.walkRun(context.Background(), loadDefinition(t, nestedEachDefinition), in) }) == nil {
		t.Fatal("Run returned, want the recorder's panic to unwind it")
	}
	x := seen.got[len(seen.got)-1]
	want := "outer=failed[0=failed(inner=failed[0=succeeded(send=succeeded)])]"
	if x.Status != hatua.RunFailed || outline(x.Steps) != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, outline(x.Steps), want)
	}
}

// recordTryDefinition retries lookup and notify up to attempts times, mailing
// a warning from its handler once they run out.
func recordTryDefinition(attempts int) string {
	return fmt.Sprintf(`
id: wf_try
name: Try
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: guard
    use: core.try@1
    with: { attempts: %d }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
      - id: notify
        use: component.mail.send@1
        with: { to: "{{steps.lookup.customer}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.step}}" }
  - id: after
    use: component.mail.send@1
    with: { to: done }
`, attempts)
}

func TestRecordHoldsTheAttemptOfATryThatRanLast(t *testing.T) {
	seen := &emissions{}
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")), WithRecorder(seen.emit))

	result, err := engine.Run(context.Background(), loadDefinition(t, recordTryDefinition(3)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "guard=succeeded lookup=succeeded notify=succeeded warn=skipped after=succeeded"
	if got := outline(result.Execution.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	if lookup := stepRun(t, result.Execution.Steps, "lookup"); lookup.Error != nil {
		t.Fatalf("lookup error = %+v, want the last attempt's, none", lookup.Error)
	}
	failedFirst := slices.Contains(seen.outlines(),
		"running: guard=running lookup=failed notify=pending warn=pending after=pending")
	if !failedFirst {
		t.Fatalf("emissions =\n%s\nwant one showing the first attempt's failure", strings.Join(seen.outlines(), "\n"))
	}
}

func TestRecordShowsATryHandingOverToItsHandler(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy"), errors.New("still busy")))

	result, err := engine.Run(context.Background(), loadDefinition(t, recordTryDefinition(2)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "guard=succeeded lookup=failed notify=skipped warn=succeeded after=succeeded"
	if got := outline(result.Execution.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	if lookup.Error == nil || !strings.Contains(lookup.Error.Message, "still busy") {
		t.Fatalf("lookup error = %+v, want the last attempt's", lookup.Error)
	}
	guard := stepRun(t, result.Execution.Steps, "guard")
	if guard.Error != nil {
		t.Fatalf("guard error = %+v, want none: its handler handled the failure", guard.Error)
	}
	if want := map[string]any{"attempts": 2.0}; !reflect.DeepEqual(guard.ResolvedInput, want) {
		t.Fatalf("guard resolved_input = %#v, want %#v", guard.ResolvedInput, want)
	}
}

// tryLoopDefinition retries a body whose for_each runs a pass per item before
// lookup, the Step that fails.
const tryLoopDefinition = `
id: wf_try_loop
name: Try a loop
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
      - id: each
        use: core.for_each@1
        with: { list: "{{triggers.start.items}}" }
        steps:
          - id: send
            use: component.mail.send@1
            with: { to: "{{steps.each.item}}" }
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.step}}" }
`

func TestRecordHoldsOnlyTheLastAttemptsPassesOfALoopInATry(t *testing.T) {
	seen := &emissions{}
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")), WithRecorder(seen.emit))
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": []any{"a", "b"}}

	result, err := engine.Run(context.Background(), loadDefinition(t, tryLoopDefinition), in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := sentTo(rec); !slices.Equal(got, []string{"a", "b", "a", "b"}) {
		t.Fatalf("mail.send calls = %v, want both passes in each of two attempts", got)
	}
	failedFirst := slices.Contains(seen.outlines(),
		"running: guard=running each=succeeded[0=succeeded(send=succeeded) 1=succeeded(send=succeeded)] lookup=failed warn=pending")
	if !failedFirst {
		t.Fatalf("emissions =\n%s\nwant one showing the first attempt's passes and failure", strings.Join(seen.outlines(), "\n"))
	}
	want := "guard=succeeded each=succeeded[0=succeeded(send=succeeded) 1=succeeded(send=succeeded)] lookup=succeeded warn=skipped"
	if got := outline(result.Execution.Steps); got != want {
		t.Fatalf("steps = %s, want %s: the loop holds the last attempt's passes and no others", got, want)
	}
}

// tryLoopUnreachedDefinition retries a body whose for_each sits between two
// lookups, so an attempt can fail before it reaches the loop.
const tryLoopUnreachedDefinition = `
id: wf_try_loop_unreached
name: Try a loop it does not reach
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
      - id: first
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
      - id: each
        use: core.for_each@1
        with: { list: "{{triggers.start.items}}" }
        steps:
          - id: send
            use: component.mail.send@1
            with: { to: "{{steps.each.item}}" }
      - id: second
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.step}}" }
`

func TestRecordDropsTheLoopPassesOfAnAttemptThatIsNotTheLast(t *testing.T) {
	rec := &recorder{}
	var mu sync.Mutex
	calls := 0
	// The first lookup of the first attempt succeeds and every later one
	// fails: the first attempt runs the loop and fails after it, the second
	// fails before reaching it.
	lookup := func(_ context.Context, f map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls > 1 {
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
	}
	engine := tryEngine(t, rec, lookup)
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": []any{"a", "b"}}

	result, err := engine.Run(context.Background(), loadDefinition(t, tryLoopUnreachedDefinition), in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := sentTo(rec); !slices.Equal(got, []string{"a", "b", "first"}) {
		t.Fatalf("mail.send calls = %v, want the first attempt's passes then the handler", got)
	}
	want := "guard=succeeded first=failed each=skipped second=skipped warn=succeeded"
	if got := outline(result.Execution.Steps); got != want {
		t.Fatalf("steps = %s, want %s: the loop the last attempt never reached holds no passes", got, want)
	}
}

// vaultManifest declares a component with a secret field beside a plain one.
const vaultManifest = `
components:
  - kind: component
    use: component.vault.call@1
    name: Call the vault
    fields:
      - { k: url, label: URL, kind: text, req: true }
      - { k: token, label: Token, kind: secret, req: true }
      - { k: extra, label: Extra, kind: secret }
      - { k: unset, label: Unset, kind: secret }
    outputs:
      - { k: ok, label: OK, t: bool }
`

// vaultDefinition calls the vault at the root and in each pass of a loop.
const vaultDefinition = `
id: wf_vault
name: Vault
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: call
    use: component.vault.call@1
    with:
      url: "https://vault.example/{{triggers.start.name}}"
      token: s3cr3t-token
      extra: { nested: s3cr3t-nested }
  - id: each
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: again
        use: component.vault.call@1
        with:
          url: "{{steps.each.item}}"
          token: s3cr3t-token
`

func TestRecordNeverHoldsTheValueOfASecretField(t *testing.T) {
	manifests := loadEngineManifests(t)
	vault, err := hatua.LoadManifests([]byte(vaultManifest))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	var mu sync.Mutex
	var received []map[string]any
	reg := NewRegistry()
	err = reg.Register("component.vault.call@1", func(_ context.Context, f map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, f)
		return map[string]any{"ok": true}, nil
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	seen := &emissions{}
	engine := newServed(t, reg, append(manifests, vault...), NewMemoryStore(), WithRunContext(engineContextKeys), WithSealer(newSecretsSealer(t)), WithRecorder(seen.emit))
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": []any{"https://vault.example/b"}}

	def := loadDefinition(t, vaultDefinition)
	result, err := engine.Run(context.Background(), def, in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(received) != 2 || received[0]["token"] != "s3cr3t-token" || received[1]["token"] != "s3cr3t-token" {
		t.Fatalf("Handler received %#v, want the real token on both calls", received)
	}
	if want := map[string]any{"nested": "s3cr3t-nested"}; !reflect.DeepEqual(received[0]["extra"], want) {
		t.Fatalf("Handler received extra = %#v, want %#v", received[0]["extra"], want)
	}

	call := stepRun(t, result.Execution.Steps, "call")
	want := map[string]any{"url": "https://vault.example/Ada", "token": SecretPlaceholder, "extra": SecretPlaceholder}
	if !reflect.DeepEqual(call.ResolvedInput, want) {
		t.Fatalf("call resolved_input = %#v, want %#v", call.ResolvedInput, want)
	}
	again := stepRun(t, stepRun(t, result.Execution.Steps, "each").Iterations[0].Steps, "again")
	want = map[string]any{"url": "https://vault.example/b", "token": SecretPlaceholder}
	if !reflect.DeepEqual(again.ResolvedInput, want) {
		t.Fatalf("again resolved_input = %#v, want %#v", again.ResolvedInput, want)
	}

	for i, x := range append(seen.got, result.Execution) {
		text, err := yaml.Marshal(x)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(text), "s3cr3t") {
			t.Fatalf("record %d holds a secret:\n%s", i, text)
		}
	}
}

func TestMaskedReplacesTheWholeValueOfASecretFieldOfAnyShape(t *testing.T) {
	manifest := hatua.Manifest{Fields: []hatua.Field{
		{Kind: "text", K: "url"},
		{Kind: "secret", K: "token"},
		{Kind: "secret", K: "object"},
		{Kind: "secret", K: "list"},
		{Kind: "secret", K: "unset"},
	}}
	resolved := map[string]any{
		"url":    "https://vault.example/Ada",
		"token":  "s3cr3t-token",
		"object": map[string]any{"nested": "s3cr3t-nested"},
		"list":   []any{"s3cr3t-item", map[string]any{"deep": "s3cr3t-deep"}},
	}

	got := masked(resolved, manifest)

	want := map[string]any{
		"url":    "https://vault.example/Ada",
		"token":  SecretPlaceholder,
		"object": SecretPlaceholder,
		"list":   SecretPlaceholder,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("masked = %#v, want %#v", got, want)
	}
	if resolved["token"] != "s3cr3t-token" {
		t.Errorf("masked changed its input: token = %#v", resolved["token"])
	}
}

func TestTheRunStateKeepsEveryAccountWithItsSecretFieldsMasked(t *testing.T) {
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
	store, _ := newSpyStore()
	sealer := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	engine := newServed(t, reg, append(loadEngineManifests(t), vault...), store, WithRunContext(engineContextKeys), WithSealer(sealer))
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": []any{"https://vault.example/b", "https://vault.example/c"}}
	def := loadDefinition(t, vaultDefinition)
	if _, err := engine.Run(context.Background(), def, in); err != nil {
		t.Fatalf("Run: %v", err)
	}

	commits := store.accepted()
	masked := map[string]any{"url": "https://vault.example/Ada", "token": SecretPlaceholder, "extra": SecretPlaceholder}
	if got := commits[len(commits)-1].state.Records["call"][0].Input; !reflect.DeepEqual(got, masked) {
		t.Errorf("stored account of call resolved %#v, want %#v", got, masked)
	}
	each := commits[len(commits)-1].state.Records["each"]
	if len(each) != 1 || len(each[0].Passes) != 2 || len(each[0].Passes[0].Steps) != 0 || len(each[0].Passes[1].Steps) != 0 {
		t.Fatalf("stored account of each = %+v, want both its passes without body accounts", each)
	}
	// The definition holds the token sealed, and nothing the run resolved
	// from it keeps it.
	for i, c := range commits {
		text, err := json.Marshal(c.state)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(text), "s3cr3t") {
			t.Fatalf("commit %d stores a secret:\n%s", i, text)
		}
	}
}

// greetBlock is a Block that mails its param and returns what was sent.
const greetBlock = `
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: line, label: Line, t: text }
    steps:
      - id: send
        use: component.mail.send@1
        with: { to: "{{params.who}}" }
      - id: ret
        use: core.return@1
        with: { line: "{{steps.send.sent}}" }`

func TestRecordListsABlockCallAsOneStep(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, blockDefinition(greetBlock, `
  - id: hello
    use: block.greet
    with: { who: "{{triggers.start.name}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "{{steps.hello.line}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := outline(result.Execution.Steps), "hello=succeeded after=succeeded"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	hello := stepRun(t, result.Execution.Steps, "hello")
	if want := map[string]any{"who": "Ada"}; !reflect.DeepEqual(hello.ResolvedInput, want) {
		t.Fatalf("hello resolved_input = %#v, want %#v", hello.ResolvedInput, want)
	}
	if want := map[string]any{"line": "to Ada"}; !reflect.DeepEqual(hello.Output, want) {
		t.Fatalf("hello output = %#v, want %#v", hello.Output, want)
	}
}

func TestRecordNamesTheStepInsideABlockThatFailedTheCall(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("mail is down")
	}
	engine := recordEngine(t, handlers)
	def := loadDefinition(t, blockDefinition(greetBlock, `
  - id: hello
    use: block.greet
    with: { who: "{{triggers.start.name}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err == nil {
		t.Fatal("Run succeeded, want the Block's send to fail it")
	}
	if got, want := outline(result.Execution.Steps), "hello=failed"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	hello := stepRun(t, result.Execution.Steps, "hello")
	if hello.Error == nil || !strings.Contains(hello.Error.Message, fmt.Sprintf("%q", hatua.StepKey("greet", "send"))) {
		t.Fatalf("hello error = %+v, want it to name greet/send", hello.Error)
	}
}

func TestRecordMarksTheStepACancelledRunInterruptedFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		return nil, ctx.Err()
	}
	engine := recordEngine(t, handlers)

	result, _ := engine.walkRun(ctx, loadDefinition(t, controlFlowDefinition), controlInput(true))
	if result.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", result.Status)
	}
	x := result.Execution
	want := "lookup=failed split=skipped mark=skipped priority=skipped standard=skipped after=skipped"
	if got := outline(x.Steps); x.Status != hatua.RunFailed || got != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, got, want)
	}
	if lookup := stepRun(t, x.Steps, "lookup"); lookup.Error == nil || lookup.Error.Code != ErrorCodeCancelled {
		t.Fatalf("lookup error = %+v, want code %q", lookup.Error, ErrorCodeCancelled)
	}
}

func TestRecordMarksTheStepACancelledRunStoppedBeforeFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		cancel()
		return map[string]any{"customer": "cust-Ada"}, nil
	}
	seen := &emissions{}
	engine := recordEngine(t, handlers, WithRecorder(seen.emit))

	result, _ := engine.walkRun(ctx, loadDefinition(t, controlFlowDefinition), controlInput(true))
	if result.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", result.Status)
	}
	x := result.Execution
	want := "lookup=succeeded split=failed mark=skipped priority=skipped standard=skipped after=skipped"
	if got := outline(x.Steps); x.Status != hatua.RunFailed || got != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, got, want)
	}
	emitted := seen.outlines()
	stoppedBefore := "running: lookup=succeeded split=failed mark=pending priority=pending standard=pending after=pending"
	if len(emitted) < 2 || emitted[len(emitted)-2] != stoppedBefore {
		t.Fatalf("emissions =\n%s\nwant the one before the run ends to be\n%s", strings.Join(emitted, "\n"), stoppedBefore)
	}
	split := stepRun(t, x.Steps, "split")
	if split.Error == nil || split.Error.Code != ErrorCodeCancelled || split.DurationMS != 0 {
		t.Fatalf("split = %+v, want failed as cancelled without having run", split)
	}
}

func TestRecordMarksTheContainersAroundACancelledStepFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		cancel()
		return map[string]any{"customer": "cust-Ada"}, nil
	}
	engine := recordEngine(t, handlers)
	def := loadDefinition(t, `
id: wf_nested_cancel
name: Nested cancel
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
      - when: "{{true}}"
        steps:
          - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
          - { id: notify, use: component.mail.send@1, with: { to: Ada } }
      - when: "{{false}}"
        steps:
          - { id: other, use: component.mail.send@1, with: { to: nobody } }
`)

	result, err := engine.walkRun(ctx, def, startInput())
	if result.Status != StatusCancelled {
		t.Fatalf("result = %+v, err = %v; want the run cancelled", result, err)
	}
	x := result.Execution
	if got, want := outline(x.Steps), "split=failed lookup=succeeded notify=failed other=skipped"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	for _, id := range []string{"split", "notify"} {
		if step := stepRun(t, x.Steps, id); step.Error == nil || step.Error.Code != ErrorCodeCancelled {
			t.Fatalf("%s error = %+v, want code %q", id, step.Error, ErrorCodeCancelled)
		}
	}
}

func TestRecordCopiesItHandsOutAreNotChangedByTheRun(t *testing.T) {
	type kept struct {
		copy hatua.Execution
		then []byte
	}
	var handed []kept
	emit := func(x hatua.Execution) {
		data, err := yaml.Marshal(x)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		handed = append(handed, kept{copy: x, then: data})
	}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(emit))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a", "b"}}

	if _, err := engine.Run(context.Background(), loadDefinition(t, eachMailDefinition), in); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(handed) < 2 {
		t.Fatalf("%d emissions, want the run's every change", len(handed))
	}
	for i, k := range handed {
		now, err := yaml.Marshal(k.copy)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(now) != string(k.then) {
			t.Fatalf("emission %d changed after it was handed out:\nthen\n%s\nnow\n%s", i, k.then, now)
		}
	}
}

func TestRecordIsNotChangedByAHostEditingItsCopy(t *testing.T) {
	emit := func(x hatua.Execution) {
		x.Trigger.Payload["items"] = "scribbled"
		for i := range x.Steps {
			x.Steps[i].Status = hatua.StepSkipped
			if input, ok := x.Steps[i].ResolvedInput.(map[string]any); ok {
				input["list"] = "scribbled"
			}
			for j := range x.Steps[i].Iterations {
				x.Steps[i].Iterations[j].Steps[0].Output = "scribbled"
			}
		}
	}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(emit))
	in := startInput()
	in.Payload = map[string]any{"items": []any{"a", "b"}}

	result, err := engine.Run(context.Background(), loadDefinition(t, eachMailDefinition), in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	x := result.Execution
	want := "each=succeeded[0=succeeded(send=succeeded find=succeeded) 1=succeeded(send=succeeded find=succeeded)] after=succeeded"
	if got := outline(x.Steps); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	each := stepRun(t, x.Steps, "each")
	if want := map[string]any{"list": []any{"a", "b"}}; !reflect.DeepEqual(each.ResolvedInput, want) {
		t.Fatalf("each resolved_input = %#v, want %#v", each.ResolvedInput, want)
	}
	if want := map[string]any{"sent": "to b"}; !reflect.DeepEqual(each.Iterations[1].Steps[0].Output, want) {
		t.Fatalf("pass 1 send output = %#v, want %#v", each.Iterations[1].Steps[0].Output, want)
	}
	if want := map[string]any{"items": []any{"a", "b"}}; !reflect.DeepEqual(x.Trigger.Payload, want) {
		t.Fatalf("payload = %#v, want %#v", x.Trigger.Payload, want)
	}
	if want := []any{"a", "b"}; !reflect.DeepEqual(in.Payload["items"], want) {
		t.Fatalf("RunInput payload = %#v, want it untouched", in.Payload)
	}
}

// bag is a named map type: a value of it in a Handler's output is copied
// through reflection rather than as a map[string]any.
type bag map[string]any

// typedOutput is what a Handler returns that holds a container of every kind
// the record copies, nested, typed and nil.
func typedOutput() map[string]any {
	return map[string]any{
		"customer": "cust-Ada",
		"nested":   map[string]any{"list": []any{"a", map[string]any{"deep": "b"}}},
		"tags":     []string{"x", "y"},
		"scores":   map[string]int{"x": 1},
		"rows":     []map[string]any{{"k": "v"}},
		"bag":      bag{"none": nil, "list": []any{"z"}},
		"noTags":   []string(nil),
		"noScores": map[string]int(nil),
		"count":    3,
	}
}

// typedOutputWant is typedOutput as the record holds it: numbers normalised,
// every container of the same type and contents.
func typedOutputWant() map[string]any {
	out := typedOutput()
	out["count"] = 3.0
	return out
}

// scribble overwrites, in place, every container typedOutput holds.
func scribble(output map[string]any) {
	output["customer"] = "scribbled"
	nested := output["nested"].(map[string]any)
	nested["list"].([]any)[0] = "scribbled"
	nested["list"].([]any)[1].(map[string]any)["deep"] = "scribbled"
	output["tags"].([]string)[0] = "scribbled"
	output["scores"].(map[string]int)["x"] = 99
	output["rows"].([]map[string]any)[0]["k"] = "scribbled"
	b := output["bag"].(bag)
	b["none"] = "scribbled"
	b["list"].([]any)[0] = "scribbled"
}

func TestRecordHoldsADeepCopyOfAHandlersOutput(t *testing.T) {
	var returned map[string]any
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		returned = typedOutput()
		return returned, nil
	}
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		scribble(returned)
		return send(ctx, f)
	}
	engine := recordEngine(t, handlers)

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if returned["customer"] != "scribbled" {
		t.Fatalf("the Handler's own output = %#v, want it scribbled by the later Step", returned)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	if want := typedOutputWant(); !reflect.DeepEqual(lookup.Output, want) {
		t.Fatalf("lookup output = %#v, want %#v as the Handler returned it", lookup.Output, want)
	}
	output := lookup.Output.(map[string]any)
	if output["noTags"].([]string) != nil || output["noScores"].(map[string]int) != nil {
		t.Fatalf("nil containers recorded as %#v and %#v, want them nil", output["noTags"], output["noScores"])
	}
	if b := output["bag"].(bag); b["none"] != nil {
		t.Fatalf("bag none = %#v, want nil", b["none"])
	}
}

func TestRecordIsNotChangedByAHostEditingTypedValuesInItsCopy(t *testing.T) {
	emit := func(x hatua.Execution) {
		for _, step := range x.Steps {
			if output, ok := step.Output.(map[string]any); ok && step.ID == "lookup" {
				scribble(output)
			}
		}
	}
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return typedOutput(), nil
	}
	engine := recordEngine(t, handlers, WithRecorder(emit))

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	if want := typedOutputWant(); !reflect.DeepEqual(lookup.Output, want) {
		t.Fatalf("lookup output = %#v, want %#v", lookup.Output, want)
	}
}

func TestRecordHoldsNoPayloadForARunFiredWithout(t *testing.T) {
	seen := &emissions{}
	engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit))
	def := loadDefinition(t, `
id: wf_bare
name: Bare
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - { id: send, use: component.mail.send@1, with: { to: Ada } }
`)
	in := startInput()
	in.Payload = nil

	result, err := engine.Run(context.Background(), def, in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for i, x := range append(seen.got, result.Execution) {
		if x.Trigger == nil || x.Trigger.ID != "start" || x.Trigger.Payload != nil {
			t.Fatalf("record %d trigger = %+v, want start with no payload", i, x.Trigger)
		}
	}
}

func TestRecordListsOnlyTheCallWhenARunIsCancelledInsideABlock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		cancel()
		return send(ctx, f)
	}
	seen := &emissions{}
	engine := recordEngine(t, handlers, WithRecorder(seen.emit))
	def := loadDefinition(t, blockDefinition(greetBlock, `
  - id: hello
    use: block.greet
    with: { who: "{{triggers.start.name}}" }
  - id: after
    use: component.crm.lookup@1
    with: { name: Ada }`))

	result, _ := engine.walkRun(ctx, def, startInput())
	if result.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", result.Status)
	}
	x := result.Execution
	if got, want := outline(x.Steps), "hello=failed after=skipped"; x.Status != hatua.RunFailed || got != want {
		t.Fatalf("record = %s: %s, want failed: %s", x.Status, got, want)
	}
	hello := stepRun(t, x.Steps, "hello")
	if hello.Error == nil || hello.Error.Code != ErrorCodeCancelled || !strings.Contains(hello.Error.Message, fmt.Sprintf("%q", hatua.StepKey("greet", "ret"))) {
		t.Fatalf("hello error = %+v, want code %q naming greet/ret", hello.Error, ErrorCodeCancelled)
	}
	for i, got := range seen.outlines() {
		if strings.Contains(got, "send=") || strings.Contains(got, "ret=") {
			t.Fatalf("emission %d = %s, want the Block's Steps never listed", i, got)
		}
	}
}

// hostCause is the text a Host cancels a run with. It may name anything the
// Host knows, so none of it belongs in the record.
const hostCause = "shutdown: lost connection to db.example.invalid:5432 as user svc-placeholder"

// cancelCauseDefinition reaches a Host Step, and a `core.try` waiting to retry
// one, inside a fork inside a loop, so a cancellation is recorded at every
// depth the record nests.
const cancelCauseDefinition = `
id: wf_cancel_cause
name: Cancel cause
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: loop
    use: core.repeat@1
    until: "{{true}}"
    steps:
      - id: split
        use: core.fork@1
        concurrent: false
        branches:
          - when: "{{true}}"
            steps:
              - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
              - id: guard
                use: core.try@1
                with: { attempts: 2, backoff_ms: 3600000 }
                steps:
                  - { id: notify, use: component.mail.send@1, with: { to: Ada } }
                handler:
                  - { id: warn, use: component.mail.send@1, with: { to: ops } }
          - when: "{{false}}"
            steps:
              - { id: other, use: component.mail.send@1, with: { to: nobody } }
`

// recordedErrors is every RunError in steps, at any depth, the iterations of
// each loop included.
func recordedErrors(steps []hatua.StepRun) []hatua.RunError {
	var out []hatua.RunError
	for _, step := range steps {
		if step.Error != nil {
			out = append(out, *step.Error)
		}
		for _, pass := range step.Iterations {
			if pass.Error != nil {
				out = append(out, *pass.Error)
			}
			out = append(out, recordedErrors(pass.Steps)...)
		}
	}
	return out
}

// checkNoCauseRecorded fails the test when any of records names hostCause or
// records a cancellation with anything but a fixed message, and when none of
// them records the cancellation want.
func checkNoCauseRecorded(t *testing.T, records []hatua.Execution, want string) {
	t.Helper()
	found := false
	for i, x := range records {
		data, err := yaml.Marshal(x)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(data), "db.example.invalid") {
			t.Fatalf("record %d carries the cancel cause:\n%s", i, data)
		}
		errs := recordedErrors(x.Steps)
		if x.Error != nil {
			errs = append(errs, *x.Error)
		}
		for _, runErr := range errs {
			if runErr.Code == ErrorCodeCancelled && !strings.HasPrefix(runErr.Message, "the run") {
				t.Fatalf("record %d error = %+v, want a fixed cancellation", i, runErr)
			}
			found = found || runErr.Message == want
		}
	}
	if !found {
		t.Fatalf("no record names %q", want)
	}
}

func TestTheRecordOfACancelledRunCarriesNoneOfTheCancelCause(t *testing.T) {
	cause := errors.New(hostCause)
	for _, tc := range []struct {
		name string
		// lookup and send are the Handlers' work, given the run's cancel; arm
		// makes the next record emitted cancel the run.
		lookup func(ctx context.Context, cancel context.CancelCauseFunc) (map[string]any, error)
		send   func(arm func()) (map[string]any, error)
		want   string
	}{
		{
			name: "while a step ran",
			lookup: func(_ context.Context, cancel context.CancelCauseFunc) (map[string]any, error) {
				cancel(cause)
				return nil, errors.New("crm gave up")
			},
			want: `the run was cancelled while step "lookup" ran`,
		},
		{
			name: "while a step ran, returning the cause",
			lookup: func(ctx context.Context, cancel context.CancelCauseFunc) (map[string]any, error) {
				cancel(cause)
				return nil, fmt.Errorf("crm: %w", context.Cause(ctx))
			},
			want: `the run was cancelled while step "lookup" ran`,
		},
		{
			name: "before a step",
			lookup: func(_ context.Context, cancel context.CancelCauseFunc) (map[string]any, error) {
				cancel(cause)
				return map[string]any{"customer": "cust-Ada"}, nil
			},
			want: `the run was cancelled before step "guard"`,
		},
		{
			name: "while a try waited to retry",
			send: func(arm func()) (map[string]any, error) {
				arm()
				return nil, errors.New("mail is busy")
			},
			want: `the run was cancelled while step "guard" waited to retry`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			armed := false
			handlers := standardHandlers(&recorder{})
			if tc.lookup != nil {
				handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
					return tc.lookup(ctx, cancel)
				}
			}
			if tc.send != nil {
				handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
					return tc.send(func() { armed = true })
				}
			}
			seen := &emissions{}
			emit := func(x hatua.Execution) {
				seen.emit(x)
				if armed {
					cancel(cause)
				}
			}
			engine := recordEngine(t, handlers, WithRecorder(emit))

			result, err := engine.walkRun(ctx, loadDefinition(t, cancelCauseDefinition), startInput())
			if result.Status != StatusCancelled || !errors.Is(err, cause) || !strings.Contains(err.Error(), hostCause) {
				t.Fatalf("Run = %s, %v; want cancelled with the cause in the error", result.Status, err)
			}
			checkNoCauseRecorded(t, append(seen.got, result.Execution), tc.want)
			if runErr := result.Execution.Error; runErr == nil || runErr.Message != tc.want || runErr.Code != ErrorCodeCancelled {
				t.Errorf("run error = %+v, want %q with code %s", runErr, tc.want, ErrorCodeCancelled)
			}
			loop := stepRun(t, result.Execution.Steps, "loop")
			if len(loop.Iterations) != 1 {
				t.Fatalf("loop = %s, want one pass", outline(result.Execution.Steps))
			}
			pass := loop.Iterations[0]
			for what, runErr := range map[string]*hatua.RunError{
				"loop": loop.Error, "its pass": pass.Error, "split": stepRun(t, pass.Steps, "split").Error,
			} {
				if runErr == nil || runErr.Code != ErrorCodeCancelled {
					t.Errorf("record of %s = %+v, want code %s", what, runErr, ErrorCodeCancelled)
				}
			}
		})
	}
}

// checkRunError fails the test unless x carries the error want, and the Step
// id in x.Steps records the same one.
func checkRunError(t *testing.T, x hatua.Execution, id string, want hatua.RunError) {
	t.Helper()
	if x.Error == nil || !reflect.DeepEqual(*x.Error, want) {
		t.Fatalf("run error = %+v, want %+v", x.Error, want)
	}
	if step := stepRun(t, x.Steps, id); step.Error == nil || !reflect.DeepEqual(*step.Error, *x.Error) {
		t.Fatalf("%s error = %+v, want the run's %+v", id, step.Error, *x.Error)
	}
}

func TestRecordCarriesTheErrorOfTheCoreFailOrStopThatFailedTheRun(t *testing.T) {
	for verb, code := range map[string]string{hatua.FailVerb: ErrorTypeFail, hatua.StopVerb: ErrorCodeStop} {
		t.Run(verb, func(t *testing.T) {
			seen := &emissions{}
			engine := recordEngine(t, standardHandlers(&recorder{}), WithRecorder(seen.emit))

			result, err := engine.Run(context.Background(), loadDefinition(t, failDefinition(verb)), startInput())
			if err == nil {
				t.Fatal("Run succeeded, want the run failed")
			}
			want := hatua.RunError{Message: "no account for cust-Ada", Code: code, Payload: failPayload}
			final := seen.got[len(seen.got)-1]
			checkRunError(t, final, "halt", want)
			checkRunError(t, result.Execution, "halt", want)
			input := map[string]any{"message": "no account for cust-Ada", "outcome": failPayload}
			if halt := stepRun(t, final.Steps, "halt"); !reflect.DeepEqual(halt.ResolvedInput, input) {
				t.Fatalf("halt resolved_input = %#v, want %#v", halt.ResolvedInput, input)
			}
			if final.Status != hatua.RunFailed || final.Outcome != nil {
				t.Fatalf("record = %s with outcome %#v, want failed with none", final.Status, final.Outcome)
			}
			for i, x := range seen.got[:len(seen.got)-1] {
				if x.Error != nil {
					t.Fatalf("emission %d (%s) carries error %+v, want none before the run ends", i, x.Status, x.Error)
				}
			}
			result.Execution.Error.Payload["customer"] = "changed"
			if final.Error.Payload["customer"] != "cust-Ada" {
				t.Fatalf("an emitted payload changed with the returned one: %#v", final.Error.Payload)
			}

			text, err := yaml.Marshal(final)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var read struct {
				Error hatua.RunError `yaml:"error"`
			}
			if err := yaml.Unmarshal(text, &read); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			// YAML reads a whole number back as an int.
			written := hatua.RunError{Message: want.Message, Code: code, Payload: map[string]any{"customer": "cust-Ada", "retries": 3, "from": "workflow"}}
			if !reflect.DeepEqual(read.Error, written) {
				t.Fatalf("record writes error %+v, want %+v", read.Error, written)
			}
		})
	}
}

func TestRecordCarriesNoPayloadForACoreFailOrStopWithAnEmptyOutcome(t *testing.T) {
	for verb, code := range map[string]string{hatua.FailVerb: ErrorTypeFail, hatua.StopVerb: ErrorCodeStop} {
		t.Run(verb, func(t *testing.T) {
			engine := recordEngine(t, standardHandlers(&recorder{}))
			def := loadDefinition(t, blockDefinition(` []`, `
  - id: halt
    use: `+verb+`
    with:
      message: halted
      outcome: []`))

			result, err := engine.Run(context.Background(), def, startInput())
			if err == nil {
				t.Fatal("Run succeeded, want the run failed")
			}
			checkRunError(t, result.Execution, "halt", hatua.RunError{Message: "halted", Code: code})
		})
	}
}

func TestRecordCarriesTheErrorOfAHostStepThatFailedTheRun(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		code string
	}{
		"untyped":         {errors.New("crm is down"), ErrorTypeError},
		"typed":           {&typedTestError{kind: "unavailable"}, "unavailable"},
		"named type fail": {&typedTestError{kind: ErrorTypeFail}, ErrorTypeFail},
		"named type stop": {&typedTestError{kind: ErrorCodeStop}, ErrorCodeStop},
	} {
		t.Run(name, func(t *testing.T) {
			handlers := standardHandlers(&recorder{})
			handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
				return nil, c.err
			}
			engine := recordEngine(t, handlers)

			result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
			if err == nil {
				t.Fatal("Run succeeded, want lookup to fail it")
			}
			checkRunError(t, result.Execution, "lookup", hatua.RunError{Message: err.Error(), Code: c.code})
		})
	}
}

func TestRecordCarriesTheErrorOfARepeatPastItsCeiling(t *testing.T) {
	engine := loopEngine(t, &recorder{}, WithRepeatCeiling(2))

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{var.count >= 10}}")), startInput())
	if err == nil {
		t.Fatal("Run succeeded, want the ceiling to fail it")
	}
	checkRunError(t, result.Execution, "loop", hatua.RunError{Message: err.Error(), Code: ErrorCodeRepeatCeiling})
}

func TestRecordCarriesTheErrorOfACoreFailInsideAContainerAndABlock(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, blockDefinition(`
  - id: refusing
    name: Refusing
    params: []
    outputs: []
    steps:
      - id: refuse
        use: core.fail@1
        with:
          message: refused
          outcome:
            - { key: why, value: closed, type: text }`, `
  - id: each
    use: core.repeat@1
    until: "{{true}}"
    steps:
      - { id: call, use: block.refusing }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err == nil || result.FailedStep != "refuse" {
		t.Fatalf("Run = %v at %q, want failed at refuse", err, result.FailedStep)
	}
	want := hatua.RunError{Message: "refused", Code: ErrorTypeFail, Payload: map[string]any{"why": "closed"}}
	checkRunError(t, result.Execution, "each", want)
	pass := stepRun(t, result.Execution.Steps, "each").Iterations[0]
	if call := stepRun(t, pass.Steps, "call"); call.Error == nil || !reflect.DeepEqual(*call.Error, want) {
		t.Fatalf("call error = %+v, want %+v", call.Error, want)
	}
}

func TestRecordCarriesNoErrorForARunThatSucceeded(t *testing.T) {
	engine := recordEngine(t, standardHandlers(&recorder{}))
	for name, def := range map[string]string{"ran out of steps": flowDefinition, "ended": endEarlyDefinition} {
		result, err := engine.Run(context.Background(), loadDefinition(t, def), startInput())
		if err != nil || result.Execution.Error != nil {
			t.Fatalf("%s: Run = %v with record error %+v, want success with none", name, err, result.Execution.Error)
		}
		text, err := yaml.Marshal(result.Execution)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(text), "\nerror:") {
			t.Fatalf("%s: record writes an error:\n%s", name, text)
		}
	}
}

func TestRecordNamesTheRunsOwnLostSessionWithAFixedMessage(t *testing.T) {
	const detail = "db.internal.test:5432"
	store, _ := newSpyStore()
	// The first commit creates the Run State, the second starts lookup's
	// attempt and the third records its success.
	store.refuse = func(n int) error {
		if n == 3 {
			return fmt.Errorf("dial tcp %s: refused", detail)
		}
		return nil
	}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)

	result, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	checkRunError(t, result.Execution, "lookup", hatua.RunError{Message: sessionLostMessage, Code: ErrorCodeSessionLost})
}

func TestRecordOfARunWhoseFinalCommitFailsCarriesTheStepsOwnError(t *testing.T) {
	store, _ := newSpyStore()
	// The first commit creates the Run State and the second starts lookup's
	// attempt; the third, recording lookup's success, is the last accepted,
	// and the final one is refused.
	refuseLast(store, 3)
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)

	result, err := engine.walkRun(context.Background(), loadDefinition(t, failDefinition(hatua.FailVerb)), startInput())
	var failed *failError
	if !errors.Is(err, ErrSessionLost) || !errors.As(err, &failed) {
		t.Fatalf("err = %v, want the lost Session joined with the fail", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "halt" {
		t.Fatalf("result = %s at %q, want failed at halt", result.Status, result.FailedStep)
	}
	want := hatua.RunError{Message: "no account for cust-Ada", Code: ErrorTypeFail, Payload: failPayload}
	checkRunError(t, result.Execution, "halt", want)
}

func TestRecordOfARunThatSucceededButWhoseFinalCommitFailsNamesTheLostSession(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	def := loadDefinition(t, endEarlyDefinition)
	// Every commit but the final one is accepted: a run of the same definition
	// counts them.
	reference, _ := newSpyStore()
	counted, _ := storeEngine(t, standardHandlers(&recorder{}), reference)
	if _, err := counted.walkRun(context.Background(), def, startInput()); err != nil {
		t.Fatalf("counting run: %v", err)
	}
	refuseLast(store, len(reference.accepted())-1)

	result, err := engine.walkRun(context.Background(), def, startInput())
	if !errors.Is(err, ErrSessionLost) || result.Status != StatusFailed {
		t.Fatalf("Run = %s, %v; want failed as a lost Session", result.Status, err)
	}
	if want := (hatua.RunError{Message: sessionLostMessage, Code: ErrorCodeSessionLost}); result.Execution.Error == nil || !reflect.DeepEqual(*result.Execution.Error, want) {
		t.Fatalf("run error = %+v, want %+v", result.Execution.Error, want)
	}
}

// branchRecord is a record of a run whose root list is a fork at "split",
// whose Branches are given, then a Step "after", handing each copy to emit.
func branchRecord(branches []hatua.Branch, emit func(hatua.Execution)) *record {
	def := hatua.Definition{ID: "wf", Version: 1, Steps: []hatua.Step{
		{ID: "split", Use: hatua.ForkVerb, Branches: branches},
		{ID: "after", Use: "component.crm.lookup@1"},
	}}
	engine := &engine{clock: tickingClock(), emit: emit}
	return newRecord(engine, def, RunInput{RunID: "run_1", Trigger: "manual"}, engine.clock(), func(error) bool { return false }, &runOwner{runID: "run_1"})
}

func TestARecordIgnoresAStepItDoesNotList(t *testing.T) {
	var emitted int
	r := branchRecord(nil, func(hatua.Execution) { emitted++ })
	unlisted := hatua.Step{ID: "unlisted", Use: hatua.SignalVerb}
	before := emitted
	r.start(nil, unlisted)
	r.park(nil, unlisted)
	r.finish(nil, unlisted, nil)
	r.cancelBefore(nil, unlisted, errors.New("cancelled"))
	if emitted != before {
		t.Errorf("record emitted %d times for a step it does not list, want none", emitted-before)
	}
}

func TestALoopInsideABranchLeavesItsSiblingsStepsInTheForksList(t *testing.T) {
	inner := hatua.Step{ID: "inner", Use: "component.crm.lookup@1"}
	spin := hatua.Step{ID: "spin", Use: hatua.RepeatVerb, Steps: []hatua.Step{inner}}
	plain := hatua.Step{ID: "plain", Use: "component.crm.lookup@1"}
	r := branchRecord([]hatua.Branch{{Steps: []hatua.Step{spin}}, {Steps: []hatua.Step{plain}}}, nil)
	split := hatua.Step{ID: "split", Use: hatua.ForkVerb}
	a, b := (*walk)(nil).branch("split"), (*walk)(nil).branch("split")

	r.start(nil, split)
	r.start(a, spin)
	pass := r.beginPass(a, spin, 0)
	// b's Step runs while a is inside a pass: it is listed beside the fork,
	// never in a's pass.
	r.start(b, plain)
	r.finish(b, plain, nil)
	r.start(a, inner)
	r.finish(a, inner, nil)
	r.endPass(a, pass, nil)
	r.finish(a, spin, nil)
	r.finish(nil, split, nil)

	want := "running: split=succeeded spin=succeeded[0=succeeded(inner=succeeded)] plain=succeeded after=pending"
	if got := string(r.execution().Status) + ": " + outline(r.execution().Steps); got != want {
		t.Errorf("record = %s\nwant      %s", got, want)
	}
	if len(r.passes) != 0 {
		t.Errorf("passes held once every walk left its own = %v, want none", r.passes)
	}
}

func TestConcurrentWalksRecordTheirOwnPassesAndEmitOneCopyAtATime(t *testing.T) {
	var branches []hatua.Branch
	var loops []hatua.Step
	for i := range concurrentWalks {
		body := hatua.Step{ID: fmt.Sprintf("s%d", i), Use: "component.crm.lookup@1"}
		loop := hatua.Step{ID: fmt.Sprintf("loop%d", i), Use: hatua.RepeatVerb, Steps: []hatua.Step{body}}
		plain := hatua.Step{ID: fmt.Sprintf("plain%d", i), Use: "component.crm.lookup@1"}
		loops = append(loops, loop)
		branches = append(branches, hatua.Branch{Steps: []hatua.Step{loop, plain}})
	}
	var inFlight, emitted atomic.Int32
	var overlapped atomic.Bool
	r := branchRecord(branches, func(hatua.Execution) {
		if inFlight.Add(1) > 1 {
			overlapped.Store(true)
		}
		emitted.Add(1)
		inFlight.Add(-1)
	})
	before := emitted.Load()

	var wg sync.WaitGroup
	for i, loop := range loops {
		wg.Go(func() {
			w := (*walk)(nil).branch("split")
			r.start(w, loop)
			for pass := range walkPasses {
				p := r.beginPass(w, loop, pass)
				r.announce()
				r.start(w, loop.Steps[0])
				r.finish(w, loop.Steps[0], nil)
				r.endPass(w, p, nil)
			}
			r.finish(w, loop, nil)
			plain := branches[i].Steps[1]
			r.start(w, plain)
			r.finish(w, plain, nil)
		})
	}
	wg.Wait()

	if overlapped.Load() {
		t.Error("emit was called while another call of it was running")
	}
	// Each walk changes the record at its loop's start and finish, at each
	// pass's start and end and its Step's start and finish, and at its plain
	// Step's start and finish.
	if got, want := emitted.Load()-before, int32(concurrentWalks*(2+walkPasses*4+2)); got != want {
		t.Errorf("copies emitted = %d, want %d", got, want)
	}
	steps := r.execution().Steps
	for i := range concurrentWalks {
		loop := stepRun(t, steps, fmt.Sprintf("loop%d", i))
		if len(loop.Iterations) != walkPasses {
			t.Errorf("loop%d holds %d passes, want %d", i, len(loop.Iterations), walkPasses)
		}
		for _, pass := range loop.Iterations {
			if got, want := outline(pass.Steps), fmt.Sprintf("s%d=succeeded", i); got != want {
				t.Errorf("loop%d pass %d = %s, want %s", i, pass.Index, got, want)
			}
		}
		if plain := stepRun(t, steps, fmt.Sprintf("plain%d", i)); plain.Status != hatua.StepSucceeded {
			t.Errorf("plain%d = %s, want succeeded in the fork's list", i, plain.Status)
		}
	}
}

func TestARecordHasNoAccountForAStepItsListDoesNotHold(t *testing.T) {
	r := &record{root: newFrame(nil)}
	absent := hatua.Step{ID: "absent", Use: "component.mail.send@1"}
	w := (*walk)(nil).branch("decide")
	if account := r.loopProgress(w, absent); account != nil {
		t.Errorf("loopProgress = %v, want nil", account)
	}
	if account := r.completed(w, absent, map[string]any{"ok": true}, time.Now()); account != nil {
		t.Errorf("completed = %v, want nil", account)
	}
	if account := r.progress(w, absent); account != nil {
		t.Errorf("progress = %v, want nil", account)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if account := r.accountLocked(w, absent, true); account != nil {
		t.Errorf("accountLocked = %v, want nil", account)
	}
}

// A run's record starts when its first walk does, so the time a queued run
// waited for a worker is in neither its start nor its duration.
func TestARecordOfAQueuedRunStartsWhenItsWalkDoes(t *testing.T) {
	var offset atomic.Int64
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return base.Add(time.Duration(offset.Load())) }
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithClock(clock))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	offset.Store(int64(time.Hour))
	serve(t, runner)

	result := awaitRun(t, "run_1", runner)
	if result.Status != StatusSucceeded {
		t.Fatalf("run = %q, %v; want succeeded", result.Status, result.Err)
	}
	if want := "2026-01-02T04:04:05.000Z"; result.Execution.StartedAt != want {
		t.Fatalf("started_at = %s, want %s", result.Execution.StartedAt, want)
	}
}

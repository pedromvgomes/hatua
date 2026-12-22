package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.vipengele.org/commons/logging/logtest"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// engineManifests declares every non-core verb the engine tests use; the
// engine resolves core verbs through the SDK's core manifests.
const engineManifests = `
components:
  - kind: component
    use: component.crm.lookup@1
    name: Look up customer
    fields:
      - { k: name, label: Name, kind: text, req: true }
      - { k: tenant, label: Tenant, kind: text }
    outputs:
      - { k: customer, label: Customer, t: text }
  - kind: component
    use: component.mail.send@1
    name: Send mail
    fields:
      - { k: to, label: To, kind: text, req: true }
    outputs:
      - { k: sent, label: Sent, t: text }
  - kind: component
    use: component.data.shape@1
    name: Shape
    fields:
      - { k: label, label: Label, kind: text }
      - { k: entries, label: Entries, kind: map }
      - { k: mode, label: Mode, kind: select, options: [{ value: "{{raw}}", label: Raw }] }
    outputs: []
`

var engineContextKeys = []hatua.ContextKey{{K: "tenant", Label: "Tenant", T: "text"}}

func loadDefinition(t *testing.T, yaml string) hatua.Definition {
	t.Helper()
	def, err := hatua.LoadDefinition([]byte(yaml))
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	return *def
}

func loadEngineManifests(t *testing.T) []hatua.Manifest {
	t.Helper()
	manifests, err := hatua.LoadManifests([]byte(engineManifests))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	return manifests
}

// recorder registers Handlers that log every call, so a test can tell which
// Handlers ran and with what fields.
type recorder struct {
	mu    sync.Mutex
	calls []call
}

type call struct {
	verb   string
	fields map[string]any
}

func (r *recorder) handler(verb string, run Handler) Handler {
	return func(ctx context.Context, fields map[string]any) (map[string]any, error) {
		r.mu.Lock()
		r.calls = append(r.calls, call{verb: verb, fields: fields})
		r.mu.Unlock()
		return run(ctx, fields)
	}
}

func (r *recorder) verbs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, c := range r.calls {
		out = append(out, c.verb)
	}
	return out
}

func newTestEngine(t *testing.T, handlers map[string]Handler) *served {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), WithRunContext(engineContextKeys))
	return engine
}

func standardHandlers(rec *recorder) map[string]Handler {
	return map[string]Handler{
		"component.crm.lookup@1": rec.handler("component.crm.lookup@1", func(_ context.Context, f map[string]any) (map[string]any, error) {
			return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
		}),
		"component.mail.send@1": rec.handler("component.mail.send@1", func(_ context.Context, f map[string]any) (map[string]any, error) {
			return map[string]any{"sent": "to " + f["to"].(string)}, nil
		}),
	}
}

func startInput() RunInput {
	return RunInput{
		RunID:   "run_1",
		Trigger: "start",
		Payload: map[string]any{"name": "Ada"},
		Run:     map[string]any{"tenant": "acme"},
		Now:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

const flowDefinition = `
id: wf_flow
name: Flow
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
    with:
      to: "{{steps.lookup.customer}}"
  - id: done
    use: core.end@1
`

func TestEngineRunsHostStepsToCoreEnd(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := Result{
		Status: StatusSucceeded,
		Steps: []StepResult{
			{ID: "lookup", Use: "component.crm.lookup@1", Output: map[string]any{"customer": "cust-Ada"}},
			{ID: "notify", Use: "component.mail.send@1", Output: map[string]any{"sent": "to cust-Ada"}},
			{ID: "done", Use: "core.end@1"},
		},
		Ended: true,
	}
	result.Execution = hatua.Execution{}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("result =\n%#v\nwant\n%#v", result, want)
	}
}

func TestEngineResolvesTriggerRunContextAndStepOutputs(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("calls = %v, want two", rec.verbs())
	}
	if got, want := rec.calls[0].fields, map[string]any{"name": "Ada", "tenant": "acme"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lookup fields = %#v, want %#v", got, want)
	}
	if got, want := rec.calls[1].fields, map[string]any{"to": "cust-Ada"}; !reflect.DeepEqual(got, want) {
		t.Errorf("notify fields = %#v, want %#v", got, want)
	}
}

func TestEngineSucceedsWhenStepsRunOut(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, flowDefinition)
	def.Steps = def.Steps[:2]

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != StatusSucceeded || result.Ended || len(result.Steps) != 2 {
		t.Fatalf("result = %+v, want succeeded with two Steps and not ended", result)
	}
}

func TestEngineCoreEndStopsLaterSteps(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, `
id: wf_end
name: End early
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
`)

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !result.Ended || result.Status != StatusSucceeded {
		t.Fatalf("result = %+v, want succeeded through core.end", result)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only crm.lookup", got)
	}
}

func TestEngineCoreEndCarriesItsOutcomeIntoTheResult(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: done
    use: core.end@1
    with:
      outcome:
        - { key: customer, value: "{{steps.lookup.customer}}", type: text }
        - { key: total, value: "{{1 + 2}}", type: number }
        - { key: from, value: "{{var.root}}", type: text }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{"customer": "cust-Ada", "total": 3.0, "from": "workflow"}
	if result.Status != StatusSucceeded || !result.Ended || !reflect.DeepEqual(result.Outcome, want) {
		t.Fatalf("result = %s, ended %t, outcome %#v; want succeeded, ended, outcome %#v", result.Status, result.Ended, result.Outcome, want)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only crm.lookup", got)
	}
	if done := result.Steps[1]; done.ID != "done" || done.Output != nil {
		t.Fatalf("end traced as %+v, want done with no output", done)
	}
	if input := stepRun(t, result.Execution.Steps, "done").ResolvedInput; !reflect.DeepEqual(input, map[string]any{"outcome": want}) {
		t.Fatalf("end resolved_input = %#v, want the resolved outcome", input)
	}
}

func TestEngineCoreEndWithoutAnOutcomeEndsWithNone(t *testing.T) {
	for name, with := range map[string]string{
		"no outcome field": ``,
		"an outcome of none": `
    with: { outcome: [] }`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			engine := newTestEngine(t, standardHandlers(rec))
			def := loadDefinition(t, blockDefinition(` []`, `
  - id: done
    use: core.end@1`+with))

			result, err := engine.Run(context.Background(), def, startInput())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Status != StatusSucceeded || !result.Ended || result.Outcome != nil {
				t.Fatalf("result = %s, ended %t, outcome %#v; want succeeded, ended, no outcome", result.Status, result.Ended, result.Outcome)
			}
			if result.Execution.Outcome != nil {
				t.Fatalf("record outcome = %#v, want none", result.Execution.Outcome)
			}
		})
	}
}

func TestEngineRunThatRunsOutOfStepsHasNoOutcome(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, flowDefinition)
	def.Steps = def.Steps[:2]

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Ended || result.Outcome != nil || result.Execution.Outcome != nil {
		t.Fatalf("result ended %t with outcome %#v, record outcome %#v; want neither", result.Ended, result.Outcome, result.Execution.Outcome)
	}
}

func TestEngineCoreEndInABlockCarriesItsOutcomeOutOfTheRun(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: finish
    name: Finish
    params:
      - { k: who, label: Who, t: text }
    outputs: []
    steps:
      - id: done
        use: core.end@1
        with:
          outcome:
            - { key: who, value: "{{params.who}}", type: text }`, `
  - id: call
    use: block.finish
    with: { who: "{{triggers.start.name}}" }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := map[string]any{"who": "Ada"}; !result.Ended || !reflect.DeepEqual(result.Outcome, want) || !reflect.DeepEqual(result.Execution.Outcome, want) {
		t.Fatalf("ended %t, outcome %#v, record outcome %#v; want ended with %#v", result.Ended, result.Outcome, result.Execution.Outcome, want)
	}
	if len(sentTo(rec)) != 0 {
		t.Fatalf("sent to %v, want nothing after the call", sentTo(rec))
	}
}

func TestEngineCoreEndWhoseOutcomeDoesNotResolveFailsTheRun(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: done
    use: core.end@1
    with:
      outcome:
        - { key: n, value: "{{1 / 0}}", type: number }`))

	result, err := engine.Run(context.Background(), def, startInput())
	var templateErr *TemplateError
	if result.Status != StatusFailed || result.FailedStep != "done" || !errors.As(err, &templateErr) || templateErr.Field != "outcome.n" {
		t.Fatalf("result = %s at %q, %v; want failed at done with a *TemplateError at outcome.n", result.Status, result.FailedStep, err)
	}
	if result.Ended || result.Outcome != nil || result.Execution.Outcome != nil {
		t.Fatalf("ended %t, outcome %#v, record outcome %#v; want none", result.Ended, result.Outcome, result.Execution.Outcome)
	}
}

func TestEngineHandlerErrorFailsTheRun(t *testing.T) {
	rec := &recorder{}
	handlers := standardHandlers(rec)
	boom := errors.New("crm is down")
	handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(context.Context, map[string]any) (map[string]any, error) {
		return nil, boom
	})
	engine := newTestEngine(t, handlers)

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the Handler's error", err)
	}
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "lookup" || stepErr.Use != "component.crm.lookup@1" {
		t.Fatalf("err = %#v, want a *StepError naming lookup", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "lookup" || result.Err != err {
		t.Fatalf("result = %+v, want failed at lookup carrying the error", result)
	}
	if len(result.Steps) != 0 || result.Ended {
		t.Fatalf("result.Steps = %v, Ended = %v; want no completed Steps", result.Steps, result.Ended)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only crm.lookup", got)
	}
}

func TestSubmitWithACancelledContextRunsNothing(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := engine.Submit(ctx, loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineCancelledBetweenSteps(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(rec)
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		cancel()
		return lookup(ctx, f)
	}
	engine := newTestEngine(t, handlers)

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	if result.Status != StatusCancelled || result.FailedStep != "" {
		t.Fatalf("result = %+v, want cancelled between Steps", result)
	}
	if len(result.Steps) != 1 || result.Steps[0].ID != "lookup" {
		t.Fatalf("result.Steps = %v, want only lookup", result.Steps)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only crm.lookup", got)
	}
}

func TestEngineCancelledDuringAStep(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		<-ctx.Done()
		return nil, errors.New("lookup abandoned")
	})
	engine := newTestEngine(t, handlers)

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "lookup" {
		t.Fatalf("err = %v, want it to carry the Step's error", err)
	}
	if result.Status != StatusCancelled || result.FailedStep != "lookup" || len(result.Steps) != 0 {
		t.Fatalf("result = %+v, want cancelled at lookup", result)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1"}) {
		t.Fatalf("handlers called = %v, want only crm.lookup", got)
	}
}

func TestEngineRefusesAnInvalidDefinition(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, flowDefinition)
	// `to` is a required field; leaving it out is a publish-blocking
	// diagnostic.
	def.Steps[1].With = nil

	result, err := engine.Run(context.Background(), def, startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *InvalidDefinitionError", err)
	}
	found := slices.ContainsFunc(invalid.Diagnostics, func(d hatua.Diagnostic) bool {
		return d.Code == hatua.CodeFieldRequired && d.StepID == "notify" && d.FieldKey == "to"
	})
	if !found {
		t.Fatalf("diagnostics = %+v, want FIELD_REQUIRED on notify.to", invalid.Diagnostics)
	}
	if !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result = %+v, want the zero Result", result)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineRefusesAReferenceWithoutRunContextKeys(t *testing.T) {
	reg := NewRegistry()
	for verb, h := range standardHandlers(&recorder{}) {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore())

	_, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *InvalidDefinitionError for an undeclared run.tenant", err)
	}
}

func TestEngineRefusesUnregisteredVerbsUpFront(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, map[string]Handler{})

	result, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	var missing *MissingHandlersError
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *MissingHandlersError", err)
	}
	if want := []string{"component.crm.lookup@1", "component.mail.send@1"}; !slices.Equal(missing.Verbs, want) {
		t.Fatalf("missing verbs = %v, want %v", missing.Verbs, want)
	}
	if !errors.Is(err, ErrUnregisteredVerb) {
		t.Fatalf("err = %v, want it to match ErrUnregisteredVerb", err)
	}
	if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
		t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
	}
}

func TestEngineRefusesUnsupportedStepsUpFront(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, `
id: wf_fork
name: Fork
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
  - id: split
    use: core.fork@1
    branches:
      - label: One
        steps:
          - id: one
            use: component.mail.send@1
            with:
              to: "{{steps.lookup.customer}}"
      - label: Other
        steps:
          - id: other
            use: component.mail.send@1
            with:
              to: other
`)
	holdRegion(&def.Steps[1])

	result, err := engine.Run(context.Background(), def, startInput())
	var unsupported *UnsupportedStepError
	if !errors.As(err, &unsupported) {
		t.Fatalf("err = %v, want *UnsupportedStepError", err)
	}
	if unsupported.StepID != "split" || unsupported.Use != "core.fork@1" {
		t.Fatalf("unsupported = %+v, want split / core.fork", unsupported)
	}
	if !errors.Is(err, ErrUnsupportedStep) {
		t.Fatalf("err = %v, want it to match ErrUnsupportedStep", err)
	}
	if !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result = %+v, want the zero Result", result)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

// holdRegion gives step a body of Steps, a region no verb but a loop or a
// `core.try` owns. Nothing the loader reads builds one on any other verb, but a
// Definition built in Go can.
func holdRegion(step *hatua.Step) {
	step.Steps = []hatua.Step{{ID: "stray", Use: "component.mail.send@1", With: map[string]any{"to": "stray"}}}
}

func TestEngineRefusesAnUndeclaredTrigger(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	in := startInput()
	in.Trigger = "webhook"

	_, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), in)
	if !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("err = %v, want ErrUnknownTrigger", err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineSeedsAVariableWithoutAHoleAsItsText(t *testing.T) {
	var got map[string]any
	engine := newTestEngine(t, map[string]Handler{
		"component.mail.send@1": func(_ context.Context, f map[string]any) (map[string]any, error) {
			got = f
			return map[string]any{"sent": "yes"}, nil
		},
	})
	def := loadDefinition(t, `
id: wf_vars
name: Vars
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: recipient
    t: text
    value: ops@example.com
steps:
  - id: notify
    use: component.mail.send@1
    with:
      to: "{{var.recipient}}"
`)

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := map[string]any{"to": "ops@example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %#v, want %#v", got, want)
	}
}

// shapeEngine returns a Runner whose data.shape Handler is a typed Node with
// a string Label, recording the fields it is called with into got.
func shapeEngine(t *testing.T, got *map[string]any, called *bool) *served {
	t.Helper()
	type shapeIn struct {
		Label   string
		Entries map[string]any
		Mode    string
	}
	shape, err := Node[shapeIn, map[string]any](func(_ context.Context, in shapeIn) (map[string]any, error) {
		*called = true
		*got = map[string]any{"label": in.Label, "entries": in.Entries, "mode": in.Mode}
		return map[string]any{}, nil
	}).Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	return newTestEngine(t, map[string]Handler{"component.data.shape@1": shape})
}

func countInput() RunInput {
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "count": 3}
	return in
}

func TestEngineCoercesANumberInATextFieldToText(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	def := loadDefinition(t, `
id: wf_text
name: Text
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{triggers.start.count}}"
`)

	if _, err := engine.Run(context.Background(), def, countInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got["label"] != "3" {
		t.Fatalf("label = %#v, want the text \"3\"", got["label"])
	}
}

func TestEngineHandsAMapFieldOverAsAKeyedObject(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	def := loadDefinition(t, `
id: wf_map
name: Map
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: shape
    use: component.data.shape@1
    with:
      mode: "{{raw}}"
      entries:
        - { key: who, value: "{{triggers.start.name}}", type: text }
        - { key: total, value: "{{triggers.start.count}}", type: number }
        - { key: shown, value: "{{triggers.start.count}}", type: text }
`)

	if _, err := engine.Run(context.Background(), def, countInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{
		"label":   "",
		"entries": map[string]any{"who": "Ada", "total": float64(3), "shown": "3"},
		"mode":    "{{raw}}",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %#v, want %#v", got, want)
	}
}

func TestEngineResolvesVariableTemplatesInDeclarationOrder(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	def := loadDefinition(t, `
id: wf_var_templates
name: Variable templates
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: first
    t: number
    value: "{{ 1 + 1 }}"
  - key: second
    t: text
    value: "{{ var.first }} for {{ triggers.start.name }}"
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{var.second}}"
      entries:
        - { key: first, value: "{{var.first}}", type: number }
`)

	if _, err := engine.Run(context.Background(), def, countInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{
		"label":   "2 for Ada",
		"entries": map[string]any{"first": float64(2)},
		"mode":    "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %#v, want %#v", got, want)
	}
}

func TestEngineSeedsNonStringVariablesWithTheirLiteralValues(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	def := loadDefinition(t, `
id: wf_var_literals
name: Variable literals
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: limit
    t: number
    value: 5
  - key: ratio
    t: number
    value: 0.5
  - key: on
    t: boolean
    value: true
  - key: tags
    t: list
    value: [a, 2, false]
  - key: config
    t: object
    value:
      retries: 3
      verbose: true
      nested: { name: x }
steps:
  - id: shape
    use: component.data.shape@1
    with:
      entries:
        - { key: limit, value: "{{var.limit}}", type: number }
        - { key: ratio, value: "{{var.ratio}}", type: number }
        - { key: on, value: "{{var.on}}", type: boolean }
        - { key: tags, value: "{{var.tags}}", type: list }
        - { key: config, value: "{{var.config}}", type: object }
`)

	if _, err := engine.Run(context.Background(), def, countInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{
		"limit": float64(5),
		"ratio": 0.5,
		"on":    true,
		"tags":  []any{"a", float64(2), false},
		"config": map[string]any{
			"retries": float64(3),
			"verbose": true,
			"nested":  map[string]any{"name": "x"},
		},
	}
	if !called {
		t.Fatal("the Handler did not run")
	}
	if !reflect.DeepEqual(got["entries"], want) {
		t.Fatalf("entries = %#v, want %#v", got["entries"], want)
	}
}

func TestEngineRefusesARunWhoseVariableTemplateFails(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	def := loadDefinition(t, `
id: wf_var_fails
name: Variable fails
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: ratio
    t: number
    value: "{{ 1 / 0 }}"
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{var.ratio}}"
`)

	result, err := engine.Run(context.Background(), def, countInput())
	var varErr *VariableError
	if !errors.As(err, &varErr) || varErr.Key != "ratio" {
		t.Fatalf("err = %v, want a *VariableError naming ratio", err)
	}
	if !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result = %+v, want the zero Result", result)
	}
	if called {
		t.Fatal("a Handler ran, want none")
	}
}

// greetEngine returns a Runner given greetFunctions through WithFunctions,
// whose data.shape Handler records the fields it is called with into got.
func greetEngine(t *testing.T, got *map[string]any) *served {
	t.Helper()
	reg := NewRegistry()
	err := reg.Register("component.data.shape@1", func(_ context.Context, fields map[string]any) (map[string]any, error) {
		*got = fields
		return map[string]any{}, nil
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), WithFunctions(greetFunctions(t)))
	return engine
}

func TestEngineCallsAHostFunctionFromAVariable(t *testing.T) {
	var got map[string]any
	engine := greetEngine(t, &got)
	def := loadDefinition(t, `
id: wf_host_var
name: Host function in a variable
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: greeting
    t: text
    value: "{{ crm.greet(triggers.start.name) }}"
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{var.greeting}}"
`)

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got["label"] != "Hello, Ada" {
		t.Fatalf("label = %#v, want %q", got["label"], "Hello, Ada")
	}
}

// A Host function's declaration is handed to the validator, so a Step field
// calling it is in scope and the run reaches the Handler.
func TestEngineCallsAHostFunctionFromAStepField(t *testing.T) {
	var got map[string]any
	engine := greetEngine(t, &got)
	def := loadDefinition(t, `
id: wf_host_step
name: Host function in a step
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{ crm.greet(triggers.start.name) }}"
`)

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got["label"] != "Hello, Ada" {
		t.Fatalf("label = %#v, want %q", got["label"], "Hello, Ada")
	}
}

// A repeat's `until` is checked against the Host's declarations as a Step
// field is, so a Host function is callable from it.
func TestEngineCallsAHostFunctionFromARepeatsUntil(t *testing.T) {
	var got map[string]any
	engine := greetEngine(t, &got)
	def := loadDefinition(t, `
id: wf_host_until
name: Host function in until
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: loop
    use: core.repeat@1
    until: '{{ crm.greet(triggers.start.name) == "Hello, Ada" }}'
    steps:
      - id: shape
        use: component.data.shape@1
        with:
          label: Ada
`)

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got["label"] != "Ada" {
		t.Fatalf("label = %#v, want %q", got["label"], "Ada")
	}
}

func TestNewRunnerRefusesAHostFunctionShadowingACoreOne(t *testing.T) {
	host := expressions.Registry{"text.upper": expressions.CoreFunctions()["text.upper"]}
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithFunctions(host)); err == nil {
		t.Fatal("NewRunner accepted a Host function named text.upper")
	}
}

func TestNewRunnerRefusesAHostFunctionWhoseQualifiedNameDisagreesWithItsNamespaceAndName(t *testing.T) {
	host, err := expressions.HostFunctions(
		[]expressions.FunctionSpec{{
			Namespace: "crm",
			Name:      "greet",
			Qualified: "component.crm.hello@1",
			Params:    []expressions.ParamSpec{{Name: "name", Type: expressions.TypeText}},
			Returns:   expressions.TypeText,
		}},
		map[string]expressions.FunctionImpl{
			"component.crm.hello@1": func(args []expressions.Value, _ expressions.Context) expressions.Value {
				return "Hello, " + args[0].(string)
			},
		},
	)
	if err != nil {
		t.Fatalf("HostFunctions: %v", err)
	}
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithFunctions(host)); err == nil {
		t.Fatal("NewRunner accepted crm.greet qualified as crm.hello")
	}
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithFunctions(greetFunctions(t))); err != nil {
		t.Fatalf("NewRunner refused a consistent Host function: %v", err)
	}
}

func TestNewRunnerRejectsANilRegistry(t *testing.T) {
	if _, err := NewRunner(nil, nil, NewMemoryStore()); !errors.Is(err, ErrNilRegistry) {
		t.Fatalf("err = %v, want ErrNilRegistry", err)
	}
}

func TestNewRunnerRefusesASecretFieldOnACoreVerb(t *testing.T) {
	for _, core := range hatua.CoreManifests() {
		use := core.Use
		keys := []string{"token"}
		for _, f := range core.Fields {
			keys = append(keys, f.K)
		}
		for _, key := range keys {
			manifest := hatua.Manifest{Use: use, Fields: []hatua.Field{{K: key, Kind: "secret"}}}
			_, err := NewRunner(NewRegistry(), []hatua.Manifest{manifest}, NewMemoryStore())
			if !errors.Is(err, ErrSecretControlField) || !strings.Contains(err.Error(), use) || !strings.Contains(err.Error(), key) {
				t.Errorf("%s.%s: err = %v, want ErrSecretControlField naming the use and field", use, key, err)
			}
		}
		plain := hatua.Manifest{Use: use, Fields: []hatua.Field{{K: "token"}}}
		if _, err := NewRunner(NewRegistry(), []hatua.Manifest{plain}, NewMemoryStore()); err != nil {
			t.Errorf("%s: manifest without a secret field refused: %v", use, err)
		}
	}
}

func TestNewRunnerRefusesTwoManifestsForOneUse(t *testing.T) {
	manifest := hatua.Manifest{Use: "component.vault.call@1"}
	_, err := NewRunner(NewRegistry(), []hatua.Manifest{manifest, manifest}, NewMemoryStore())
	if !errors.Is(err, ErrDuplicateManifest) || !strings.Contains(err.Error(), "component.vault.call@1") {
		t.Fatalf("err = %v, want ErrDuplicateManifest naming the use", err)
	}
}

func TestNewRunnerRejectsANilLogger(t *testing.T) {
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithLogger(nil)); !errors.Is(err, ErrNilLogger) {
		t.Fatalf("err = %v, want ErrNilLogger", err)
	}
}

// A run with no WithLogger writes nothing to the process-wide default logger,
// failed Steps included. It replaces slog's default, so it does not run in
// parallel.
func TestNewRunnerDefaultsToADiscardingLogger(t *testing.T) {
	sink := logtest.New()
	previous := slog.Default()
	slog.SetDefault(slog.New(sink))
	t.Cleanup(func() { slog.SetDefault(previous) })

	empty := newServed(t, NewRegistry(), nil, NewMemoryStore())
	if empty.logger == nil {
		t.Fatal("logger is nil, want a default")
	}

	rec := &recorder{}
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("crm is down")
	})
	engine := newTestEngine(t, handlers)
	result, _ := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if result.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", result.Status)
	}
	if got := sink.Records(); len(got) != 0 {
		t.Fatalf("the default logger captured %d records, want none: %v", len(got), got)
	}
}

func TestInvalidDefinitionErrorNamesTheFirstDiagnostic(t *testing.T) {
	err := &InvalidDefinitionError{Diagnostics: []hatua.Diagnostic{{
		Code: hatua.CodeFieldRequired, Message: "To is required.", StepID: "notify",
	}}}
	if msg := err.Error(); !strings.Contains(msg, `"notify"`) || !strings.Contains(msg, "To is required.") {
		t.Fatalf("Error() = %q, want it to name the step and the message", msg)
	}
}

const nowDefinition = `
id: wf_now
name: Now
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - key: at
    t: text
    value: "{{ dt.now() }}"
steps:
  - id: shape
    use: component.data.shape@1
    with:
      label: "{{dt.now()}}"
      entries:
        - { key: at, value: "{{var.at}}", type: text }
`

func TestEngineReadsDtNowFromRunInputNow(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)

	if _, err := engine.Run(context.Background(), loadDefinition(t, nowDefinition), countInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{
		"label":   "2026-01-02T03:04:05Z",
		"entries": map[string]any{"at": "2026-01-02T03:04:05Z"},
		"mode":    "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %#v, want %#v", got, want)
	}
}

func TestEngineReadsTheSystemClockOnceWhenNowIsZero(t *testing.T) {
	var got map[string]any
	var called bool
	engine := shapeEngine(t, &got, &called)
	in := countInput()
	in.Now = time.Time{}

	// dt.now() renders to the millisecond, so the bounds widen to whole
	// milliseconds either side.
	before := time.Now().Truncate(time.Millisecond)
	if _, err := engine.Run(context.Background(), loadDefinition(t, nowDefinition), in); err != nil {
		t.Fatalf("Run: %v", err)
	}
	after := time.Now().Add(time.Millisecond)

	label, _ := got["label"].(string)
	at, err := time.Parse(time.RFC3339Nano, label)
	if err != nil {
		t.Fatalf("label = %q, want an RFC 3339 instant: %v", label, err)
	}
	if at.Before(before) || at.After(after) {
		t.Fatalf("dt.now() = %v, want an instant between %v and %v", at, before, after)
	}
	if entries, _ := got["entries"].(map[string]any); entries["at"] != label {
		t.Fatalf("variable read dt.now() as %v and the step as %q, want one instant for the whole run", entries["at"], label)
	}
}

func TestMissingHandlersErrorListsVerbsSorted(t *testing.T) {
	engine := newTestEngine(t, map[string]Handler{})
	def := loadDefinition(t, `
id: wf_missing
name: Missing
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: notify
    use: component.mail.send@1
    with:
      to: ops@example.com
  - id: shape
    use: component.data.shape@1
  - id: lookup
    use: component.crm.lookup@1
    with:
      name: Ada
`)

	_, err := engine.Run(context.Background(), def, startInput())
	var missing *MissingHandlersError
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *MissingHandlersError", err)
	}
	if want := []string{"component.crm.lookup@1", "component.data.shape@1", "component.mail.send@1"}; !slices.Equal(missing.Verbs, want) {
		t.Fatalf("missing verbs = %v, want %v", missing.Verbs, want)
	}
}

// controlFlowDefinition forks on a boolean manual input: the Branch taken
// writes `route` and sends to it, and a Step after the fork reads the
// variable.
const controlFlowDefinition = `
id: wf_control
name: Control
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
    with:
      inputs:
        - { k: name, label: Name, t: text }
        - { k: vip, label: VIP, t: boolean }
vars:
  - { key: route, t: text, value: standard }
steps:
  - id: lookup
    use: component.crm.lookup@1
    with:
      name: "{{triggers.start.name}}"
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: VIP
        when: "{{triggers.start.vip}}"
        steps:
          - id: mark
            use: core.set_var@1
            with: { key: route, value: "priority for {{steps.lookup.customer}}" }
          - id: priority
            use: component.mail.send@1
            with:
              to: "{{var.route}}"
      - label: Standard
        when: "{{!triggers.start.vip}}"
        steps:
          - id: standard
            use: component.mail.send@1
            with:
              to: "{{steps.lookup.customer}}"
  - id: after
    use: component.mail.send@1
    with:
      to: "{{var.route}}"
`

func controlInput(vip any) RunInput {
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "vip": vip}
	return in
}

func TestEngineRunsTheChosenBranchAndTracesTheForkAfterIt(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	result, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), controlInput(true))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := Result{
		Status: StatusSucceeded,
		Steps: []StepResult{
			{ID: "lookup", Use: "component.crm.lookup@1", Output: map[string]any{"customer": "cust-Ada"}},
			{ID: "mark", Use: "core.set_var@1"},
			{ID: "priority", Use: "component.mail.send@1", Output: map[string]any{"sent": "to priority for cust-Ada"}},
			{ID: "split", Use: "core.fork@1"},
			{ID: "after", Use: "component.mail.send@1", Output: map[string]any{"sent": "to priority for cust-Ada"}},
		},
		Vars: map[string]any{"route": "priority for cust-Ada"},
	}
	result.Execution = hatua.Execution{}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("result =\n%#v\nwant\n%#v", result, want)
	}
}

func TestEngineSkipsABranchWhoseConditionDoesNotHold(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	result, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), controlInput(false))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var trace []string
	for _, step := range result.Steps {
		trace = append(trace, step.ID)
	}
	if want := []string{"lookup", "standard", "split", "after"}; !slices.Equal(trace, want) {
		t.Fatalf("trace = %v, want %v", trace, want)
	}
	if want := map[string]any{"route": "standard"}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v", result.Vars, want)
	}
}

func TestEngineFailsAForkWhoseConditionIsNotABoolean(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, `
id: wf_null_when
name: Null when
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
      - label: Never
        when: "{{triggers.start.name == 'Bob'}}"
        steps:
          - { id: bob, use: component.mail.send@1, with: { to: bob } }
      - label: Null
        when: "{{null}}"
        steps:
          - { id: never, use: component.mail.send@1, with: { to: never } }
      - label: Always
        steps:
          - { id: fallback, use: component.mail.send@1, with: { to: fallback } }
`)

	result, err := engine.Run(context.Background(), def, startInput())
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "split" || stepErr.Use != "core.fork@1" {
		t.Fatalf("err = %v, want a *StepError naming split", err)
	}
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) || templateErr.Field != "branches[1].when" {
		t.Fatalf("err = %v, want a *TemplateError naming branches[1].when", err)
	}
	var conditionErr *ConditionError
	if !errors.As(err, &conditionErr) || conditionErr.Actual != expressions.TypeNull {
		t.Fatalf("err = %v, want a *ConditionError for null", err)
	}
	if got := errorType(err, nil); got != ErrorTypeExpression {
		t.Fatalf("errorType = %q, want %q", got, ErrorTypeExpression)
	}
	if !isCatchable(err) {
		t.Fatalf("isCatchable(%v) = false, want a failed condition catchable", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "split" || len(result.Steps) != 0 {
		t.Fatalf("result = %+v, want failed at split with nothing completed", result)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineCancelledDuringANestedStep(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(rec)
	handlers["component.mail.send@1"] = rec.handler("component.mail.send@1", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		return nil, ctx.Err()
	})
	engine := newTestEngine(t, handlers)

	result, err := engine.walkRun(ctx, loadDefinition(t, controlFlowDefinition), controlInput(true))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	var cancelled *cancelError
	if errors.As(err, &cancelled) {
		t.Fatalf("err = %#v, want the cancellation without the engine's internal marker", err)
	}
	if result.Status != StatusCancelled || result.FailedStep != "priority" || result.Err != err {
		t.Fatalf("result = %+v, want cancelled at priority", result)
	}
	var trace []string
	for _, step := range result.Steps {
		trace = append(trace, step.ID)
	}
	if want := []string{"lookup", "mark"}; !slices.Equal(trace, want) {
		t.Fatalf("trace = %v, want %v", trace, want)
	}
}

func TestEngineRefusesAnUnsupportedStepNestedInABranch(t *testing.T) {
	for _, tc := range []struct {
		name, use, yaml string
	}{
		{"host step holding a region", "component.mail.send@1", `
          - { id: inner, use: component.mail.send@1, with: { to: a } }`},
		{"fork holding a region", "core.fork@1", `
          - id: inner
            use: core.fork@1
            branches:
              - label: A
                steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]
              - label: B
                steps: [{ id: b, use: component.mail.send@1, with: { to: b } }]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := newTestEngine(t, standardHandlers(rec))
			def, err := hatua.LoadDefinition([]byte(`
id: wf_nested
name: Nested
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    with: { name: Ada }
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: Ada
        when: "{{triggers.start.name == 'Ada'}}"
        steps:` + tc.yaml + `
      - label: Otherwise
        when: "{{triggers.start.name != 'Ada'}}"
        steps: []
`))
			if err != nil {
				t.Fatalf("LoadDefinition: %v", err)
			}
			holdRegion(&def.Steps[1].Branches[0].Steps[0])

			result, err := engine.Run(context.Background(), *def, startInput())
			var unsupported *UnsupportedStepError
			if !errors.As(err, &unsupported) || unsupported.StepID != "inner" || unsupported.Use != tc.use {
				var invalid *InvalidDefinitionError
				if errors.As(err, &invalid) {
					t.Fatalf("definition refused as invalid: %v", invalid.Diagnostics)
				}
				t.Fatalf("err = %v, want *UnsupportedStepError naming inner / %s", err, tc.use)
			}
			if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
				t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
			}
		})
	}
}

func TestEngineRefusesAMissingHandlerNestedInABranch(t *testing.T) {
	rec := &recorder{}
	handlers := standardHandlers(rec)
	delete(handlers, "component.mail.send@1")
	engine := newTestEngine(t, handlers)

	_, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), controlInput(false))
	var missing *MissingHandlersError
	if !errors.As(err, &missing) || !slices.Equal(missing.Verbs, []string{"component.mail.send@1"}) {
		t.Fatalf("err = %v, want *MissingHandlersError naming mail.send", err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineRecordsACoreMapsEntriesAsItsOutput(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, `
id: wf_map
name: Map
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: shape
    use: core.map@1
    with:
      entries:
        - { key: greeting, value: "Dear {{triggers.start.name}}", type: text }
        - { key: count, value: "{{1 + 2}}", type: number }
  - id: notify
    use: component.mail.send@1
    with:
      to: "{{steps.shape.greeting}} x{{steps.shape.count}}"
`)

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := map[string]any{"greeting": "Dear Ada", "count": 3.0}; !reflect.DeepEqual(result.Steps[0].Output, want) {
		t.Fatalf("core.map output = %#v, want %#v", result.Steps[0].Output, want)
	}
	shape := stepRun(t, result.Execution.Steps, "shape")
	if want := map[string]any{"entries": map[string]any{"greeting": "Dear Ada", "count": 3.0}}; !reflect.DeepEqual(shape.ResolvedInput, want) {
		t.Fatalf("core.map resolved_input = %#v, want %#v", shape.ResolvedInput, want)
	}
	if want := "to Dear Ada x3"; result.Steps[1].Output["sent"] != want {
		t.Fatalf("notify output = %v, want sent %q", result.Steps[1].Output, want)
	}
}

func TestEngineRefusesAManualPayloadThatDoesNotFitItsInputs(t *testing.T) {
	def := loadDefinition(t, `
id: wf_payload
name: Payload
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
    with:
      inputs:
        - { k: name, label: Name, t: text }
        - { k: count, label: Count, t: number }
        - k: lines
          label: Lines
          t: list
          of:
            - { k: sku, label: SKU, t: text }
steps:
  - id: lookup
    use: component.crm.lookup@1
    with:
      name: "{{triggers.start.name}}"
`)
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    []PayloadInput
	}{
		{
			name:    "missing and null inputs",
			payload: map[string]any{"name": nil, "lines": []any{}},
			want: []PayloadInput{
				{Path: "name", Want: "text"},
				{Path: "count", Want: "number"},
			},
		},
		{
			name:    "wrong types at every level",
			payload: map[string]any{"name": 7, "count": "7", "lines": []any{map[string]any{"sku": 1}, "x"}},
			want: []PayloadInput{
				{Path: "name", Want: "text", Got: expressions.TypeNumber},
				{Path: "count", Want: "number", Got: expressions.TypeText},
				{Path: "lines[0].sku", Want: "text", Got: expressions.TypeNumber},
				{Path: "lines[1]", Want: "object", Got: expressions.TypeText},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := newTestEngine(t, standardHandlers(rec))
			in := startInput()
			in.Payload = tc.payload

			result, err := engine.Run(context.Background(), def, in)
			var payloadErr *PayloadError
			if !errors.As(err, &payloadErr) || payloadErr.Trigger != "start" {
				t.Fatalf("err = %v, want *PayloadError naming start", err)
			}
			if !reflect.DeepEqual(payloadErr.Inputs, tc.want) {
				t.Fatalf("inputs = %+v, want %+v", payloadErr.Inputs, tc.want)
			}
			if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
				t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
			}
		})
	}
}

func TestEngineAcceptsAManualPayloadThatFitsItsInputs(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	result, err := engine.Run(context.Background(), loadDefinition(t, controlFlowDefinition), RunInput{
		RunID:   "run_1",
		Trigger: "start",
		Payload: map[string]any{"name": "Ada", "vip": false, "extra": 1},
		Now:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %+v, %v; want a payload with an undeclared extra key accepted", result, err)
	}
}

func TestScopeNestedSharesVariablesButKeepsItsOutputs(t *testing.T) {
	scope := newScope(expressions.CoreFunctions())
	scope.RecordOutput("before", map[string]any{"x": 1})
	scope.SetVar("v", "outer")

	child := scope.nested()
	child.RecordOutput("inside", map[string]any{"y": 2})
	child.SetVar("v", "inner")

	if _, ok := child.Context().Steps["before"]; !ok {
		t.Fatalf("nested scope cannot read a Step recorded before it")
	}
	if _, ok := scope.Context().Steps["inside"]; ok {
		t.Fatalf("an output recorded in a nested scope is readable outside it")
	}
	if got := scope.Context().Vars["v"]; got != "inner" {
		t.Fatalf("var.v = %v after a nested write, want inner", got)
	}
}

// typedTestError names its own type, as a Host's error does.
type typedTestError struct{ kind string }

func (e *typedTestError) Error() string     { return "typed: " + e.kind }
func (e *typedTestError) ErrorType() string { return e.kind }

func TestErrorTypeReadsTheFirstTypeInTheChain(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"untyped", errors.New("boom"), ErrorTypeError},
		{"host type through a StepError", &StepError{StepID: "s", Use: "component.x.y@1", Err: &typedTestError{kind: "timeout"}}, "timeout"},
		{"template", &StepError{Err: &TemplateError{Field: "to", Err: errors.New("missing")}}, ErrorTypeExpression},
		{"joined templates", errors.Join(&TemplateError{Field: "a"}, &TemplateError{Field: "b"}), ErrorTypeExpression},
		{"node field", &StepError{Err: &FieldError{Field: "count", Err: ErrFieldType}}, ErrorTypeDecode},
		{"list", &StepError{Err: &ListError{Actual: expressions.TypeText}}, ErrorTypeList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorType(tc.err, nil); got != tc.want {
				t.Fatalf("errorType(%v, nil) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsCatchableRefusesACancellationAnywhereInTheChain(t *testing.T) {
	stepErr := &StepError{StepID: "s", Use: "component.x.y@1", Err: errors.New("boom")}
	if !isCatchable(stepErr) {
		t.Fatalf("isCatchable(%v) = false, want a Step error catchable", stepErr)
	}
	cancelled := &cancelError{err: fmt.Errorf("runner: run cancelled: %w", stepErr)}
	if isCatchable(cancelled) {
		t.Fatalf("isCatchable(%v) = true, want a cancellation uncatchable", cancelled)
	}
	if wrapped := fmt.Errorf("outer: %w", cancelled); isCatchable(wrapped) {
		t.Fatalf("isCatchable(%v) = true, want a wrapped cancellation uncatchable", wrapped)
	}
}

// loopEngine is an engine over the standard Handlers with the given options.
func loopEngine(t *testing.T, rec *recorder, opts ...Option) *served {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range standardHandlers(rec) {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), append([]Option{WithRunContext(engineContextKeys)}, opts...)...)
	return engine
}

// traceOf is the ids of the Steps a run completed, in order.
func traceOf(result Result) []string {
	trace := []string{}
	for _, step := range result.Steps {
		trace = append(trace, step.ID)
	}
	return trace
}

// sentTo is the `to` field of every mail.send call, in order.
func sentTo(rec *recorder) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := []string{}
	for _, c := range rec.calls {
		if c.verb == "component.mail.send@1" {
			out = append(out, c.fields["to"].(string))
		}
	}
	return out
}

// repeatDefinition counts up in a Board variable until it reaches the given
// limit, sending the count on every pass, then sends once after the loop.
func repeatDefinition(until string) string {
	return `
id: wf_repeat
name: Repeat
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
    until: "` + until + `"
    steps:
      - id: bump
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
      - id: send
        use: component.mail.send@1
        with: { to: "{{var.count}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "done at {{var.count}}" }
`
}

func TestEngineRepeatsItsBodyUntilTheConditionHolds(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{var.count >= 3}}")), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"bump", "send", "bump", "send", "bump", "send", "loop", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"1", "2", "3", "done at 3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := map[string]any{"count": 3.0}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v", result.Vars, want)
	}
}

func TestEngineRepeatRunsItsBodyOnceWhenUntilAlreadyHolds(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{true}}")), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"bump", "send", "loop", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestEngineRepeatFailsAnUntilThatIsNotABoolean(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{null}}")), startInput())
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) || templateErr.Field != "until" {
		t.Fatalf("err = %v, want a *TemplateError naming until", err)
	}
	if !isCatchable(err) || errorType(err, nil) != ErrorTypeExpression {
		t.Fatalf("err = %v, want a catchable expression error", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "loop" {
		t.Fatalf("result = %+v, want failed at loop", result)
	}
	if want := []string{"bump", "send"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestEngineRepeatMayRunExactlyItsCeiling(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec, WithRepeatCeiling(3))

	_, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{var.count >= 3}}")), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"1", "2", "3", "done at 3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
}

func TestEngineRepeatPastItsCeilingFailsTheRunUncatchably(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec, WithRepeatCeiling(3))

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{false}}")), startInput())
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) || ceiling.StepID != "loop" || ceiling.Ceiling != 3 {
		t.Fatalf("err = %v, want a *RepeatCeilingError naming loop and 3", err)
	}
	if isCatchable(err) {
		t.Fatalf("isCatchable(%v) = true, want a breached ceiling uncatchable", err)
	}
	if wrapped := (&StepError{StepID: "outer", Use: "component.x.y@1", Err: err}); isCatchable(wrapped) {
		t.Fatalf("isCatchable(%v) = true, want a wrapped breached ceiling uncatchable", wrapped)
	}
	if result.Status != StatusFailed || result.FailedStep != "loop" || result.Err != err {
		t.Fatalf("result = %+v, want failed at loop", result)
	}
	if want := []string{"1", "2", "3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := []string{"bump", "send", "bump", "send", "bump", "send"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestEngineRepeatCeilingDefaultsToAThousandPasses(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{false}}")), startInput())
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) || ceiling.Ceiling != DefaultRepeatCeiling {
		t.Fatalf("err = %v, want a *RepeatCeilingError at %d", err, DefaultRepeatCeiling)
	}
	if DefaultRepeatCeiling != 1000 {
		t.Fatalf("DefaultRepeatCeiling = %d, want 1000", DefaultRepeatCeiling)
	}
	if got := len(sentTo(rec)); got != 1000 {
		t.Fatalf("body ran %d times, want 1000", got)
	}
	if got := result.Vars["count"]; got != 1000.0 {
		t.Fatalf("var.count = %v, want 1000", got)
	}
}

func TestNewRunnerRefusesARepeatCeilingOutsideTheRestorableRange(t *testing.T) {
	for _, n := range []int{0, -1, maxRestoredPasses + 1} {
		_, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithRepeatCeiling(n))
		if !errors.Is(err, ErrRepeatCeiling) {
			t.Fatalf("NewRunner(WithRepeatCeiling(%d)) err = %v, want ErrRepeatCeiling", n, err)
		}
	}
}

func TestNewRunnerAcceptsARepeatCeilingOfTheMostPassesRestored(t *testing.T) {
	runner, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithRepeatCeiling(maxRestoredPasses))
	if err != nil || runner.engine.repeatCeiling != maxRestoredPasses {
		t.Fatalf("NewRunner(WithRepeatCeiling(%d)) = %v; want it accepted", maxRestoredPasses, err)
	}
}

func TestEngineMaxConcurrentBranchesDefaultsToEight(t *testing.T) {
	engine := newServed(t, NewRegistry(), nil, NewMemoryStore())
	if DefaultMaxConcurrentBranches != 8 || engine.maxConcurrentBranches != DefaultMaxConcurrentBranches {
		t.Fatalf("maxConcurrentBranches = %d, want %d (8)", engine.maxConcurrentBranches, DefaultMaxConcurrentBranches)
	}
}

func TestWithMaxConcurrentBranchesSetsTheBound(t *testing.T) {
	engine := newServed(t, NewRegistry(), nil, NewMemoryStore(), WithMaxConcurrentBranches(3))
	if engine.maxConcurrentBranches != 3 {
		t.Fatalf("maxConcurrentBranches = %d, want 3", engine.maxConcurrentBranches)
	}
}

func TestNewRunnerRefusesMaxConcurrentBranchesBelowOne(t *testing.T) {
	for _, n := range []int{0, -1} {
		_, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithMaxConcurrentBranches(n))
		if !errors.Is(err, ErrMaxConcurrentBranches) {
			t.Fatalf("NewRunner(WithMaxConcurrentBranches(%d)) err = %v, want ErrMaxConcurrentBranches", n, err)
		}
	}
}

func TestEngineMaxRunBranchesDefaultsToSixtyFour(t *testing.T) {
	engine := newServed(t, NewRegistry(), nil, NewMemoryStore())
	if DefaultMaxRunBranches != 64 || engine.maxRunBranches != DefaultMaxRunBranches {
		t.Fatalf("maxRunBranches = %d, want %d (64)", engine.maxRunBranches, DefaultMaxRunBranches)
	}
}

func TestWithMaxRunBranchesSetsTheBudget(t *testing.T) {
	engine := newServed(t, NewRegistry(), nil, NewMemoryStore(), WithMaxRunBranches(3))
	if engine.maxRunBranches != 3 {
		t.Fatalf("maxRunBranches = %d, want 3", engine.maxRunBranches)
	}
}

func TestNewRunnerRefusesMaxRunBranchesBelowOne(t *testing.T) {
	for _, n := range []int{0, -1} {
		_, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithMaxRunBranches(n))
		if !errors.Is(err, ErrMaxRunBranches) {
			t.Fatalf("NewRunner(WithMaxRunBranches(%d)) err = %v, want ErrMaxRunBranches", n, err)
		}
	}
}

func TestEngineRepeatCeilingCountsPassesPerEntryIntoTheLoop(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec, WithRepeatCeiling(2))
	def := loadDefinition(t, `
id: wf_repeat_entries
name: Repeat entries
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
    with:
      inputs:
        - { k: items, label: Items, t: list }
vars:
  - { key: n, t: number, value: 0 }
steps:
  - id: each
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: reset
        use: core.set_var@1
        with: { key: n, value: 0 }
      - id: loop
        use: core.repeat@1
        until: "{{var.n >= 2}}"
        steps:
          - id: bump
            use: core.set_var@1
            with: { key: n, value: "{{var.n + 1}}" }
`)

	result, err := engine.Run(context.Background(), def, itemsInput([]any{1, 2, 3}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.Count(strings.Join(traceOf(result), " "), "bump"); got != 6 {
		t.Fatalf("trace = %v, want six passes of bump across three entries", traceOf(result))
	}
}

// forEachDefinition sends to each element of the `items` input, then once
// after the loop.
const forEachDefinition = `
id: wf_for_each
name: For each
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
    with:
      inputs:
        - { k: name, label: Name, t: text }
        - { k: items, label: Items, t: list }
vars:
  - { key: seen, t: number, value: 0 }
steps:
  - id: each
    use: core.for_each@1
    with: { list: "{{triggers.start.items}}" }
    steps:
      - id: count
        use: core.set_var@1
        with: { key: seen, value: "{{var.seen + 1}}" }
      - id: send
        use: component.mail.send@1
        with: { to: "{{steps.each.item}} #{{var.seen}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "after {{var.seen}}" }
`

func itemsInput(items any) RunInput {
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": items}
	return in
}

func TestEngineForEachBindsEachItemForItsBody(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, forEachDefinition), itemsInput([]any{"a", "b", "c"}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"a #1", "b #2", "c #3", "after 3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := []string{"count", "send", "count", "send", "count", "send", "each", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if result.Steps[6].Output != nil {
		t.Fatalf("each traced with output %v, want none", result.Steps[6].Output)
	}
}

func TestEngineForEachOverAnEmptyListRunsNoPasses(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)

	result, err := engine.Run(context.Background(), loadDefinition(t, forEachDefinition), itemsInput([]any{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"each", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"after 0"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
}

func TestEngineForEachFailsAListThatIsNotAList(t *testing.T) {
	for _, tc := range []struct {
		name, list string
		want       expressions.ValueType
	}{
		{"null", "{{null}}", expressions.TypeNull},
		{"text", "{{triggers.start.items[0]}}", expressions.TypeText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := loopEngine(t, rec)
			def := loadDefinition(t, strings.Replace(forEachDefinition, "{{triggers.start.items}}", tc.list, 1))

			result, err := engine.Run(context.Background(), def, itemsInput([]any{"a"}))
			var stepErr *StepError
			if !errors.As(err, &stepErr) || stepErr.StepID != "each" || stepErr.Use != hatua.ForEachVerb {
				t.Fatalf("err = %v, want a *StepError naming each", err)
			}
			var listErr *ListError
			if !errors.As(err, &listErr) || listErr.Actual != tc.want {
				t.Fatalf("err = %v, want a *ListError for %s", err, tc.want)
			}
			if got := errorType(err, nil); got != ErrorTypeList {
				t.Fatalf("errorType = %q, want %q", got, ErrorTypeList)
			}
			if !isCatchable(err) {
				t.Fatalf("isCatchable(%v) = false, want a list error catchable", err)
			}
			if result.Status != StatusFailed || result.FailedStep != "each" || len(result.Steps) != 0 {
				t.Fatalf("result = %+v, want failed at each with nothing completed", result)
			}
			if got := rec.verbs(); len(got) != 0 {
				t.Fatalf("handlers called = %v, want none", got)
			}
		})
	}
}

func TestEngineCoreEndInsideALoopStopsTheRun(t *testing.T) {
	rec := &recorder{}
	engine := loopEngine(t, rec)
	def := loadDefinition(t, strings.Replace(forEachDefinition, `      - id: send
        use: component.mail.send@1`, `      - id: decide
        use: core.fork@1
        concurrent: false
        branches:
          - label: First
            when: "{{var.seen == 1}}"
            steps:
              - id: stop
                use: core.end@1
          - label: Otherwise
            when: "{{var.seen != 1}}"
            steps: []
      - id: send
        use: component.mail.send@1`, 1))

	result, err := engine.Run(context.Background(), def, itemsInput([]any{"a", "b"}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"count", "stop"}; !slices.Equal(traceOf(result), want) || !result.Ended {
		t.Fatalf("trace = %v, ended = %v; want %v and ended", traceOf(result), result.Ended, want)
	}
}

func TestEngineLoopBodyOutputsAreNotReadableAfterTheLoop(t *testing.T) {
	for _, tc := range []struct {
		name, def string
		in        RunInput
	}{
		{"repeat", repeatDefinition("{{var.count >= 2}}"), startInput()},
		{"for_each", forEachDefinition, itemsInput([]any{"a", "b"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := loopEngine(t, rec)
			handlers, err := engine.check(loadDefinition(t, tc.def), false)
			if err != nil {
				t.Fatalf("check: %v", err)
			}
			def := loadDefinition(t, tc.def)
			scope := newScope(engine.functions)
			scope.SetTrigger(tc.in.Trigger, tc.in.Payload)
			for _, v := range def.Vars {
				scope.SetVar(v.Key, v.Value)
			}
			run := &boardRun{engine: engine.engine, def: def, board: hatua.RootBoard, handlers: handlers}
			if _, err := run.steps(context.Background(), scope, def.Steps); err != nil {
				t.Fatalf("steps: %v", err)
			}
			steps := scope.Context().Steps
			if want := []string{"after"}; !slices.Equal(slices.Sorted(maps.Keys(steps)), want) {
				t.Fatalf("steps readable after the loop = %v, want %v", slices.Sorted(maps.Keys(steps)), want)
			}
		})
	}
}

// tryDefinition is a Board holding one `core.try`, guard, configured by with
// and running body, whose handler sends the failure it reads as
// "<type>|<step>|<message>"; one Step after the try sends how many attempts
// the body started, counted in a Board variable.
func tryDefinition(with, body string) string {
	if with != "" {
		with = "\n    with: " + with
	}
	return `
id: wf_try
name: Try
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: tries, t: number, value: 0 }
steps:
  - id: guard
    use: core.try@1` + with + `
    steps:
      - id: count
        use: core.set_var@1
        with: { key: tries, value: "{{var.tries + 1}}" }` + body + `
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}|{{steps.guard.error.step}}|{{steps.guard.error.message}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "after {{var.tries}}" }
`
}

// lookupBody is a try body that looks the customer up and mails them.
const lookupBody = `
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
      - id: notify
        use: component.mail.send@1
        with: { to: "{{steps.lookup.customer}}" }`

// failingLookup is a crm.lookup Handler that returns errs in order, one per
// call, and succeeds once they run out.
func failingLookup(errs ...error) Handler {
	var mu sync.Mutex
	calls := 0
	return func(_ context.Context, f map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= len(errs) {
			return nil, errs[calls-1]
		}
		return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
	}
}

// tryEngine is an engine whose mail.send is the standard one and whose
// crm.lookup is lookup, both recorded by rec.
func tryEngine(t *testing.T, rec *recorder, lookup Handler, opts ...Option) *served {
	t.Helper()
	reg := NewRegistry()
	if err := reg.Register("component.crm.lookup@1", rec.handler("component.crm.lookup@1", lookup)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := reg.Register("component.mail.send@1", standardHandlers(rec)["component.mail.send@1"]); err != nil {
		t.Fatalf("Register: %v", err)
	}
	engine := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), append([]Option{WithRunContext(engineContextKeys)}, opts...)...)
	return engine
}

// lookups is how many times crm.lookup was called.
func lookups(rec *recorder) int {
	return strings.Count(strings.Join(rec.verbs(), " "), "component.crm.lookup@1")
}

func TestEngineTryRetriesItsBodyUntilItSucceeds(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy"), errors.New("busy")))

	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("{ attempts: 3 }", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"count", "count", "count", "lookup", "notify", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"cust-Ada", "after 3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := map[string]any{"tries": 3.0}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v", result.Vars, want)
	}
}

func TestEngineTryFailsBeforeItsBodyWhenAttemptsIsAboveTheMostAttempts(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")))
	def := loadDefinition(t, tryDefinition("{ attempts: 1e20 }", lookupBody))

	run, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "guard" {
		t.Fatalf("err = %v, want a *StepError at guard", err)
	}
	if !strings.Contains(err.Error(), "above the most attempts of 1000") {
		t.Fatalf("err = %v, want it to name the most attempts", err)
	}
	if len(run.trace) != 0 || len(rec.verbs()) != 0 {
		t.Fatalf("trace = %v, handlers called = %v; want neither the body nor the handler run", run.trace, rec.verbs())
	}
}

func TestEngineTryFailsBeforeItsBodyOnANaNAttemptsOrBackoff(t *testing.T) {
	for _, c := range []struct{ with, want string }{
		{"{ attempts: .nan }", "attempts is not a number"},
		{"{ attempts: 2, backoff_ms: .nan }", "backoff_ms is not a number"},
	} {
		t.Run(c.with, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, failingLookup(errors.New("busy")))
			def := loadDefinition(t, tryDefinition(c.with, lookupBody))

			run, _, _, err := runUnchecked(t, engine, def)
			var stepErr *StepError
			if !errors.As(err, &stepErr) || stepErr.StepID != "guard" {
				t.Fatalf("err = %v, want a *StepError at guard", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to say %q", err, c.want)
			}
			if len(run.trace) != 0 || len(rec.verbs()) != 0 {
				t.Fatalf("trace = %v, handlers called = %v; want neither the body nor the handler run", run.trace, rec.verbs())
			}
		})
	}
}

func TestEngineTryFailsBeforeItsBodyOnANonNumericAttemptsOrBackoff(t *testing.T) {
	for _, c := range []struct{ with, want string }{
		{"{ attempts: true }", "attempts is boolean, not a number"},
		{"{ attempts: 2, backoff_ms: [1] }", "backoff_ms is list, not a number"},
	} {
		t.Run(c.with, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, failingLookup(errors.New("busy")))
			def := loadDefinition(t, tryDefinition(c.with, lookupBody))

			run, _, _, err := runUnchecked(t, engine, def)
			var stepErr *StepError
			if !errors.As(err, &stepErr) || stepErr.StepID != "guard" {
				t.Fatalf("err = %v, want a *StepError at guard", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to say %q", err, c.want)
			}
			if len(run.trace) != 0 || len(rec.verbs()) != 0 {
				t.Fatalf("trace = %v, handlers called = %v; want neither the body nor the handler run", run.trace, rec.verbs())
			}
		})
	}
}

func TestEngineTryAttemptsAreNotBoundedByTheRepeatCeiling(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy"), errors.New("busy")), WithRepeatCeiling(2))

	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("{ attempts: 3 }", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"count", "count", "count", "lookup", "notify", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want the body run all three attempts", traceOf(result))
	}
}

func TestEngineTryAcceptsAttemptsEqualToTheMostAttempts(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup())

	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("{ attempts: 1000 }", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"count", "lookup", "notify", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want the body run once", traceOf(result))
	}
}

func TestEngineTryRunsItsHandlerWithTheFailureOnceAttemptsRunOut(t *testing.T) {
	rec := &recorder{}
	timeout := &typedTestError{kind: "timeout"}
	engine := tryEngine(t, rec, failingLookup(timeout, timeout))

	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("{ attempts: 2 }", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != StatusSucceeded {
		t.Fatalf("status = %q, want the handled failure to let the run succeed", result.Status)
	}
	if want := []string{"count", "count", "warn", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"timeout|lookup|typed: timeout", "after 2"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if guard := result.Steps[3]; guard.Output != nil {
		t.Fatalf("guard traced with output %v, want none", guard.Output)
	}
}

func TestEngineTryRunsItsBodyOnceWhenAttemptsIsBlankByTheValidatorsWhitespaceSet(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup())

	_, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition(`{ attempts: "\uFEFF" }`, lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := lookups(rec); got != 1 {
		t.Fatalf("crm.lookup called %d times, want 1", got)
	}
	if want := []string{"cust-Ada", "after 1"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
}

func TestEngineTryRunsItsBodyOnceWhenAttemptsIsLeftEmpty(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")))

	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := lookups(rec); got != 1 {
		t.Fatalf("crm.lookup called %d times, want 1", got)
	}
	if want := []string{"error|lookup|busy", "after 1"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := []string{"count", "warn", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestEngineTryTracesTheBodyStepsAFailedAttemptCompleted(t *testing.T) {
	rec := &recorder{}
	calls := 0
	engine := tryEngine(t, rec, func(_ context.Context, f map[string]any) (map[string]any, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("second lookup failed")
		}
		return map[string]any{"customer": "cust-" + f["name"].(string)}, nil
	})
	def := loadDefinition(t, tryDefinition("", lookupBody+`
      - id: again
        use: component.crm.lookup@1
        with: { name: "{{steps.notify.sent}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"count", "lookup", "notify", "warn", "guard", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"cust-Ada", "error|again|second lookup failed", "after 1"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
}

func TestEngineTryNamesTheFailuresType(t *testing.T) {
	forkBody := `
      - id: decide
        use: core.fork@1
        concurrent: false
        branches:
          - label: Never
            when: "{{null}}"
            steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]
          - label: Always
            steps: []`
	eachBody := `
      - id: each
        use: core.for_each@1
        with: { list: "{{triggers.start.name}}" }
        steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]`
	for _, tc := range []struct {
		name, body string
		lookup     Handler
		want       string
	}{
		{"host type", lookupBody, failingLookup(&typedTestError{kind: "unavailable"}), "unavailable|lookup|typed: unavailable"},
		{"untyped", lookupBody, failingLookup(errors.New("boom")), "error|lookup|boom"},
		{"expression", forkBody, failingLookup(), "expression|decide|"},
		{"list", eachBody, failingLookup(), "list|each|runner: list resolved to text, not a list"},
		{"decode", lookupBody, decodingLookup(t), "decode|lookup|runner: field name:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, tc.lookup)

			result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("", tc.body)), startInput())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			sent := sentTo(rec)
			if len(sent) != 2 || !strings.HasPrefix(sent[0], tc.want) {
				t.Fatalf("sent to %v, want the handler's message to start %q", sent, tc.want)
			}
			if result.Status != StatusSucceeded {
				t.Fatalf("status = %q, want succeeded", result.Status)
			}
		})
	}
}

// decodingLookup is a crm.lookup Node whose input cannot hold the text name
// it is given, so it fails with a *FieldError.
func decodingLookup(t *testing.T) Handler {
	t.Helper()
	type in struct {
		Name int `hatua:"name"`
	}
	h, err := Node[in, map[string]any](func(context.Context, in) (map[string]any, error) {
		return map[string]any{}, nil
	}).Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	return h
}

func TestEngineTryNamesTheInnermostStepThatFailed(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"inside a fork", `
      - id: decide
        use: core.fork@1
        concurrent: false
        branches:
          - label: Ada
            when: "{{triggers.start.name == 'Ada'}}"
            steps: [{ id: deep, use: component.crm.lookup@1, with: { name: x } }]
          - label: Otherwise
            when: "{{triggers.start.name != 'Ada'}}"
            steps: []`, "error|deep|down"},
		{"in a nested try's failing handler", `
      - id: inner
        use: core.try@1
        steps:
          - { id: first, use: component.crm.lookup@1, with: { name: x } }
        handler:
          - { id: fallback, use: component.crm.lookup@1, with: { name: "{{steps.inner.error.step}}" } }`, "error|fallback|down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, failingLookup(errors.New("down"), errors.New("down")))

			result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("", tc.body)), startInput())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if want := []string{tc.want, "after 1"}; !slices.Equal(sentTo(rec), want) {
				t.Fatalf("sent to %v, want %v", sentTo(rec), want)
			}
			if slices.Contains(traceOf(result), "inner") {
				t.Fatalf("trace = %v, want the inner try, whose handler failed, untraced", traceOf(result))
			}
		})
	}
}

func TestEngineTryWhoseHandlerFailsFailsWithTheHandlersError(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("down"), errors.New("also down")))
	def := loadDefinition(t, strings.Replace(tryDefinition("", lookupBody), `      - id: warn
        use: component.mail.send@1
        with: { to:`, `      - id: warn
        use: component.crm.lookup@1
        with: { name:`, 1))

	result, err := engine.Run(context.Background(), def, startInput())
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "warn" || stepErr.Err.Error() != "also down" {
		t.Fatalf("err = %v, want the handler's own error at warn", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "warn" {
		t.Fatalf("result = %+v, want failed at warn", result)
	}
	if want := []string{"count"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v: neither the try nor the Step after it", traceOf(result), want)
	}
}

func TestEngineTryNeverCatchesABreachedRepeatCeiling(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(), WithRepeatCeiling(2))
	def := loadDefinition(t, tryDefinition("{ attempts: 2 }", `
      - id: loop
        use: core.repeat@1
        until: "{{false}}"
        steps: [{ id: spin, use: component.crm.lookup@1, with: { name: x } }]`))

	result, err := engine.Run(context.Background(), def, startInput())
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) || ceiling.StepID != "loop" {
		t.Fatalf("err = %v, want the *RepeatCeilingError at loop", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "loop" {
		t.Fatalf("result = %+v, want failed at loop", result)
	}
	if got := lookups(rec); got != 2 {
		t.Fatalf("crm.lookup called %d times, want 2: one attempt, never retried", got)
	}
	if len(sentTo(rec)) != 0 || result.Vars["tries"] != 1.0 {
		t.Fatalf("sent to %v, tries = %v; want no handler and one attempt", sentTo(rec), result.Vars["tries"])
	}
}

func TestEngineTryNeverCatchesANestedTryAboveTheMostAttempts(t *testing.T) {
	// The Run State cannot record .inf, a failure an enclosing try catches, so
	// that case holds only while the limit is checked first.
	for _, attempts := range []string{"1001", ".inf"} {
		t.Run(attempts, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, failingLookup())
			def := loadDefinition(t, tryDefinition("{ attempts: 2 }", `
      - id: inner
        use: core.try@1
        with: { attempts: `+attempts+` }
        steps: [{ id: lookup, use: component.crm.lookup@1, with: { name: x } }]
        handler: [{ id: rescue, use: component.mail.send@1, with: { to: rescue } }]`))

			result, err := engine.Run(context.Background(), def, startInput())
			var stepErr *StepError
			if !errors.As(err, &stepErr) || stepErr.StepID != "inner" {
				t.Fatalf("err = %v, want a *StepError at inner", err)
			}
			if !strings.Contains(err.Error(), "above the most attempts of 1000") {
				t.Fatalf("err = %v, want it to name the most attempts", err)
			}
			if result.Status != StatusFailed || result.FailedStep != "inner" {
				t.Fatalf("result = %+v, want failed at inner", result)
			}
			if len(rec.verbs()) != 0 || result.Vars["tries"] != 1.0 {
				t.Fatalf("handlers called = %v, tries = %v; want none and one attempt", rec.verbs(), result.Vars["tries"])
			}
		})
	}
}

func TestEngineTryNeverCatchesACancelledRun(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	engine := tryEngine(t, rec, func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		<-ctx.Done()
		return nil, errors.New("lookup abandoned")
	})

	result, err := engine.walkRun(ctx, loadDefinition(t, tryDefinition("{ attempts: 3 }", lookupBody)), startInput())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	if result.Status != StatusCancelled || result.FailedStep != "lookup" {
		t.Fatalf("result = %+v, want cancelled at lookup", result)
	}
	if got := lookups(rec); got != 1 || len(sentTo(rec)) != 0 {
		t.Fatalf("crm.lookup called %d times, sent to %v; want one attempt and no handler", got, sentTo(rec))
	}
}

func TestEngineTryWaitsItsBackoffBetweenAttempts(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy"), errors.New("busy")))

	start := time.Now()
	result, err := engine.Run(context.Background(), loadDefinition(t, tryDefinition("{ attempts: 3, backoff_ms: 15 }", lookupBody)), startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 30*time.Millisecond {
		t.Fatalf("run took %v, want at least two waits of 15ms", elapsed)
	}
	if got := lookups(rec); got != 3 || result.Status != StatusSucceeded {
		t.Fatalf("crm.lookup called %d times, status %q; want 3 and succeeded", got, result.Status)
	}
}

func TestEngineTryBackoffIsInterruptedByACancelledRun(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")))

	start := time.Now()
	result, err := engine.walkRun(ctx, loadDefinition(t, tryDefinition("{ attempts: 2, backoff_ms: 3600000 }", lookupBody)), startInput())
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("run took %v, want the wait cut short by the deadline", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `"guard" waited to retry`) {
		t.Fatalf("err = %v, want the deadline, naming the try that was waiting", err)
	}
	if result.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", result.Status)
	}
	if got := lookups(rec); got != 1 || len(sentTo(rec)) != 0 {
		t.Fatalf("crm.lookup called %d times, sent to %v; want one attempt and no handler", got, sentTo(rec))
	}
}

func TestEngineTryPassesACoreEndThrough(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		lookup     Handler
		want       []string
	}{
		{"in the body", `
      - { id: stop, use: core.end@1 }`, failingLookup(), []string{"count", "stop"}},
		{"in the handler", lookupBody, failingLookup(errors.New("down"), errors.New("down"), errors.New("down")), []string{"count", "count", "count", "stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := tryEngine(t, rec, tc.lookup)
			def := tryDefinition("{ attempts: 3 }", tc.body)
			if tc.name == "in the handler" {
				def = strings.Replace(def, `    handler:
`, `    handler:
      - id: decide
        use: core.fork@1
        concurrent: false
        branches:
          - label: Exhausted
            when: "{{var.tries == 3}}"
            steps:
              - { id: stop, use: core.end@1 }
          - label: Otherwise
            when: "{{var.tries != 3}}"
            steps: []
`, 1)
			}

			result, err := engine.Run(context.Background(), loadDefinition(t, def), startInput())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !result.Ended || !slices.Equal(traceOf(result), tc.want) {
				t.Fatalf("trace = %v, ended = %v; want %v and ended", traceOf(result), result.Ended, tc.want)
			}
		})
	}
}

func TestEngineTryOutputsAreNotReadableAfterTheTry(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("busy")))
	src := tryDefinition("{ attempts: 2 }", lookupBody)
	def := loadDefinition(t, src)
	handlers, err := engine.check(def, false)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	scope := newScope(engine.functions)
	scope.SetTrigger("start", map[string]any{"name": "Ada"})
	scope.SetVar("tries", 0)
	run := &boardRun{engine: engine.engine, def: def, board: hatua.RootBoard, handlers: handlers}
	if _, err := run.steps(context.Background(), scope, def.Steps); err != nil {
		t.Fatalf("steps: %v", err)
	}
	steps := scope.Context().Steps
	if want := []string{"after"}; !slices.Equal(slices.Sorted(maps.Keys(steps)), want) {
		t.Fatalf("steps readable after the try = %v, want %v", slices.Sorted(maps.Keys(steps)), want)
	}
}

// blockDefinition is a workflow declaring blocks and running steps, both
// given as YAML indented to sit under their keys.
func blockDefinition(blocks, steps string) string {
	return `
id: wf_blocks
name: Blocks
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: root, t: text, value: workflow }
blocks:` + blocks + `
steps:` + steps + `
`
}

// runUnchecked runs def's root Board without the checks Runner.Submit makes
// first, so a test can reach what a validated definition cannot.
func runUnchecked(t *testing.T, engine *served, def hatua.Definition) (*boardRun, *Scope, flow, error) {
	t.Helper()
	handlers := map[string]Handler{}
	for _, verb := range []string{"component.crm.lookup@1", "component.mail.send@1"} {
		h, err := engine.registry.Lookup(verb)
		if err != nil {
			t.Fatalf("Lookup(%q): %v", verb, err)
		}
		handlers[verb] = h
	}
	scope := newScope(engine.functions)
	scope.SetTrigger("start", map[string]any{"name": "Ada"})
	scope.SetRun(map[string]any{"tenant": "acme"})
	for _, v := range def.Vars {
		scope.SetVar(v.Key, v.Value)
	}
	run := &boardRun{engine: engine.engine, def: def, board: hatua.RootBoard, handlers: handlers, trace: []StepResult{}}
	next, err := run.steps(context.Background(), scope, def.Steps)
	return run, scope, next, err
}

func TestEngineBlockCallBindsParamsAndRecordsWhatItsReturnBound(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
      - { k: times, label: Times, t: number }
    outputs:
      - { k: line, label: Line, t: text }
      - { k: times, label: Times, t: number }
    steps:
      - id: send
        use: component.mail.send@1
        with: { to: "{{params.who}} x{{params.times}} at {{run.tenant}}" }
      - id: ret
        use: core.return@1
        with: { line: "{{steps.send.sent}}", times: "{{params.times + 1}}" }`, `
  - id: hello
    use: block.greet
    with: { who: "{{triggers.start.name}}", times: "{{2}}" }
  - id: after
    use: component.mail.send@1
    with: { to: "{{steps.hello.line}} then {{steps.hello.times}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"send", "ret", "hello", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"Ada x2 at acme", "to Ada x2 at acme then 3"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if ret := result.Steps[1]; ret.Output != nil {
		t.Fatalf("return traced with output %v, want none", ret.Output)
	}
	if want := map[string]any{"line": "to Ada x2 at acme", "times": 3.0}; !reflect.DeepEqual(result.Steps[2].Output, want) {
		t.Fatalf("call traced with output %v, want %v", result.Steps[2].Output, want)
	}
	if want := map[string]any{"root": "workflow"}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want only the workflow's %v", result.Vars, want)
	}
}

func TestEngineBlockWithoutAReturnOutputsAnEmptyObject(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: notify
    name: Notify
    steps:
      - { id: send, use: component.mail.send@1, with: { to: ops } }`, `
  - { id: call, use: block.notify }`))

	run, scope, _, err := runUnchecked(t, engine, def)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if want := []string{"send", "call"}; !slices.Equal(traceOf(Result{Steps: run.trace}), want) {
		t.Fatalf("trace = %v, want %v", traceOf(Result{Steps: run.trace}), want)
	}
	if got := run.trace[1].Output; got == nil || len(got) != 0 {
		t.Fatalf("call traced with output %#v, want an empty object", got)
	}
	steps := scope.Context().Steps
	if want := []string{"call"}; !slices.Equal(slices.Sorted(maps.Keys(steps)), want) {
		t.Fatalf("steps readable after the call = %v, want %v: nothing the Block recorded", slices.Sorted(maps.Keys(steps)), want)
	}
	if got, ok := steps["call"].(map[string]any); !ok || len(got) != 0 {
		t.Fatalf("steps.call = %#v, want an empty object", steps["call"])
	}
}

func TestEngineBlockScopeHoldsNoTriggerNoWorkflowVarsAndNoCallerSteps(t *testing.T) {
	for _, tc := range []struct{ name, ref string }{
		{"trigger", "{{triggers.start.name}}"},
		{"fired trigger", "{{TRIGGER}}"},
		{"workflow variable", "{{var.root}}"},
		{"caller step", "{{steps.before.sent}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := newTestEngine(t, standardHandlers(rec))
			def := loadDefinition(t, blockDefinition(`
  - id: peek
    name: Peek
    steps:
      - id: look
        use: component.mail.send@1
        with: { to: "`+tc.ref+`" }`, `
  - { id: before, use: component.mail.send@1, with: { to: first } }
  - { id: call, use: block.peek }`))

			_, _, _, err := runUnchecked(t, engine, def)
			var stepErr *StepError
			if !errors.As(err, &stepErr) || stepErr.StepID != "look" || stepErr.Board != "peek" {
				t.Fatalf("err = %v, want a *StepError at peek/look", err)
			}
			var templateErr *TemplateError
			if !errors.As(err, &templateErr) {
				t.Fatalf("err = %v, want a *TemplateError", err)
			}
			if want := []string{"first"}; !slices.Equal(sentTo(rec), want) {
				t.Fatalf("sent to %v, want %v", sentTo(rec), want)
			}
		})
	}
}

func TestEngineBlockCallParamThatDoesNotResolveFailsTheCall(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
    steps:
      - { id: send, use: component.mail.send@1, with: { to: "{{params.who}}" } }`, `
  - id: call
    use: block.greet
    with: { who: "{{steps.nothing.name}}" }`))

	_, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "call" || stepErr.Board != hatua.RootBoard {
		t.Fatalf("err = %v, want a *StepError at call", err)
	}
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) || templateErr.Field != "who" {
		t.Fatalf("err = %v, want a *TemplateError naming who", err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none: no Step of the Block runs", got)
	}
}

func TestEngineBlockVariablesAreSeededAfreshOnEveryCall(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: tally
    name: Tally
    params:
      - { k: start, label: Start, t: text }
    outputs:
      - { k: log, label: Log, t: text }
    vars:
      - { key: log, t: text, value: "{{params.start}}" }
    steps:
      - id: add
        use: core.set_var@1
        with: { key: log, value: "{{var.log}}+" }
      - id: ret
        use: core.return@1
        with: { log: "{{var.log}}" }`, `
  - id: one
    use: block.tally
    with: { start: a }
  - id: two
    use: block.tally
    with: { start: b }
  - id: report
    use: component.mail.send@1
    with: { to: "{{steps.one.log}} {{steps.two.log}} {{var.root}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"a+ b+ workflow"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if want := map[string]any{"root": "workflow"}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v", result.Vars, want)
	}
}

func TestEngineBlockCallsABlock(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: outer
    name: Outer
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: said, label: Said, t: text }
    steps:
      - id: inner_call
        use: block.inner
        with: { who: "{{params.who}}!" }
      - id: ret
        use: core.return@1
        with: { said: "{{steps.inner_call.said}}" }
  - id: inner
    name: Inner
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: said, label: Said, t: text }
    steps:
      - { id: send, use: component.mail.send@1, with: { to: "{{params.who}}" } }
      - id: ret
        use: core.return@1
        with: { said: "{{steps.send.sent}}" }`, `
  - id: call
    use: block.outer
    with: { who: "{{triggers.start.name}}" }
  - { id: after, use: component.mail.send@1, with: { to: "{{steps.call.said}}" } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"send", "ret", "inner_call", "ret", "call", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
	if want := []string{"Ada!", "to Ada!"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
}

func TestEngineReturnFromATryHandlerEndsTheCall(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("down"), errors.New("down")))
	def := loadDefinition(t, blockDefinition(`
  - id: fetch
    name: Fetch
    outputs:
      - { k: customer, label: Customer, t: text }
    steps:
      - id: guard
        use: core.try@1
        with: { attempts: 2 }
        steps:
          - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
          - id: ok
            use: core.return@1
            with: { customer: "{{steps.lookup.customer}}" }
        handler:
          - id: fallback
            use: core.return@1
            with: { customer: "{{steps.guard.error.step}} failed" }`, `
  - { id: call, use: block.fetch }
  - { id: after, use: component.mail.send@1, with: { to: "{{steps.call.customer}}" } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"fallback", "call", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v: the try, ended by its handler's return, untraced", traceOf(result), want)
	}
	if want := []string{"lookup failed"}; !slices.Equal(sentTo(rec), want) {
		t.Fatalf("sent to %v, want %v", sentTo(rec), want)
	}
	if got := lookups(rec); got != 2 {
		t.Fatalf("crm.lookup called %d times, want 2", got)
	}
}

func TestEngineFailureInABlockNamesTheStepOnItsBoard(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("down")))
	def := loadDefinition(t, blockDefinition(`
  - id: fetch
    name: Fetch
    steps:
      - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }`, `
  - { id: call, use: block.fetch }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "lookup" || stepErr.Board != "fetch" {
		t.Fatalf("err = %v, want the *StepError at fetch/lookup", err)
	}
	if !strings.Contains(err.Error(), `"fetch/lookup"`) {
		t.Fatalf("err = %q, want it to name the Step as fetch/lookup", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "lookup" {
		t.Fatalf("result = %+v, want failed at lookup", result)
	}
	if got := traceOf(result); len(got) != 0 || len(sentTo(rec)) != 0 {
		t.Fatalf("trace = %v, sent to %v; want neither the call nor the Step after it", got, sentTo(rec))
	}
}

func TestEngineRepeatCeilingInABlockNamesItsBoard(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(), WithRepeatCeiling(2))
	def := loadDefinition(t, blockDefinition(`
  - id: spin
    name: Spin
    steps:
      - id: loop
        use: core.repeat@1
        until: "{{false}}"
        steps: [{ id: look, use: component.crm.lookup@1, with: { name: x } }]`, `
  - { id: call, use: block.spin }`))

	result, err := engine.Run(context.Background(), def, startInput())
	var ceiling *RepeatCeilingError
	if !errors.As(err, &ceiling) || ceiling.StepID != "loop" || ceiling.Board != "spin" {
		t.Fatalf("err = %v, want the *RepeatCeilingError at spin/loop", err)
	}
	if !strings.Contains(err.Error(), `"spin/loop"`) || result.FailedStep != "loop" {
		t.Fatalf("err = %q, failed step %q; want spin/loop named and loop failed", err, result.FailedStep)
	}
}

func TestEngineChecksTheBlocksItsCallsReach(t *testing.T) {
	blocks := `
  - id: used
    name: Used
    steps:
      - id: nested
        use: block.deeper
  - id: deeper
    name: Deeper
    steps:
      - { id: look, use: component.crm.lookup@1, with: { name: x } }
  - id: unused
    name: Unused
    steps:
      - { id: send, use: component.mail.send@1, with: { to: x } }`

	t.Run("a missing handler in a reached block", func(t *testing.T) {
		rec := &recorder{}
		handlers := standardHandlers(rec)
		delete(handlers, "component.crm.lookup@1")
		engine := newTestEngine(t, handlers)

		result, err := engine.Run(context.Background(), loadDefinition(t, blockDefinition(blocks, `
  - { id: call, use: block.used }`)), startInput())
		var missing *MissingHandlersError
		if !errors.As(err, &missing) || !slices.Equal(missing.Verbs, []string{"component.crm.lookup@1"}) {
			t.Fatalf("err = %v, want *MissingHandlersError naming crm.lookup", err)
		}
		if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
			t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
		}
	})

	t.Run("a block nothing reaches", func(t *testing.T) {
		rec := &recorder{}
		handlers := standardHandlers(rec)
		delete(handlers, "component.mail.send@1")
		engine := newTestEngine(t, handlers)

		result, err := engine.Run(context.Background(), loadDefinition(t, blockDefinition(blocks, `
  - { id: call, use: block.used }`)), startInput())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if want := []string{"look", "nested", "call"}; !slices.Equal(traceOf(result), want) {
			t.Fatalf("trace = %v, want %v", traceOf(result), want)
		}
	})

	t.Run("an unsupported step in a reached block", func(t *testing.T) {
		rec := &recorder{}
		engine := newTestEngine(t, standardHandlers(rec))
		def := loadDefinition(t, blockDefinition(`
  - id: fan
    name: Fan
    steps:
      - { id: inner, use: component.mail.send@1, with: { to: a } }`, `
  - { id: call, use: block.fan }`))
		holdRegion(&def.Blocks[0].Steps[0])

		result, err := engine.Run(context.Background(), def, startInput())
		var unsupported *UnsupportedStepError
		if !errors.As(err, &unsupported) || unsupported.StepID != "inner" || unsupported.Board != "fan" {
			t.Fatalf("err = %v, want *UnsupportedStepError naming fan/inner", err)
		}
		if !strings.Contains(err.Error(), `"fan/inner"`) {
			t.Fatalf("err = %q, want it to name fan/inner", err)
		}
		if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
			t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
		}
	})
}

func TestExecutableAcceptsAReturnOnlyInsideABlock(t *testing.T) {
	ret := hatua.Step{ID: "ret", Use: hatua.ReturnVerb}
	if executable(hatua.RootBoard, ret) {
		t.Fatal("a core.return on the root Board is executable, want it refused")
	}
	if !executable("blk", ret) {
		t.Fatal("a core.return on a Block's Board is not executable")
	}
	if !executable(hatua.RootBoard, hatua.Step{ID: "call", Use: "block.blk"}) {
		t.Fatal("a Block call is not executable")
	}
	if executable(hatua.RootBoard, hatua.Step{ID: "call", Use: "block.blk", Steps: []hatua.Step{ret}}) {
		t.Fatal("a Block call holding a region is executable, want it refused")
	}
}

func TestExecutableAcceptsAForkWhicheverItsTiming(t *testing.T) {
	no, yes := false, true
	branches := []hatua.Branch{
		{When: "{{true}}", Steps: []hatua.Step{{ID: "a", Use: "component.mail.send@1"}}},
		{Steps: []hatua.Step{{ID: "b", Use: "component.mail.send@1"}}},
	}
	for _, tc := range []struct {
		name       string
		concurrent *bool
	}{
		{"concurrent left out", nil},
		{"concurrent: true", &yes},
		{"concurrent: false", &no},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fork := hatua.Step{ID: "split", Use: hatua.ForkVerb, Concurrent: tc.concurrent, Branches: branches}
			if !executable(hatua.RootBoard, fork) {
				t.Fatal("executable = false, want a fork with only Branches executable")
			}
		})
	}
}

func TestEngineReturnOnTheRootBoardIsRefused(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - { id: ret, use: core.return@1 }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err == nil || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result = %+v, err = %v; want the run refused", result, err)
	}

	_, _, next, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "ret" || next != flowNext {
		t.Fatalf("next = %v, err = %v; want a *StepError at ret", next, err)
	}
	if len(sentTo(rec)) != 0 {
		t.Fatalf("sent to %v, want nothing after the return", sentTo(rec))
	}
}

func TestNewRunnerAcceptsARepeatCeilingOfOne(t *testing.T) {
	t.Run("until holds after the one pass", func(t *testing.T) {
		rec := &recorder{}
		engine := loopEngine(t, rec, WithRepeatCeiling(1))

		_, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{true}}")), startInput())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if want := []string{"1", "done at 1"}; !slices.Equal(sentTo(rec), want) {
			t.Fatalf("sent to %v, want %v", sentTo(rec), want)
		}
	})

	t.Run("until does not hold after the one pass", func(t *testing.T) {
		rec := &recorder{}
		engine := loopEngine(t, rec, WithRepeatCeiling(1))

		_, err := engine.Run(context.Background(), loadDefinition(t, repeatDefinition("{{false}}")), startInput())
		var ceiling *RepeatCeilingError
		if !errors.As(err, &ceiling) || ceiling.Ceiling != 1 {
			t.Fatalf("err = %v, want a *RepeatCeilingError at 1", err)
		}
		if want := []string{"1"}; !slices.Equal(sentTo(rec), want) {
			t.Fatalf("sent to %v, want %v", sentTo(rec), want)
		}
	})
}

func TestWaitEndsInACancellationWhenTheRunIsCancelled(t *testing.T) {
	step := hatua.Step{ID: "guard", Use: hatua.TryVerb}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for _, d := range []time.Duration{0, -time.Millisecond, time.Hour} {
		err := wait(ctx, step, d)
		var cancelled *cancelError
		if !errors.As(err, &cancelled) || !errors.Is(err, context.Canceled) {
			t.Fatalf("wait(%v) = %v, want a *cancelError wrapping context.Canceled", d, err)
		}
		if !strings.Contains(err.Error(), `"guard" waited to retry`) {
			t.Fatalf("wait(%v) = %q, want it to name the try", d, err)
		}
	}
}

func TestWaitReturnsOnceItsDurationHasPassed(t *testing.T) {
	step := hatua.Step{ID: "guard", Use: hatua.TryVerb}
	for _, d := range []time.Duration{0, -time.Millisecond, time.Millisecond} {
		if err := wait(context.Background(), step, d); err != nil {
			t.Fatalf("wait(%v) = %v, want nil", d, err)
		}
	}
}

func TestFailureOfReadsTheInnermostStepError(t *testing.T) {
	cause := &typedTestError{kind: "timeout"}
	for _, tc := range []struct {
		name string
		err  error
		want map[string]any
	}{
		{
			"a step error inside a step error",
			fmt.Errorf("outer: %w", &StepError{StepID: "call", Use: "block.fetch", Err: &StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: cause}}),
			map[string]any{"message": "typed: timeout", "type": "timeout", "step": "lookup", "payload": map[string]any{}},
		},
		{
			"an innermost step error with no cause",
			&StepError{StepID: "call", Use: "block.fetch", Err: &StepError{StepID: "lookup", Use: "component.crm.lookup@1"}},
			map[string]any{
				"message": `runner: step "call" (block.fetch): runner: step "lookup" (component.crm.lookup@1): <nil>`,
				"type":    ErrorTypeError,
				"step":    "lookup",
				"payload": map[string]any{},
			},
		},
		{
			"no step error",
			cause,
			map[string]any{"message": "typed: timeout", "type": "timeout", "step": "", "payload": map[string]any{}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureOf(tc.err, nil); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("failureOf = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestInvalidDefinitionErrorNamesTheFirstDiagnosticsSubject(t *testing.T) {
	for _, tc := range []struct {
		name       string
		diagnostic hatua.Diagnostic
		want       string
	}{
		{"a step in a block", hatua.Diagnostic{Code: "c", Message: "m.", StepID: "send", BlockID: "greet"}, `runner: workflow definition is not valid: 1 diagnostic(s), first c (step "greet/send"): m.`},
		{"a trigger", hatua.Diagnostic{Code: "c", Message: "m.", TriggerID: "start"}, `runner: workflow definition is not valid: 1 diagnostic(s), first c (trigger "start"): m.`},
		{"a block", hatua.Diagnostic{Code: "c", Message: "m.", BlockID: "greet"}, `runner: workflow definition is not valid: 1 diagnostic(s), first c (block "greet"): m.`},
		{"a connection", hatua.Diagnostic{Code: "c", Message: "m.", ConnectionID: "crm"}, `runner: workflow definition is not valid: 1 diagnostic(s), first c (connection "crm"): m.`},
		{"the workflow", hatua.Diagnostic{Code: "c", Message: "m."}, `runner: workflow definition is not valid: 1 diagnostic(s), first c: m.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &InvalidDefinitionError{Diagnostics: []hatua.Diagnostic{tc.diagnostic, {Code: "other", Message: "later."}}}
			want := strings.Replace(tc.want, "1 diagnostic(s)", "2 diagnostic(s)", 1)
			if got := err.Error(); got != want {
				t.Fatalf("Error() = %q, want %q", got, want)
			}
		})
	}

	if got, want := (&InvalidDefinitionError{}).Error(), "runner: workflow definition is not valid"; got != want {
		t.Fatalf("Error() with no diagnostics = %q, want %q", got, want)
	}
}

func TestMissingHandlersErrorQuotesEachVerb(t *testing.T) {
	err := &MissingHandlersError{Verbs: []string{"component.crm.lookup@1", "component.mail.send@1"}}
	if got, want := err.Error(), `runner: no handler is registered for "component.crm.lookup@1", "component.mail.send@1"`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, ErrUnregisteredVerb) {
		t.Fatalf("errors.Is(%v, ErrUnregisteredVerb) = false", err)
	}
}

func TestUnsupportedStepErrorNamesTheStepAndItsVerb(t *testing.T) {
	err := &UnsupportedStepError{StepID: "fan", Board: "greet", Use: hatua.ForkVerb}
	if got, want := err.Error(), `runner: step "greet/fan" (core.fork@1): step is not executable by this engine`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestVariableErrorNamesTheVariableAndExposesItsCause(t *testing.T) {
	cause := errors.New("division by zero")
	err := &VariableError{Key: "ratio", Err: cause}
	if got, want := err.Error(), `runner: variable "ratio": division by zero`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("errors.Is(%v, cause) = false, want the evaluator's error exposed", err)
	}
}

func TestReachableBoardsWalksCallsDepthFirstAndSkipsUndeclaredBlocks(t *testing.T) {
	def := loadDefinition(t, blockDefinition(`
  - id: outer
    name: Outer
    steps:
      - { id: deep, use: block.inner }
      - { id: again, use: block.outer }
  - id: inner
    name: Inner
    steps:
      - { id: send, use: component.mail.send@1, with: { to: x } }
  - id: later
    name: Later
    steps: []
  - id: unused
    name: Unused
    steps: []`, `
  - { id: first, use: block.outer }
  - { id: missing, use: block.nowhere }
  - { id: second, use: block.later }
  - { id: twice, use: block.inner }`))

	ids := []hatua.BoardID{}
	for _, board := range reachableBoards(def) {
		ids = append(ids, board.ID)
	}
	if want := []hatua.BoardID{hatua.RootBoard, "outer", "inner", "later"}; !slices.Equal(ids, want) {
		t.Fatalf("reachable boards = %v, want %v", ids, want)
	}
}

const scheduledDefinition = `
id: wf_scheduled
name: Scheduled
version: 1
status: published
triggers:
  - id: nightly
    use: core.schedule@1
    with: { cron: "0 7 * * *" }
steps:
  - { id: send, use: component.mail.send@1, with: { to: "{{triggers.nightly.at}}" } }
`

func TestEngineRunsAScheduleWithAUTCDatetimeAndTakesExtraKeysAsGiven(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, scheduledDefinition)

	result, err := engine.Run(context.Background(), def, RunInput{RunID: "run_1", Trigger: "nightly", Payload: map[string]any{"at": "2030-01-31T07:00:00Z", "extra": 1}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"2030-01-31T07:00:00Z"}; !slices.Equal(sentTo(rec), want) || result.Status != StatusSucceeded {
		t.Fatalf("sent to %v, status %q; want %v and succeeded", sentTo(rec), result.Status, want)
	}
}

func TestEngineRunsAScheduleWhoseAtIsATime(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, scheduledDefinition)

	at := time.Date(2030, time.January, 31, 7, 0, 0, 0, time.UTC)
	result, err := engine.Run(context.Background(), def, RunInput{RunID: "run_1", Trigger: "nightly", Payload: map[string]any{"at": at}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"2030-01-31T07:00:00Z"}; !slices.Equal(sentTo(rec), want) || result.Status != StatusSucceeded {
		t.Fatalf("sent to %v, status %q; want %v and succeeded", sentTo(rec), result.Status, want)
	}
}

func TestEngineRefusesAScheduleWhoseAtIsNotADatetime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    []PayloadInput
	}{
		{"a time of day", map[string]any{"at": "07:00"}, []PayloadInput{{Path: "at", Want: "datetime", Got: expressions.TypeText}}},
		{"a missing at", map[string]any{"extra": 1}, []PayloadInput{{Path: "at", Want: "datetime"}}},
		{"a nil payload", nil, []PayloadInput{{Path: "at", Want: "datetime"}}},
		{"a non-string at", map[string]any{"at": 7.0}, []PayloadInput{{Path: "at", Want: "datetime", Got: expressions.TypeNumber}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			engine := newTestEngine(t, standardHandlers(rec))
			def := loadDefinition(t, scheduledDefinition)

			result, err := engine.Run(context.Background(), def, RunInput{RunID: "run_1", Trigger: "nightly", Payload: tc.payload})
			var payloadErr *PayloadError
			if !errors.As(err, &payloadErr) || payloadErr.Trigger != "nightly" {
				t.Fatalf("err = %v, want *PayloadError naming nightly", err)
			}
			if !reflect.DeepEqual(payloadErr.Inputs, tc.want) {
				t.Fatalf("inputs = %+v, want %+v", payloadErr.Inputs, tc.want)
			}
			if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
				t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
			}
		})
	}
}

func TestEngineBindsANonTemplateParamAsWritten(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: count
    name: Count
    params:
      - { k: times, label: Times, t: number }
    outputs:
      - { k: times, label: Times, t: number }
    steps:
      - id: ret
        use: core.return@1
        with: { times: "{{params.times + 1}}" }`, `
  - id: call
    use: block.count
    with: { times: 2, ignored: 5 }`))

	run, _, _, err := runUnchecked(t, engine, def)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if want := map[string]any{"times": 3.0}; !reflect.DeepEqual(run.trace[1].Output, want) {
		t.Fatalf("call traced with output %v, want %v", run.trace[1].Output, want)
	}
}

func TestEngineBlockCallReportsEveryParamThatDoesNotResolveInKeyOrder(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: greet
    name: Greet
    params:
      - { k: zeta, label: Zeta, t: text }
      - { k: alpha, label: Alpha, t: text }
      - { k: mid, label: Mid, t: text }
    steps:
      - { id: send, use: component.mail.send@1, with: { to: "{{params.alpha}}" } }`, `
  - id: call
    use: block.greet
    with: { zeta: "{{steps.nothing.z}}", alpha: "{{steps.nothing.a}}", mid: "{{steps.nothing.m}}" }`))

	_, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "call" {
		t.Fatalf("err = %v, want a *StepError at call", err)
	}
	joined, ok := stepErr.Err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("err = %v, want every failing param joined", stepErr.Err)
	}
	fields := []string{}
	for _, failure := range joined.Unwrap() {
		var templateErr *TemplateError
		if !errors.As(failure, &templateErr) {
			t.Fatalf("failure = %v, want a *TemplateError", failure)
		}
		fields = append(fields, templateErr.Field)
	}
	if want := []string{"alpha", "mid", "zeta"}; !slices.Equal(fields, want) {
		t.Fatalf("failing params = %v, want %v", fields, want)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none", got)
	}
}

func TestEngineBlockFailsACallWhoseVariableDoesNotResolve(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: tally
    name: Tally
    vars:
      - { key: log, t: text, value: "{{steps.nothing.log}}" }
    steps:
      - { id: send, use: component.mail.send@1, with: { to: "{{var.log}}" } }`, `
  - { id: call, use: block.tally }`))

	_, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "call" || stepErr.Board != hatua.RootBoard {
		t.Fatalf("err = %v, want a *StepError at call", err)
	}
	var varErr *VariableError
	if !errors.As(err, &varErr) || varErr.Key != "log" {
		t.Fatalf("err = %v, want a *VariableError naming log", err)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Fatalf("handlers called = %v, want none: no Step of the Block runs", got)
	}
}

func TestEngineReturnFailsWhenAnOutputDoesNotResolve(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: fetch
    name: Fetch
    outputs:
      - { k: customer, label: Customer, t: text }
    steps:
      - id: ret
        use: core.return@1
        with: { customer: "{{steps.nothing.customer}}" }`, `
  - { id: call, use: block.fetch }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	run, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "ret" || stepErr.Board != "fetch" {
		t.Fatalf("err = %v, want a *StepError at fetch/ret", err)
	}
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) || templateErr.Field != "customer" {
		t.Fatalf("err = %v, want a *TemplateError naming customer", err)
	}
	if len(run.trace) != 0 || len(sentTo(rec)) != 0 {
		t.Fatalf("trace = %v, sent to %v; want neither the return, the call nor the Step after it", traceOf(Result{Steps: run.trace}), sentTo(rec))
	}
}

func TestEngineFailsACallToAnUndeclaredBlock(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - { id: call, use: block.nowhere }`))

	_, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "call" {
		t.Fatalf("err = %v, want a *StepError at call", err)
	}
	if !strings.Contains(err.Error(), `no block is named "nowhere"`) {
		t.Fatalf("err = %q, want it to name the undeclared Block", err)
	}
}

func TestEngineSetVarFailsWhenItsKeyNamesNoVariableOnTheBoard(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - { id: write, use: core.set_var@1, with: { key: missing, value: x } }`))

	run, scope, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "write" {
		t.Fatalf("err = %v, want a *StepError at write", err)
	}
	if !strings.Contains(err.Error(), `no variable on this board is named "missing"`) {
		t.Fatalf("err = %q, want it to name the variable", err)
	}
	if _, ok := scope.currentVars()["missing"]; ok || len(run.trace) != 0 {
		t.Fatalf("vars = %v, trace = %v; want nothing written and nothing traced", scope.currentVars(), run.trace)
	}
}

func TestEngineCoreMapWithoutEntriesOutputsAnEmptyObject(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - { id: shape, use: core.map@1 }`))

	run, scope, _, err := runUnchecked(t, engine, def)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if got := run.trace[0].Output; got == nil || len(got) != 0 {
		t.Fatalf("map traced with output %#v, want an empty object", got)
	}
	if got, ok := scope.Context().Steps["shape"].(map[string]any); !ok || len(got) != 0 {
		t.Fatalf("steps.shape = %#v, want an empty object", scope.Context().Steps["shape"])
	}
}

func TestEngineForEachFailsAListThatDoesNotResolve(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: each
    use: core.for_each@1
    with: { list: "{{steps.nothing.items}}" }
    steps: [{ id: send, use: component.mail.send@1, with: { to: x } }]`))

	run, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "each" {
		t.Fatalf("err = %v, want a *StepError at each", err)
	}
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) || errorType(err, nil) != ErrorTypeExpression {
		t.Fatalf("err = %v, want an expression *TemplateError", err)
	}
	if len(run.trace) != 0 || len(sentTo(rec)) != 0 {
		t.Fatalf("trace = %v, sent to %v; want the body never run", run.trace, sentTo(rec))
	}
}

func TestEngineTryFailsBeforeItsBodyWhenAttemptsDoesNotResolve(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup())
	def := loadDefinition(t, tryDefinition(`{ attempts: "{{steps.nothing.n}}" }`, lookupBody))

	run, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "guard" {
		t.Fatalf("err = %v, want a *StepError at guard", err)
	}
	var templateErr *TemplateError
	if !errors.As(err, &templateErr) {
		t.Fatalf("err = %v, want a *TemplateError", err)
	}
	if len(run.trace) != 0 || len(rec.verbs()) != 0 {
		t.Fatalf("trace = %v, handlers called = %v; want neither the body nor the handler run", run.trace, rec.verbs())
	}
}

func TestEngineTryWithoutAHandlerFailsWithItsBodysError(t *testing.T) {
	rec := &recorder{}
	engine := tryEngine(t, rec, failingLookup(errors.New("down"), errors.New("down")))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps: [{ id: lookup, use: component.crm.lookup@1, with: { name: Ada } }]
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	run, _, _, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "lookup" || stepErr.Err.Error() != "down" {
		t.Fatalf("err = %v, want the body's *StepError at lookup", err)
	}
	if got := lookups(rec); got != 2 || len(run.trace) != 0 || len(sentTo(rec)) != 0 {
		t.Fatalf("crm.lookup called %d times, trace = %v, sent to %v; want both attempts and nothing after", got, run.trace, sentTo(rec))
	}
}

// failDefinition looks the customer up and fails the run with a message and
// payload read from that lookup and a variable.
func failDefinition(verb string) string {
	return blockDefinition(` []`, `
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: halt
    use: `+verb+`
    with:
      message: "no account for {{steps.lookup.customer}}"
      outcome:
        - { key: customer, value: "{{steps.lookup.customer}}", type: text }
        - { key: retries, value: "{{1 + 2}}", type: number }
        - { key: from, value: "{{var.root}}", type: text }`)
}

// failPayload is the payload failDefinition's outcome resolves to.
var failPayload = map[string]any{"customer": "cust-Ada", "retries": 3.0, "from": "workflow"}

func TestEngineCoreFailFailsTheRunWithItsMessageAndPayload(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))

	result, err := engine.Run(context.Background(), loadDefinition(t, failDefinition(hatua.FailVerb)), startInput())
	var stepErr *StepError
	var failed *failError
	if !errors.As(err, &stepErr) || stepErr.StepID != "halt" || !errors.As(stepErr.Err, &failed) {
		t.Fatalf("err = %v, want a *StepError at halt wrapping the fail", err)
	}
	if failed.message != "no account for cust-Ada" || !reflect.DeepEqual(failed.payload, failPayload) {
		t.Fatalf("fail = %q with %#v, want its resolved message and payload %#v", failed.message, failed.payload, failPayload)
	}
	if errorType(err, raiserOf(err)) != ErrorTypeFail {
		t.Fatalf("errorType = %q, want %q", errorType(err, raiserOf(err)), ErrorTypeFail)
	}
	if result.Status != StatusFailed || result.FailedStep != "halt" || result.Err != err || result.Ended || result.Outcome != nil {
		t.Fatalf("result = %s at %q, ended %t, outcome %#v; want failed at halt with no outcome", result.Status, result.FailedStep, result.Ended, result.Outcome)
	}
	if want := []string{"lookup"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestEngineCoreTryCatchesACoreFailAndItsHandlerReadsThePayload(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
      - id: refuse
        use: core.fail@1
        with:
          message: "refused {{steps.lookup.customer}}"
          outcome:
            - { key: reason, value: "{{steps.lookup.customer}}-closed", type: text }
    handler:
      - id: why
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.payload.reason}}" }
      - id: what
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}:{{steps.guard.error.step}}:{{steps.guard.error.message}}" }
  - { id: after, use: component.mail.send@1, with: { to: done } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the try to handle the fail", result.Status, err)
	}
	want := []string{"cust-Ada-closed", "fail:refuse:refused cust-Ada", "done"}
	if got := sentTo(rec); !slices.Equal(got, want) {
		t.Fatalf("sent to %v, want %v", got, want)
	}
	if got := rec.verbs()[:3]; !slices.Equal(got, []string{"component.crm.lookup@1", "component.crm.lookup@1", "component.mail.send@1"}) {
		t.Fatalf("handlers called = %v, want the body run for both attempts before the handler", rec.verbs())
	}
}

func TestEngineCoreStopIsNeitherCaughtNorRetried(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    with: { attempts: 3 }
    steps:
      - { id: before, use: component.mail.send@1, with: { to: body } }
      - id: halt
        use: core.stop@1
        with:
          message: halted
          outcome:
            - { key: code, value: "{{40 + 2}}", type: number }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handler } }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	var stopped *stopError
	if !errors.As(err, &stopped) || stopped.stepID != "halt" || stopped.message != "halted" ||
		!reflect.DeepEqual(stopped.payload, map[string]any{"code": 42.0}) {
		t.Fatalf("err = %v, want the stop at halt with its message and payload", err)
	}
	if got, want := err.Error(), `runner: step "halt" (core.stop@1): halted`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if result.Status != StatusFailed || result.FailedStep != "halt" {
		t.Fatalf("result = %s at %q, want failed at halt", result.Status, result.FailedStep)
	}
	if got := sentTo(rec); !slices.Equal(got, []string{"body"}) {
		t.Fatalf("sent to %v, want the body once and neither the handler nor a retry", got)
	}
}

func TestEngineCoreStopInABlockCalledFromATryBodyIsNotCaught(t *testing.T) {
	rec := &recorder{}
	engine := newTestEngine(t, standardHandlers(rec))
	def := loadDefinition(t, blockDefinition(`
  - id: halting
    name: Halting
    params:
      - { k: where, label: Where, t: text }
    outputs: []
    steps:
      - { id: inside, use: component.mail.send@1, with: { to: block } }
      - id: halt
        use: core.stop@1
        with: { message: "halted in {{params.where}}" }`, `
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - { id: call, use: block.halting, with: { where: "{{var.root}}" } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handler } }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	var stopped *stopError
	if !errors.As(err, &stopped) || stopped.board != "halting" || stopped.payload != nil {
		t.Fatalf("err = %v, want the stop in the halting block with no payload", err)
	}
	if got, want := err.Error(), `runner: step "halting/halt" (core.stop@1): halted in workflow`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if result.Status != StatusFailed || result.FailedStep != "halt" {
		t.Fatalf("result = %s at %q, want failed at halt", result.Status, result.FailedStep)
	}
	if got := sentTo(rec); !slices.Equal(got, []string{"block"}) {
		t.Fatalf("sent to %v, want the block's Step once and neither the handler nor a retry", got)
	}
}

func TestEngineCoreTryCatchesAHostErrorThatNamesItsTypeStop(t *testing.T) {
	rec := &recorder{}
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = rec.handler("component.crm.lookup@1", func(context.Context, map[string]any) (map[string]any, error) {
		return nil, &typedTestError{kind: ErrorCodeStop}
	})
	engine := newTestEngine(t, handlers)
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: handled
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the Host's error caught", result.Status, err)
	}
	if got := rec.verbs(); !slices.Equal(got, []string{"component.crm.lookup@1", "component.crm.lookup@1", "component.mail.send@1"}) {
		t.Fatalf("handlers called = %v, want both attempts then the handler", got)
	}
	if got := sentTo(rec); !slices.Equal(got, []string{"stop"}) {
		t.Fatalf("sent to %v, want the handler to read type stop", got)
	}
}

// nestedRunLookup is a crm.lookup Handler that runs failDefinition(verb) on
// a Runner of its own and returns that run's error, as a Host Step that
// starts a run of its own does. runs counts the nested runs.
func nestedRunLookup(t *testing.T, verb string, runs *int) Handler {
	inner := newTestEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, failDefinition(verb))
	return func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		*runs++
		_, err := inner.Run(ctx, def, startInput())
		return nil, err
	}
}

func TestEngineCoreTryRetriesAndHandlesAnotherRunsFailOrStopAsAnOrdinaryFailure(t *testing.T) {
	for _, verb := range []string{hatua.FailVerb, hatua.StopVerb} {
		t.Run(verb, func(t *testing.T) {
			rec := &recorder{}
			runs := 0
			var caught map[string]any
			var nested error
			handlers := standardHandlers(rec)
			lookup := nestedRunLookup(t, verb, &runs)
			handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
				out, err := lookup(ctx, f)
				nested = err
				return out, err
			}
			handlers["component.data.shape@1"] = func(_ context.Context, f map[string]any) (map[string]any, error) {
				caught = f
				return map[string]any{}, nil
			}
			engine := newTestEngine(t, handlers)
			def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    with: { attempts: 3 }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: why
        use: component.data.shape@1
        with: { entries: "{{steps.guard.error.payload}}" }
      - id: what
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}|{{steps.guard.error.step}}|{{steps.guard.error.message}}" }
  - { id: after, use: component.mail.send@1, with: { to: done } }`))

			result, err := engine.Run(context.Background(), def, startInput())
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Run = %s, %v; want the try to handle the nested run's %s", result.Status, err, verb)
			}
			if runs != 3 {
				t.Fatalf("nested runs = %d, want every attempt to run one", runs)
			}
			if got := caught["entries"]; !reflect.DeepEqual(got, map[string]any{}) {
				t.Fatalf("error.payload = %#v, want an empty object, not the nested run's outcome", got)
			}
			if nested == nil {
				t.Fatal("the nested run returned no error")
			}
			// error.step is the Step whose Handler returned the nested run's
			// error, and error.message that error's whole text, never the
			// nested run's Step or its message.
			handled := ErrorTypeError + "|lookup|" + nested.Error()
			if got := sentTo(rec); !slices.Equal(got, []string{handled, "done"}) {
				t.Fatalf("sent to %q, want the handler to read %q, then the Step after the try", got, handled)
			}
		})
	}
}

func TestEngineRecordsAnotherRunsUncaughtFailOrStopAsAnOrdinaryFailure(t *testing.T) {
	for _, verb := range []string{hatua.FailVerb, hatua.StopVerb} {
		t.Run(verb, func(t *testing.T) {
			runs := 0
			handlers := standardHandlers(&recorder{})
			handlers["component.crm.lookup@1"] = nestedRunLookup(t, verb, &runs)
			engine := newTestEngine(t, handlers)
			def := loadDefinition(t, blockDefinition(` []`, `
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - { id: after, use: component.mail.send@1, with: { to: never } }`))

			result, err := engine.Run(context.Background(), def, startInput())
			if err == nil || result.Status != StatusFailed || result.FailedStep != "lookup" {
				t.Fatalf("Run = %s at %q, %v; want failed at lookup", result.Status, result.FailedStep, err)
			}
			want := hatua.RunError{Message: err.Error(), Code: ErrorTypeError}
			if got := result.Execution.Error; got == nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("record error = %+v, want %+v", got, want)
			}
		})
	}
}

func TestEngineCoreTryNamesItsOwnStepWhenAHandlerReturnsAStopRelayedThroughAnotherRun(t *testing.T) {
	// The innermost run stops; the middle run's Handler returns that stop, an
	// ordinary failure of the middle run's relay Step; and the outer run's
	// Handler returns the middle run's error.
	innermost := newTestEngine(t, standardHandlers(&recorder{}))
	stopDef := loadDefinition(t, blockDefinition(` []`, `
  - { id: halt, use: core.stop@1, with: { message: halted inside } }`))
	middleHandlers := standardHandlers(&recorder{})
	middleHandlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		_, err := innermost.Run(ctx, stopDef, startInput())
		return nil, err
	}
	middle := newTestEngine(t, middleHandlers)
	relayDef := loadDefinition(t, blockDefinition(` []`, `
  - { id: relay, use: component.crm.lookup@1, with: { name: "{{triggers.start.name}}" } }`))

	rec := &recorder{}
	var nested error
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		_, nested = middle.Run(ctx, relayDef, startInput())
		return nil, nested
	}
	engine := newTestEngine(t, handlers)
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: what
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}|{{steps.guard.error.step}}|{{steps.guard.error.message}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the try to handle the relayed stop", result.Status, err)
	}
	var relay *StepError
	if !errors.As(nested, &relay) || relay.StepID != "relay" {
		t.Fatalf("middle run's err = %v, want the stop inside its relay Step's error", nested)
	}
	// The relay Step belongs to the middle run, whose chain holds a stop this
	// run did not raise: error.step is the Step whose Handler returned it, and
	// error.message that Handler's whole error text.
	handled := ErrorTypeError + "|lookup|" + nested.Error()
	if got := sentTo(rec); !slices.Equal(got, []string{handled}) {
		t.Fatalf("sent to %q, want the handler to read %q", got, handled)
	}
}

func TestEngineCoreTryReadsAHostTypeJoinedPastAnotherRunsFail(t *testing.T) {
	rec := &recorder{}
	runs := 0
	nestedLookup := nestedRunLookup(t, hatua.FailVerb, &runs)
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		_, err := nestedLookup(ctx, f)
		return nil, errors.Join(err, &typedTestError{kind: "timeout"})
	}
	engine := newTestEngine(t, handlers)
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: guard
    use: core.try@1
    steps:
      - id: lookup
        use: component.crm.lookup@1
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: what
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}" }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want the try to handle the Handler's error", result.Status, err)
	}
	if runs != 1 {
		t.Fatalf("nested runs = %d, want one", runs)
	}
	// Another run's core.fail names no type of this run's, so the type is the
	// next TypedError in the chain: the Host's own.
	if got := sentTo(rec); !slices.Equal(got, []string{"timeout"}) {
		t.Fatalf("sent to %q, want the handler to read the Host's type timeout", got)
	}
}

func TestEngineOutcomeErrorWhoseMessageDoesNotResolveFailsTheRun(t *testing.T) {
	for _, verb := range []string{hatua.FailVerb, hatua.StopVerb} {
		t.Run(verb, func(t *testing.T) {
			engine := newTestEngine(t, standardHandlers(&recorder{}))
			def := loadDefinition(t, blockDefinition(` []`, `
  - id: halt
    use: `+verb+`
    with: { message: "{{1 / 0}}" }`))

			result, err := engine.Run(context.Background(), def, startInput())
			var templateErr *TemplateError
			if !errors.As(err, &templateErr) || templateErr.Field != "message" {
				t.Fatalf("err = %v, want a *TemplateError naming message", err)
			}
			if _, _, raised := outcomeError(err, nil); raised {
				t.Fatalf("err = %v, want no fail or stop raised", err)
			}
			if result.Status != StatusFailed || result.FailedStep != "halt" {
				t.Fatalf("result = %s at %q, want failed at halt", result.Status, result.FailedStep)
			}
		})
	}
}

func TestEngineRunsTheOutcomeErrorVerbs(t *testing.T) {
	for _, verb := range []string{hatua.FailVerb, hatua.StopVerb} {
		if !executable(hatua.RootBoard, hatua.Step{ID: "halt", Use: verb}) {
			t.Errorf("%s is not executable on the root Board", verb)
		}
		if !executable("block", hatua.Step{ID: "halt", Use: verb}) {
			t.Errorf("%s is not executable on a Block's Board", verb)
		}
		if executable(hatua.RootBoard, hatua.Step{ID: "halt", Use: verb, Steps: []hatua.Step{{ID: "x", Use: "component.mail.send@1"}}}) {
			t.Errorf("%s holding Steps is executable, want it refused", verb)
		}
	}
}

func TestFailureOfCarriesThePayloadOfACoreFailAndAnEmptyOneOtherwise(t *testing.T) {
	payload := map[string]any{"reason": "closed"}
	caught := failureOf(&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload}}, nil)
	want := map[string]any{"message": "refused", "type": ErrorTypeFail, "step": "refuse", "payload": payload}
	if !reflect.DeepEqual(caught, want) {
		t.Fatalf("failureOf(fail) = %#v, want %#v", caught, want)
	}
	caught["payload"].(map[string]any)["reason"] = "changed"
	if payload["reason"] != "closed" {
		t.Fatal("the caught payload shares its map with the fail's")
	}
	for name, err := range map[string]error{
		"a fail declaring none":   &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}},
		"a Host error":            &StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: errors.New("crm is down")},
		"a Host error typed fail": &StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorTypeFail}},
	} {
		if got := failureOf(err, nil)["payload"]; !reflect.DeepEqual(got, map[string]any{}) {
			t.Errorf("%s: payload = %#v, want an empty object", name, got)
		}
	}
}

// unsupportedTriggerEngine is a Runner whose Host declares core.manual@2, a
// Trigger version the runner does not implement, and the definition using it.
func unsupportedTriggerEngine(t *testing.T, rec *recorder, store Store, opts ...Option) (*served, hatua.Definition) {
	t.Helper()
	manifests := append(loadEngineManifests(t), hatua.Manifest{
		Kind: hatua.KindTrigger, Use: "core.manual@2", Name: "Manual v2", Fields: []hatua.Field{}, Outputs: []hatua.Output{},
	})
	reg := NewRegistry()
	for verb, h := range standardHandlers(rec) {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	engine := newServed(t, reg, manifests, store, append([]Option{WithRunContext(engineContextKeys)}, opts...)...)
	def := loadDefinition(t, `
id: wf_v2
name: V2
version: 1
status: published
triggers:
  - id: start
    use: core.manual@2
steps:
  - id: notify
    use: component.mail.send@1
    with:
      to: someone
`)
	return engine, def
}

func wantUnknownTriggerVersion(t *testing.T, result Result, err error, rec *recorder) {
	t.Helper()
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *InvalidDefinitionError", err)
	}
	found := slices.ContainsFunc(invalid.Diagnostics, func(d hatua.Diagnostic) bool {
		return d.Code == hatua.CodeComponentUnknown && d.TriggerID == "start"
	})
	if !found {
		t.Fatalf("diagnostics = %+v, want COMPONENT_UNKNOWN on trigger start", invalid.Diagnostics)
	}
	if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
		t.Fatalf("result = %+v, want the zero Result and no Handler called", result)
	}
}

func TestEngineRefusesACoreTriggerVersionItDoesNotImplement(t *testing.T) {
	rec := &recorder{}
	engine, def := unsupportedTriggerEngine(t, rec, NewMemoryStore())
	result, err := engine.Run(context.Background(), def, startInput())
	wantUnknownTriggerVersion(t, result, err, rec)
}

func TestEngineMasksSecretsAfterTheHostMutatesItsManifestSlices(t *testing.T) {
	manifests := loadEngineManifests(t)
	vault, err := hatua.LoadManifests([]byte(vaultManifest))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	reg := NewRegistry()
	err = reg.Register("component.vault.call@1", func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	engine := newServed(t, reg, append(manifests, vault...), NewMemoryStore(), WithRunContext(engineContextKeys), WithSealer(newSecretsSealer(t)))
	for _, m := range vault {
		for i := range m.Fields {
			m.Fields[i].Kind = "text"
		}
	}
	in := startInput()
	in.Payload = map[string]any{"name": "Ada", "items": []any{"https://vault.example/b"}}

	def := loadDefinition(t, vaultDefinition)
	result, err := engine.Run(context.Background(), def, in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	call := stepRun(t, result.Execution.Steps, "call")
	if got, _ := call.ResolvedInput.(map[string]any); got["token"] != SecretPlaceholder {
		t.Fatalf("call resolved_input = %#v, want the token masked", call.ResolvedInput)
	}
}

const versionedManifests = `
components:
  - { kind: component, use: component.x@1, name: X one, fields: [], outputs: [] }
  - { kind: component, use: component.x@2, name: X two, fields: [], outputs: [] }
`

// versionRefusal is a Definition naming a version the Runner cannot run, and
// what refusing it must look like.
type versionRefusal struct {
	name string
	// manifests is the Host's own manifests, and registered the verbs it
	// registers Handlers for.
	manifests  string
	registered []string
	steps      string
	trigger    string
	check      func(t *testing.T, err error)
}

func wantDiagnostic(code hatua.DefinitionCode) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		var invalid *InvalidDefinitionError
		if !errors.As(err, &invalid) {
			t.Fatalf("err = %v, want *InvalidDefinitionError", err)
		}
		if !slices.ContainsFunc(invalid.Diagnostics, func(d hatua.Diagnostic) bool { return d.Code == code }) {
			t.Fatalf("diagnostics = %+v, want %s", invalid.Diagnostics, code)
		}
	}
}

var versionRefusals = []versionRefusal{
	{
		name:       "a version of a Component with no Handler",
		manifests:  versionedManifests,
		registered: []string{"component.x@2"},
		steps:      "- { id: one, use: component.x@1 }",
		check: func(t *testing.T, err error) {
			var missing *MissingHandlersError
			if !errors.As(err, &missing) || !slices.Equal(missing.Verbs, []string{"component.x@1"}) {
				t.Fatalf("err = %v, want *MissingHandlersError naming component.x@1", err)
			}
		},
	},
	{
		name:       "a version of a Component the Host does not declare",
		manifests:  "components:\n  - { kind: component, use: component.x@2, name: X two, fields: [], outputs: [] }",
		registered: []string{"component.x@2"},
		steps:      "- { id: one, use: component.x@1 }",
		check:      wantDiagnostic(hatua.CodeComponentUnknown),
	},
	{
		name:  "a version of core.try the runner does not implement",
		steps: "- { id: guard, use: core.try@2, steps: [{ id: inner, use: core.end@1 }], handler: [{ id: h, use: core.end@1 }] }",
		check: wantDiagnostic(hatua.CodeComponentUnknown),
	},
	{
		name:      "a Host-declared core verb at a version the runner does not implement is refused as unknown",
		manifests: "components:\n  - { kind: component, use: core.try@2, name: Try two, fields: [], outputs: [] }",
		steps:     "- { id: guard, use: core.try@2 }",
		check:     wantDiagnostic(hatua.CodeComponentUnknown),
	},
	{
		name:    "a Trigger version the runner does not implement",
		trigger: "core.manual@2",
		check:   wantDiagnostic(hatua.CodeComponentUnknown),
	},
}

// versionEngine is a Runner for the Host r describes, and the Definition r
// names.
func (r versionRefusal) versionEngine(t *testing.T, rec *recorder, store Store, opts ...Option) (*served, hatua.Definition) {
	t.Helper()
	manifests := loadEngineManifests(t)
	if r.manifests != "" {
		extra, err := hatua.LoadManifests([]byte(r.manifests))
		if err != nil {
			t.Fatalf("LoadManifests: %v", err)
		}
		manifests = append(manifests, extra...)
	}
	reg := NewRegistry()
	for _, verb := range r.registered {
		if err := reg.Register(verb, rec.handler(verb, func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{}, nil
		})); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	engine := newServed(t, reg, manifests, store, append([]Option{WithRunContext(engineContextKeys)}, opts...)...)
	trigger, steps := r.trigger, r.steps
	if trigger == "" {
		trigger = "core.manual@1"
	}
	if steps == "" {
		steps = "- { id: done, use: core.end@1 }"
	}
	return engine, loadDefinition(t, fmt.Sprintf(`
id: wf_versions
name: Versions
version: 1
status: published
triggers:
  - { id: start, use: %s }
steps:
  %s
`, trigger, steps))
}

func TestEngineRefusesAVersionItCannotRunBeforeAnyStepRuns(t *testing.T) {
	for _, r := range versionRefusals {
		t.Run(r.name, func(t *testing.T) {
			rec := &recorder{}
			engine, def := r.versionEngine(t, rec, NewMemoryStore())
			result, err := engine.Run(context.Background(), def, startInput())
			r.check(t, err)
			if !reflect.DeepEqual(result, Result{}) || len(rec.verbs()) != 0 {
				t.Fatalf("result = %+v, handlers = %v; want the zero Result and none called", result, rec.verbs())
			}
		})
	}
}

// A recorder panicking on the waiting record runs after the final commit
// stored the run parked, so Await reports the run waiting with its record, and
// the panic goes to the error hook alone.
func TestARecorderPanicOnTheWaitingRecordLeavesAwaitReportingTheParkedRun(t *testing.T) {
	store := NewMemoryStore()
	reported := make(chan error, 4)
	var parkedStepTold atomic.Bool
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}),
		WithSchedulerClock((&manualClock{}).clock()),
		WithRecorder(func(x hatua.Execution) {
			// The Step is recorded waiting while the run still walks.
			if x.Status == hatua.RunRunning && slices.ContainsFunc(x.Steps, func(s hatua.StepRun) bool { return s.Status == hatua.StepWaiting }) {
				parkedStepTold.Store(true)
			}
			if x.Status == hatua.RunWaiting {
				panic("the recorder broke")
			}
		}),
		WithErrorHook(func(_ string, err error) { reported <- err }))
	serve(t, runner)

	runID, err := runner.Submit(context.Background(), loadDefinition(t, parkDefinition(signalPark)), runInput("recorded"))
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	result := awaitRun(t, runID, runner)
	if result.Status != StatusWaiting || result.Err != nil {
		t.Fatalf("run = %s, %v; want waiting", result.Status, result.Err)
	}
	if result.Execution.RunID != runID || result.Execution.Status != hatua.RunWaiting {
		t.Fatalf("Execution = %q, %s; want run %q waiting", result.Execution.RunID, result.Execution.Status, runID)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, errPanicked) {
			t.Fatalf("error hook = %v, want errPanicked", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the error hook was not told of the panic")
	}
	if !parkedStepTold.Load() {
		t.Error("the recorder was not told of the parked Step while the run was running")
	}
	if got := scheduleOf(t, store, runID); got != ScheduleParked {
		t.Fatalf("Schedule = %q, want %q", got, ScheduleParked)
	}
}

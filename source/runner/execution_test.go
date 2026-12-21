package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.vipengele.org/commons/execctx"
)

// probeKey is a property no runner code sets: a Set on a node that is still
// open is readable, and a Set on a closed one is dropped.
var probeKey = execctx.NewKey[string]("probe")

// seen is what one Handler call saw of its execution context.
type seen struct {
	ctx      context.Context
	step     string
	attempt  int
	runID    string
	workflow string
	version  string
	trigger  string
	chain    string
}

// observer wraps handlers so every call is noted, under the Step it ran for.
type observer struct {
	mu    sync.Mutex
	calls []seen
}

func (o *observer) wrap(inner Handler) Handler {
	return func(ctx context.Context, f map[string]any) (map[string]any, error) {
		s := seen{ctx: ctx}
		s.step, _ = stepKey.Get(ctx)
		s.attempt, _ = attemptProp.Get(ctx)
		s.runID, _ = runIDKey.Get(ctx)
		s.workflow, _ = workflowKey.Get(ctx)
		s.version, _ = workflowVersionKey.Get(ctx)
		s.trigger, _ = triggerKey.Get(ctx)
		for _, a := range execctx.Attrs(ctx) {
			if a.Key == "execution_context" {
				for _, g := range a.Value.Group() {
					if g.Key == "chain" {
						s.chain = g.Value.String()
					}
				}
			}
		}
		o.mu.Lock()
		o.calls = append(o.calls, s)
		o.mu.Unlock()
		return inner(ctx, f)
	}
}

func (o *observer) handlers(inner map[string]Handler) map[string]Handler {
	out := map[string]Handler{}
	for verb, h := range inner {
		out[verb] = o.wrap(h)
	}
	return out
}

func (o *observer) steps() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, c := range o.calls {
		out = append(out, c.step)
	}
	return out
}

// requireClosed fails the test for each noted call whose node still accepts a
// property.
func (o *observer) requireClosed(t *testing.T) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.calls) == 0 {
		t.Fatal("no Handler ran, so no node was checked")
	}
	for _, c := range o.calls {
		probeKey.Set(c.ctx, "late")
		if _, open := probeKey.Get(c.ctx); open {
			t.Errorf("the node of step %q is still open after the run", c.step)
		}
	}
}

func TestEachConcurrentBranchSeesItsOwnStepAndTheRunsIdentity(t *testing.T) {
	gate := newBarrier(3)
	obs := &observer{}
	engine := newTestEngine(t, obs.handlers(sendHandlers(func(_ context.Context, to string) error {
		return gate.arrive()
	})))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: A
        steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]
      - label: B
        steps: [{ id: b, use: component.mail.send@1, with: { to: b } }]
      - label: C
        steps: [{ id: c, use: component.mail.send@1, with: { to: c } }]`))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := slices.Sorted(slices.Values(obs.steps())); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("steps the Handlers saw = %v, want a, b and c, one each", got)
	}
	for _, c := range obs.calls {
		if c.runID != "run_1" || c.workflow != "wf_fork" || c.version != "1" || c.trigger != "start" || c.attempt != 1 {
			t.Errorf("step %q saw %+v, want run_1, wf_fork, version 1, trigger start and attempt 1", c.step, c)
		}
		if n := len(strings.Split(c.chain, ",")); n < 3 {
			t.Errorf("step %q chain = %q, want the run, the fork and the Step", c.step, c.chain)
		}
	}
	obs.requireClosed(t)
}

func TestAStepOfARunWalkedInPlaceSeesTheRunsIdentityAndTrigger(t *testing.T) {
	obs := &observer{}
	engine := newTestEngine(t, obs.handlers(standardHandlers(&recorder{})))

	if result, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil || result.Status != StatusSucceeded {
		t.Fatalf("walkRun = %s, %v", result.Status, err)
	}
	for _, c := range obs.calls {
		if c.runID != "run_1" || c.workflow != "wf_flow" || c.version != "1" || c.trigger != "start" {
			t.Errorf("step %q saw %+v, want run_1, wf_flow, version 1 and trigger start", c.step, c)
		}
	}
	obs.requireClosed(t)
}

func TestAStepRunsUnderAttemptNumbersAndABlocksInnerStepsGetNodes(t *testing.T) {
	obs := &observer{}
	failures := 1
	handlers := obs.handlers(standardHandlers(&recorder{}))
	inner := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		out, err := inner(ctx, f)
		if failures > 0 {
			failures--
			return nil, errors.New("flaky")
		}
		return out, err
	}
	engine := newTestEngine(t, handlers)
	def := loadDefinition(t, blockDefinition(`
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
        with: { line: "{{steps.send.sent}}" }`, `
  - id: lookup
    use: component.crm.lookup@1
    policy: { attempts: 2 }
    with: { name: Ada }
  - id: hello
    use: block.greet
    with: { who: "{{steps.lookup.customer}}" }
  - id: done
    use: core.end@1`))

	if result, err := engine.Run(context.Background(), def, startInput()); err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v", result.Status, err)
	}
	if got, want := obs.steps(), []string{"lookup", "lookup", "send"}; !slices.Equal(got, want) {
		t.Fatalf("steps the Handlers saw = %v, want %v", got, want)
	}
	if a, b := obs.calls[0].attempt, obs.calls[1].attempt; a != 1 || b != 2 {
		t.Errorf("attempts = %d, %d; want 1, 2", a, b)
	}
	obs.requireClosed(t)
}

func TestEveryNodeIsClosedWhenTheRunFailsOrIsCancelled(t *testing.T) {
	t.Run("failure", func(t *testing.T) {
		obs := &observer{}
		handlers := obs.handlers(standardHandlers(&recorder{}))
		inner := handlers["component.mail.send@1"]
		handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
			_, _ = inner(ctx, f)
			return nil, errors.New("refused")
		}
		engine := newTestEngine(t, handlers)
		result, _ := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput())
		if result.Status != StatusFailed {
			t.Fatalf("status = %s, want failed", result.Status)
		}
		obs.requireClosed(t)
	})
	t.Run("cancellation", func(t *testing.T) {
		obs := &observer{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		handlers := obs.handlers(standardHandlers(&recorder{}))
		inner := handlers["component.mail.send@1"]
		handlers["component.mail.send@1"] = func(c context.Context, f map[string]any) (map[string]any, error) {
			_, _ = inner(c, f)
			cancel()
			return nil, c.Err()
		}
		engine := newTestEngine(t, handlers)
		result, _ := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
		if result.Status != StatusCancelled {
			t.Fatalf("status = %s, want cancelled", result.Status)
		}
		obs.requireClosed(t)
	})
}

func TestAResumeStartsNodesOnlyForTheStepsItRuns(t *testing.T) {
	obs := &observer{}
	handlers := obs.handlers(standardHandlers(&recorder{}))
	var engine *served
	interrupted := true
	inner := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(c context.Context, f map[string]any) (map[string]any, error) {
		if interrupted {
			interrupted = false
			engine.halt()
			return nil, c.Err()
		}
		return inner(c, f)
	}
	store, _ := newSpyStore()
	engine, _ = storeEngine(t, handlers, store)
	def := loadDefinition(t, flowDefinition)
	if _, err := engine.interrupted(context.Background(), def, startInput()); err != nil {
		t.Fatalf("interrupted run: %v", err)
	}
	first := len(obs.calls)

	if result, err := engine.Resume(context.Background(), "run_1"); err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v", result.Status, err)
	}
	resumed := obs.calls[first:]
	if len(resumed) != 1 || resumed[0].step != "notify" {
		t.Fatalf("steps the resume ran = %+v, want only notify", resumed)
	}
	r := resumed[0]
	if r.runID != "run_1" || r.workflow != "wf_flow" || r.trigger != "start" {
		t.Errorf("resumed step saw %+v, want the run's identity, its trigger read from the stored state", r)
	}
	if n := len(strings.Split(r.chain, ",")); n != 2 {
		t.Errorf("resumed chain = %q, want the run and the Step only", r.chain)
	}
	obs.requireClosed(t)
}

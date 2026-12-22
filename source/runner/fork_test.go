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
	"testing"
	"time"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// forkWait bounds every wait a fork test's Handlers make on one another, so a
// Branch that never arrives fails the test instead of hanging it. No test
// sleeps for it: each wait ends as soon as what it waits for happens. The one
// timed wait is gaugeSettle, for what nothing signals: that a Branch a bound
// should keep out never arrives, or that a fork has taken in a Branch's error.
const forkWait = 5 * time.Second

// await blocks until ch is closed, or fails with what it waited for once
// forkWait has passed.
func await(ch <-chan struct{}, what string) error {
	select {
	case <-ch:
		return nil
	case <-time.After(forkWait):
		return fmt.Errorf("timed out waiting for %s", what)
	}
}

// barrier releases its callers once n of them have arrived, so passing it
// proves n Handlers were in flight at once.
type barrier struct {
	n       int
	mu      sync.Mutex
	arrived int
	all     chan struct{}
}

func newBarrier(n int) *barrier { return &barrier{n: n, all: make(chan struct{})} }

func (b *barrier) arrive() error {
	b.mu.Lock()
	if b.arrived++; b.arrived == b.n {
		close(b.all)
	}
	b.mu.Unlock()
	return await(b.all, fmt.Sprintf("%d handlers at the barrier", b.n))
}

// events is an ordered log Handlers on several goroutines append to.
type events struct {
	mu  sync.Mutex
	log []string
}

func (e *events) add(event string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log = append(e.log, event)
}

func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.log)
}

// sendHandlers is the standard Handlers with mail.send replaced by send, which
// receives the resolved `to`.
func sendHandlers(send func(ctx context.Context, to string) error) map[string]Handler {
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		to, _ := f["to"].(string)
		if err := send(ctx, to); err != nil {
			return nil, err
		}
		return map[string]any{"sent": "to " + to}, nil
	}
	return handlers
}

// twoVarDefinition is a workflow with variables x and y, both "base", whose
// root Board is steps.
func twoVarDefinition(steps string) string {
	return `
id: wf_fork
name: Fork
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: x, t: text, value: base }
  - { key: y, t: text, value: base }
steps:` + steps + `
`
}

func TestConcurrentForkRunsItsBranchesAtOnceAndJoinsWhenAllHaveEnded(t *testing.T) {
	gate := newBarrier(3)
	cDone := make(chan struct{})
	log := &events{}
	engine := newTestEngine(t, sendHandlers(func(_ context.Context, to string) error {
		if to != "after" {
			if err := gate.arrive(); err != nil {
				return err
			}
		}
		switch to {
		case "a":
			// a ends last, so the fork can only end once the slowest Branch has.
			if err := await(cDone, "c to end"); err != nil {
				return err
			}
		case "c":
			defer close(cDone)
		}
		log.add(to)
		return nil
	}))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: A
        steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]
      - label: B
        steps: [{ id: b, use: component.mail.send@1, with: { to: b } }]
      - label: C
        steps: [{ id: c, use: component.mail.send@1, with: { to: c } }]
  - { id: after, use: component.mail.send@1, with: { to: after } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := log.all(); len(got) != 4 || got[3] != "after" || slices.Index(got, "c") > slices.Index(got, "a") {
		t.Fatalf("handlers ended %v, want a after c and after last", got)
	}
	if want := []string{"a", "b", "c", "split", "after"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want the Branches in declaration order, then the fork", traceOf(result))
	}
}

// gaugeSettle is how long a gauge holds a full first wave of Handlers, so a
// Branch beyond the bound that nothing keeps from starting arrives while they
// are still in flight. It is short next to forkWait.
const gaugeSettle = 100 * time.Millisecond

// gauge counts the Handlers in flight. Each one it admits waits for bound of
// them to be in flight at once, then holds for gaugeSettle, so a fork that
// does not limit its Branches shows more than bound in flight. Handlers after
// the first wave find the bound already reached and only hold.
type gauge struct {
	mu                    sync.Mutex
	bound                 int
	inFlight, most, began int
	filled                bool
	full                  chan struct{}
}

func newGauge(bound int) *gauge {
	return &gauge{bound: bound, full: make(chan struct{})}
}

func (g *gauge) run() error {
	g.mu.Lock()
	g.inFlight++
	g.began++
	g.most = max(g.most, g.inFlight)
	if g.inFlight == g.bound && !g.filled {
		g.filled = true
		close(g.full)
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
	}()

	if err := await(g.full, fmt.Sprintf("%d Branches in flight", g.bound)); err != nil {
		return err
	}
	time.Sleep(gaugeSettle)
	return nil
}

func TestConcurrentForkRunsNoMoreBranchesAtOnceThanItsBound(t *testing.T) {
	const bound, total = 2, 5
	g := newGauge(bound)
	engine, _ := storeEngine(t, sendHandlers(func(context.Context, string) error { return g.run() }), nil, WithMaxConcurrentBranches(bound))
	var branches strings.Builder
	for i := range total {
		fmt.Fprintf(&branches, `
      - label: B%[1]d
        steps: [{ id: b%[1]d, use: component.mail.send@1, with: { to: b%[1]d } }]`, i)
	}
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:`+branches.String()))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if g.most != bound || g.began != total {
		t.Fatalf("at most %d in flight of %d started, want %d of %d", g.most, g.began, bound, total)
	}
}

func TestNestedConcurrentForkTakesSlotsOfItsOwn(t *testing.T) {
	engine, _ := storeEngine(t, sendHandlers(func(context.Context, string) error { return nil }), nil, WithMaxConcurrentBranches(1))
	def := loadDefinition(t, twoVarDefinition(`
  - id: outer
    use: core.fork@1
    branches:
      - label: Nests
        steps:
          - id: inner
            use: core.fork@1
            branches:
              - label: One
                steps: [{ id: one, use: component.mail.send@1, with: { to: one } }]
              - label: Two
                steps: [{ id: two, use: component.mail.send@1, with: { to: two } }]
      - label: Plain
        steps: [{ id: plain, use: component.mail.send@1, with: { to: plain } }]`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"one", "two", "inner", "plain", "outer"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestConcurrentForkFailureStopsItsSiblingsWithoutCancellingTheRun(t *testing.T) {
	store, _ := newTestStore()
	started := make(chan struct{})
	var cause error
	var queuedRan bool
	engine, _ := storeEngine(t, sendHandlers(func(ctx context.Context, to string) error {
		switch to {
		case "waiting":
			close(started)
			<-ctx.Done()
			cause = context.Cause(ctx)
			return ctx.Err()
		case "doomed":
			if err := await(started, "the waiting branch to start"); err != nil {
				return err
			}
			return errors.New("boom")
		case "queued":
			queuedRan = true
		}
		return nil
	}), store, WithMaxConcurrentBranches(2))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: Fails
        steps: [{ id: doomed, use: component.mail.send@1, with: { to: doomed } }]
      - label: Waits
        steps:
          - { id: waiting, use: component.mail.send@1, with: { to: waiting } }
          - { id: never, use: component.mail.send@1, with: { to: never } }
      - label: Queued
        steps: [{ id: queued, use: component.mail.send@1, with: { to: queued } }]`))

	result, err := engine.Run(context.Background(), def, startInput())
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "doomed" || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the *StepError of doomed", err)
	}
	if result.Status != StatusFailed || result.FailedStep != "doomed" {
		t.Fatalf("result = %s at %q, want failed at doomed", result.Status, result.FailedStep)
	}
	var sibling *siblingFailed
	if !errors.As(cause, &sibling) || sibling.fork != "split" {
		t.Fatalf("waiting saw cause %v, want the fork's *siblingFailed", cause)
	}
	if queuedRan {
		t.Fatal("the branch waiting for a slot ran, want it never started")
	}

	steps := result.Execution.Steps
	waiting := stepRun(t, steps, "waiting")
	if waiting.Status != hatua.StepFailed || waiting.Error == nil ||
		!strings.HasPrefix(waiting.Error.Message, siblingFailedReason) || strings.Contains(waiting.Error.Message, "cancelled") {
		t.Fatalf("record of waiting = %s %+v, want failed by a sibling branch", waiting.Status, waiting.Error)
	}
	for _, id := range []string{"never", "queued"} {
		if run := stepRun(t, steps, id); run.Status != hatua.StepSkipped {
			t.Fatalf("record of %s = %s, want skipped", id, run.Status)
		}
	}
	if run := stepRun(t, steps, "split"); run.Status != hatua.StepFailed || run.Error == nil || !strings.Contains(run.Error.Message, "boom") {
		t.Fatalf("record of split = %s %+v, want failed with boom", run.Status, run.Error)
	}
	if result.Execution.Error == nil || !strings.Contains(result.Execution.Error.Message, "boom") {
		t.Fatalf("run error = %+v, want boom", result.Execution.Error)
	}

	failedAt := map[Path]bool{}
	for _, entry := range journalOf(store, "run_1") {
		if entry.Status == hatua.StepFailed {
			failedAt[entry.Path] = true
		}
	}
	for _, path := range []Path{"split.doomed", "split.waiting", "split"} {
		if !failedAt[path] {
			t.Fatalf("journal = %v, want %s journaled failed", journalPaths(journalOf(store, "run_1")), path)
		}
	}
}

func TestForkFailureCaughtByATryKeepsWhatEachTimingMerges(t *testing.T) {
	for _, tc := range []struct {
		name, concurrent string
		want             string
	}{
		{"concurrent", "", "base"},
		{"concurrent: false", "\n        concurrent: false", "written"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrote := make(chan struct{})
			var after string
			engine := newTestEngine(t, sendHandlers(func(_ context.Context, to string) error {
				switch {
				case to == "wrote":
					close(wrote)
				case to == "doomed":
					if err := await(wrote, "the writing branch to finish"); err != nil {
						return err
					}
					return errors.New("boom")
				case strings.HasPrefix(to, "after "):
					after = to
				}
				return nil
			}))
			def := loadDefinition(t, twoVarDefinition(`
  - id: guard
    use: core.try@1
    steps:
      - id: split
        use: core.fork@1`+tc.concurrent+`
        branches:
          - label: Writes
            steps:
              - { id: write, use: core.set_var@1, with: { key: x, value: written } }
              - { id: wrote, use: component.mail.send@1, with: { to: wrote } }
          - label: Fails
            steps: [{ id: doomed, use: component.mail.send@1, with: { to: doomed } }]
    handler:
      - { id: caught, use: component.mail.send@1, with: { to: caught } }
  - { id: after, use: component.mail.send@1, with: { to: "after {{var.x}}" } }`))

			result, err := engine.Run(context.Background(), def, startInput())
			if err != nil || result.Status != StatusSucceeded {
				t.Fatalf("Run = %s, %v; want the caught failure to leave the run succeeded", result.Status, err)
			}
			if after != "after "+tc.want || result.Vars["x"] != tc.want {
				t.Fatalf("after read %q, vars %v; want x = %q", after, result.Vars, tc.want)
			}
		})
	}
}

// limitFunctions declares ops.limit, which returns what limit does.
func limitFunctions(t *testing.T, limit func() float64) expressions.Registry {
	t.Helper()
	host, err := expressions.HostFunctions(
		[]expressions.FunctionSpec{{
			Namespace: "ops",
			Name:      "limit",
			Qualified: "ops.limit",
			Returns:   expressions.TypeNumber,
		}},
		map[string]expressions.FunctionImpl{
			"ops.limit": func([]expressions.Value, expressions.Context) expressions.Value { return limit() },
		},
	)
	if err != nil {
		t.Fatalf("HostFunctions: %v", err)
	}
	return host
}

func TestUncatchableErrorRaisedAfterAForkFailedIsNotCaughtByATry(t *testing.T) {
	const limited = `{ id: inner, use: core.try@1, with: { attempts: "{{ ops.limit() }}" }, steps: [{ id: body, use: component.mail.send@1, with: { to: body } }], handler: [{ id: rescue, use: component.mail.send@1, with: { to: rescue } }] }`
	const waiting = `{ id: waiting, use: component.mail.send@1, with: { to: waiting } }`
	for _, tc := range []struct {
		name, branches string
		// settle is held before the limit is breached. In a nested fork the
		// waiting Branch's cancellation should reach that fork first, and nothing
		// signals that it has; either order must fail the run alike.
		settle time.Duration
	}{
		{"beside the failure", `
          - { label: Limited, steps: [` + limited + `] }
          - { label: Waits, steps: [` + waiting + `] }`, 0},
		{"in a nested fork the failure stopped", `
          - label: Nested
            steps:
              - id: nested
                use: core.fork@1
                branches:
                  - { label: Limited, steps: [` + limited + `] }
                  - { label: Waits, steps: [` + waiting + `] }`, gaugeSettle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolving, started, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			log := &events{}
			handlers := sendHandlers(func(ctx context.Context, to string) error {
				switch to {
				case "gate":
					if err := await(resolving, "the nested try to resolve its attempts"); err != nil {
						return err
					}
					return await(started, "the waiting branch to start")
				case "waiting":
					close(started)
					<-ctx.Done()
					close(stopped)
					return ctx.Err()
				}
				log.add(to)
				return nil
			})
			// The fork cancels its Branches only once it holds the first failure,
			// so the limit is breached strictly after it.
			limit := func() float64 {
				close(resolving)
				if err := await(stopped, "the waiting branch to be stopped"); err != nil {
					t.Error(err)
				}
				time.Sleep(tc.settle)
				return maxTryAttempts + 1
			}
			store, _ := newTestStore()
			engine, _ := storeEngine(t, handlers, store, WithFunctions(limitFunctions(t, limit)))
			def := loadDefinition(t, twoVarDefinition(`
  - id: guard
    use: core.try@1
    steps:
      - id: split
        use: core.fork@1
        branches:
          - label: Fails
            steps:
              - { id: gate, use: component.mail.send@1, with: { to: gate } }
              - { id: doomed, use: core.fail@1, with: { message: broke } }`+tc.branches+`
    handler:
      - { id: caught, use: component.mail.send@1, with: { to: caught } }`))

			result, err := engine.Run(context.Background(), def, startInput())
			var limitErr *attemptsLimitError
			if !errors.As(err, &limitErr) || result.Status != StatusFailed {
				t.Fatalf("Run = %s, %v; want failed by the attempts limit", result.Status, err)
			}
			if got := result.Execution.Error; got == nil || got.Code != ErrorCodeAttemptsLimit {
				t.Fatalf("run error = %+v, want the code %s", got, ErrorCodeAttemptsLimit)
			}
			if sent := log.all(); len(sent) != 0 {
				t.Fatalf("sent to %v, want no handler run", sent)
			}
		})
	}
}

func TestConcurrentForkMergesInDeclarationOrderAndHidesSiblingWrites(t *testing.T) {
	lastDone := make(chan struct{})
	var read string
	engine := newTestEngine(t, sendHandlers(func(_ context.Context, to string) error {
		switch {
		case to == "first":
			return await(lastDone, "the last branch to finish writing")
		case to == "last-done":
			close(lastDone)
		case strings.HasPrefix(to, "read "):
			read = to
		}
		return nil
	}))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: First
        steps:
          - { id: wait_last, use: component.mail.send@1, with: { to: first } }
          - { id: read, use: component.mail.send@1, with: { to: "read {{var.x}}" } }
          - { id: set_first, use: core.set_var@1, with: { key: x, value: first } }
          - { id: set_y, use: core.set_var@1, with: { key: y, value: first } }
      - label: Last
        steps:
          - { id: set_last, use: core.set_var@1, with: { key: x, value: last } }
          - { id: done_last, use: component.mail.send@1, with: { to: last-done } }`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if read != "read base" {
		t.Fatalf("the first branch read %q, want the value from before the fork", read)
	}
	if want := map[string]any{"x": "last", "y": "first"}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v: the last branch declared wins, whichever ended last", result.Vars, want)
	}
}

func TestConcurrentForkPersistsItsBaseAndMergesNothingOnFailure(t *testing.T) {
	store, _ := newTestStore()
	firstDone := make(chan struct{})
	engine, _ := storeEngine(t, sendHandlers(func(_ context.Context, to string) error {
		switch to {
		case "first-done":
			close(firstDone)
		case "doomed":
			if err := await(firstDone, "the first branch to finish"); err != nil {
				return err
			}
			return errors.New("boom")
		}
		return nil
	}), store)
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: First
        steps:
          - { id: set_x, use: core.set_var@1, with: { key: x, value: first } }
          - { id: first_done, use: component.mail.send@1, with: { to: first-done } }
      - label: Second
        steps:
          - { id: set_y, use: core.set_var@1, with: { key: y, value: second } }
          - { id: doomed, use: component.mail.send@1, with: { to: doomed } }`))

	if _, err := engine.Run(context.Background(), def, startInput()); err == nil {
		t.Fatal("Run succeeded, want the fork's failure")
	}
	state := loadStored(t, store, "run_1")
	base := map[string]any{"x": "base", "y": "base"}
	if !reflect.DeepEqual(state.Vars, base) {
		t.Fatalf("root vars = %v, want %v: a failed fork merges nothing", state.Vars, base)
	}
	want := ForkState{
		Branches:   []int{0, 1},
		Concurrent: true,
		Base:       base,
	}
	if got := state.Forks["split"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("fork state =\n%#v\nwant\n%#v", got, want)
	}
	for _, path := range []Path{"split.set_x", "split.first_done", "split.set_y"} {
		if _, ok := state.Outputs[path]; !ok {
			t.Fatalf("outputs = %v, want %s committed", state.Outputs, path)
		}
	}

	encoded, err := json.Marshal(state.Forks["split"])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded ForkState
	if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, want) {
		t.Fatalf("fork state round-tripped to %#v (%v), want %#v", decoded, err, want)
	}
}

func TestBranchPanicReachesTheCallerOnceItsSiblingsHaveReturned(t *testing.T) {
	store, _ := newTestStore()
	started, returned := make(chan struct{}), make(chan struct{})
	engine, _ := storeEngine(t, sendHandlers(func(ctx context.Context, to string) error {
		switch to {
		case "waiting":
			defer close(returned)
			close(started)
			<-ctx.Done()
			return ctx.Err()
		case "breaks":
			if err := await(started, "the waiting branch to start"); err != nil {
				return err
			}
			panic("the branch broke")
		}
		return nil
	}), store)
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: Breaks
        steps: [{ id: breaks, use: component.mail.send@1, with: { to: breaks } }]
      - label: Waits
        steps: [{ id: waiting, use: component.mail.send@1, with: { to: waiting } }]`))

	got := recovered(func() { _, _ = engine.walkRun(context.Background(), def, startInput()) })
	if got != "the branch broke" {
		t.Fatalf("Run panicked with %v, want the branch's panic", got)
	}
	select {
	case <-returned:
	default:
		t.Fatal("the panic reached the caller before the sibling branch returned")
	}
	// The Session is closed as the panic unwinds, so a new one starts at once.
	loadStored(t, store, "run_1")
}

func TestSequentialForkRunsOneBranchAtATime(t *testing.T) {
	log := &events{}
	engine := newTestEngine(t, sendHandlers(func(_ context.Context, to string) error {
		log.add(to)
		return nil
	}))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - label: A
        steps:
          - { id: a1, use: component.mail.send@1, with: { to: a1 } }
          - { id: a2, use: component.mail.send@1, with: { to: a2 } }
      - label: B
        steps:
          - { id: b1, use: component.mail.send@1, with: { to: b1 } }`))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"a1", "a2", "b1"}; !slices.Equal(log.all(), want) {
		t.Fatalf("handlers ran %v, want %v", log.all(), want)
	}
}

func TestConcurrentBranchReachingAnEndFailsTheForkRatherThanPanicking(t *testing.T) {
	engine := newTestEngine(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: Ends
        steps: [{ id: finish, use: core.end@1 }]
      - label: Sends
        steps: [{ id: send, use: component.mail.send@1, with: { to: x } }]`))

	var invalid *InvalidDefinitionError
	if _, err := engine.Run(context.Background(), def, startInput()); !errors.As(err, &invalid) {
		t.Fatalf("Run err = %v, want the validator to refuse a core.end in a concurrent branch", err)
	}
	_, _, next, err := runUnchecked(t, engine, def)
	var stepErr *StepError
	if !errors.As(err, &stepErr) || stepErr.StepID != "split" || next != flowNext {
		t.Fatalf("next = %v, err = %v; want a *StepError at split", next, err)
	}
}

func TestRunBranchBudgetBoundsHandlersAcrossForksNestedThroughBlocks(t *testing.T) {
	// Every Handler blocks the goroutine it runs on, and the only goroutines
	// that run Steps are the run's own walk and at most budget Branch
	// goroutines, so at most budget+1 Handlers are in flight. The first wave
	// reaches it: the root fork's first two Branches take the budget, the
	// third runs on the root walk, and each walks down to a leaf on its own.
	// Unbounded, every one of the 3*2*2 leaves would be in flight at once.
	const budget, leaves = 2, 12
	g := newGauge(budget + 1)
	engine, _ := storeEngine(t, sendHandlers(func(context.Context, string) error { return g.run() }), nil, WithMaxRunBranches(budget))
	def := loadDefinition(t, blockDefinition(`
  - id: leaf
    name: Leaf
    steps:
      - id: split
        use: core.fork@1
        branches:
          - label: One
            steps: [{ id: one, use: component.mail.send@1, with: { to: one } }]
          - label: Two
            steps: [{ id: two, use: component.mail.send@1, with: { to: two } }]
  - id: mid
    name: Mid
    steps:
      - id: split
        use: core.fork@1
        branches:
          - label: One
            steps: [{ id: one, use: block.leaf }]
          - label: Two
            steps: [{ id: two, use: block.leaf }]`, `
  - id: split
    use: core.fork@1
    branches:
      - label: One
        steps: [{ id: one, use: block.mid }]
      - label: Two
        steps: [{ id: two, use: block.mid }]
      - label: Three
        steps: [{ id: three, use: block.mid }]`))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if g.most != budget+1 || g.began != leaves {
		t.Fatalf("at most %d in flight of %d started, want %d of %d", g.most, g.began, budget+1, leaves)
	}
}

func TestNestedForkUnderASpentRunBudgetRunsItsBranchesOnItsWalk(t *testing.T) {
	// The budget of 1 goes to the outer fork's first Branch, which holds it
	// until a and b have met, so the second Branch and both inner forks find it
	// spent. b arriving proves the second Branch's inner fork ran under the
	// spent budget instead of waiting for it.
	meet := newBarrier(2)
	engine, _ := storeEngine(t, sendHandlers(func(_ context.Context, to string) error {
		if to == "a" || to == "b" {
			return meet.arrive()
		}
		return nil
	}), nil, WithMaxRunBranches(1))
	def := loadDefinition(t, twoVarDefinition(`
  - id: outer
    use: core.fork@1
    branches:
      - label: A
        steps:
          - id: inner_a
            use: core.fork@1
            branches:
              - label: A1
                steps:
                  - { id: set_a1, use: core.set_var@1, with: { key: x, value: a1 } }
                  - { id: a, use: component.mail.send@1, with: { to: a } }
              - label: A2
                steps: [{ id: set_a2, use: core.set_var@1, with: { key: y, value: a2 } }]
      - label: B
        steps:
          - id: inner_b
            use: core.fork@1
            branches:
              - label: B1
                steps: [{ id: b, use: component.mail.send@1, with: { to: b } }]
              - label: B2
                steps: [{ id: set_b2, use: core.set_var@1, with: { key: y, value: b2 } }]`))

	result, err := engine.Run(context.Background(), def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := map[string]any{"x": "a1", "y": "b2"}; !reflect.DeepEqual(result.Vars, want) {
		t.Fatalf("vars = %v, want %v: each fork merges in declaration order", result.Vars, want)
	}
	want := []string{"set_a1", "a", "set_a2", "inner_a", "b", "set_b2", "inner_b", "outer"}
	if !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestInlineBranchFreesItsForkSlotForTheBranchesAfterIt(t *testing.T) {
	// The outer fork's first Branch takes the budget of 1, so the inner fork's
	// Branches run on its walk, one slot of 1 between them.
	ctx, cancel := context.WithTimeout(context.Background(), forkWait)
	defer cancel()
	engine, _ := storeEngine(t, sendHandlers(func(context.Context, string) error { return nil }), nil,
		WithMaxRunBranches(1), WithMaxConcurrentBranches(1))
	def := loadDefinition(t, twoVarDefinition(`
  - id: outer
    use: core.fork@1
    branches:
      - label: Nests
        steps:
          - id: inner
            use: core.fork@1
            branches:
              - label: One
                steps: [{ id: one, use: component.mail.send@1, with: { to: one } }]
              - label: Two
                steps: [{ id: two, use: component.mail.send@1, with: { to: two } }]
              - label: Three
                steps: [{ id: three, use: component.mail.send@1, with: { to: three } }]
      - label: Plain
        steps: [{ id: plain, use: component.mail.send@1, with: { to: plain } }]`))

	result, err := engine.Run(ctx, def, startInput())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"one", "two", "three", "inner", "plain", "outer"}; !slices.Equal(traceOf(result), want) {
		t.Fatalf("trace = %v, want %v", traceOf(result), want)
	}
}

func TestRunBudgetReturnsEachBranchTokenForTheForksAfterIt(t *testing.T) {
	// With a budget of 1, each fork's first Branch takes the token and its
	// second runs on the fork's walk, so the two meet only when the token the
	// first fork took is back for the second.
	first, second := newBarrier(2), newBarrier(2)
	engine, _ := storeEngine(t, sendHandlers(func(_ context.Context, to string) error {
		if strings.HasPrefix(to, "first") {
			return first.arrive()
		}
		return second.arrive()
	}), nil, WithMaxRunBranches(1))
	def := loadDefinition(t, twoVarDefinition(`
  - id: first
    use: core.fork@1
    branches:
      - label: A
        steps: [{ id: first_a, use: component.mail.send@1, with: { to: first-a } }]
      - label: B
        steps: [{ id: first_b, use: component.mail.send@1, with: { to: first-b } }]
  - id: second
    use: core.fork@1
    branches:
      - label: A
        steps: [{ id: second_a, use: component.mail.send@1, with: { to: second-a } }]
      - label: B
        steps: [{ id: second_b, use: component.mail.send@1, with: { to: second-b } }]`))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestBoardRunWithoutABudgetAlwaysTakesABranchToken(t *testing.T) {
	unbounded := &boardRun{}
	for range 3 {
		if !unbounded.takeRunBranch() {
			t.Fatal("takeRunBranch = false on a boardRun without a budget, want true")
		}
	}
	unbounded.releaseRunBranch()

	bounded := &boardRun{runBranches: make(chan struct{}, 1)}
	if !bounded.takeRunBranch() || bounded.takeRunBranch() {
		t.Fatal("a budget of 1 gave out other than exactly one token")
	}
	bounded.releaseRunBranch()
	if !bounded.takeRunBranch() {
		t.Fatal("takeRunBranch = false after the token was released, want true")
	}
}

func TestAcquireHoldsNoSlotOnceItsContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slots := make(chan struct{}, 1)
	// A free slot and a done context are both ready, and select takes either:
	// repeating covers the slot taken and given back as well as the one never
	// taken.
	for range 64 {
		if acquire(ctx, slots) {
			t.Fatal("acquire = true on a done context, want false")
		}
		if len(slots) != 0 {
			t.Fatal("acquire holds a slot on a done context, want none")
		}
	}
}

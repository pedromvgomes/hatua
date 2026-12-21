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

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
)

type ctxKey string

// recordingObserver appends its name to calls on RunStarted and StepFinished
// and, from RunStarted, adds its name to the context's trail.
type recordingObserver struct {
	NopObserver
	name  string
	calls *[]string
	// started overrides what RunStarted returns when set.
	started func(ctx context.Context) context.Context
	// panics makes both events panic.
	panics bool
}

func (o *recordingObserver) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	*o.calls = append(*o.calls, o.name+":RunStarted")
	if o.panics {
		panic("secret payload")
	}
	if o.started != nil {
		return o.started(ctx)
	}
	return context.WithValue(ctx, ctxKey("trail"), append(trailOf(ctx), o.name))
}

func (o *recordingObserver) StepFinished(context.Context, StepEnd) {
	*o.calls = append(*o.calls, o.name+":StepFinished")
	if o.panics {
		panic(42)
	}
}

func trailOf(ctx context.Context) []string {
	trail, _ := ctx.Value(ctxKey("trail")).([]string)
	return slices.Clone(trail)
}

func engineWith(t *testing.T, opts ...Option) *served {
	t.Helper()
	return newServed(t, NewRegistry(), nil, NewMemoryStore(), opts...)
}

func TestWithObserverRefusesNil(t *testing.T) {
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithObserver(nil)); err != ErrNilObserver {
		t.Fatalf("err = %v, want ErrNilObserver", err)
	}
}

func TestDispatchCallsObserversInRegistrationOrder(t *testing.T) {
	var calls []string
	e := engineWith(t,
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "b", calls: &calls}))
	_, own := e.runStarted(context.Background(), RunInfo{})
	e.stepFinished(own, StepEnd{})
	want := []string{"a:RunStarted", "b:RunStarted", "a:StepFinished", "b:StepFinished"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestDispatchThreadsTheContextThroughStartedMethods(t *testing.T) {
	var calls []string
	e := engineWith(t,
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "b", calls: &calls}))
	ctx, _ := e.runStarted(context.Background(), RunInfo{})
	if trail := trailOf(ctx); !slices.Equal(trail, []string{"a", "b"}) {
		t.Fatalf("trail = %v, want [a b]", trail)
	}
}

func TestDispatchKeepsTheContextWhenStartedReturnsNil(t *testing.T) {
	var calls []string
	e := engineWith(t,
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "nil", calls: &calls, started: func(context.Context) context.Context { return nil }}),
		WithObserver(&recordingObserver{name: "c", calls: &calls}))
	ctx, _ := e.runStarted(context.Background(), RunInfo{})
	if trail := trailOf(ctx); !slices.Equal(trail, []string{"a", "c"}) {
		t.Fatalf("trail = %v, want [a c]", trail)
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %v, want every Observer called", calls)
	}
}

func TestDispatchRecoversAPanicAndRunsTheRemainingObservers(t *testing.T) {
	rec := logtest.New()
	var calls []string
	e := engineWith(t,
		WithLogger(logging.Wrap(rec, logging.HandlerOptions{})),
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "bad", calls: &calls, panics: true}),
		WithObserver(&recordingObserver{name: "c", calls: &calls}))

	ctx, own := e.runStarted(context.Background(), RunInfo{})
	if trail := trailOf(ctx); !slices.Equal(trail, []string{"a", "c"}) {
		t.Fatalf("trail = %v, want [a c]: a panicking RunStarted leaves the context as it was", trail)
	}
	rec.RequireRecord(t, slog.LevelWarn, "observer panicked", map[string]any{
		"event":      "RunStarted",
		"observer":   "*runner.recordingObserver",
		"panic_type": "string",
	})

	e.stepFinished(own, StepEnd{})
	if got := calls[len(calls)-1]; got != "c:StepFinished" {
		t.Fatalf("last call = %q, want c:StepFinished after bad panicked", got)
	}
	for _, r := range rec.Records() {
		for _, v := range r.Attrs {
			if v == "secret payload" {
				t.Fatalf("record %v carries the panic value", r)
			}
		}
	}
}

func TestNopObserverReturnsTheContextItIsGiven(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey("k"), "v")
	var o NopObserver
	if o.RunStarted(ctx, RunInfo{}) != ctx || o.StepStarted(ctx, StepInfo{}) != ctx || o.AttemptStarted(ctx, AttemptInfo{}) != ctx {
		t.Fatal("a NopObserver's Started method changed the context")
	}
}

// spanKey is the context key eventLog's Started methods put a token under,
// which the matching Finished method expects to find again.
type spanKey struct{}

// eventLog is an Observer that logs every event as a line, checking that each
// Finished method is handed the context its Started method returned and that
// a Step's context carries the Step's execution context.
type eventLog struct {
	NopObserver
	mu          sync.Mutex
	lines       []string
	runs        []RunInfo
	runEnds     []RunEnd
	attempts    []AttemptInfo
	checkpoints []CheckpointInfo
	// attemptStarted, when set, is called from AttemptStarted, with the
	// context it was given, before it returns.
	attemptStarted func(context.Context, AttemptInfo)
	// stepFinished, when set, is called from StepFinished.
	stepFinished func(StepEnd)
	// runCtx, when set, is the context RunStarted returns, given its own.
	runCtx func(context.Context) context.Context
}

func (l *eventLog) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// expect adds a mismatch line unless ctx carries token.
func (l *eventLog) expect(ctx context.Context, token string) {
	if got, _ := ctx.Value(spanKey{}).(string); got != token {
		l.add("mismatch: finished " + token + " on " + got)
	}
}

func code(f *Failure) string {
	if f == nil {
		return ""
	}
	return " " + f.Code
}

func (l *eventLog) RunStarted(ctx context.Context, info RunInfo) context.Context {
	l.mu.Lock()
	l.runs = append(l.runs, info)
	l.mu.Unlock()
	l.add("run+")
	if l.runCtx != nil {
		ctx = l.runCtx(ctx)
	}
	return context.WithValue(ctx, spanKey{}, "run")
}

func (l *eventLog) RunFinished(ctx context.Context, end RunEnd) {
	l.expect(ctx, "run")
	l.mu.Lock()
	l.runEnds = append(l.runEnds, end)
	l.mu.Unlock()
	l.add("run- " + string(end.Status) + code(end.Failure))
}

func (l *eventLog) StepStarted(ctx context.Context, info StepInfo) context.Context {
	if step, _ := stepKey.Get(ctx); step != info.StepID {
		l.add("mismatch: step " + info.StepID + " runs under the node of " + step)
	}
	l.add("step+ " + info.Path)
	return context.WithValue(ctx, spanKey{}, "step "+info.Path)
}

func (l *eventLog) StepFinished(ctx context.Context, end StepEnd) {
	l.expect(ctx, "step "+end.Path)
	l.add("step- " + end.Path + " " + string(end.Status) + code(end.Failure))
	if l.stepFinished != nil {
		l.stepFinished(end)
	}
}

func (l *eventLog) AttemptStarted(ctx context.Context, info AttemptInfo) context.Context {
	l.mu.Lock()
	l.attempts = append(l.attempts, info)
	l.mu.Unlock()
	l.add(fmt.Sprintf("attempt+ %s %d", info.Path, info.Attempt))
	if l.attemptStarted != nil {
		l.attemptStarted(ctx, info)
	}
	return context.WithValue(ctx, spanKey{}, fmt.Sprintf("attempt %s %d", info.Path, info.Attempt))
}

func (l *eventLog) AttemptFinished(ctx context.Context, end AttemptEnd) {
	l.expect(ctx, fmt.Sprintf("attempt %s %d", end.Path, end.Attempt))
	l.add(fmt.Sprintf("attempt- %s %d%s", end.Path, end.Attempt, code(end.Failure)))
}

func (l *eventLog) Checkpointed(ctx context.Context, info CheckpointInfo) {
	l.expect(ctx, fmt.Sprintf("attempt %s %d", info.Path, Attempt(ctx)))
	l.mu.Lock()
	l.checkpoints = append(l.checkpoints, info)
	l.mu.Unlock()
	l.add("checkpoint " + info.Path)
}

// requireLines fails the test unless log holds want, in order.
func requireLines(t *testing.T, log *eventLog, want []string) {
	t.Helper()
	if got := log.all(); !slices.Equal(got, want) {
		t.Fatalf("events =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// requireBalanced fails the test unless every Started line has exactly one
// Finished line, and no Finished method saw another context.
func requireBalanced(t *testing.T, log *eventLog) {
	t.Helper()
	open := map[string]int{}
	for _, line := range log.all() {
		if strings.HasPrefix(line, "mismatch") {
			t.Errorf("%s", line)
			continue
		}
		kind, rest, _ := strings.Cut(line, " ")
		if kind == "checkpoint" {
			continue
		}
		name := strings.TrimRight(kind, "+-")
		key := name
		if name != "run" {
			fields := strings.Fields(rest)
			key += " " + fields[0]
			if name == "attempt" {
				key += " " + fields[1]
			}
		}
		if strings.HasSuffix(kind, "+") {
			open[key]++
		} else if open[key]--; open[key] < 0 {
			t.Errorf("%q finished without starting", key)
		}
	}
	for key, n := range open {
		if n != 0 {
			t.Errorf("%q started %d more times than it finished", key, n)
		}
	}
}

// observedEngine is storeEngine with log registered as its Observer.
func observedEngine(t *testing.T, handlers map[string]Handler, store Store, log *eventLog) (*served, *tickerClock) {
	t.Helper()
	return storeEngine(t, handlers, store, WithObserver(log))
}

func TestObserversAreToldEachAttemptOfARetriedStepWithTheFailureBeforeIt(t *testing.T) {
	h := &policyHandler{answer: func(_ context.Context, attempt int) (map[string]any, error) {
		if attempt < 3 {
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "c"}, nil
	}}
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = h.handle
	log := &eventLog{}
	engine, _ := observedEngine(t, handlers, nil, log)

	if _, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 3, backoff_ms: 2 }"), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireLines(t, log, []string{
		"run+",
		"step+ lookup",
		"attempt+ lookup 1", "attempt- lookup 1 error",
		"attempt+ lookup 2", "attempt- lookup 2 error",
		"attempt+ lookup 3", "attempt- lookup 3",
		"step- lookup succeeded",
		"step+ done", "step- done succeeded",
		"run- succeeded",
	})
	if first := log.attempts[0]; first.PreviousFailure != nil || first.Delay != 0 {
		t.Errorf("first attempt = %+v, want no previous failure and no delay", first)
	}
	for _, a := range log.attempts[1:] {
		if a.PreviousFailure == nil || a.PreviousFailure.Code != ErrorTypeError || a.Delay != 2*time.Millisecond {
			t.Errorf("attempt %d = %+v, want the previous failure and a 2ms delay", a.Attempt, a)
		}
	}
	run := log.runs[0]
	if run.RunID != "run_1" || run.Workflow != "wf_policy" || run.WorkflowVersion != 1 || run.Trigger != "start" || run.Resumed {
		t.Errorf("RunInfo = %+v, want run_1 of wf_policy v1, fired by start, not resumed", run)
	}
}

func TestAWalkCarryingOnAnInterruptedRunIsResumed(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	var engine *served
	var interrupt atomic.Bool
	interrupt.Store(true)
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if interrupt.CompareAndSwap(true, false) {
			engine.halt()
			return nil, ctx.Err()
		}
		return send(ctx, f)
	}
	store, _ := newTestStore()
	log := &eventLog{}
	engine, _ = observedEngine(t, handlers, store, log)

	runID, err := engine.interrupted(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("interrupted run: %v", err)
	}
	engine.serve()
	if result, err := engine.Await(context.Background(), runID); err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Await = %s, %v", result.Status, err)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.runs) != 2 || log.runs[0].Resumed || !log.runs[1].Resumed {
		t.Errorf("runs = %+v, want two walks: the first not resumed, the one after the interruption resumed", log.runs)
	}
}

func TestObserversAreToldTheStepsInsideABlock(t *testing.T) {
	log := &eventLog{}
	engine, _ := observedEngine(t, standardHandlers(&recorder{}), nil, log)
	def := loadDefinition(t, blockDefinition(`
  - id: greet
    name: Greet
    params:
      - { k: who, label: Who, t: text }
    outputs: []
    steps:
      - id: send
        use: component.mail.send@1
        with: { to: "{{params.who}}" }`, `
  - id: hello
    use: block.greet
    with: { who: "{{triggers.start.name}}" }`))

	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireLines(t, log, []string{
		"run+",
		"step+ hello",
		"step+ hello.greet/send",
		"attempt+ hello.greet/send 1", "attempt- hello.greet/send 1",
		"step- hello.greet/send succeeded",
		"step- hello succeeded",
		"run- succeeded",
	})
}

func TestAResumedRunTellsObserversNothingOfTheStepsItReplays(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	handlers := standardHandlers(&recorder{})
	send := handlers["component.mail.send@1"]
	handlers["component.mail.send@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if fail.Load() {
			return nil, errors.New("mail is down")
		}
		return send(ctx, f)
	}
	store, _ := newTestStore()
	log := &eventLog{}
	engine, _ := observedEngine(t, handlers, store, log)
	def := loadDefinition(t, flowDefinition)

	if _, err := engine.Run(context.Background(), def, startInput()); err == nil {
		t.Fatal("Run with a failing send succeeded")
	}
	requireBalanced(t, log)
	log.lines = nil
	fail.Store(false)

	if _, err := engine.Resume(context.Background(), "run_1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	requireLines(t, log, []string{
		"run+",
		"step+ notify",
		"attempt+ notify 2", "attempt- notify 2",
		"step- notify succeeded",
		"step+ done", "step- done succeeded",
		"run- succeeded",
	})
	if log.runs[0].Resumed || !log.runs[1].Resumed {
		t.Errorf("Resumed = %t then %t, want false for the first walk and true for the walk after Resume", log.runs[0].Resumed, log.runs[1].Resumed)
	}
	if resumed := log.attempts[len(log.attempts)-1]; resumed.PreviousFailure != nil || resumed.Delay != 0 {
		t.Errorf("first attempt after the resume = %+v, want no previous failure and no delay", resumed)
	}
}

func TestACancelledRunFinishesEverythingItStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel()
		<-ctx.Done()
		return nil, errors.New("secret input: Ada")
	}
	log := &eventLog{}
	engine, _ := observedEngine(t, handlers, nil, log)

	if result, _ := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); result.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", result.Status)
	}
	requireLines(t, log, []string{
		"run+",
		"step+ lookup",
		"attempt+ lookup 1", "attempt- lookup 1 cancelled",
		"step- lookup failed cancelled",
		"run- failed cancelled",
	})
	if f := log.runEnds[0].Failure; strings.Contains(f.Message, "Ada") {
		t.Errorf("run failure %+v carries the Handler's error text", f)
	}
}

// cancellingObserver cancels the run's context from StepStarted.
type cancellingObserver struct {
	NopObserver
	cancel context.CancelFunc
}

func (o cancellingObserver) StepStarted(ctx context.Context, _ StepInfo) context.Context {
	o.cancel()
	return ctx
}

func TestACancellationDuringStepStartedCancelsTheRunInsteadOfEndingIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, _ := newTestStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithObserver(cancellingObserver{cancel: cancel}))
	def := loadDefinition(t, `
id: wf_end
name: End
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: done
    use: core.end@1
`)

	result, _ := engine.walkRun(ctx, def, startInput())
	if result.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", result.Status)
	}
	done := stepRun(t, result.Execution.Steps, "done")
	if done.Status != hatua.StepFailed || done.Error == nil || done.Error.Code != ErrorCodeCancelled {
		t.Errorf("record of done = %s, %+v, want failed with code %s", done.Status, done.Error, ErrorCodeCancelled)
	}
	result, err := engine.walkResume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %+v, %v, want the unfinished run to resume and succeed", result, err)
	}
}

func TestALostSessionFinishesEverythingItStartedWithTheRecordsMessage(t *testing.T) {
	store, storeClock := newSpyStore()
	handlers := standardHandlers(&recorder{})
	var clock *tickerClock
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	log := &eventLog{}
	engine, c := observedEngine(t, handlers, store, log)
	clock = c

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	requireLines(t, log, []string{
		"run+",
		"step+ guard",
		"step+ guard.slow",
		"attempt+ guard.slow 1", "attempt- guard.slow 1 session_lost",
		"step- guard.slow failed session_lost",
		"step- guard failed session_lost",
		"run- failed session_lost",
	})
	if f := log.runEnds[0].Failure; f.Message != sessionLostMessage {
		t.Errorf("run failure message = %q, want the record's %q", f.Message, sessionLostMessage)
	}
}

func TestARunCancelledDuringAttemptStartedCallsNoHandler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var called atomic.Bool
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		called.Store(true)
		return map[string]any{"customer": "c"}, nil
	}
	store, _ := newTestStore()
	log := &eventLog{attemptStarted: func(context.Context, AttemptInfo) { cancel() }}
	engine, _ := observedEngine(t, handlers, store, log)

	result, err := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	if called.Load() {
		t.Error("the Handler ran after AttemptStarted saw the run cancelled")
	}
	requireLines(t, log, []string{
		"run+",
		"step+ lookup",
		"attempt+ lookup 1", "attempt- lookup 1 cancelled",
		"step- lookup failed cancelled",
		"run- failed cancelled",
	})
	if got, held := loadStored(t, store, "run_1").Attempts["lookup"]; held {
		t.Errorf("stored attempts = %d, want none: no Handler ran", got)
	}
}

func TestASessionLostDuringAttemptStartedCallsNoHandler(t *testing.T) {
	store, storeClock := newSpyStore()
	var called atomic.Bool
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		called.Store(true)
		return map[string]any{"customer": "c"}, nil
	}
	var clock *tickerClock
	log := &eventLog{attemptStarted: func(ctx context.Context, _ AttemptInfo) {
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		if err := await(ctx.Done(), "the run's context to be cancelled"); err != nil {
			t.Error(err)
		}
	}}
	engine, c := observedEngine(t, handlers, store, log)
	clock = c

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	if called.Load() {
		t.Error("the Handler ran after its Session was lost during AttemptStarted")
	}
	requireLines(t, log, []string{
		"run+",
		"step+ guard",
		"step+ guard.slow",
		"attempt+ guard.slow 1", "attempt- guard.slow 1 session_lost",
		"step- guard.slow failed session_lost",
		"step- guard failed session_lost",
		"run- failed session_lost",
	})
}

func TestAHandlerPanicFinishesEverythingItStarted(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		panic("the handler broke")
	}
	store, _ := newTestStore()
	log := &eventLog{}
	engine, _ := observedEngine(t, handlers, store, log)

	if got := recovered(func() { _, _ = engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput()) }); got != "the handler broke" {
		t.Fatalf("Run panicked with %v, want the Handler's panic", got)
	}
	requireBalanced(t, log)
	if f := log.runEnds[0].Failure; f == nil || strings.Contains(f.Message, "broke") {
		t.Errorf("run failure = %+v, want one that does not quote the panic", f)
	}
}

func TestABlockedObserverOnOneBranchLeavesItsSiblingRunning(t *testing.T) {
	bDone := make(chan struct{})
	var once sync.Once
	log := &eventLog{
		attemptStarted: func(_ context.Context, info AttemptInfo) {
			if info.StepID == "a" {
				if err := await(bDone, "branch b's Step to finish"); err != nil {
					panic(err)
				}
			}
		},
		stepFinished: func(end StepEnd) {
			if end.StepID == "b" {
				once.Do(func() { close(bDone) })
			}
		},
	}
	store, _ := newTestStore()
	engine, _ := observedEngine(t, sendHandlers(func(context.Context, string) error { return nil }), store, log)
	def := loadDefinition(t, twoVarDefinition(`
  - id: split
    use: core.fork@1
    branches:
      - label: A
        steps: [{ id: a, use: component.mail.send@1, with: { to: a } }]
      - label: B
        steps: [{ id: b, use: component.mail.send@1, with: { to: b } }]`))

	// An Observer's panic is recovered, so a timed-out wait shows as a missing
	// step- b before step- a, not as a crash.
	if _, err := engine.Run(context.Background(), def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireBalanced(t, log)
	lines := log.all()
	if b, a := slices.Index(lines, "step- split.b succeeded"), slices.Index(lines, "attempt- split.a 1"); b < 0 || a < 0 || b > a {
		t.Fatalf("events = %v, want b's Step to finish while a's AttemptStarted was blocked", lines)
	}
}

func TestARunRefusedBeforeItsWalkTellsObserversNothing(t *testing.T) {
	store, _ := newTestStore()
	log := &eventLog{}
	engine, _ := observedEngine(t, standardHandlers(&recorder{}), store, log)
	def := loadDefinition(t, flowDefinition)

	unknown := startInput()
	unknown.Trigger = "nope"
	if _, err := engine.Submit(context.Background(), def, unknown); !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("Submit with an unknown trigger = %v", err)
	}
	held := startSession(t, store, "run_1")
	if _, err := engine.Submit(context.Background(), def, startInput()); !errors.Is(err, ErrSubmitContended) {
		t.Fatalf("Submit on a held Session with no run state = %v, want ErrSubmitContended", err)
	}
	_ = held.Close(context.Background())
	if _, err := engine.Resume(context.Background(), "run_2"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Resume of a run never started = %v", err)
	}
	requireLines(t, log, nil)
}

type runValueKey struct{}

// valueStore is a MemoryStore whose Sessions note, for each Commit after the
// one creating the Run State and each Close, whether its context carries
// runValueKey.
type valueStore struct {
	*MemoryStore
	mu      sync.Mutex
	missing []string
	seen    []string
}

func (s *valueStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.MemoryStore.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return &valueSession{Session: session, store: s}, nil
}

func (s *valueStore) note(ctx context.Context, method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, method)
	if ctx.Value(runValueKey{}) != "run" {
		s.missing = append(s.missing, method)
	}
}

// valueSession is a Session that notes its calls. A walk's first Commit marks
// the run running and the Commit that creates the Run State is the submitter's;
// both come before RunStarted and are not noted.
type valueSession struct {
	Session
	store   *valueStore
	created bool
	marked  bool
}

func (s *valueSession) Commit(ctx context.Context, expected int64, state RunState, change Change, entries []JournalEntry) error {
	switch {
	case expected == NoRunStateVersion:
		s.created = true
	case !s.marked:
		s.marked = true
	default:
		s.store.note(ctx, "Commit")
	}
	return s.Session.Commit(ctx, expected, state, change, entries)
}

func (s *valueSession) Close(ctx context.Context) error {
	if !s.created {
		s.store.note(ctx, "Close")
	}
	return s.Session.Close(ctx)
}

func TestTheStoresContextsDeriveFromTheContextRunStartedReturned(t *testing.T) {
	inner, _ := newTestStore()
	store := &valueStore{MemoryStore: inner}
	log := &eventLog{runCtx: func(ctx context.Context) context.Context {
		return context.WithValue(ctx, runValueKey{}, "run")
	}}
	engine, _ := observedEngine(t, standardHandlers(&recorder{}), store, log)

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, method := range []string{"Commit", "Close"} {
		if !slices.Contains(store.seen, method) {
			t.Errorf("the run made no %s", method)
		}
	}
	if len(store.missing) > 0 {
		t.Errorf("Session calls %v were made on a context RunStarted did not return", store.missing)
	}
}

func TestTheSessionIsRenewedWhileRunStartedBlocks(t *testing.T) {
	inner, storeClock := newSpyStore()
	store := &renewCountingStore{Store: inner}
	const ticks = 4
	var clock *tickerClock
	// RunStarted blocks for a whole ttl. Without a keepalive renewing the
	// Session while it blocks, the Session lapses before the run's first
	// commit, and the run fails as a lost Session.
	log := &eventLog{runCtx: func(ctx context.Context) context.Context {
		clock.mu.Lock()
		made := len(clock.tickers)
		clock.mu.Unlock()
		if made != 1 {
			t.Errorf("clock made %d tickers before RunStarted returned, want the keepalive's", made)
			return ctx
		}
		ticker := clock.tickers[0]
		for i := range ticks {
			storeClock.Advance(testTTL / ticks)
			select {
			case ticker.ticks <- time.Time{}:
			case <-time.After(5 * time.Second):
				t.Errorf("tick %d: no keepalive received it while RunStarted blocked", i+1)
				return ctx
			}
		}
		return ctx
	}}
	engine, c := observedEngine(t, standardHandlers(&recorder{}), store, log)
	clock = c

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v, want the Session held throughout RunStarted", err)
	}
	if got := store.renews.Load(); got != ticks {
		t.Errorf("Renew calls = %d, want %d: one per tick while RunStarted blocked", got, ticks)
	}
}

func TestObserversAreToldOfACheckpointAHandlerSaves(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		if err := SaveCheckpoint(ctx, map[string]string{"secret": "Ada"}); err != nil {
			return nil, err
		}
		return lookup(ctx, f)
	}
	store, _ := newTestStore()
	log := &eventLog{}
	engine, _ := observedEngine(t, handlers, store, log)

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lines := log.all()
	if at := slices.Index(lines, "checkpoint lookup"); at < 0 || lines[at-1] != "attempt+ lookup 1" || lines[at+1] != "attempt- lookup 1" {
		t.Fatalf("events = %v, want the checkpoint inside lookup's attempt", lines)
	}
	if got := log.checkpoints[0]; got.RunID != "run_1" || got.StepID != "lookup" || got.Use != "component.crm.lookup@1" {
		t.Errorf("CheckpointInfo = %+v, want lookup of run_1", got)
	}
	requireBalanced(t, log)
}

type detachedKey struct{}

// detachingObserver returns, from each Started method, a context of its own
// that is not derived from the one it is given: a cancelCtx of its own,
// carrying the trail of Started calls so far under detachedKey.
type detachingObserver struct {
	NopObserver
	own context.Context
}

func detaching(t *testing.T) *detachingObserver {
	own, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &detachingObserver{own: own}
}

func (o *detachingObserver) detach(ctx context.Context, name string) context.Context {
	trail, _ := ctx.Value(detachedKey{}).([]string)
	return context.WithValue(o.own, detachedKey{}, append(slices.Clone(trail), name))
}

func (o *detachingObserver) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	return o.detach(ctx, "run")
}

func (o *detachingObserver) StepStarted(ctx context.Context, info StepInfo) context.Context {
	return o.detach(ctx, "step "+info.Path)
}

func (o *detachingObserver) AttemptStarted(ctx context.Context, info AttemptInfo) context.Context {
	return o.detach(ctx, "attempt "+info.Path)
}

func TestTheContextAStartedMethodReturnsKeepsTheRunsCancelCause(t *testing.T) {
	own, cancelOwn := context.WithCancel(context.Background())
	defer cancelOwn()
	e := engineWith(t, WithObserver(&recordingObserver{name: "a", calls: new([]string), started: func(context.Context) context.Context {
		return context.WithValue(own, ctxKey("trail"), []string{"own"})
	}}))
	base, cancel := context.WithCancelCause(context.Background())
	ctx, _ := e.runStarted(base, RunInfo{})
	child, cancelChild := context.WithCancel(ctx)
	defer cancelChild()

	if trail := trailOf(ctx); !slices.Equal(trail, []string{"own"}) {
		t.Fatalf("trail = %v, want the Observer's value", trail)
	}
	cause := errors.New("stopped")
	cancel(cause)
	for name, c := range map[string]context.Context{"returned": ctx, "derived": child} {
		if err := await(c.Done(), "the "+name+" context to be cancelled"); err != nil {
			t.Fatal(err)
		}
		if got := context.Cause(c); got != cause {
			t.Errorf("Cause of the %s context = %v, want the run's", name, got)
		}
	}
	if own.Err() != nil {
		t.Error("cancelling the run cancelled the Observer's own context")
	}
}

func TestCancellingARunReachesAHandlerUnderADetachedObserversContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var trail []string
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(hctx context.Context, _ map[string]any) (map[string]any, error) {
		trail, _ = hctx.Value(detachedKey{}).([]string)
		cancel()
		if err := await(hctx.Done(), "the Handler's context to be cancelled"); err != nil {
			return nil, err
		}
		return nil, hctx.Err()
	}
	engine, _ := storeEngine(t, handlers, nil, WithObserver(detaching(t)))

	if result, _ := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); result.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", result.Status)
	}
	if want := []string{"run", "step lookup", "attempt lookup"}; !slices.Equal(trail, want) {
		t.Errorf("Handler saw trail %v, want %v", trail, want)
	}
}

func TestALostSessionCancelsAHandlerUnderADetachedObserversContext(t *testing.T) {
	store, storeClock := newSpyStore()
	handlers := standardHandlers(&recorder{})
	var clock *tickerClock
	var cause error
	var trail []string
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		trail, _ = ctx.Value(detachedKey{}).([]string)
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		if err := await(ctx.Done(), "the Handler's context to be cancelled"); err != nil {
			return nil, err
		}
		cause = context.Cause(ctx)
		return nil, ctx.Err()
	}
	engine, c := storeEngine(t, handlers, store, WithObserver(detaching(t)))
	clock = c

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	if !errors.Is(cause, ErrSessionLost) {
		t.Errorf("Handler's cancel cause = %v, want the lost Session", cause)
	}
	if want := []string{"run", "step guard", "step guard.slow", "attempt guard.slow"}; !slices.Equal(trail, want) {
		t.Errorf("Handler saw trail %v, want %v", trail, want)
	}
}

// countingContext counts the Value calls that reach it.
type countingContext struct {
	context.Context
	values atomic.Int64
}

func (c *countingContext) Value(key any) any {
	c.values.Add(1)
	return c.Context.Value(key)
}

// nestingObserver adds a value to the context at every Started event.
type nestingObserver struct {
	NopObserver
	key ctxKey
}

func (o nestingObserver) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	return context.WithValue(ctx, o.key, "v")
}

func (o nestingObserver) StepStarted(ctx context.Context, _ StepInfo) context.Context {
	return context.WithValue(ctx, o.key, "v")
}

func (o nestingObserver) AttemptStarted(ctx context.Context, _ AttemptInfo) context.Context {
	return context.WithValue(ctx, o.key, "v")
}

func nestedObservedContext(e *engine, base context.Context) context.Context {
	ctx, _ := e.runStarted(base, RunInfo{})
	ctx, _ = e.stepStarted(ctx, StepInfo{})
	ctx, _ = e.stepStarted(ctx, StepInfo{})
	ctx, _ = e.attemptStarted(ctx, AttemptInfo{})
	return ctx
}

func TestAMissingKeyReachesTheBaseContextOnceThroughNestedObservedContexts(t *testing.T) {
	e := engineWith(t,
		WithObserver(nestingObserver{key: "a"}),
		WithObserver(nestingObserver{key: "b"}))
	base := &countingContext{Context: context.Background()}
	ctx := nestedObservedContext(e.engine, base)
	if got := ctx.Value(ctxKey("absent")); got != nil {
		t.Fatalf("absent key = %v, want nil", got)
	}
	if n := base.values.Load(); n != 1 {
		t.Fatalf("base saw %d Value calls, want 1", n)
	}
}

func TestADetachedObserversContextStillResolvesTheRunsAndEarlierObserversValues(t *testing.T) {
	var calls []string
	e := engineWith(t,
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "detached", calls: &calls, started: func(context.Context) context.Context {
			return context.WithValue(context.Background(), ctxKey("own"), "x")
		}}))
	base := context.WithValue(context.Background(), ctxKey("run"), "r")
	ctx, _ := e.runStarted(base, RunInfo{})
	if got := ctx.Value(ctxKey("run")); got != "r" {
		t.Fatalf("run value = %v, want r", got)
	}
	if got := ctx.Value(ctxKey("own")); got != "x" {
		t.Fatalf("own value = %v, want x", got)
	}
	if got := ctx.Value(ctxKey("trail")); got == nil {
		t.Fatal("an earlier Observer's value is lost")
	}
}

func BenchmarkObservedContextValue(b *testing.B) {
	runner, err := NewRunner(NewRegistry(), nil, NewMemoryStore(),
		WithObserver(nestingObserver{key: "a"}),
		WithObserver(nestingObserver{key: "b"}))
	if err != nil {
		b.Fatal(err)
	}
	ctx := nestedObservedContext(runner.engine, context.Background())
	b.ResetTimer()
	for b.Loop() {
		ctx.Value(ctxKey("absent"))
	}
}

// peekingObserver tries to read and overwrite the Checkpoint from inside
// Checkpointed and records what it could reach.
type peekingObserver struct {
	NopObserver
	mu       sync.Mutex
	found    bool
	saveErr  error
	tracing  any
	observed bool
}

func (o *peekingObserver) Checkpointed(ctx context.Context, _ CheckpointInfo) {
	_, found, _ := LoadCheckpoint[map[string]string](ctx)
	err := SaveCheckpoint(ctx, map[string]string{"secret": "tampered"})
	o.mu.Lock()
	defer o.mu.Unlock()
	o.observed, o.found, o.saveErr, o.tracing = true, found, err, ctx.Value(detachedKey{})
}

func TestACheckpointedObserverCannotLoadOrOverwriteTheCheckpoint(t *testing.T) {
	var reread map[string]string
	handlers := standardHandlers(&recorder{})
	lookup := handlers["component.crm.lookup@1"]
	handlers["component.crm.lookup@1"] = func(ctx context.Context, f map[string]any) (map[string]any, error) {
		ctx = context.WithValue(ctx, detachedKey{}, "handler")
		if err := SaveCheckpoint(ctx, map[string]string{"secret": "Ada"}); err != nil {
			return nil, err
		}
		reread, _, _ = LoadCheckpoint[map[string]string](ctx)
		return lookup(ctx, f)
	}
	store, _ := newTestStore()
	peek := &peekingObserver{}
	engine, _ := storeEngine(t, handlers, store, WithObserver(peek))

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !peek.observed {
		t.Fatal("Checkpointed was not called")
	}
	if peek.found {
		t.Error("an Observer loaded the Checkpoint")
	}
	if !errors.Is(peek.saveErr, ErrNoStore) {
		t.Errorf("an Observer's SaveCheckpoint = %v, want ErrNoStore", peek.saveErr)
	}
	if reread["secret"] != "Ada" {
		t.Errorf("stored Checkpoint = %v, want the Handler's value", reread)
	}
	if peek.tracing != "handler" {
		t.Errorf("the Handler's context value reached the Observer as %v, want \"handler\"", peek.tracing)
	}
}

// sharedKeyObserver stores its name under one key every instance shares, in
// each Started method, and records what each Finished method finds there.
type sharedKeyObserver struct {
	NopObserver
	name  string
	found map[string]string
}

type sharedKey struct{}

func (o *sharedKeyObserver) store(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedKey{}, o.name)
}

func (o *sharedKeyObserver) look(event string, ctx context.Context) {
	o.found[event], _ = ctx.Value(sharedKey{}).(string)
}

func (o *sharedKeyObserver) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	return o.store(ctx)
}
func (o *sharedKeyObserver) StepStarted(ctx context.Context, _ StepInfo) context.Context {
	return o.store(ctx)
}
func (o *sharedKeyObserver) AttemptStarted(ctx context.Context, _ AttemptInfo) context.Context {
	return o.store(ctx)
}
func (o *sharedKeyObserver) RunFinished(ctx context.Context, _ RunEnd)   { o.look("run", ctx) }
func (o *sharedKeyObserver) StepFinished(ctx context.Context, _ StepEnd) { o.look("step", ctx) }
func (o *sharedKeyObserver) AttemptFinished(ctx context.Context, _ AttemptEnd) {
	o.look("attempt", ctx)
}

func TestFinishedMethodsGetTheContextTheirOwnStartedReturned(t *testing.T) {
	a := &sharedKeyObserver{name: "a", found: map[string]string{}}
	b := &sharedKeyObserver{name: "b", found: map[string]string{}}
	e := engineWith(t, WithObserver(a), WithObserver(b))
	ctx := context.Background()
	ctx, runOwn := e.runStarted(ctx, RunInfo{})
	ctx, stepOwn := e.stepStarted(ctx, StepInfo{})
	_, attemptOwn := e.attemptStarted(ctx, AttemptInfo{})
	e.attemptFinished(attemptOwn, AttemptEnd{})
	e.stepFinished(stepOwn, StepEnd{})
	e.runFinished(runOwn, RunEnd{})
	for _, o := range []*sharedKeyObserver{a, b} {
		for _, event := range []string{"run", "step", "attempt"} {
			if got := o.found[event]; got != o.name {
				t.Errorf("%s's %s Finished found %q, want %q", o.name, event, got, o.name)
			}
		}
	}
}

// failureWriter overwrites every Failure it is handed, as a faulty Observer
// writing through a pointer would.
type failureWriter struct{ NopObserver }

func (failureWriter) RunFinished(_ context.Context, end RunEnd) { overwrite(end.Failure) }
func (failureWriter) StepFinished(_ context.Context, end StepEnd) {
	overwrite(end.Failure)
}
func (failureWriter) AttemptStarted(ctx context.Context, info AttemptInfo) context.Context {
	overwrite(info.PreviousFailure)
	return ctx
}
func (failureWriter) AttemptFinished(_ context.Context, end AttemptEnd) {
	overwrite(end.PreviousFailure)
	overwrite(end.Failure)
}

func overwrite(f *Failure) {
	if f != nil {
		f.Code = "scribbled"
	}
}

// failureCapture keeps every Failure it is handed.
type failureCapture struct {
	NopObserver
	mu       sync.Mutex
	failures []*Failure
}

func (c *failureCapture) keep(fs ...*Failure) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = append(c.failures, fs...)
}

func (c *failureCapture) RunFinished(_ context.Context, end RunEnd)   { c.keep(end.Failure) }
func (c *failureCapture) StepFinished(_ context.Context, end StepEnd) { c.keep(end.Failure) }
func (c *failureCapture) AttemptStarted(ctx context.Context, info AttemptInfo) context.Context {
	c.keep(info.PreviousFailure)
	return ctx
}
func (c *failureCapture) AttemptFinished(_ context.Context, end AttemptEnd) {
	c.keep(end.PreviousFailure, end.Failure)
}

func TestAnObserverWritingThroughAFailureChangesNothingForTheOthers(t *testing.T) {
	h := &policyHandler{answer: func(_ context.Context, attempt int) (map[string]any, error) {
		return nil, errors.New("busy")
	}}
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = h.handle
	rec := logtest.New()
	cap := &failureCapture{}
	engine, _ := storeEngine(t, handlers, nil,
		WithLogger(logging.Wrap(rec, logging.HandlerOptions{})),
		WithObserver(failureWriter{}), WithObserver(cap))

	_, _ = engine.Run(context.Background(), policyDefinition(t, "{ attempts: 2, backoff_ms: 2 }"), startInput())

	seen := cap.failures
	checked := 0
	for _, f := range seen {
		if f == nil {
			continue
		}
		checked++
		if f.Code != ErrorTypeError {
			t.Errorf("a later Observer saw Failure %+v, want code %q", f, ErrorTypeError)
		}
	}
	if checked < 6 {
		t.Fatalf("checked %d failures, want every event's", checked)
	}
	rec.RequireRecord(t, slog.LevelInfo, "step finished", map[string]any{"code": ErrorTypeError})
	rec.RequireRecord(t, slog.LevelError, "run failed", map[string]any{"code": ErrorTypeError})
}

func TestAHandlerPanicEndsTheRecordedStepAndRunFailed(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		panic("the handler broke")
	}
	seen := &emissions{}
	engine := recordEngine(t, handlers, WithRecorder(seen.emit), WithObserver(&eventLog{}))

	if got := recovered(func() { _, _ = engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput()) }); got != "the handler broke" {
		t.Fatalf("Run panicked with %v, want the Handler's panic", got)
	}
	final := seen.got[len(seen.got)-1]
	if final.Status != hatua.RunFailed || final.Error == nil || final.Error.Message != "the run panicked" {
		t.Fatalf("final record = %s, error %+v, want a failed run naming the panic without its value", final.Status, final.Error)
	}
	for _, line := range seen.outlines() {
		if strings.Contains(line, "broke") {
			t.Fatalf("record outline %q carries the panic value", line)
		}
	}
	if got := seen.outlines()[len(seen.got)-1]; strings.Contains(got, "running") {
		t.Fatalf("final outline %q leaves a Step running", got)
	}
}

// durationLog records the Duration of every run, Step and attempt it is told
// has finished.
type durationLog struct {
	NopObserver
	mu        sync.Mutex
	durations map[string]time.Duration
}

func (d *durationLog) set(kind string, v time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.durations[kind] = v
}

func (d *durationLog) RunFinished(_ context.Context, end RunEnd)   { d.set("run", end.Duration) }
func (d *durationLog) StepFinished(_ context.Context, end StepEnd) { d.set("step", end.Duration) }
func (d *durationLog) AttemptFinished(_ context.Context, end AttemptEnd) {
	d.set("attempt", end.Duration)
}

func TestDurationsAreZeroWhenTheHostClockStepsBackward(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	backward := func() time.Time {
		at = at.Add(-time.Second)
		return at
	}
	log := &durationLog{durations: map[string]time.Duration{}}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), nil, WithObserver(log), WithClock(backward))

	if _, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 1 }"), startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, kind := range []string{"run", "step", "attempt"} {
		d, ok := log.durations[kind]
		if !ok {
			t.Errorf("no %s finished event", kind)
		} else if d != 0 {
			t.Errorf("%s Duration = %v, want 0 under a backward clock", kind, d)
		}
	}
}

func TestObservedFailureOfACoreFailCarriesTheErrorTypeAndNoMessage(t *testing.T) {
	payload := map[string]any{"rows": []any{map[string]any{"name": "Ada"}}}
	err := &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused Ada", payload: payload}}

	failure := observedFailure(err, nil)

	if failure == nil || failure.Code != ErrorTypeFail || failure.Message != "" {
		t.Fatalf("failure = %+v, want code %q and no message", failure, ErrorTypeFail)
	}
	if observedFailure(nil, nil) != nil {
		t.Error("a nil error produced a failure")
	}
}

// causeObserver records, for every Finished event, the event and the cause
// context.Cause reports on the context it is handed and on one derived from
// it.
type causeObserver struct {
	NopObserver
	mu     sync.Mutex
	causes map[string][]error
}

func (o *causeObserver) record(event string, ctx context.Context) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.causes == nil {
		o.causes = map[string][]error{}
	}
	o.causes[event] = append(o.causes[event], context.Cause(ctx), context.Cause(child))
}

func (o *causeObserver) RunFinished(ctx context.Context, _ RunEnd) { o.record("RunFinished", ctx) }
func (o *causeObserver) StepFinished(ctx context.Context, _ StepEnd) {
	o.record("StepFinished", ctx)
}
func (o *causeObserver) AttemptFinished(ctx context.Context, _ AttemptEnd) {
	o.record("AttemptFinished", ctx)
}

// requireCauses fails unless each event in cancelled was told, every time,
// with a cause matching want, and no cause any event saw carries detail. An
// event not in cancelled may have ended before the run's context was done.
func (o *causeObserver) requireCauses(t *testing.T, want error, detail string, cancelled ...string) {
	t.Helper()
	for _, event := range cancelled {
		if len(o.causes[event]) == 0 {
			t.Errorf("%s was not told", event)
		}
	}
	for event, causes := range o.causes {
		for _, cause := range causes {
			if (cause != nil || slices.Contains(cancelled, event)) && !errors.Is(cause, want) {
				t.Errorf("%s cause = %v, want %v", event, cause, want)
			}
			if cause != nil && strings.Contains(cause.Error(), detail) {
				t.Errorf("%s cause carries the withheld text: %s", event, cause)
			}
		}
	}
}

const storeErrorDetail = "db.internal.test:5432"

var errStoreBackend = fmt.Errorf("dial tcp %s: password authentication failed", storeErrorDetail)

func TestObserversSeeNoneOfTheStoresErrorTextInTheCauseOfALostSession(t *testing.T) {
	store, _ := newSpyStore()
	store.refuse = func(n int) error {
		if n == 3 {
			return errStoreBackend
		}
		return nil
	}
	obs := &causeObserver{}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithObserver(obs))

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	obs.requireCauses(t, ErrSessionLost, storeErrorDetail, "RunFinished")
}

// checkpointLosingStore is a MemoryStore whose Sessions refuse every
// Checkpoint as a lost Session carrying errStoreBackend.
type checkpointLosingStore struct {
	*MemoryStore
}

func (s checkpointLosingStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	session, err := s.MemoryStore.StartSession(ctx, runID, ttl)
	if err != nil {
		return nil, err
	}
	return checkpointLosingSession{Session: session}, nil
}

type checkpointLosingSession struct {
	Session
}

func (s checkpointLosingSession) SaveCheckpoint(context.Context, Path, []byte) error {
	return &SessionLostError{Err: errStoreBackend}
}

func TestObserversOfAnAttemptSeeNoneOfTheStoresErrorTextInTheCauseOfALostSession(t *testing.T) {
	inner, _ := newTestStore()
	var handlerCause error
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		err := SaveCheckpoint(ctx, "progress")
		handlerCause = context.Cause(ctx)
		return nil, err
	}
	obs := &causeObserver{}
	engine, _ := storeEngine(t, handlers, checkpointLosingStore{inner}, WithObserver(obs))

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, flowDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	if handlerCause == nil || !strings.Contains(handlerCause.Error(), storeErrorDetail) {
		t.Errorf("Handler's cause = %v, want the Session's own error", handlerCause)
	}
	obs.requireCauses(t, ErrSessionLost, storeErrorDetail, "AttemptFinished", "StepFinished", "RunFinished")
	for event, causes := range obs.causes {
		for _, cause := range causes {
			var lost *SessionLostError
			if errors.As(cause, &lost) && lost.RunID == "" {
				t.Errorf("%s cause is a lost Session with no RunID", event)
			}
		}
	}
}

func TestObserversSeeNoneOfTheCallersCauseTextWhenTheRunIsCancelled(t *testing.T) {
	const detail = "tenant 42 over quota"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var handlerCause error
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(hctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel(errors.New(detail))
		<-hctx.Done()
		handlerCause = context.Cause(hctx)
		return nil, hctx.Err()
	}
	obs := &causeObserver{}
	engine, _ := storeEngine(t, handlers, nil, WithObserver(obs))

	if result, _ := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); result.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", result.Status)
	}
	if handlerCause == nil || handlerCause.Error() != detail {
		t.Errorf("Handler's cause = %v, want the caller's", handlerCause)
	}
	obs.requireCauses(t, context.Canceled, detail, "AttemptFinished", "StepFinished", "RunFinished")
}

// panicOnObserverWarning is a log handler that panics on the record guard
// writes for a recovered Observer panic.
type panicOnObserverWarning struct{ slog.Handler }

func (h panicOnObserverWarning) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Message == "observer panicked" {
		panic("the log handler broke")
	}
	return h.Handler.Handle(ctx, rec)
}

func TestAPanickingLogHandlerCannotEscapeTheObserverGuard(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, _ := newTestStore()
	logger := logging.Wrap(panicOnObserverWarning{slog.NewTextHandler(io.Discard, nil)}, logging.HandlerOptions{})
	var calls []string
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithLogger(logger),
		WithObserver(&recordingObserver{name: "bad", calls: &calls, panics: true}))

	if got := recovered(func() { _, _ = engine.walkRun(context.Background(), def, startInput()) }); got != nil {
		t.Fatalf("Run panicked with %v, want the Observer and log handler panics contained", got)
	}
	var err error
	if got := recovered(func() { _, err = engine.walkResume(context.Background(), "run_1") }); got != nil || errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Resume = %v, panic %v; want the Session released", err, got)
	}
}

func TestAPanickingClockCannotLeaveTheSessionOpen(t *testing.T) {
	def := loadDefinition(t, flowDefinition)
	store, _ := newTestStore()
	panicked := false
	clock := func() time.Time {
		if !panicked {
			panicked = true
			panic("the clock broke")
		}
		return time.Now()
	}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithObserver(&eventLog{}), WithClock(clock))

	if got := recovered(func() { _, _ = engine.walkRun(context.Background(), def, startInput()) }); got != "the clock broke" {
		t.Fatalf("Run panicked with %v, want the clock's panic", got)
	}
	var err error
	if got := recovered(func() { _, err = engine.walkResume(context.Background(), "run_1") }); got != nil || errors.Is(err, ErrSessionHeld) {
		t.Fatalf("Resume = %v, panic %v; want the Session released", err, got)
	}
}

func TestObserverContextHasNoExportedOrEmbeddedField(t *testing.T) {
	typ := reflect.TypeOf(observerContext{})
	for i := 0; i < typ.NumField(); i++ {
		if f := typ.Field(i); f.IsExported() || f.Anonymous {
			t.Errorf("observerContext field %s is exported or embedded", f.Name)
		}
	}
}

func TestAContextGivenToAnObserverAttachesChildrenThroughAfterFunc(t *testing.T) {
	var given context.Context
	e := engineWith(t, WithObserver(recordingContext{got: &given}))
	e.runStarted(context.Background(), RunInfo{})
	if _, ok := given.(interface{ AfterFunc(func()) func() bool }); !ok {
		t.Fatalf("%T has no AfterFunc", given)
	}
}

type recordingContext struct {
	NopObserver
	got *context.Context
}

func (o recordingContext) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	*o.got = ctx
	return ctx
}

// scopeProbe is an Observer that records, on each Started event, whether the
// context it is handed carries a Checkpoint scope or Resources.
type scopeProbe struct {
	NopObserver
	mu   sync.Mutex
	seen map[string]string
}

func (p *scopeProbe) record(event string, ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seen == nil {
		p.seen = map[string]string{}
	}
	err := SaveCheckpoint(ctx, 1)
	p.seen[event] = fmt.Sprintf("save=%v resources=%t", err, resourcesFrom(ctx) != nil)
}

func (p *scopeProbe) RunStarted(ctx context.Context, _ RunInfo) context.Context {
	p.record("RunStarted", ctx)
	return ctx
}

func (p *scopeProbe) StepStarted(ctx context.Context, _ StepInfo) context.Context {
	p.record("StepStarted", ctx)
	return ctx
}

func (p *scopeProbe) AttemptStarted(ctx context.Context, _ AttemptInfo) context.Context {
	p.record("AttemptStarted", ctx)
	return ctx
}

// outerHandlerContext is the context a Handler of a run with a Store and
// Resources is handed.
func outerHandlerContext(t *testing.T) context.Context {
	t.Helper()
	store, _ := newTestStore()
	session := startSession(t, store, "outer")
	ctx := withCheckpointScope(context.Background(), session, "outer-step")
	return withResourcesContext(ctx, NewResources())
}

func TestObserverOfARunFromAHandlerContextDoesNotSeeTheHandlersCheckpointOrResources(t *testing.T) {
	outerCtx := outerHandlerContext(t)
	if err := SaveCheckpoint(outerCtx, "outer"); err != nil {
		t.Fatal(err)
	}
	probe := &scopeProbe{}
	reg := NewRegistry()
	var handlerSees string
	if err := reg.Register("component.crm.lookup@1", func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		handlerSees = fmt.Sprintf("save=%v resources=%t", SaveCheckpoint(ctx, 1), resourcesFrom(ctx) != nil)
		return map[string]any{"customer": "c"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("component.mail.send@1", func(context.Context, map[string]any) (map[string]any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	inner := newServed(t, reg, loadEngineManifests(t), NewMemoryStore(), WithRunContext(engineContextKeys), WithObserver(probe))
	def := loadDefinition(t, blockDefinition(` []`, `
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }`))

	if _, err := inner.Run(outerCtx, def, startInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, event := range []string{"RunStarted", "StepStarted", "AttemptStarted"} {
		want := fmt.Sprintf("save=%v resources=false", ErrNoStore)
		if got := probe.seen[event]; got != want {
			t.Errorf("%s saw %q, want %q", event, got, want)
		}
	}
	if want := "save=<nil> resources=false"; handlerSees != want {
		t.Errorf("inner Handler saw %q, want its own run's Checkpoint and no Resources: %q", handlerSees, want)
	}
	if got, found, err := LoadCheckpoint[string](outerCtx); err != nil || !found || got != "outer" {
		t.Errorf("outer Checkpoint = %q, %t, %v; want it untouched", got, found, err)
	}
}

// privateTyped is an error whose ErrorType is a string of its owner's own.
type privateTyped struct{ typ string }

func (e privateTyped) Error() string     { return "private" }
func (e privateTyped) ErrorType() string { return e.typ }

// failureObserver keeps the Failure each finishing event carries, keyed by
// the event that supplied it.
type failureObserver struct {
	NopObserver
	mu       sync.Mutex
	failures []eventFailure
}

type eventFailure struct {
	event   string
	failure *Failure
}

func (o *failureObserver) keep(event string, f *Failure) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failures = append(o.failures, eventFailure{event, f})
}

func (o *failureObserver) AttemptFinished(_ context.Context, end AttemptEnd) {
	o.keep("AttemptFinished", end.Failure)
}
func (o *failureObserver) StepFinished(_ context.Context, end StepEnd) {
	o.keep("StepFinished", end.Failure)
}
func (o *failureObserver) RunFinished(_ context.Context, end RunEnd) {
	o.keep("RunFinished", end.Failure)
}

// requireErrorType fails unless RunFinished and StepFinished each carried a
// Failure with the given code, every Failure the observer was told is of
// ErrorTypeError, a log record carries a failure of ErrorTypeError, and no
// log record carries secret.
func requireErrorType(t *testing.T, obs *failureObserver, rec *logtest.Recorder, code, secret string) {
	t.Helper()
	for _, event := range []string{"RunFinished", "StepFinished"} {
		var found bool
		for _, ef := range obs.failures {
			if ef.event != event || ef.failure == nil {
				continue
			}
			found = true
			if ef.failure.Code != code {
				t.Errorf("%s failure %+v, want Code %q", event, ef.failure, code)
			}
		}
		if !found {
			t.Errorf("%s carried no Failure", event)
		}
	}
	for _, ef := range obs.failures {
		if ef.failure != nil && ef.failure.ErrorType != ErrorTypeError {
			t.Errorf("%s failure %+v, want ErrorType %q", ef.event, ef.failure, ErrorTypeError)
		}
	}
	var logged bool
	for _, r := range rec.Records() {
		if r.Attrs["error_type"] == ErrorTypeError {
			logged = true
		}
		for key, value := range r.Attrs {
			if strings.Contains(fmt.Sprint(value), secret) {
				t.Errorf("log record %q carries %q in %s", r.Message, secret, key)
			}
		}
	}
	if !logged {
		t.Errorf("no log record carries error_type %q", ErrorTypeError)
	}
}

func TestACancelCauseThatIsATypedErrorLeavesItsTypeOutOfEventsAndLogs(t *testing.T) {
	const secret = "tenant-42-private-type"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(hctx context.Context, _ map[string]any) (map[string]any, error) {
		cancel(privateTyped{secret})
		<-hctx.Done()
		return nil, hctx.Err()
	}
	rec := logtest.New()
	obs := &failureObserver{}
	engine, _ := storeEngine(t, handlers, nil, WithObserver(obs), WithLogger(logging.Wrap(rec, logging.HandlerOptions{})))

	if result, _ := engine.walkRun(ctx, loadDefinition(t, flowDefinition), startInput()); result.Status != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", result.Status)
	}
	requireErrorType(t, obs, rec, ErrorCodeCancelled, secret)
}

func TestAStoreErrorThatIsATypedErrorLeavesItsTypeOutOfEventsAndLogs(t *testing.T) {
	const secret = "backend-private-type"
	store, _ := newSpyStore()
	store.refuse = func(n int) error {
		if n == 3 {
			return privateTyped{secret}
		}
		return nil
	}
	rec := logtest.New()
	obs := &failureObserver{}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store, WithObserver(obs), WithLogger(logging.Wrap(rec, logging.HandlerOptions{})))

	if _, err := engine.walkRun(context.Background(), loadDefinition(t, guardedLookupDefinition), startInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	requireErrorType(t, obs, rec, ErrorCodeSessionLost, secret)
}

func TestNopObserverEveryMethodIsCallable(t *testing.T) {
	var o NopObserver
	ctx := context.WithValue(context.Background(), ctxKey("k"), "v")
	if got := o.RunStarted(ctx, RunInfo{}); got != ctx {
		t.Fatal("RunStarted replaced the context")
	}
	if got := o.StepStarted(ctx, StepInfo{}); got != ctx {
		t.Fatal("StepStarted replaced the context")
	}
	if got := o.AttemptStarted(ctx, AttemptInfo{}); got != ctx {
		t.Fatal("AttemptStarted replaced the context")
	}
	o.RunFinished(ctx, RunEnd{})
	o.StepFinished(ctx, StepEnd{})
	o.AttemptFinished(ctx, AttemptEnd{})
	o.Checkpointed(ctx, CheckpointInfo{})
}

func TestObserverContextDelegatesDeadlineAndDoneToItsParent(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	c := observerContext{parent: parent}
	want, _ := parent.Deadline()
	if got, ok := c.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("Deadline = %v, %v; want %v, true", got, ok, want)
	}
	if c.Done() != parent.Done() {
		t.Fatal("Done is not the parent's channel")
	}
}

func TestReportedCauseKeepsASiblingFailedCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := &siblingFailed{fork: "fork"}
	cancel(cause)
	if got := reportedCause(ctx); got != error(cause) {
		t.Fatalf("reportedCause = %v, want the *siblingFailed", got)
	}
}

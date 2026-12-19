package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
)

// sentinel is the value a run's trigger payload and Step input carry, which
// must reach no log record and no event.
const sentinel = "SENTINEL-4f9c1b"

// nodeHandler adds the execution-context properties of the record's context to
// the record, as a Host's handler does to write them.
type nodeHandler struct{ slog.Handler }

func (h nodeHandler) Handle(ctx context.Context, rec slog.Record) error {
	rec.AddAttrs(execctx.Attrs(ctx)...)
	return h.Handler.Handle(ctx, rec)
}

// everyEvent is an Observer that keeps every event it is told, rendered as
// JSON. JSON follows the *Failure an event holds, where %+v prints a nested
// pointer as its address and a search of it finds nothing.
type everyEvent struct {
	NopObserver
	mu     sync.Mutex
	events []string
}

func (o *everyEvent) add(event any) {
	shown, err := json.Marshal(event)
	if err != nil {
		shown = []byte(fmt.Sprintf("unrenderable event %T: %v", event, err))
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, string(shown))
}

func (o *everyEvent) RunStarted(ctx context.Context, i RunInfo) context.Context {
	o.add(i)
	return ctx
}
func (o *everyEvent) RunFinished(_ context.Context, e RunEnd) { o.add(e) }
func (o *everyEvent) StepStarted(ctx context.Context, i StepInfo) context.Context {
	o.add(i)
	return ctx
}
func (o *everyEvent) StepFinished(_ context.Context, e StepEnd) { o.add(e) }
func (o *everyEvent) AttemptStarted(ctx context.Context, i AttemptInfo) context.Context {
	o.add(i)
	return ctx
}
func (o *everyEvent) AttemptFinished(_ context.Context, e AttemptEnd)  { o.add(e) }
func (o *everyEvent) Checkpointed(_ context.Context, i CheckpointInfo) { o.add(i) }

// loggedEngine is an Engine whose log records are captured and whose events
// are kept.
func loggedEngine(t *testing.T, handlers map[string]Handler, store Store) (*Engine, *logtest.Recorder, *everyEvent, *tickerClock) {
	t.Helper()
	rec := logtest.New()
	events := &everyEvent{}
	logger := logging.Wrap(nodeHandler{rec}, logging.HandlerOptions{})
	engine, clock := storeEngine(t, handlers, store, WithLogger(logger), WithObserver(events))
	return engine, rec, events, clock
}

// sentinelInput is a RunInput whose trigger payload holds the sentinel.
func sentinelInput() RunInput {
	in := startInput()
	in.Payload = map[string]any{"name": sentinel}
	return in
}

// requireNoSentinel fails when a record, at any level, carries the sentinel in
// its message, an attribute key or an attribute value.
func requireNoSentinel(t *testing.T, rec *logtest.Recorder) {
	t.Helper()
	for _, r := range rec.Records() {
		var b strings.Builder
		fmt.Fprintf(&b, "%s %v", r.Message, r.Attrs)
		if strings.Contains(b.String(), sentinel) {
			t.Errorf("record %q at %v carries the sentinel: %v", r.Message, r.Level, r.Attrs)
		}
	}
}

// requireNoSentinelInEvents fails when no event was told, or when any event,
// the Failures it holds included, carries the sentinel.
func requireNoSentinelInEvents(t *testing.T, events *everyEvent) {
	t.Helper()
	if len(events.events) == 0 {
		t.Fatal("no events were told")
	}
	for _, e := range events.events {
		if strings.Contains(e, sentinel) {
			t.Errorf("event carries the sentinel: %s", e)
		}
	}
}

const sentinelFailDefinition = `
id: wf_fail
name: Fail
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    with: { name: "{{triggers.start.name}}" }
  - id: refuse
    use: core.fail@1
    with:
      message: "refused {{steps.lookup.customer}}"
      outcome:
        - { key: reason, value: "{{triggers.start.name}}", type: text }
`

func TestASucceededRunLogsItsStartAndEndAndEachStepWithoutData(t *testing.T) {
	engine, rec, events, _ := loggedEngine(t, standardHandlers(&recorder{}), nil)

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), sentinelInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	rec.RequireRecord(t, slog.LevelInfo, "run started", map[string]any{"run_id": "run_1", "workflow": "wf_flow", "resumed": false})
	rec.RequireRecord(t, slog.LevelInfo, "step finished", map[string]any{"run_id": "run_1", "step": "lookup", "status": "succeeded"})
	rec.RequireRecord(t, slog.LevelInfo, "run finished", map[string]any{"run_id": "run_1", "status": "succeeded"})
	rec.RequireNone(t, slog.LevelWarn)
	requireNoSentinel(t, rec)
	requireNoSentinelInEvents(t, events)
}

func TestARetryIsLoggedWithTheFailuresCodeAndNotItsText(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = (&policyHandler{answer: func(_ context.Context, attempt int) (map[string]any, error) {
		if attempt < 2 {
			return nil, errors.New("busy for " + sentinel)
		}
		return map[string]any{"customer": "c"}, nil
	}}).handle
	engine, rec, events, _ := loggedEngine(t, handlers, nil)

	if _, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 2, backoff_ms: 2 }"), sentinelInput()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	retry := rec.RequireRecord(t, slog.LevelInfo, "step attempt failed, retrying", map[string]any{
		"run_id":     "run_1",
		"step":       "lookup",
		"attempt":    int64(1),
		"code":       ErrorTypeError,
		"error_type": ErrorTypeError,
		"delay":      2 * time.Millisecond,
	})
	if _, leaked := retry.Attrs["message"]; leaked {
		t.Errorf("retry record carries a failure message: %v", retry.Attrs)
	}
	requireNoSentinel(t, rec)
	requireNoSentinelInEvents(t, events)
}

func TestAFailedRunLogsAtErrorLevelWithoutTheHandlersErrorText(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.crm.lookup@1"] = func(_ context.Context, in map[string]any) (map[string]any, error) {
		return nil, fmt.Errorf("lookup of %v failed", in["name"])
	}
	engine, rec, events, _ := loggedEngine(t, handlers, nil)

	if _, err := engine.Run(context.Background(), loadDefinition(t, flowDefinition), sentinelInput()); err == nil {
		t.Fatal("Run succeeded, want a failure")
	}
	rec.RequireRecord(t, slog.LevelError, "run failed", map[string]any{"run_id": "run_1", "status": "failed", "code": ErrorTypeError})
	rec.RequireRecord(t, slog.LevelInfo, "step finished", map[string]any{"step": "lookup", "status": "failed", "code": ErrorTypeError})
	requireNoSentinel(t, rec)
	requireNoSentinelInEvents(t, events)
}

func TestACoreFailLogsItsCodeAndNotItsMessageOrPayload(t *testing.T) {
	engine, rec, events, _ := loggedEngine(t, standardHandlers(&recorder{}), nil)

	if _, err := engine.Run(context.Background(), loadDefinition(t, sentinelFailDefinition), sentinelInput()); err == nil {
		t.Fatal("Run succeeded, want a failure")
	}
	rec.RequireRecord(t, slog.LevelError, "run failed", map[string]any{"code": ErrorTypeFail, "error_type": ErrorTypeFail})
	requireNoSentinel(t, rec)
	requireNoSentinelInEvents(t, events)
}

func TestALostSessionLogsAFailedRunWithoutTheStoresText(t *testing.T) {
	store, storeClock := newSpyStore()
	handlers := standardHandlers(&recorder{})
	var clock *tickerClock
	handlers["component.crm.lookup@1"] = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		storeClock.Advance(testTTL + 1)
		clock.ticker(t).tick()
		<-ctx.Done()
		return nil, fmt.Errorf("%s: %w", sentinel, ctx.Err())
	}
	engine, rec, events, c := loggedEngine(t, handlers, store)
	clock = c

	if _, err := engine.Run(context.Background(), loadDefinition(t, guardedLookupDefinition), sentinelInput()); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("err = %v, want a lost Session", err)
	}
	rec.RequireRecord(t, slog.LevelError, "run failed", map[string]any{"run_id": "run_1", "code": ErrorCodeSessionLost})
	requireNoSentinel(t, rec)
	requireNoSentinelInEvents(t, events)
}

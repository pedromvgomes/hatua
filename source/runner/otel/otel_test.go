package runnerotel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"go.vipengele.org/telemetry/core"

	hatua "hatua.dev/go"
	"hatua.dev/runner"
	runnerotel "hatua.dev/runner-otel"
)

const manifests = `
components:
  - kind: component
    use: component.test.call@1
    name: Call
    fields:
      - { k: to, label: To, kind: text }
    outputs:
      - { k: out, label: Out, t: text }
`

// providerSpan is a span with no identity of its own that names a tracer
// provider: a span started under it is recorded by that provider and begins a
// trace of its own.
type providerSpan struct {
	noop.Span
	provider trace.TracerProvider
}

func (s providerSpan) TracerProvider() trace.TracerProvider { return s.provider }

func recording(t *testing.T) (context.Context, *tracetest.SpanRecorder) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return trace.ContextWithSpan(context.Background(), providerSpan{provider: tp}), rec
}

// harness is a served Runner observed by the adapter, walking under serveCtx.
type harness struct {
	t      *testing.T
	runner *runner.Runner
}

func serve(t *testing.T, serveCtx context.Context, tel *telemetry.Telemetry, handler runner.Handler) harness {
	t.Helper()
	reg := runner.NewRegistry()
	if err := reg.Register("component.test.call@1", handler); err != nil {
		t.Fatalf("Register: %v", err)
	}
	loaded, err := hatua.LoadManifests([]byte(manifests))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	r, err := runner.NewRunner(reg, loaded, runner.NewMemoryStore(), runner.WithObserver(runnerotel.New(tel)))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(serveCtx)
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return harness{t: t, runner: r}
}

func (h harness) run(steps string) runner.Result {
	h.t.Helper()
	def, err := hatua.LoadDefinition([]byte(`
id: wf_test
name: Test
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:` + steps))
	if err != nil {
		h.t.Fatalf("LoadDefinition: %v", err)
	}
	if _, err := h.runner.Submit(context.Background(), *def, runner.RunInput{RunID: "run_1", Trigger: "start"}); err != nil {
		h.t.Fatalf("Submit: %v", err)
	}
	return h.await()
}

func (h harness) await() runner.Result {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := h.runner.Await(ctx, "run_1")
	if err != nil {
		h.t.Fatalf("Await: %v", err)
	}
	return result
}

func succeed(context.Context, map[string]any) (map[string]any, error) {
	return map[string]any{"out": "ok"}, nil
}

const oneStep = `
  - { id: call, use: component.test.call@1 }
`

func named(spans []sdktrace.ReadOnlySpan, name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

func only(t *testing.T, rec *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	found := named(rec.Ended(), name)
	if len(found) != 1 {
		t.Fatalf("spans named %q = %d, want 1", name, len(found))
	}
	return found[0]
}

func attrs(s sdktrace.ReadOnlySpan) map[attribute.Key]string {
	out := map[attribute.Key]string{}
	for _, a := range s.Attributes() {
		out[a.Key] = a.Value.Emit()
	}
	return out
}

func requireAttrs(t *testing.T, s sdktrace.ReadOnlySpan, want map[attribute.Key]string) {
	t.Helper()
	got := attrs(s)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("span %q: %s = %q, want %q", s.Name(), k, got[k], v)
		}
	}
}

func requireChild(t *testing.T, child, parent sdktrace.ReadOnlySpan) {
	t.Helper()
	if child.Parent().SpanID() != parent.SpanContext().SpanID() || child.SpanContext().TraceID() != parent.SpanContext().TraceID() {
		t.Errorf("span %q is not a child of %q", child.Name(), parent.Name())
	}
}

func TestARunItsStepAndItsAttemptNestAndAHandlersSpanIsTheAttemptsChild(t *testing.T) {
	ctx, rec := recording(t)
	h := serve(t, ctx, nil, func(ctx context.Context, f map[string]any) (map[string]any, error) {
		err := telemetry.Span(ctx, "work", func(context.Context) error { return nil })
		return map[string]any{"out": "ok"}, err
	})
	if result := h.run(oneStep); result.Status != runner.StatusSucceeded {
		t.Fatalf("status = %s, %v", result.Status, result.Err)
	}

	run, step, attempt, work := only(t, rec, "run wf_test"), only(t, rec, "step call"), only(t, rec, "attempt"), only(t, rec, "work")
	requireChild(t, step, run)
	requireChild(t, attempt, step)
	requireChild(t, work, attempt)
	requireAttrs(t, run, map[attribute.Key]string{
		"run_id": "run_1", "workflow": "wf_test", "workflow_version": "1", "trigger": "start",
		"hatua.status": "succeeded", "hatua.resumed": "false",
	})
	requireAttrs(t, step, map[attribute.Key]string{
		"run_id": "run_1", "step": "call", "hatua.status": "succeeded",
		"hatua.use": "component.test.call@1", "hatua.path": "call", "hatua.board": "",
	})
	requireAttrs(t, attempt, map[attribute.Key]string{
		"step": "call", "attempt": "1",
		"hatua.use": "component.test.call@1", "hatua.path": "call",
	})
	for _, s := range []sdktrace.ReadOnlySpan{run, step, attempt} {
		if s.Status().Code != codes.Unset {
			t.Errorf("span %q status = %v, want unset", s.Name(), s.Status())
		}
	}
	if got, ok := attrs(attempt)["hatua.previous_error_code"]; ok {
		t.Errorf("first attempt carries previous_error_code %q", got)
	}
}

func TestARetriedAttemptCarriesThePreviousFailureAndTheDelay(t *testing.T) {
	ctx, rec := recording(t)
	calls := 0
	h := serve(t, ctx, nil, func(context.Context, map[string]any) (map[string]any, error) {
		if calls++; calls == 1 {
			return nil, errors.New("busy")
		}
		return map[string]any{"out": "ok"}, nil
	})
	if result := h.run(`
  - { id: call, use: component.test.call@1, policy: { attempts: 2, backoff_ms: 3 } }
`); result.Status != runner.StatusSucceeded {
		t.Fatalf("status = %s, %v", result.Status, result.Err)
	}

	attempts := named(rec.Ended(), "attempt")
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
	if attempts[0].Status().Code != codes.Error {
		t.Errorf("first attempt status = %v, want error", attempts[0].Status())
	}
	requireAttrs(t, attempts[1], map[attribute.Key]string{
		"attempt": "2", "hatua.previous_error_code": runner.ErrorTypeError, "hatua.retry_delay_ms": "3",
	})
	if only(t, rec, "step call").Status().Code != codes.Unset {
		t.Error("a Step that succeeds on a retry ends without an error")
	}
}

// dump is everything a span holds, as text.
func dump(s sdktrace.ReadOnlySpan) string {
	text := fmt.Sprint(s.Name(), s.Status().Description, s.Attributes())
	for _, e := range s.Events() {
		text += fmt.Sprint(e.Name, e.Attributes)
	}
	return text
}

func TestAFailedSpanCarriesTheFailureAndNothingTheRunHandled(t *testing.T) {
	ctx, rec := recording(t)
	h := serve(t, ctx, nil, func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("secret-error")
	})
	if result := h.run(`
  - { id: call, use: component.test.call@1, with: { to: secret-input } }
`); result.Status != runner.StatusFailed {
		t.Fatalf("status = %s, want failed", result.Status)
	}

	spans := rec.Ended()
	if len(spans) != 3 {
		t.Fatalf("spans = %d, want 3", len(spans))
	}
	for _, s := range spans {
		if s.Status().Code != codes.Error || s.Status().Description != runner.ErrorTypeError {
			t.Errorf("span %q status = %+v, want an error of the code alone", s.Name(), s.Status())
		}
		requireAttrs(t, s, map[attribute.Key]string{"hatua.error_code": runner.ErrorTypeError, "hatua.error_type": runner.ErrorTypeError})
		if text := dump(s); strings.Contains(text, "secret") {
			t.Errorf("span %q carries what the run handled: %s", s.Name(), text)
		}
	}
}

func TestAFailureWithAMessageEndsWithTheCodeAndTheMessage(t *testing.T) {
	ctx, rec := recording(t)
	h := serve(t, ctx, nil, func(context.Context, map[string]any) (map[string]any, error) {
		panic("secret-panic")
	})
	h.run(oneStep)

	attempt := only(t, rec, "attempt")
	code, message, found := strings.Cut(attempt.Status().Description, ": ")
	if !found || code != attrs(attempt)["hatua.error_code"] || message == "" {
		t.Errorf("description = %q, want the code and the message", attempt.Status().Description)
	}
	if strings.Contains(dump(attempt), "secret") {
		t.Errorf("attempt carries the panic value: %s", dump(attempt))
	}
}

func TestAParkedRunAndItsResumeAreTwoTracesOfOneRunID(t *testing.T) {
	ctx, rec := recording(t)
	h := serve(t, ctx, nil, succeed)
	if result := h.run(`
  - { id: pause, use: core.signal@1, with: { name: go } }
`); result.Status != runner.StatusWaiting {
		t.Fatalf("status = %s, %v, want waiting", result.Status, result.Err)
	}
	for _, name := range []string{"run wf_test", "step pause"} {
		s := only(t, rec, name)
		requireAttrs(t, s, map[attribute.Key]string{"hatua.status": "waiting"})
		if s.Status().Code != codes.Unset {
			t.Errorf("parked span %q status = %v, want unset", name, s.Status())
		}
	}
	if err := h.runner.Signal(context.Background(), "run_1", "go", nil); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	// Await can still hold the parked Result until the resuming walk begins.
	deadline := time.Now().Add(10 * time.Second)
	for h.await().Status != runner.StatusSucceeded {
		if time.Now().After(deadline) {
			t.Fatal("the signalled run did not succeed")
		}
		time.Sleep(time.Millisecond)
	}

	runs := named(rec.Ended(), "run wf_test")
	if len(runs) != 2 {
		t.Fatalf("run spans = %d, want 2", len(runs))
	}
	if runs[0].SpanContext().TraceID() == runs[1].SpanContext().TraceID() {
		t.Error("both walks share a trace")
	}
	requireAttrs(t, runs[0], map[attribute.Key]string{"run_id": "run_1", "hatua.resumed": "false"})
	requireAttrs(t, runs[1], map[attribute.Key]string{"run_id": "run_1", "hatua.resumed": "true", "hatua.status": "succeeded"})
}

func TestACheckpointIsAnEventOnTheSpanItIsSavedIn(t *testing.T) {
	ctx, rec := recording(t)
	h := serve(t, ctx, nil, func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		if err := runner.SaveCheckpoint(ctx, "secret-first"); err != nil {
			return nil, err
		}
		err := telemetry.Span(ctx, "work", func(ctx context.Context) error {
			return runner.SaveCheckpoint(ctx, "secret-second")
		})
		return map[string]any{"out": "ok"}, err
	})
	h.run(oneStep)

	for _, name := range []string{"attempt", "work"} {
		events := only(t, rec, name).Events()
		if len(events) != 1 || events[0].Name != "checkpoint" || len(events[0].Attributes) != 0 {
			t.Errorf("events of %q = %+v, want one bare checkpoint", name, events)
		}
	}
}

func TestConcurrentBranchesEachNestUnderTheirOwnSpans(t *testing.T) {
	ctx, rec := recording(t)
	var meet sync.WaitGroup
	meet.Add(2)
	h := serve(t, ctx, nil, func(context.Context, map[string]any) (map[string]any, error) {
		meet.Done()
		meet.Wait()
		return map[string]any{"out": "ok"}, nil
	})
	if result := h.run(`
  - id: fork
    use: core.fork@1
    branches:
      - label: Left
        steps:
          - { id: a, use: component.test.call@1 }
      - label: Right
        steps:
          - { id: b, use: component.test.call@1 }
`); result.Status != runner.StatusSucceeded {
		t.Fatalf("status = %s, %v", result.Status, result.Err)
	}

	fork := only(t, rec, "step fork")
	requireChild(t, fork, only(t, rec, "run wf_test"))
	attempts := named(rec.Ended(), "attempt")
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
	for _, id := range []string{"a", "b"} {
		step := only(t, rec, "step "+id)
		requireChild(t, step, fork)
		i := slices.IndexFunc(attempts, func(s sdktrace.ReadOnlySpan) bool { return attrs(s)["step"] == id })
		if i < 0 {
			t.Fatalf("no attempt of %q", id)
		}
		requireChild(t, attempts[i], step)
	}
}

// exported is the part of a span the stdout exporter writes that the tests read.
type exported struct{ Name string }

func TestATelemetryExportsTheSpansAndAHandlersSpansThroughItsOwnProviders(t *testing.T) {
	var out bytes.Buffer
	cfg := telemetry.DefaultConfig()
	cfg.Enabled, cfg.ServiceName, cfg.Exporter = true, "test", telemetry.ExporterStdout
	cfg.Metrics, cfg.Logs = false, false
	tel, err := telemetry.New(context.Background(), cfg, telemetry.WithWriter(&out))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, rec := recording(t)
	h := serve(t, ctx, tel, func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		err := telemetry.Span(ctx, "work", func(context.Context) error { return nil })
		return map[string]any{"out": "ok"}, err
	})
	h.run(oneStep)
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	var names []string
	for dec := json.NewDecoder(&out); dec.More(); {
		var s exported
		if err := dec.Decode(&s); err != nil {
			t.Fatalf("decode: %v", err)
		}
		names = append(names, s.Name)
	}
	slices.Sort(names)
	if want := []string{"attempt", "run wf_test", "step call", "work"}; !slices.Equal(names, want) {
		t.Errorf("exported = %v, want %v", names, want)
	}
	if got := len(rec.Ended()); got != 0 {
		t.Errorf("%d spans reached the provider of the context's span", got)
	}
}

func TestANilTelemetryKeepsTheOneTheContextCarries(t *testing.T) {
	var out bytes.Buffer
	cfg := telemetry.DefaultConfig()
	cfg.Enabled, cfg.ServiceName, cfg.Exporter = true, "test", telemetry.ExporterStdout
	cfg.Metrics, cfg.Logs = false, false
	tel, err := telemetry.New(context.Background(), cfg, telemetry.WithWriter(&out))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := serve(t, telemetry.NewContext(context.Background(), tel), nil, succeed)
	h.run(oneStep)
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !strings.Contains(out.String(), `"run wf_test"`) {
		t.Errorf("the run span did not reach the context's Telemetry: %s", out.String())
	}
}

func TestADisabledTelemetryRecordsNothing(t *testing.T) {
	tel, err := telemetry.New(context.Background(), telemetry.Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, rec := recording(t)
	h := serve(t, ctx, tel, succeed)
	if result := h.run(oneStep); result.Status != runner.StatusSucceeded {
		t.Fatalf("status = %s, %v", result.Status, result.Err)
	}
	if got := len(rec.Ended()); got != 0 {
		t.Errorf("spans = %d, want none", got)
	}
}

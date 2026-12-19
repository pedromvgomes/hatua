package runner

import (
	"context"
	"log/slog"
	"slices"
	"testing"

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

func engineWith(t *testing.T, opts ...Option) *Engine {
	t.Helper()
	e, err := NewEngine(NewRegistry(), nil, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestWithObserverRefusesNil(t *testing.T) {
	if _, err := NewEngine(NewRegistry(), nil, WithObserver(nil)); err != ErrNilObserver {
		t.Fatalf("err = %v, want ErrNilObserver", err)
	}
}

func TestDispatchCallsObserversInRegistrationOrder(t *testing.T) {
	var calls []string
	e := engineWith(t,
		WithObserver(&recordingObserver{name: "a", calls: &calls}),
		WithObserver(&recordingObserver{name: "b", calls: &calls}))
	e.runStarted(context.Background(), RunInfo{})
	e.stepFinished(context.Background(), StepEnd{})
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
	ctx := e.runStarted(context.Background(), RunInfo{})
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
	ctx := e.runStarted(context.Background(), RunInfo{})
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

	ctx := e.runStarted(context.Background(), RunInfo{})
	if trail := trailOf(ctx); !slices.Equal(trail, []string{"a", "c"}) {
		t.Fatalf("trail = %v, want [a c]: a panicking RunStarted leaves the context as it was", trail)
	}
	rec.RequireRecord(t, slog.LevelWarn, "observer panicked", map[string]any{
		"event":      "RunStarted",
		"observer":   "*runner.recordingObserver",
		"panic_type": "string",
	})

	e.stepFinished(context.Background(), StepEnd{})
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

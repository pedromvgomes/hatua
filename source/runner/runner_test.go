package runner

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// newTestRunner returns a Runner over a spyStore, with the engine tests'
// manifests and the Handlers handlers.
func newTestRunner(t *testing.T, handlers map[string]Handler, opts ...RunnerOption) (*Runner, *spyStore) {
	t.Helper()
	reg := NewRegistry()
	for verb, h := range handlers {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	store := &spyStore{inner: NewMemoryStore()}
	opts = append([]RunnerOption{WithRunContext(engineContextKeys)}, opts...)
	runner, err := NewRunner(reg, loadEngineManifests(t), store, opts...)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner, store
}

func TestNewRunnerRefusesWhatItCannotRun(t *testing.T) {
	store := NewMemoryStore()
	var typedNil *MemoryStore
	tests := []struct {
		name  string
		store Store
		opts  []RunnerOption
		want  error
	}{
		{"nil store", nil, nil, ErrNilStore},
		{"typed nil store", typedNil, nil, ErrNilStore},
		{"poll interval", store, []RunnerOption{WithPollInterval(0)}, ErrPollInterval},
		{"max concurrent runs", store, []RunnerOption{WithMaxConcurrentRuns(0)}, ErrMaxConcurrentRuns},
		{"await retention", store, []RunnerOption{WithAwaitRetention(0)}, ErrAwaitRetention},
		{"error hook", store, []RunnerOption{WithErrorHook(nil)}, ErrNilErrorHook},
		{"clock", store, []RunnerOption{WithSchedulerClock(Clock{Now: time.Now})}, ErrNilClock},
		{"engine option", store, []RunnerOption{WithRepeatCeiling(0)}, ErrRepeatCeiling},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewRunner(NewRegistry(), nil, tt.store, tt.opts...); !errors.Is(err, tt.want) {
				t.Fatalf("NewRunner = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := NewRunner(nil, nil, store); !errors.Is(err, ErrNilRegistry) {
		t.Fatalf("NewRunner without a registry = %v, want ErrNilRegistry", err)
	}
}

func TestSubmitRefusesWhatRunRefusesAndQueuesNothing(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	def := loadDefinition(t, flowDefinition)
	def.Steps[1].With = nil

	runID, err := runner.Submit(context.Background(), def, startInput())
	var invalid *InvalidDefinitionError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *InvalidDefinitionError", err)
	}
	if runID != "" {
		t.Fatalf("run id = %q, want none", runID)
	}

	in := startInput()
	in.Trigger = "nowhere"
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in); !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("err = %v, want ErrUnknownTrigger", err)
	}
	if got := store.accepted(); len(got) != 0 {
		t.Fatalf("commits = %d, want none", len(got))
	}
}

func TestSubmitCommitsTheRunQueuedWithItsDefinition(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))

	runID, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if runID != "run_1" {
		t.Fatalf("run id = %q, want run_1", runID)
	}
	commits := store.accepted()
	if len(commits) != 1 {
		t.Fatalf("commits = %d, want 1", len(commits))
	}
	c := commits[0]
	if c.expected != NoRunStateVersion || c.state.Version != 0 || c.schedule != ScheduleQueued {
		t.Fatalf("commit = expected %d, version %d, schedule %q; want a first commit queued", c.expected, c.state.Version, c.schedule)
	}
	if c.state.Definition == "" || c.state.Status != "" || c.state.Trigger != "start" {
		t.Fatalf("state = %+v, want an unfinished run holding its definition", c.state)
	}
	due, err := store.Due(context.Background(), time.Now(), 10)
	if err != nil || !reflect.DeepEqual(due, []string{"run_1"}) {
		t.Fatalf("Due = %v, %v; want run_1", due, err)
	}
}

func TestSubmitGeneratesARunID(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	in := startInput()
	in.RunID = ""

	first, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in)
	if err != nil || first == "" {
		t.Fatalf("Submit = %q, %v; want an id", first, err)
	}
	second, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), in)
	if err != nil || second == first {
		t.Fatalf("second Submit = %q, %v; want another id than %q", second, err, first)
	}
}

func TestSubmitOfAnExistingRunIDReturnsThatRunUnchanged(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	if _, err := runner.Submit(context.Background(), loadDefinition(t, flowDefinition), startInput()); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// The second definition is invalid, and nothing of it is compared.
	def := loadDefinition(t, flowDefinition)
	def.Steps[1].With = nil
	runID, err := runner.Submit(context.Background(), def, startInput())
	if err != nil || runID != "run_1" {
		t.Fatalf("Submit again = %q, %v; want run_1", runID, err)
	}
	if got := len(store.accepted()); got != 1 {
		t.Fatalf("commits = %d, want 1", got)
	}
}

func TestResumeRequeuesAFailedRun(t *testing.T) {
	handlers := standardHandlers(&recorder{})
	handlers["component.mail.send@1"] = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("down")
	}
	runner, store := newTestRunner(t, handlers)
	ctx := context.Background()
	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result, _ := runner.engine.Resume(ctx, runID); result.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	if due, _ := store.Due(ctx, time.Now(), 10); len(due) != 0 {
		t.Fatalf("Due = %v, want the failed run stopped", due)
	}

	if err := runner.Resume(ctx, runID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	commits := store.accepted()
	if last := commits[len(commits)-1]; last.schedule != ScheduleQueued || last.state.Status != "" {
		t.Fatalf("last commit = schedule %q, status %q; want queued, unfinished", last.schedule, last.state.Status)
	}
	if due, _ := store.Due(ctx, time.Now(), 10); !reflect.DeepEqual(due, []string{runID}) {
		t.Fatalf("Due = %v, want %s", due, runID)
	}
}

func TestResumeRefusesWhatItCannotQueue(t *testing.T) {
	runner, store := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()
	runID, err := runner.Submit(ctx, loadDefinition(t, flowDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result, err := runner.engine.Resume(ctx, runID); err != nil || result.Status != StatusSucceeded {
		t.Fatalf("engine Resume = %q, %v; want succeeded", result.Status, err)
	}
	before := len(store.accepted())

	if err := runner.Resume(ctx, runID); !errors.Is(err, ErrRunFinished) {
		t.Fatalf("Resume of a succeeded run = %v, want ErrRunFinished", err)
	}
	if err := runner.Resume(ctx, "unknown"); !errors.Is(err, ErrNoRunState) {
		t.Fatalf("Resume of an unknown run = %v, want ErrNoRunState", err)
	}
	if err := runner.Resume(ctx, ""); !errors.Is(err, ErrNoRunID) {
		t.Fatalf("Resume of no run = %v, want ErrNoRunID", err)
	}
	if got := len(store.accepted()); got != before {
		t.Fatalf("commits = %d, want %d", got, before)
	}
}

func TestAwaitReturnsAResultRetainedBeforeAndAfterTheCall(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx := context.Background()

	runner.retain("early", Result{Status: StatusSucceeded})
	got, err := runner.Await(ctx, "early")
	if err != nil || got.Status != StatusSucceeded {
		t.Fatalf("Await after the run ended = %q, %v", got.Status, err)
	}

	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome)
	go func() {
		result, err := runner.Await(ctx, "late")
		done <- outcome{result, err}
	}()
	select {
	case o := <-done:
		t.Fatalf("Await returned before the run ended: %+v", o)
	case <-time.After(20 * time.Millisecond):
	}
	runner.retain("late", Result{Status: StatusFailed})
	if o := <-done; o.err != nil || o.result.Status != StatusFailed {
		t.Fatalf("Await = %q, %v; want failed", o.result.Status, o.err)
	}
}

func TestAwaitEndsWithItsContext(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.Await(ctx, "never"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Await = %v, want context.Canceled", err)
	}
}

func TestAwaitKeepsOnlyTheMostRecentResults(t *testing.T) {
	runner, _ := newTestRunner(t, standardHandlers(&recorder{}), WithAwaitRetention(2))
	for _, id := range []string{"a", "b", "c"} {
		runner.retain(id, Result{Status: StatusSucceeded})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := runner.Await(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await of an evicted run = %v, want the deadline", err)
	}
	for _, id := range []string{"b", "c"} {
		if _, err := runner.Await(context.Background(), id); err != nil {
			t.Fatalf("Await(%q) = %v", id, err)
		}
	}
}

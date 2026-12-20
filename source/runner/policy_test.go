package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	hatua "hatua.dev/go"
)

// policyDefinition runs lookup under policy, then ends.
func policyDefinition(t *testing.T, policy string) hatua.Definition {
	t.Helper()
	return loadDefinition(t, fmt.Sprintf(`
id: wf_policy
name: Policy
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    policy: %s
    with: { name: "{{triggers.start.name}}" }
  - id: done
    use: core.end@1
`, policy))
}

// guardedPolicyDefinition runs lookup under policy inside a `core.try` of
// tries attempts, whose handler sends the caught failure's type and message
// as `to`.
func guardedPolicyDefinition(t *testing.T, tries int, policy string) hatua.Definition {
	t.Helper()
	return loadDefinition(t, fmt.Sprintf(`
id: wf_policy_guarded
name: Guarded policy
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
        policy: %s
        with: { name: "{{triggers.start.name}}" }
    handler:
      - id: warn
        use: component.mail.send@1
        with: { to: "{{steps.guard.error.type}}|{{steps.guard.error.message}}" }
`, tries, policy))
}

// policyHandler is a crm.lookup Handler that notes the attempt number and
// idempotency key of each call and answers as answer says for that attempt.
type policyHandler struct {
	mu       sync.Mutex
	attempts []int
	keys     []string
	answer   func(ctx context.Context, attempt int) (map[string]any, error)
}

func (h *policyHandler) handle(ctx context.Context, _ map[string]any) (map[string]any, error) {
	h.mu.Lock()
	h.attempts = append(h.attempts, Attempt(ctx))
	h.keys = append(h.keys, IdempotencyKey(ctx))
	h.mu.Unlock()
	return h.answer(ctx, Attempt(ctx))
}

func (h *policyHandler) seen() ([]int, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int(nil), h.attempts...), append([]string(nil), h.keys...)
}

// policyEngine is an Engine whose crm.lookup is h and whose mail.send is the
// standard one, persisting through a fresh spyStore.
func policyEngine(t *testing.T, h *policyHandler) (*served, *recorder, *spyStore) {
	t.Helper()
	rec := &recorder{}
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = h.handle
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, handlers, store)
	return engine, rec, store
}

// blockUntilDone waits for ctx to end and fails with its error.
func blockUntilDone(ctx context.Context) (map[string]any, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// unavailable is a Host error naming its type.
type unavailable struct{}

func (unavailable) Error() string     { return "the crm is unavailable" }
func (unavailable) ErrorType() string { return "unavailable" }

// warned is the `to` the try's handler sent, failing the test when it did not
// run. The standard mail.send reports it as "to <to>".
func warned(t *testing.T, result Result) string {
	t.Helper()
	for _, step := range result.Steps {
		if step.ID == "warn" {
			return strings.TrimPrefix(step.Output["sent"].(string), "to ")
		}
	}
	t.Fatalf("the try's handler did not run: steps %+v", result.Steps)
	return ""
}

func TestAStepPolicyRetriesItsHandlerUnderOneKeyAndTracesTheStepOnce(t *testing.T) {
	h := &policyHandler{answer: func(_ context.Context, attempt int) (map[string]any, error) {
		if attempt < 3 {
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "cust-Ada"}, nil
	}}
	engine, _, store := policyEngine(t, h)
	result, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 3 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded", result.Status, err)
	}
	attempts, keys := h.seen()
	if !reflect.DeepEqual(attempts, []int{1, 2, 3}) {
		t.Errorf("attempts = %v, want [1 2 3]", attempts)
	}
	key := idempotencyKey("run_1", "lookup")
	if !reflect.DeepEqual(keys, []string{key, key, key}) {
		t.Errorf("keys = %v, want %q on every attempt", keys, key)
	}
	want := []StepResult{
		{ID: "lookup", Use: "component.crm.lookup@1", Output: map[string]any{"customer": "cust-Ada"}},
		{ID: "done", Use: "core.end@1"},
	}
	if !reflect.DeepEqual(result.Steps, want) {
		t.Errorf("steps = %+v, want %+v", result.Steps, want)
	}
	if lookup := stepRun(t, result.Execution.Steps, "lookup"); lookup.Status != hatua.StepSucceeded || lookup.Error != nil {
		t.Errorf("recorded lookup = %s, %+v; want succeeded with no error", lookup.Status, lookup.Error)
	}
	if got := loadStored(t, store, "run_1").Attempts["lookup"]; got != 3 {
		t.Errorf("stored attempts = %d, want 3", got)
	}
}

func TestANonRetryableErrorEndsThePolicyAndReachesTheTryAsTheHandlersOwn(t *testing.T) {
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		return nil, NonRetryable(unavailable{})
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), guardedPolicyDefinition(t, 1, "{ attempts: 3 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded through the try's handler", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
	if got, want := warned(t, result), "unavailable|the crm is unavailable"; got != want {
		t.Errorf("the try's handler read %q, want %q", got, want)
	}
}

func TestANonRetryableErrorIsRecordedAsTheHandlersOwn(t *testing.T) {
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		return nil, NonRetryable(unavailable{})
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 3 }"), startInput())
	if result.Status != StatusFailed || !errors.Is(err, unavailable{}) {
		t.Fatalf("Run = %s, %v; want failed with the handler's error", result.Status, err)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	if lookup.Error == nil || lookup.Error.Code != "unavailable" || lookup.Error.Message != err.Error() {
		t.Errorf("recorded error = %+v, want code unavailable and message %q", lookup.Error, err.Error())
	}
}

func TestAnAttemptPastItsDeadlineIsCancelledFailsAsATimeoutAndIsRetried(t *testing.T) {
	h := &policyHandler{answer: func(ctx context.Context, _ int) (map[string]any, error) {
		return blockUntilDone(ctx)
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 2, timeout_ms: 20 }"), startInput())
	if result.Status != StatusFailed {
		t.Fatalf("Run = %s, %v; want failed", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1, 2}) {
		t.Errorf("attempts = %v, want [1 2]", attempts)
	}
	var timeout *TimeoutError
	if !errors.As(err, &timeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Run error = %v, want a *TimeoutError wrapping the handler's deadline", err)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	if lookup.Error == nil || lookup.Error.Code != ErrorTypeTimeout || lookup.Error.Message != err.Error() {
		t.Errorf("recorded error = %+v, want code %q and message %q", lookup.Error, ErrorTypeTimeout, err.Error())
	}
}

func TestATryCatchesATimedOutStepOnceItsPolicyIsSpent(t *testing.T) {
	h := &policyHandler{answer: func(ctx context.Context, _ int) (map[string]any, error) {
		return blockUntilDone(ctx)
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), guardedPolicyDefinition(t, 1, "{ attempts: 2, timeout_ms: 20 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded through the try's handler", result.Status, err)
	}
	if got, want := warned(t, result), "timeout|"+(&TimeoutError{}).Error(); got != want {
		t.Errorf("the try's handler read %q, want %q", got, want)
	}
}

func TestCancellingTheRunDuringAnAttemptWithADeadlineStillEndsItUncaught(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &policyHandler{answer: func(ctx context.Context, _ int) (map[string]any, error) {
		cancel()
		return blockUntilDone(ctx)
	}}
	engine, rec, _ := policyEngine(t, h)
	result, err := engine.walkRun(ctx, guardedPolicyDefinition(t, 2, "{ attempts: 3, timeout_ms: 60000 }"), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	var timeout *TimeoutError
	if errors.As(err, &timeout) {
		t.Errorf("Run error = %v, want no *TimeoutError: the run's own context ended", err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
	if got := rec.verbs(); len(got) != 0 {
		t.Errorf("handlers called besides lookup = %v, want none: the try does not catch a cancellation", got)
	}
}

func TestAHandlerSucceedingAfterItsDeadlineHasSucceeded(t *testing.T) {
	h := &policyHandler{answer: func(ctx context.Context, _ int) (map[string]any, error) {
		<-ctx.Done()
		return map[string]any{"customer": "late"}, nil
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 2, timeout_ms: 1 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
}

func TestAnAttemptThatCannotBeCommittedIsNotRetried(t *testing.T) {
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		return nil, errors.New("busy")
	}}
	engine, _, store := policyEngine(t, h)
	// The first commit creates the Run State, the second starts attempt 1 and
	// the third would start attempt 2.
	store.refuse = func(n int) error {
		if n == 3 {
			return errors.New("the backend is unreachable")
		}
		return nil
	}
	result, err := engine.walkRun(context.Background(), policyDefinition(t, "{ attempts: 3 }"), startInput())
	if result.Status != StatusFailed || !errors.Is(err, ErrSessionLost) {
		t.Fatalf("Run = %s, %v; want failed with a lost session", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
}

func TestCancellingTheRunDuringTheBackoffEndsItWithTheWaitsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		time.AfterFunc(20*time.Millisecond, cancel)
		return nil, errors.New("busy")
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.walkRun(ctx, policyDefinition(t, "{ attempts: 3, backoff_ms: 60000 }"), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
	lookup := stepRun(t, result.Execution.Steps, "lookup")
	want := `the run was cancelled while step "lookup" waited to retry`
	if lookup.Error == nil || lookup.Error.Code != ErrorCodeCancelled || lookup.Error.Message != want {
		t.Errorf("recorded error = %+v, want code %q and message %q", lookup.Error, ErrorCodeCancelled, want)
	}
}

func TestCancellingTheRunWhileAnAttemptIsBeingCommittedRunsNoHandler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		return map[string]any{"customer": "cust-Ada"}, nil
	}}
	engine, _, store := policyEngine(t, h)
	committing := make(chan struct{})
	cancelled := make(chan struct{})
	// The second commit starts attempt 1; it returns only once the run is
	// cancelled, and succeeds.
	store.refuse = func(n int) error {
		if n == 2 {
			close(committing)
			<-cancelled
		}
		return nil
	}
	go func() {
		<-committing
		cancel()
		close(cancelled)
	}()
	def := policyDefinition(t, "{ attempts: 3 }")
	result, err := engine.walkRun(ctx, def, startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	if attempts, _ := h.seen(); len(attempts) != 0 {
		t.Fatalf("attempts = %v, want none", attempts)
	}
	if got, held := loadStored(t, store, "run_1").Attempts["lookup"]; held {
		t.Errorf("stored attempts = %d, want none: no Handler ran", got)
	}

	store.refuse = nil
	result, err = engine.walkResume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want [1]: the Handler's first call is attempt 1", attempts)
	}
}

func TestCancellingTheRunWhileALaterAttemptIsBeingCommittedKeepsTheEarlierCount(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &policyHandler{answer: func(_ context.Context, attempt int) (map[string]any, error) {
		if attempt == 1 {
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "cust-Ada"}, nil
	}}
	engine, _, store := policyEngine(t, h)
	committing := make(chan struct{})
	cancelled := make(chan struct{})
	// The second commit starts attempt 1 and the third starts attempt 2; the
	// third returns only once the run is cancelled, and succeeds.
	store.refuse = func(n int) error {
		if n == 3 {
			close(committing)
			<-cancelled
		}
		return nil
	}
	go func() {
		<-committing
		cancel()
		close(cancelled)
	}()
	def := policyDefinition(t, "{ attempts: 3 }")
	result, err := engine.walkRun(ctx, def, startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Fatalf("attempts = %v, want only [1]", attempts)
	}
	if got := loadStored(t, store, "run_1").Attempts["lookup"]; got != 1 {
		t.Errorf("stored attempts = %d, want 1: only the first Handler call ran", got)
	}

	store.refuse = nil
	result, err = engine.walkResume(context.Background(), "run_1")
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Resume = %s, %v; want succeeded", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1, 2}) {
		t.Errorf("attempts = %v, want [1 2]: the Handler's next call is attempt 2", attempts)
	}
}

func TestEachAttemptReceivesItsOwnCopyOfTheResolvedFields(t *testing.T) {
	var mu sync.Mutex
	var present []bool
	rec := &recorder{}
	handlers := standardHandlers(rec)
	handlers["component.crm.lookup@1"] = func(ctx context.Context, in map[string]any) (map[string]any, error) {
		_, ok := in["name"]
		delete(in, "name")
		mu.Lock()
		present = append(present, ok)
		mu.Unlock()
		if Attempt(ctx) == 1 {
			return nil, errors.New("busy")
		}
		return map[string]any{"customer": "cust-Ada"}, nil
	}
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, handlers, store)
	result, err := engine.Run(context.Background(), policyDefinition(t, "{ attempts: 2 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded", result.Status, err)
	}
	if !reflect.DeepEqual(present, []bool{true, true}) {
		t.Errorf("name present per attempt = %v, want [true true]: a Handler's edits to its input are not seen by the next attempt", present)
	}
}

func TestATryAroundAStepRetriesItsWholePolicyOnEachAttempt(t *testing.T) {
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		return nil, unavailable{}
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.Run(context.Background(), guardedPolicyDefinition(t, 2, "{ attempts: 2 }"), startInput())
	if err != nil || result.Status != StatusSucceeded {
		t.Fatalf("Run = %s, %v; want succeeded through the try's handler", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1, 2, 3, 4}) {
		t.Errorf("attempts = %v, want [1 2 3 4]: two tries of two attempts each", attempts)
	}
	if got, want := warned(t, result), "unavailable|the crm is unavailable"; got != want {
		t.Errorf("the try's handler read %q, want %q", got, want)
	}
}

func TestAnOversizedBackoffWaitsRatherThanOverflowingIntoNoWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &policyHandler{answer: func(context.Context, int) (map[string]any, error) {
		time.AfterFunc(20*time.Millisecond, cancel)
		return nil, errors.New("busy")
	}}
	engine, _, _ := policyEngine(t, h)
	result, err := engine.walkRun(ctx, policyDefinition(t, "{ attempts: 2, backoff_ms: 10000000000000 }"), startInput())
	if result.Status != StatusCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %s, %v; want cancelled", result.Status, err)
	}
	if attempts, _ := h.seen(); !reflect.DeepEqual(attempts, []int{1}) {
		t.Errorf("attempts = %v, want only [1]", attempts)
	}
}

func TestMillisecondsSaturatesInsteadOfOverflowing(t *testing.T) {
	const limit = math.MaxInt64 / int64(time.Millisecond)
	for ms, want := range map[int64]time.Duration{
		0:              0,
		limit:          time.Duration(limit) * time.Millisecond,
		limit + 1:      time.Duration(math.MaxInt64),
		1500:           1500 * time.Millisecond,
		10000000000000: time.Duration(math.MaxInt64),
		math.MaxInt64:  time.Duration(math.MaxInt64),
	} {
		if got := milliseconds(ms); got != want {
			t.Errorf("milliseconds(%d) = %v, want %v", ms, got, want)
		}
	}
}

func TestTimeoutErrorMessage(t *testing.T) {
	const want = "The step took too long and was stopped."
	if got := (&TimeoutError{}).Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestNonRetryableOfNilIsNil(t *testing.T) {
	if err := NonRetryable(nil); err != nil {
		t.Fatalf("NonRetryable(nil) = %v, want nil", err)
	}
}

func TestAbandoningAnAttemptWithoutAPersisterIsANoop(t *testing.T) {
	(*persister)(nil).abandonAttempt(Path("lookup"))
}

package runner

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	hatua "hatua.dev/go"
)

// parkClock is a Runner Clock whose time moves only when advance is called and
// whose timers never fire, so a Serve on it polls only when it starts and when
// it is woken, and a parked run wakes only when a test resumes it.
type parkClock struct {
	mu  sync.Mutex
	now time.Time
}

func newParkClock() *parkClock {
	return &parkClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *parkClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *parkClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *parkClock) clock() Clock {
	return Clock{
		Now:       c.Now,
		AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } },
	}
}

// parking is a served Runner on a MemoryStore and a parkClock, whose Handlers
// record every call.
type parking struct {
	t      *testing.T
	runner *Runner
	store  *MemoryStore
	clock  *parkClock
	rec    *recorder
}

func newParking(t *testing.T) *parking {
	t.Helper()
	p := &parking{t: t, store: NewMemoryStore(), clock: newParkClock(), rec: &recorder{}}
	hook := WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) })
	p.runner = newStoreRunner(t, p.store, standardHandlers(p.rec), WithSchedulerClock(p.clock.clock()), hook)
	serve(t, p.runner)
	return p
}

// submit submits def as the run runID and returns the Result it ended or
// parked with.
func (p *parking) submit(def, runID string) Result {
	p.t.Helper()
	if _, err := p.runner.Submit(context.Background(), loadDefinition(p.t, def), runInput(runID)); err != nil {
		p.t.Fatalf("Submit: %v", err)
	}
	return awaitRun(p.t, runID, p.runner)
}

// resume queues the run runID again and returns the Result it ended or parked
// with once more.
func (p *parking) resume(runID string) Result {
	p.t.Helper()
	if err := p.runner.Resume(context.Background(), runID); err != nil {
		p.t.Fatalf("Resume: %v", err)
	}
	return awaitRun(p.t, runID, p.runner)
}

func (p *parking) deliver(runID, id, name string, payload map[string]any) {
	p.t.Helper()
	if err := p.store.Deliver(context.Background(), runID, SignalEntry{ID: id, Name: name, Payload: payload}); err != nil {
		p.t.Fatalf("Deliver: %v", err)
	}
}

// stored is the Schedule, the Park and the inbox the store holds for runID.
func (p *parking) stored(runID string) (Schedule, Park, []SignalEntry) {
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	run := p.store.runs[runID]
	return run.schedule, run.park, slices.Clone(run.inbox)
}

// sent is the `to` of every mail sent, in order.
func (p *parking) sent() []string {
	p.rec.mu.Lock()
	defer p.rec.mu.Unlock()
	var out []string
	for _, c := range p.rec.calls {
		if c.verb == "component.mail.send@1" {
			out = append(out, c.fields["to"].(string))
		}
	}
	return out
}

// lookups is the `name` of every lookup made, in order.
func (p *parking) lookups() []string {
	p.rec.mu.Lock()
	defer p.rec.mu.Unlock()
	var out []string
	for _, c := range p.rec.calls {
		if c.verb == "component.crm.lookup@1" {
			out = append(out, c.fields["name"].(string))
		}
	}
	return out
}

// statusOf is the status of the Step id in steps, failing the test when the
// list holds none.
func statusOf(t *testing.T, steps []hatua.StepRun, id string) hatua.StepStatus {
	t.Helper()
	for _, step := range steps {
		if step.ID == id {
			return step.Status
		}
	}
	t.Fatalf("no step %q in the record", id)
	return ""
}

// wantWaiting fails the test unless result is a parked run's: waiting, with no
// error, a `waiting` record with no `finished_at`, and each of steps holding
// the status it maps to.
func wantWaiting(t *testing.T, result Result, steps map[string]hatua.StepStatus) {
	t.Helper()
	if result.Status != StatusWaiting || result.Err != nil || result.FailedStep != "" {
		t.Fatalf("result = %s, err %v, failed step %q; want waiting with no error", result.Status, result.Err, result.FailedStep)
	}
	if got := result.Execution.Status; got != hatua.RunWaiting {
		t.Fatalf("record status = %s, want waiting", got)
	}
	if got := result.Execution.FinishedAt; got != "" {
		t.Fatalf("record finished_at = %q, want none", got)
	}
	for id, want := range steps {
		if got := statusOf(t, result.Execution.Steps, id); got != want {
			t.Errorf("step %q = %s, want %s", id, got, want)
		}
	}
}

func parkDefinition(steps string) string {
	return `
id: wf_park
name: Park
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: x, t: text, value: base }
  - { key: items, t: list, value: [a, b] }
steps:` + steps + `
`
}

func TestAWaitParksTheRunUntilItsWakeTimeAndASpuriousResumeParksItAgain(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
  - { id: pause, use: core.wait@1, with: { for: 60000 } }
  - { id: notify, use: component.mail.send@1, with: { to: after } }`)
	wake := p.clock.Now().Add(time.Minute)

	result := p.submit(def, "run_wait")
	wantWaiting(t, result, map[string]hatua.StepStatus{"lookup": hatua.StepSucceeded, "pause": hatua.StepWaiting, "notify": hatua.StepPending})
	schedule, park, _ := p.stored("run_wait")
	if schedule != ScheduleParked || !park.Wake.Equal(wake) || park.Signal != "" {
		t.Fatalf("stored = %s %+v, want parked until %s", schedule, park, wake)
	}

	p.clock.advance(30 * time.Second)
	result = p.resume("run_wait")
	wantWaiting(t, result, map[string]hatua.StepStatus{"lookup": hatua.StepSucceeded, "pause": hatua.StepWaiting, "notify": hatua.StepPending})
	if _, again, _ := p.stored("run_wait"); !again.Wake.Equal(wake) {
		t.Fatalf("park after a spurious resume = %+v, want the wake time %s unmoved", again, wake)
	}

	p.clock.advance(30 * time.Second)
	result = p.resume("run_wait")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got := statusOf(t, result.Execution.Steps, "pause"); got != hatua.StepSucceeded {
		t.Errorf("pause = %s, want succeeded", got)
	}
	if got, want := p.lookups(), []string{"Ada"}; !slices.Equal(got, want) {
		t.Errorf("lookups = %v, want %v: a step before the wait ran again", got, want)
	}
	if got, want := p.sent(), []string{"after"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAWaitWhoseWakeTimeHasPassedContinues(t *testing.T) {
	p := newParking(t)
	result := p.submit(parkDefinition(`
  - { id: pause, use: core.wait@1, with: { until: "2020-01-01T00:00:00Z" } }
  - { id: notify, use: component.mail.send@1, with: { to: after } }`), "run_past")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"after"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestASignalConsumesTheOldestOfItsNameOrParksTheRun(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.approve.payload.by}}" } }`)

	result := p.submit(def, "run_signal")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepWaiting, "notify": hatua.StepPending})
	if schedule, park, _ := p.stored("run_signal"); schedule != ScheduleParked || park != (Park{Signal: "approval"}) {
		t.Fatalf("stored = %s %+v, want parked on the signal approval", schedule, park)
	}

	p.deliver("run_signal", "s1", "other", map[string]any{"by": "nobody"})
	result = p.resume("run_signal")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepWaiting})

	p.deliver("run_signal", "s2", "approval", map[string]any{"by": "Grace"})
	p.deliver("run_signal", "s3", "approval", map[string]any{"by": "Linus"})
	result = p.resume("run_signal")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"Grace"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v: the oldest approval is consumed", got, want)
	}
	for _, step := range result.Execution.Steps {
		if step.ID == "approve" {
			if got, ok := step.Output.(map[string]any); !ok || got["payload"].(map[string]any)["by"] != "Grace" {
				t.Errorf("approve output = %#v, want the payload of s2", step.Output)
			}
		}
	}
}

func TestASignalAlreadyInTheInboxIsConsumedWithoutParking(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: first, use: core.signal@1, with: { name: go } }
  - { id: second, use: core.signal@1, with: { name: go } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.second.payload.n}}" } }`)

	result := p.submit(def, "run_queued")
	wantWaiting(t, result, map[string]hatua.StepStatus{"first": hatua.StepWaiting})
	p.deliver("run_queued", "g1", "go", map[string]any{"n": "one"})
	p.deliver("run_queued", "g2", "go", map[string]any{"n": "two"})
	p.deliver("run_queued", "k1", "keep", nil)

	result = p.resume("run_queued")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"two"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestASignalsPayloadIsReadByAStepAfterALaterPark(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval } }
  - { id: pause, use: core.wait@1, with: { for: 1000 } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.approve.payload.by}}" } }`)

	p.submit(def, "run_payload")
	p.deliver("run_payload", "a1", "approval", map[string]any{"by": "Grace"})
	wantWaiting(t, p.resume("run_payload"), map[string]hatua.StepStatus{"approve": hatua.StepSucceeded, "pause": hatua.StepWaiting})
	p.clock.advance(time.Second)
	if result := p.resume("run_payload"); result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"Grace"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestASignalLeavesTheInboxEntriesItDidNotConsume(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval } }
  - { id: pause, use: core.wait@1, with: { for: 1000 } }`)

	p.submit(def, "run_inbox")
	p.deliver("run_inbox", "a1", "approval", nil)
	p.deliver("run_inbox", "a2", "approval", nil)
	p.deliver("run_inbox", "o1", "other", nil)
	result := p.resume("run_inbox")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepSucceeded, "pause": hatua.StepWaiting})
	_, _, inbox := p.stored("run_inbox")
	var ids []string
	for _, entry := range inbox {
		ids = append(ids, entry.ID)
	}
	if want := []string{"a2", "o1"}; !slices.Equal(ids, want) {
		t.Fatalf("inbox = %v, want %v: the commit of the signal's success consumes exactly the one it read", ids, want)
	}
	if got := result.Execution.Steps[0].Output; got == nil || got.(map[string]any)["payload"] == nil {
		t.Errorf("approve output = %#v, want an empty payload object", got)
	}
}

func TestASignalWhoseTimeoutPassesFailsTheRunWithSignalTimeout(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 1000 } }
  - { id: notify, use: component.mail.send@1, with: { to: after } }`)

	result := p.submit(def, "run_timeout")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepWaiting})
	deadline := p.clock.Now().Add(time.Second)
	if _, park, _ := p.stored("run_timeout"); park != (Park{Wake: deadline, Signal: "approval"}) {
		t.Fatalf("park = %+v, want the signal approval with the deadline %s", park, deadline)
	}

	p.clock.advance(2 * time.Second)
	result = p.resume("run_timeout")
	if result.Status != StatusFailed || result.FailedStep != "approve" {
		t.Fatalf("result = %s, failed step %q (%v); want failed at approve", result.Status, result.FailedStep, result.Err)
	}
	var timeout *SignalTimeoutError
	if !errors.As(result.Err, &timeout) || timeout.Signal != "approval" {
		t.Fatalf("err = %v, want a *SignalTimeoutError naming approval", result.Err)
	}
	if got := result.Execution.Error; got == nil || got.Code != ErrorTypeSignalTimeout {
		t.Fatalf("record error = %+v, want code %s", got, ErrorTypeSignalTimeout)
	}
	if got := statusOf(t, result.Execution.Steps, "approve"); got != hatua.StepFailed {
		t.Errorf("approve = %s, want failed", got)
	}
	if got := p.sent(); len(got) != 0 {
		t.Errorf("mails = %v, want none", got)
	}
	if schedule, _, _ := p.stored("run_timeout"); schedule != ScheduleFailed {
		t.Errorf("schedule = %s, want failed", schedule)
	}

	// Resuming the failed run waits afresh, for the whole of the timeout.
	wantWaiting(t, p.resume("run_timeout"), map[string]hatua.StepStatus{"approve": hatua.StepWaiting})
	deadline = p.clock.Now().Add(time.Second)
	if _, park, _ := p.stored("run_timeout"); park != (Park{Wake: deadline, Signal: "approval"}) {
		t.Errorf("park after resuming the failed run = %+v, want the deadline %s", park, deadline)
	}
}

func TestACaughtSignalTimeoutRunsTheTrysHandler(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    steps:
      - { id: approve, use: core.signal@1, with: { name: approval, timeout: 1000 } }
    handler:
      - { id: warn, use: component.mail.send@1, with: { to: "{{steps.guard.error.type}}|{{steps.guard.error.step}}" } }`)

	result := p.submit(def, "run_caught")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "approve": hatua.StepWaiting, "warn": hatua.StepPending})
	p.clock.advance(time.Second)
	result = p.resume("run_caught")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"signal_timeout|approve"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestASignalWinsOverADeadlineReachedAtTheSameResume(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 1000 } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.approve.payload.by}}" } }`)

	p.submit(def, "run_race")
	p.clock.advance(time.Hour)
	p.deliver("run_race", "a1", "approval", map[string]any{"by": "Grace"})
	result := p.resume("run_race")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"Grace"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAParkIsNotCaughtByATryAndItsBodyCarriesOnAfterTheResume(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    with: { attempts: 3 }
    steps:
      - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
      - { id: approve, use: core.signal@1, with: { name: approval } }
      - { id: body, use: component.mail.send@1, with: { to: body } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handled } }`)

	result := p.submit(def, "run_try")
	wantWaiting(t, result, map[string]hatua.StepStatus{
		"guard": hatua.StepWaiting, "lookup": hatua.StepSucceeded, "approve": hatua.StepWaiting,
		"body": hatua.StepPending, "handled": hatua.StepPending,
	})
	p.deliver("run_try", "a1", "approval", nil)
	result = p.resume("run_try")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"body"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v: the park is neither retried nor handled", got, want)
	}
	if got, want := p.lookups(), []string{"Ada"}; !slices.Equal(got, want) {
		t.Errorf("lookups = %v, want %v", got, want)
	}
}

func TestAParkInATrysRetriedBodyCarriesOnAtItsAttemptAndReachesTheHandler(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - { id: pause, use: core.wait@1, with: { for: 1000 } }
      - { id: boom, use: core.fail@1, with: { message: broke } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handled } }`)

	result := p.submit(def, "run_attempts")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "pause": hatua.StepWaiting})
	p.clock.advance(time.Second)
	result = p.resume("run_attempts")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "pause": hatua.StepWaiting})
	p.clock.advance(time.Second)
	result = p.resume("run_attempts")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"handled"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAParkedTryRunsAgainstTheBudgetItResolvedOnEntry(t *testing.T) {
	p := newParking(t)
	def := `
id: wf_park
name: Park
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: budget, t: number, value: 2 }
steps:
  - id: guard
    use: core.try@1
    with: { attempts: "{{var.budget}}" }
    steps:
      - { id: shrink, use: core.set_var@1, with: { key: budget, value: 1 } }
      - { id: try, use: component.mail.send@1, with: { to: attempt } }
      - { id: pause, use: core.wait@1, with: { for: 1000 } }
      - { id: boom, use: core.fail@1, with: { message: broke } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handled } }
`

	result := p.submit(def, "run_budget")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "pause": hatua.StepWaiting})
	p.clock.advance(time.Second)
	result = p.resume("run_budget")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "pause": hatua.StepWaiting})
	p.clock.advance(time.Second)
	result = p.resume("run_budget")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"attempt", "attempt", "handled"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v: the try keeps the two attempts it resolved", got, want)
	}
}

func TestAParkInATrysHandlerKeepsTheFailureItCaught(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    steps:
      - { id: lookup, use: component.crm.lookup@1, with: { name: Ada } }
      - { id: boom, use: core.fail@1, with: { message: broke } }
    handler:
      - { id: approve, use: core.signal@1, with: { name: approval } }
      - { id: report, use: component.mail.send@1, with: { to: "{{steps.guard.error.message}}" } }`)

	result := p.submit(def, "run_handler")
	wantWaiting(t, result, map[string]hatua.StepStatus{"guard": hatua.StepWaiting, "boom": hatua.StepFailed, "approve": hatua.StepWaiting})
	p.deliver("run_handler", "a1", "approval", nil)
	result = p.resume("run_handler")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"broke"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
	if got, want := p.lookups(), []string{"Ada"}; !slices.Equal(got, want) {
		t.Errorf("lookups = %v, want %v: the body ran again after the park", got, want)
	}
}

func TestAParkInALoopKeepsItsPassCounter(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: each
    use: core.for_each@1
    with: { list: "{{var.items}}" }
    steps:
      - { id: lookup, use: component.crm.lookup@1, with: { name: "{{steps.each.item}}" } }
      - { id: approve, use: core.signal@1, with: { name: next } }
  - { id: notify, use: component.mail.send@1, with: { to: done } }`)

	result := p.submit(def, "run_loop")
	wantWaiting(t, result, map[string]hatua.StepStatus{"each": hatua.StepWaiting, "notify": hatua.StepPending})
	passes := result.Execution.Steps[0].Iterations
	if len(passes) != 1 || passes[0].Status != hatua.StepWaiting || statusOf(t, passes[0].Steps, "approve") != hatua.StepWaiting {
		t.Fatalf("passes = %+v, want one waiting pass parked at approve", passes)
	}

	p.deliver("run_loop", "n1", "next", nil)
	result = p.resume("run_loop")
	wantWaiting(t, result, map[string]hatua.StepStatus{"each": hatua.StepWaiting})
	passes = result.Execution.Steps[0].Iterations
	if len(passes) != 2 || passes[0].Status != hatua.StepSucceeded || passes[1].Status != hatua.StepWaiting || passes[1].Index != 1 {
		t.Fatalf("passes = %+v, want the first succeeded and the second waiting", passes)
	}

	p.deliver("run_loop", "n2", "next", nil)
	result = p.resume("run_loop")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.lookups(), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("lookups = %v, want %v: a pass ran again after the park", got, want)
	}
	if got, want := p.sent(), []string{"done"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAParkInASequentialForkKeepsItsCursorAndTheBranchsVariables(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - id: split
    use: core.fork@1
    concurrent: false
    branches:
      - steps:
          - { id: first, use: component.mail.send@1, with: { to: first } }
      - steps:
          - { id: write, use: core.set_var@1, with: { key: x, value: second } }
          - { id: approve, use: core.signal@1, with: { name: approval } }
          - { id: read, use: component.mail.send@1, with: { to: "{{var.x}}" } }
  - { id: after, use: component.mail.send@1, with: { to: "after {{var.x}}" } }`)

	result := p.submit(def, "run_fork")
	wantWaiting(t, result, map[string]hatua.StepStatus{
		"split": hatua.StepWaiting, "first": hatua.StepSucceeded, "write": hatua.StepSucceeded,
		"approve": hatua.StepWaiting, "read": hatua.StepPending, "after": hatua.StepPending,
	})
	if got := result.Vars["x"]; got != "base" {
		t.Errorf("vars.x while parked = %v, want base: a parked branch merges nothing", got)
	}

	p.deliver("run_fork", "a1", "approval", nil)
	result = p.resume("run_fork")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"first", "second", "after second"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAParkInABlockCallLeavesTheCallInProgress(t *testing.T) {
	p := newParking(t)
	def := blockDefinition(`
  - id: approval
    name: Approval
    params:
      - { k: who, label: Who, t: text }
    outputs:
      - { k: line, label: Line, t: text }
    vars:
      - { key: seen, t: text, value: "{{params.who}}" }
    steps:
      - { id: ask, use: component.mail.send@1, with: { to: "ask {{var.seen}}" } }
      - { id: approve, use: core.signal@1, with: { name: approval } }
      - id: ret
        use: core.return@1
        with: { line: "{{var.seen}} by {{steps.approve.payload.by}}" }`, `
  - id: call
    use: block.approval
    with: { who: "{{triggers.start.name}}" }
  - { id: after, use: component.mail.send@1, with: { to: "{{steps.call.line}}" } }`)

	result := p.submit(def, "run_block")
	wantWaiting(t, result, map[string]hatua.StepStatus{"call": hatua.StepWaiting, "after": hatua.StepPending})
	p.deliver("run_block", "a1", "approval", map[string]any{"by": "Grace"})
	result = p.resume("run_block")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	if got, want := p.sent(), []string{"ask Ada", "Ada by Grace"}; !slices.Equal(got, want) {
		t.Errorf("mails = %v, want %v", got, want)
	}
}

func TestAWaitAndSignalRecordTheInputTheyResolvedAtTheFirstWait(t *testing.T) {
	p := newParking(t)
	def := parkDefinition(`
  - { id: approve, use: core.signal@1, with: { name: approval, timeout: 60000 } }
  - { id: pause, use: core.wait@1, with: { for: 1000 } }`)
	want := map[string]map[string]any{
		"approve": {"name": "approval", "timeout": float64(60000)},
		"pause":   {"for": float64(1000)},
	}
	check := func(result Result, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if got := stepRun(t, result.Execution.Steps, id).ResolvedInput; !reflect.DeepEqual(got, any(want[id])) {
				t.Errorf("%s resolved_input = %#v, want %#v", id, got, want[id])
			}
		}
	}

	result := p.submit(def, "run_input")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepWaiting})
	check(result, "approve")

	p.deliver("run_input", "s1", "approval", nil)
	result = p.resume("run_input")
	wantWaiting(t, result, map[string]hatua.StepStatus{"approve": hatua.StepSucceeded, "pause": hatua.StepWaiting})
	check(result, "approve", "pause")

	p.clock.advance(time.Second)
	result = p.resume("run_input")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	check(result, "approve", "pause")
}

func TestAWaitOrSignalWhoseFieldIsUnusableFailsTheStep(t *testing.T) {
	const missing = "{{triggers.start.missing}}"
	for _, tc := range []struct {
		name, use, with, want string
	}{
		{"a for that does not resolve", "core.wait@1", `for: "` + missing + `"`, "for"},
		{"a for of zero", "core.wait@1", `for: "{{0}}"`, "for is number, not a number of milliseconds above zero"},
		{"an until that is no instant", "core.wait@1", `until: "{{triggers.start.name}}"`, `until "Ada" is not a date and time with an offset`},
		{"a name that does not resolve", "core.signal@1", `name: "` + missing + `"`, "name"},
		{"an empty name", "core.signal@1", `name: "{{''}}"`, "the signal name is empty"},
		{"a timeout of zero", "core.signal@1", `name: approval, timeout: "{{0}}"`, "timeout is number, not a number of milliseconds above zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newParking(t)
			result := p.submit(parkDefinition(`
  - { id: hold, use: `+tc.use+`, with: { `+tc.with+` } }`), "run_unusable")
			if result.Status != StatusFailed || result.FailedStep != "hold" {
				t.Fatalf("result = %s at %q (%v), want failed at hold", result.Status, result.FailedStep, result.Err)
			}
			if tc.want == "for" || tc.want == "name" {
				var templateErr *TemplateError
				if !errors.As(result.Err, &templateErr) || templateErr.Field != tc.want {
					t.Fatalf("err = %v, want a *TemplateError naming %s", result.Err, tc.want)
				}
			} else if !strings.Contains(result.Err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to say %q", result.Err, tc.want)
			}
		})
	}
}

func TestAWakeTimeTakesAnUntilHoldingAnInstantAsItIs(t *testing.T) {
	now := newParkClock().Now()
	want := now.Add(time.Hour)
	if got, err := wakeTime(map[string]any{"until": want}, now); err != nil || !got.Equal(want) {
		t.Fatalf("wakeTime = %s, %v; want %s", got, err, want)
	}
}

func TestAnInboxThatCannotBeReadLosesTheSessionOrRefusesTheResume(t *testing.T) {
	broken := errors.New("the inbox is unreadable")
	store := &faultyStore{Store: NewMemoryStore(), inboxErr: broken}
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	def := loadDefinition(t, parkDefinition(signalPark))

	result, err := engine.walkRun(context.Background(), def, runInput("run_lost"))
	if !errors.Is(err, ErrSessionLost) || !errors.Is(err, broken) || result.FailedStep != "approve" {
		t.Fatalf("run = %s at %q, %v; want a lost Session at approve wrapping the Store's error", result.Status, result.FailedStep, err)
	}

	store.inboxErr = nil
	if result, err := engine.walkRun(context.Background(), def, runInput("run_parked")); err != nil || result.Status != StatusWaiting {
		t.Fatalf("run = %s, %v; want waiting", result.Status, err)
	}
	store.inboxErr = broken
	if result, err := engine.resume(context.Background(), "run_parked", true, nil); !errors.Is(err, broken) || result.Status != "" {
		t.Fatalf("resume = %s, %v; want it refused with the Store's error", result.Status, err)
	}
}

func TestAWaitCountsAFractionOfAMillisecondUpToNanosecondPrecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		with string
		want time.Duration
	}{
		{"half a millisecond", "for: 0.5", 500 * time.Microsecond},
		{"a millisecond and a half", "for: 1.5", 1500 * time.Microsecond},
		{"a fraction of a nanosecond", "for: 0.0000001", time.Nanosecond},
		{"a signal's half-millisecond timeout", "timeout: 0.5", 500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newParking(t)
			use, name := "core.wait@1", ""
			if strings.HasPrefix(tc.with, "timeout") {
				use, name = "core.signal@1", "name: approval, "
			}
			result := p.submit(parkDefinition(`
  - { id: hold, use: `+use+`, with: { `+name+tc.with+` } }`), "run_fraction")
			wantWaiting(t, result, map[string]hatua.StepStatus{"hold": hatua.StepWaiting})
			if _, park, _ := p.stored("run_fraction"); !park.Wake.Equal(p.clock.Now().Add(tc.want)) {
				t.Fatalf("wake = %s, want %s after the clock", park.Wake, tc.want)
			}
		})
	}
}

// blockedInboxSession is a Session whose Inbox blocks until its context is done.
type blockedInboxSession struct {
	Session
	reads int
}

func (s *blockedInboxSession) Inbox(ctx context.Context) ([]SignalEntry, error) {
	s.reads++
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDueScheduleReadsNoInboxForAPassedWakeTimeAndBoundsTheReadOtherwise(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e := &engine{wakeClock: func() time.Time { return now }, sessionTTL: 20 * time.Millisecond}
	session := &blockedInboxSession{}

	timed := RunState{Waits: map[Path]WaitState{"wait": {Wake: now}}}
	if due, err := e.dueSchedule(context.Background(), session, timed, ScheduleParked); err != nil || !due {
		t.Fatalf("a passed wake time: due = %v, err = %v; want due", due, err)
	}
	if session.reads != 0 {
		t.Errorf("Inbox read %d times for a passed wake time, want none", session.reads)
	}

	signalOnly := RunState{Waits: map[Path]WaitState{"signal": {Signal: "go"}}}
	if due, err := e.dueSchedule(context.Background(), session, signalOnly, ScheduleParked); err == nil || due || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a signal-only park with a blocked Inbox: due = %v, err = %v; want a deadline error", due, err)
	}
}

func TestTheRunStateKeepsTheInputOfAParkedTryWaitAndSignal(t *testing.T) {
	store := NewMemoryStore()
	clock := newParkClock()
	reg := NewRegistry()
	rec := &recorder{}
	for verb, h := range standardHandlers(rec) {
		if err := reg.Register(verb, h); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	runner, err := NewRunner(reg, loadEngineManifests(t), store,
		WithRunContext(engineContextKeys), WithSessionTTL(testTTL), WithSealer(newSecretsSealer(t)),
		WithSchedulerClock(clock.clock()),
		WithErrorHook(func(runID string, err error) { t.Errorf("error hook: run %q: %v", runID, err) }))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	serve(t, runner)
	p := &parking{t: t, runner: runner, store: store, clock: clock, rec: rec}
	def := parkDefinition(`
  - id: guard
    use: core.try@1
    with: { attempts: 2 }
    steps:
      - { id: approve, use: core.signal@1, with: { name: approval } }
      - { id: pause, use: core.wait@1, with: { for: 1000 } }
    handler:
      - { id: handled, use: component.mail.send@1, with: { to: handled } }`)
	want := map[string]map[string]any{
		"guard":   {"attempts": float64(2)},
		"approve": {"name": "approval"},
		"pause":   {"for": float64(1000)},
	}
	stored := func() RunState {
		store.mu.Lock()
		defer store.mu.Unlock()
		state := *store.runs["run_secret"].state
		return state
	}

	wantWaiting(t, p.submit(def, "run_secret"), map[string]hatua.StepStatus{"approve": hatua.StepWaiting})
	state := stored()
	if got := state.Tries["guard"].Input; !reflect.DeepEqual(got, want["guard"]) {
		t.Errorf("stored try input = %#v, want %#v", got, want["guard"])
	}
	if got := state.Tries["guard"].BackoffMS; got != 0 {
		t.Errorf("stored try backoff = %v, want 0: the try names none", got)
	}
	if got := state.Waits["guard.approve"].Input; !reflect.DeepEqual(got, want["approve"]) {
		t.Errorf("stored signal input = %#v, want %#v", got, want["approve"])
	}

	p.deliver("run_secret", "s1", "approval", nil)
	wantWaiting(t, p.resume("run_secret"), map[string]hatua.StepStatus{"approve": hatua.StepSucceeded, "pause": hatua.StepWaiting})
	if got, ok := stored().Waits["guard.approve"]; ok {
		t.Errorf("stored wait of the succeeded signal = %#v, want none", got)
	}
	if got := stored().Waits["guard.pause"].Input; !reflect.DeepEqual(got, want["pause"]) {
		t.Errorf("stored wait input = %#v, want %#v", got, want["pause"])
	}

	clock.advance(time.Second)
	result := p.resume("run_secret")
	if result.Status != StatusSucceeded {
		t.Fatalf("result = %s (%v), want succeeded", result.Status, result.Err)
	}
	for id, input := range want {
		if got := stepRun(t, result.Execution.Steps, id).ResolvedInput; !reflect.DeepEqual(got, any(input)) {
			t.Errorf("%s resolved_input = %#v, want %#v", id, got, input)
		}
	}
}

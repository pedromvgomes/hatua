package runner

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
)

// lostAckStore is a MemoryStore whose first Deliver keeps the Signal and then
// fails with lost, the way a Store call whose write lands after its caller's
// deadline has passed does.
type lostAckStore struct {
	*MemoryStore
	lost error

	mu        sync.Mutex
	delivered []SignalEntry
}

func (s *lostAckStore) Deliver(ctx context.Context, runID string, signal SignalEntry) error {
	if err := s.MemoryStore.Deliver(ctx, runID, signal); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delivered = append(s.delivered, signal)
	if len(s.delivered) == 1 {
		return s.lost
	}
	return nil
}

// A Host that retries a Signal call which failed after the Store kept it sends
// one Signal, so a run waiting on two `core.signal` steps of that name carries
// on past the first and parks at the second.
func TestASignalRetriedAfterAFailedDeliverIsOneSignal(t *testing.T) {
	store := &lostAckStore{MemoryStore: NewMemoryStore(), lost: context.DeadlineExceeded}
	rec := &recorder{}
	runner := newStoreRunner(t, store, standardHandlers(rec), WithSchedulerClock(newParkClock().clock()))
	def := parkDefinition(`
  - { id: first, use: core.signal@1, with: { name: approval } }
  - { id: notify, use: component.mail.send@1, with: { to: "{{steps.first.payload.by}}" } }
  - { id: second, use: core.signal@1, with: { name: approval } }
  - { id: done, use: component.mail.send@1, with: { to: "{{steps.second.payload.by}}" } }`)

	stop := serve(t, runner)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run_retry")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run_retry", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s (%v), want waiting", result.Status, result.Err)
	}
	// No Serve runs while the Host sends and retries, so the run picks up
	// both attempts' deliveries in one walk.
	stop()

	payload := map[string]any{"by": "Ada"}
	if err := runner.Signal(context.Background(), "run_retry", "approval", payload, WithSignalID("approve-1")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first Signal = %v, want the deadline the store reports", err)
	}
	if err := runner.Signal(context.Background(), "run_retry", "approval", payload, WithSignalID("approve-1")); err != nil {
		t.Fatalf("retried Signal: %v", err)
	}

	serve(t, runner)
	eventually(t, "the run to succeed or park with an empty inbox", func() bool {
		got := storedPark(store.MemoryStore, "run_retry")
		return got.schedule == ScheduleSucceeded || (got.schedule == ScheduleParked && len(got.inbox) == 0)
	})

	store.mu.Lock()
	ids := entryIDs(store.delivered)
	store.mu.Unlock()
	got := storedPark(store.MemoryStore, "run_retry")
	if got.schedule != ScheduleParked || got.park != (Park{Signal: "approval"}) {
		t.Errorf("stored = %s %+v, want parked on the second approval: one Signal was sent, delivered under ids %v", got.schedule, got.park, ids)
	}
	var mails []string
	rec.mu.Lock()
	for _, c := range rec.calls {
		if c.verb == "component.mail.send@1" {
			mails = append(mails, c.fields["to"].(string))
		}
	}
	rec.mu.Unlock()
	if want := []string{"Ada"}; !slices.Equal(mails, want) {
		t.Errorf("mails = %v, want %v: the retry carried the run past the second approval", mails, want)
	}
}

// Two Signal calls that name no id are two Signals.
func TestSignalCallsWithoutAnIDAreSeparateSignals(t *testing.T) {
	store := NewMemoryStore()
	runner := newStoreRunner(t, store, standardHandlers(&recorder{}), WithSchedulerClock(newParkClock().clock()))
	def := parkDefinition(`
  - { id: first, use: core.signal@1, with: { name: approval } }`)

	stop := serve(t, runner)
	if _, err := runner.Submit(context.Background(), loadDefinition(t, def), runInput("run_two")); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result := awaitRun(t, "run_two", runner); result.Status != StatusWaiting {
		t.Fatalf("result = %s (%v), want waiting", result.Status, result.Err)
	}
	stop()

	for range 2 {
		if err := runner.Signal(context.Background(), "run_two", "approval", nil); err != nil {
			t.Fatalf("Signal: %v", err)
		}
	}
	if got := storedPark(store, "run_two"); len(got.inbox) != 2 {
		t.Errorf("inbox = %d entries, want 2", len(got.inbox))
	}
	if err := runner.Signal(context.Background(), "run_two", "approval", nil, WithSignalID("")); !errors.Is(err, ErrNoSignalID) {
		t.Errorf("empty id = %v, want ErrNoSignalID", err)
	}
}

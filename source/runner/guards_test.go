package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGuardClock is a guardClock whose timers fire only when a test says so,
// so no test sleeps.
type fakeGuardClock struct {
	mu     sync.Mutex
	timers []*fakeGuardTimer
}

func (c *fakeGuardClock) AfterFunc(d time.Duration, f func()) guardTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeGuardTimer{d: d, f: f}
	c.timers = append(c.timers, t)
	return t
}

// pending returns the timers that have neither fired nor been stopped.
func (c *fakeGuardClock) pending() []*fakeGuardTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*fakeGuardTimer
	for _, t := range c.timers {
		if !t.stopped.Load() && !t.fired.Load() {
			out = append(out, t)
		}
	}
	return out
}

// only returns the single pending timer.
func (c *fakeGuardClock) only(t *testing.T) *fakeGuardTimer {
	t.Helper()
	p := c.pending()
	if len(p) != 1 {
		t.Fatalf("%d pending timers, want 1", len(p))
	}
	return p[0]
}

type fakeGuardTimer struct {
	d       time.Duration
	f       func()
	stopped atomic.Bool
	fired   atomic.Bool
}

func (t *fakeGuardTimer) Stop() bool { return !t.stopped.Swap(true) && !t.fired.Load() }

// fire runs the timer's function, as time.AfterFunc would after d, unless the
// timer was stopped.
func (t *fakeGuardTimer) fire() {
	if t.stopped.Load() || t.fired.Swap(true) {
		return
	}
	t.f()
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// acquireAsync starts an Acquire and returns the channel its result arrives on.
type acquireResult struct {
	lease Lease[string]
	err   error
}

func acquireAsync(ctx context.Context, g ResourceGuard[string]) <-chan acquireResult {
	out := make(chan acquireResult, 1)
	go func() {
		l, err := g.Acquire(ctx)
		out <- acquireResult{l, err}
	}()
	return out
}

func mustAcquire(t *testing.T, g ResourceGuard[string]) Lease[string] {
	t.Helper()
	l, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	return l
}

func TestSemaphoreGuardRejectsAnInvalidCapacityOrTimeout(t *testing.T) {
	for name, fn := range map[string]func(){
		"zero capacity":     func() { SemaphoreGuard(0, time.Second, "r") },
		"negative capacity": func() { SemaphoreGuard(-1, time.Second, "r") },
		"zero timeout":      func() { SemaphoreGuard(1, 0, "r") },
		"negative timeout":  func() { SemaphoreGuard(1, -time.Second, "r") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			fn()
		})
	}
}

func TestSemaphoreGuardLeaseCarriesTheResourceAndTimeout(t *testing.T) {
	g := newSemaphoreGuard(1, 30*time.Second, "res", &fakeGuardClock{})
	l := mustAcquire(t, g)
	if l.Value() != "res" {
		t.Fatalf("Value = %q", l.Value())
	}
	if l.TTL() != 30*time.Second {
		t.Fatalf("TTL = %v", l.TTL())
	}
	if l.Lost() == nil {
		t.Fatal("Lost is nil")
	}
}

func TestSemaphoreGuardHonoursItsCapacityUnderConcurrentAcquirers(t *testing.T) {
	const capacity, workers = 3, 24
	g := newSemaphoreGuard(capacity, time.Minute, "r", &fakeGuardClock{})

	var inside, peak atomic.Int32
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := g.Acquire(context.Background())
			if err != nil {
				t.Errorf("Acquire: %v", err)
				return
			}
			n := inside.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			inside.Add(-1)
			_ = l.Release(context.Background())
		}()
	}
	wg.Wait()
	if got := peak.Load(); got > capacity {
		t.Fatalf("peak holders = %d, want at most %d", got, capacity)
	}
}

func TestSemaphoreGuardBlockedAcquireIsAdmittedByARelease(t *testing.T) {
	g := newSemaphoreGuard(1, time.Minute, "r", &fakeGuardClock{})
	first := mustAcquire(t, g)

	res := acquireAsync(context.Background(), g)
	select {
	case <-res:
		t.Fatal("Acquire returned while the slot was held")
	case <-time.After(20 * time.Millisecond):
	}

	if err := first.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if r := <-res; r.err != nil {
		t.Fatalf("Acquire: %v", r.err)
	}
}

func TestSemaphoreGuardBlockedAcquireEndsWithItsContext(t *testing.T) {
	g := newSemaphoreGuard(1, time.Minute, "r", &fakeGuardClock{})
	mustAcquire(t, g)

	ctx, cancel := context.WithCancel(context.Background())
	res := acquireAsync(ctx, g)
	cancel()
	if r := <-res; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("Acquire error = %v, want context.Canceled", r.err)
	}
}

func TestSemaphoreGuardRefusesAnEndedContextEvenWithAFreeSlot(t *testing.T) {
	g := newSemaphoreGuard(1, time.Minute, "r", &fakeGuardClock{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire error = %v, want context.Canceled", err)
	}
	mustAcquire(t, g)
}

func TestSemaphoreGuardExpiryClosesLostAndFreesTheSlot(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, 10*time.Second, "r", clock)
	l := mustAcquire(t, g)

	timer := clock.only(t)
	if timer.d != 10*time.Second {
		t.Fatalf("timer d = %v", timer.d)
	}
	res := acquireAsync(context.Background(), g)

	timer.fire()
	if !isClosed(l.Lost()) {
		t.Fatal("Lost is open after expiry")
	}
	if r := <-res; r.err != nil {
		t.Fatalf("Acquire after expiry: %v", r.err)
	}
	if err := l.Renew(context.Background()); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Renew after expiry = %v, want ErrLeaseLost", err)
	}
}

func TestSemaphoreGuardReleaseAfterExpiryFreesNothingMore(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, time.Second, "r", clock)
	expired := mustAcquire(t, g)
	clock.only(t).fire()

	// The expired Lease's slot went to a new holder; releasing the old Lease
	// must not take it back.
	holder := mustAcquire(t, g)
	if err := expired.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	res := acquireAsync(context.Background(), g)
	select {
	case <-res:
		t.Fatal("stale Release freed the new holder's slot")
	case <-time.After(20 * time.Millisecond):
	}
	_ = holder.Release(context.Background())
	if r := <-res; r.err != nil {
		t.Fatalf("Acquire: %v", r.err)
	}
}

func TestSemaphoreGuardRenewExtendsTheExpiry(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, 10*time.Second, "r", clock)
	l := mustAcquire(t, g)
	original := clock.only(t)

	if err := l.Renew(context.Background()); err != nil {
		t.Fatalf("Renew: %v", err)
	}
	original.fire()
	if isClosed(l.Lost()) {
		t.Fatal("the replaced timer expired the Lease")
	}

	renewed := clock.only(t)
	if renewed == original || renewed.d != 10*time.Second {
		t.Fatalf("Renew did not arm a fresh full-length timer")
	}
	renewed.fire()
	if !isClosed(l.Lost()) {
		t.Fatal("renewed Lease did not expire")
	}
}

func TestSemaphoreGuardStaleExpiryCallbackDoesNotOutliveARenew(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, time.Second, "r", clock)
	l := mustAcquire(t, g)
	stale := clock.only(t)

	// The callback was already scheduled when the Renew arrived: call it
	// directly, bypassing Stop.
	if err := l.Renew(context.Background()); err != nil {
		t.Fatalf("Renew: %v", err)
	}
	stale.f()
	if isClosed(l.Lost()) {
		t.Fatal("stale callback expired a renewed Lease")
	}
}

func TestSemaphoreGuardDoubleReleaseFreesTheSlotOnce(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, time.Minute, "r", clock)
	l := mustAcquire(t, g)

	for range 2 {
		if err := l.Release(context.Background()); err != nil {
			t.Fatalf("Release: %v", err)
		}
	}
	if isClosed(l.Lost()) {
		t.Fatal("Release closed Lost")
	}
	if n := len(clock.pending()); n != 0 {
		t.Fatalf("%d timers pending after Release", n)
	}
	if err := l.Renew(context.Background()); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Renew after Release = %v, want ErrLeaseLost", err)
	}

	// One slot free, not two.
	mustAcquire(t, g)
	res := acquireAsync(context.Background(), g)
	select {
	case <-res:
		t.Fatal("double Release freed a second slot")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestPassThroughGuardHasNoCapAndNeverLosesALease(t *testing.T) {
	g := PassThroughGuard("res")
	var leases []Lease[string]
	for range 100 {
		leases = append(leases, mustAcquire(t, g))
	}
	for _, l := range leases {
		if l.Value() != "res" {
			t.Fatalf("Value = %q", l.Value())
		}
		if l.TTL() != 0 {
			t.Fatalf("TTL = %v, want 0", l.TTL())
		}
		if l.Lost() != nil {
			t.Fatal("Lost is not nil")
		}
		if err := l.Renew(context.Background()); err != nil {
			t.Fatalf("Renew: %v", err)
		}
		if err := l.Release(context.Background()); err != nil {
			t.Fatalf("Release: %v", err)
		}
	}
}

func TestPassThroughGuardRefusesAnEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PassThroughGuard("r").Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire error = %v, want context.Canceled", err)
	}
}

func TestUseDeliversTheValueOfEachGuard(t *testing.T) {
	tests := map[string]ResourceGuard[string]{
		"semaphore":    newSemaphoreGuard(2, time.Minute, "res", &fakeGuardClock{}),
		"pass-through": PassThroughGuard("res"),
	}
	for name, guard := range tests {
		t.Run(name, func(t *testing.T) {
			r := NewResources()
			if err := Register(r, testResource, guard); err != nil {
				t.Fatalf("Register: %v", err)
			}
			ctx := withResourcesContext(context.Background(), r)

			var got string
			err := Use(ctx, testResource, func(_ context.Context, v string) error {
				got = v
				return nil
			})
			if err != nil || got != "res" {
				t.Fatalf("Use = %v, value %q", err, got)
			}
		})
	}
}

func TestUseFreesASemaphoreSlotWhenItsFunctionReturns(t *testing.T) {
	r := NewResources()
	if err := Register(r, testResource, ResourceGuard[string](SemaphoreGuard(1, time.Minute, "res"))); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := withResourcesContext(context.Background(), r)

	for range 3 {
		ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := Use(ctx2, testResource, func(context.Context, string) error { return nil })
		cancel()
		if err != nil {
			t.Fatalf("Use: %v", err)
		}
	}
}

func TestUseCancelsItsFunctionWhenASemaphoreLeaseExpires(t *testing.T) {
	clock := &fakeGuardClock{}
	r := NewResources()
	if err := Register(r, testResource, ResourceGuard[string](newSemaphoreGuard(1, time.Minute, "res", clock))); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := withResourcesContext(context.Background(), r)

	err := Use(ctx, testResource, func(fnCtx context.Context, _ string) error {
		clock.only(t).fire()
		<-fnCtx.Done()
		return context.Cause(fnCtx)
	})
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Use = %v, want ErrLeaseLost", err)
	}
}

func TestSemaphoreGuardRenewStopsTheTimerItReplaces(t *testing.T) {
	clock := &fakeGuardClock{}
	g := newSemaphoreGuard(1, 10*time.Second, "r", clock)
	l := mustAcquire(t, g)
	original := clock.only(t)

	if err := l.Renew(context.Background()); err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if !original.stopped.Load() {
		t.Error("the replaced expiry timer is still running")
	}
	if renewed := clock.only(t); renewed == original {
		t.Error("Renew armed no new timer")
	}
}

func TestSemaphoreGuardAcquireWaitingForASlotEndsWithItsContext(t *testing.T) {
	g := newSemaphoreGuard(1, time.Minute, "r", &fakeGuardClock{})
	mustAcquire(t, g)

	// waitingContext is live when Acquire first checks it and done once it
	// waits, so Acquire is refused while waiting for the held slot.
	ctx := &waitingContext{Context: context.Background(), done: make(chan struct{})}
	close(ctx.done)
	if _, err := g.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire error = %v, want context.Canceled", err)
	}
}

// waitingContext reports no error on its first Err call and context.Canceled
// on every later one, its Done channel already closed: a context that ends
// between a caller's first check of it and its wait on Done.
type waitingContext struct {
	context.Context
	done  chan struct{}
	calls atomic.Int32
}

func (c *waitingContext) Done() <-chan struct{} { return c.done }

func (c *waitingContext) Err() error {
	if c.calls.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

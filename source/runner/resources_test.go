package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A ResourceKey carries its value's type, so a Use or Register that disagrees
// with the key about it is a compile error, not a test failure:
//
//	var key = NewResourceKey[string]("name")
//	Use(ctx, key, func(ctx context.Context, v int) error { … }) // does not compile

// tickerClock is a resourceClock whose tickers tick only when a test sends on
// them, so no test sleeps.
type tickerClock struct {
	mu      sync.Mutex
	tickers []*manualTicker
}

func (c *tickerClock) NewTicker(d time.Duration) resourceTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTicker{interval: d, ticks: make(chan time.Time)}
	c.tickers = append(c.tickers, t)
	return t
}

// ticker returns the only ticker the clock has made.
func (c *tickerClock) ticker(t *testing.T) *manualTicker {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tickers) != 1 {
		t.Fatalf("clock made %d tickers, want 1", len(c.tickers))
	}
	return c.tickers[0]
}

// manualTicker delivers a tick only when tick is called. Its channel is
// unbuffered, so a tick is delivered only to a keepalive that is receiving.
type manualTicker struct {
	interval time.Duration
	ticks    chan time.Time
	stopped  atomic.Bool
}

func (t *manualTicker) C() <-chan time.Time { return t.ticks }
func (t *manualTicker) Stop()               { t.stopped.Store(true) }

// tick delivers one tick, blocking until the keepalive receives it.
func (t *manualTicker) tick() { t.ticks <- time.Time{} }

// testLease is a Lease that records its Renew and Release calls.
type testLease struct {
	value string
	ttl   time.Duration
	lost  chan struct{}

	// renew is what Renew does; nil means it succeeds.
	renew func(ctx context.Context) error
	// renewed receives once per Renew call, after it returns.
	renewed    chan struct{}
	renewCount atomic.Int32

	releaseErr   error
	releaseCount atomic.Int32
}

func newTestLease(ttl time.Duration) *testLease {
	return &testLease{value: "client", ttl: ttl, lost: make(chan struct{}), renewed: make(chan struct{}, 16)}
}

func (l *testLease) Value() string      { return l.value }
func (l *testLease) TTL() time.Duration { return l.ttl }
func (l *testLease) Renew(ctx context.Context) error {
	var err error
	if l.renew != nil {
		err = l.renew(ctx)
	}
	l.renewCount.Add(1)
	l.renewed <- struct{}{}
	return err
}
func (l *testLease) Release(context.Context) error {
	l.releaseCount.Add(1)
	return l.releaseErr
}
func (l *testLease) Lost() <-chan struct{} { return l.lost }

// testGuard hands out one lease, or refuses with err.
type testGuard struct {
	lease *testLease
	err   error
}

func (g *testGuard) Acquire(context.Context) (Lease[string], error) {
	if g.err != nil {
		return nil, g.err
	}
	return g.lease, nil
}

var testResource = NewResourceKey[string]("client")

// resourcesContext returns a context carrying Resources with lease registered
// under testResource, and the clock its keepalive ticks on.
func resourcesContext(t *testing.T, guard *testGuard) (context.Context, *tickerClock) {
	t.Helper()
	clock := &tickerClock{}
	r := NewResources(withResourceClock(clock))
	if err := Register(r, testResource, ResourceGuard[string](guard)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return withResourcesContext(context.Background(), r), clock
}

func TestUseCallsTheFunctionWithTheLeasesValueAndReleasesIt(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, _ := resourcesContext(t, &testGuard{lease: lease})

	var got string
	err := Use(ctx, testResource, func(_ context.Context, v string) error {
		got = v
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if got != "client" {
		t.Errorf("value = %q, want %q", got, "client")
	}
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
}

func TestUseReleasesTheLeaseWhenTheFunctionFails(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, _ := resourcesContext(t, &testGuard{lease: lease})
	boom := errors.New("boom")

	err := Use(ctx, testResource, func(context.Context, string) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("Use = %v, want %v", err, boom)
	}
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
}

func TestUseReleasesTheLeaseWhenTheFunctionPanicsAndRepanics(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the function's panic", r)
			}
		}()
		_ = Use(ctx, testResource, func(context.Context, string) error { panic("boom") })
		t.Error("Use returned instead of panicking")
	}()
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
	if !clock.ticker(t).stopped.Load() {
		t.Error("keepalive ticker was not stopped")
	}
}

func TestUseJoinsAReleaseFailureWithTheFunctionsError(t *testing.T) {
	lease := newTestLease(time.Minute)
	lease.releaseErr = errors.New("release failed")
	ctx, _ := resourcesContext(t, &testGuard{lease: lease})
	boom := errors.New("boom")

	err := Use(ctx, testResource, func(context.Context, string) error { return boom })
	if !errors.Is(err, boom) || !errors.Is(err, lease.releaseErr) {
		t.Fatalf("Use = %v, want both the function's and Release's errors", err)
	}
}

func TestUseReleasesOnAContextTheRunsCancellationDoesNotReach(t *testing.T) {
	lease := newTestLease(time.Minute)
	base, _ := resourcesContext(t, &testGuard{lease: lease})
	ctx, cancel := context.WithCancel(base)

	err := Use(ctx, testResource, func(context.Context, string) error {
		cancel()
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
}

func TestUseCancelsTheFunctionsContextWhenTheLeaseIsLost(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, _ := resourcesContext(t, &testGuard{lease: lease})

	var cause error
	err := Use(ctx, testResource, func(ctx context.Context, _ string) error {
		close(lease.lost)
		<-ctx.Done()
		cause = context.Cause(ctx)
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Use = %v, want the function's context.Canceled", err)
	}
	var lostErr *LeaseLostError
	if !errors.As(cause, &lostErr) || !errors.Is(cause, ErrLeaseLost) {
		t.Fatalf("cause = %v, want a *LeaseLostError", cause)
	}
	if lostErr.Resource != "client" || lostErr.Err != nil {
		t.Errorf("cause = %+v, want resource %q and no Renew error", lostErr, "client")
	}
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
}

func TestUseRenewsTheLeaseOnEachTickAtAThirdOfItsTTL(t *testing.T) {
	lease := newTestLease(30 * time.Second)
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	err := Use(ctx, testResource, func(ctx context.Context, _ string) error {
		ticker := clock.ticker(t)
		if ticker.interval != 10*time.Second {
			t.Errorf("keepalive interval = %v, want %v", ticker.interval, 10*time.Second)
		}
		for range 3 {
			ticker.tick()
			<-lease.renewed
		}
		return ctx.Err()
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if n := lease.renewCount.Load(); n != 3 {
		t.Errorf("Renew called %d times, want 3", n)
	}
}

func TestUseKeepsRenewingTheLeaseAfterACancelUntilTheFunctionReturns(t *testing.T) {
	lease := newTestLease(time.Minute)
	base, clock := resourcesContext(t, &testGuard{lease: lease})
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	const ticks = 3

	// fn ignores its context and keeps the resource a while past the cancel.
	// Without a renewal on each tick, a guard's Lease expires while fn still
	// holds the resource.
	err := Use(ctx, testResource, func(context.Context, string) error {
		cancel()
		ticker := clock.ticker(t)
		for i := range ticks {
			select {
			case ticker.ticks <- time.Time{}:
			case <-time.After(5 * time.Second):
				t.Errorf("tick %d: the keepalive stopped once the caller cancelled", i+1)
				return nil
			}
			<-lease.renewed
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if n := lease.renewCount.Load(); n != ticks {
		t.Errorf("Renew called %d times, want %d: one per tick until fn returned", n, ticks)
	}
	select {
	case clock.ticker(t).ticks <- time.Time{}:
		t.Error("keepalive still receives ticks after Use returned")
	default:
	}
}

func TestUseCancelsTheFunctionsContextWhenARenewFails(t *testing.T) {
	lease := newTestLease(time.Minute)
	renewErr := errors.New("lease expired")
	lease.renew = func(context.Context) error { return renewErr }
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	var cause error
	err := Use(ctx, testResource, func(ctx context.Context, _ string) error {
		clock.ticker(t).tick()
		<-ctx.Done()
		cause = context.Cause(ctx)
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	var lostErr *LeaseLostError
	if !errors.As(cause, &lostErr) || !errors.Is(cause, ErrLeaseLost) || !errors.Is(cause, renewErr) {
		t.Fatalf("cause = %v, want a *LeaseLostError carrying the Renew error", cause)
	}
	if n := lease.releaseCount.Load(); n != 1 {
		t.Errorf("Release called %d times, want 1", n)
	}
}

func TestUseStopsTheKeepaliveBeforeItReturns(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	err := Use(ctx, testResource, func(context.Context, string) error {
		clock.ticker(t).tick()
		<-lease.renewed
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	ticker := clock.ticker(t)
	if !ticker.stopped.Load() {
		t.Error("keepalive ticker was not stopped")
	}
	// The tick channel is unbuffered, so a send succeeds only if a keepalive
	// is still receiving on it.
	select {
	case ticker.ticks <- time.Time{}:
		t.Error("keepalive still receives ticks after Use returned")
	default:
	}
	if n := lease.renewCount.Load(); n != 1 {
		t.Errorf("Renew called %d times, want 1", n)
	}
}

func TestUseWaitsForARenewInFlightAndCutsItShort(t *testing.T) {
	lease := newTestLease(time.Minute)
	started := make(chan struct{})
	var finished atomic.Bool
	lease.renew = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		finished.Store(true)
		return ctx.Err()
	}
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	var fnCtx context.Context
	err := Use(ctx, testResource, func(ctx context.Context, _ string) error {
		fnCtx = ctx
		clock.ticker(t).tick()
		<-started
		return nil
	})
	if err != nil {
		t.Fatalf("Use: %v", err)
	}
	if !finished.Load() {
		t.Error("Use returned while a Renew was still running")
	}
	if cause := context.Cause(fnCtx); errors.Is(cause, ErrLeaseLost) {
		t.Errorf("cause = %v: a Renew cut short by Use returning is not a lost lease", cause)
	}
}

func TestUseDoesNotRenewALeaseWithNoTTL(t *testing.T) {
	lease := newTestLease(0)
	ctx, clock := resourcesContext(t, &testGuard{lease: lease})

	if err := Use(ctx, testResource, func(context.Context, string) error { return nil }); err != nil {
		t.Fatalf("Use: %v", err)
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	if len(clock.tickers) != 0 {
		t.Errorf("clock made %d tickers for a lease with no TTL, want 0", len(clock.tickers))
	}
}

func TestUseReportsAnUnregisteredKey(t *testing.T) {
	ctx, _ := resourcesContext(t, &testGuard{lease: newTestLease(time.Minute)})
	other := NewResourceKey[string]("other")

	called := false
	err := Use(ctx, other, func(context.Context, string) error {
		called = true
		return nil
	})
	var notRegistered *ResourceNotRegisteredError
	if !errors.As(err, &notRegistered) || !errors.Is(err, ErrResourceNotRegistered) {
		t.Fatalf("Use = %v, want a *ResourceNotRegisteredError", err)
	}
	if notRegistered.Resource != "other" {
		t.Errorf("Resource = %q, want %q", notRegistered.Resource, "other")
	}
	if called {
		t.Error("the function ran without a lease")
	}
}

func TestUseMatchesAKeyByIdentityNotByName(t *testing.T) {
	ctx, _ := resourcesContext(t, &testGuard{lease: newTestLease(time.Minute)})
	sameName := NewResourceKey[string]("client")

	err := Use(ctx, sameName, func(context.Context, string) error { return nil })
	if !errors.Is(err, ErrResourceNotRegistered) {
		t.Fatalf("Use = %v, want ErrResourceNotRegistered", err)
	}
}

func TestUseReportsAContextWithNoResources(t *testing.T) {
	err := Use(context.Background(), testResource, func(context.Context, string) error { return nil })
	if !errors.Is(err, ErrNoResources) {
		t.Fatalf("Use = %v, want ErrNoResources", err)
	}
}

func TestUseReportsAGuardThatRefusesWithoutCallingTheFunction(t *testing.T) {
	refused := errors.New("refused")
	ctx, _ := resourcesContext(t, &testGuard{err: refused})

	called := false
	err := Use(ctx, testResource, func(context.Context, string) error {
		called = true
		return nil
	})
	if !errors.Is(err, refused) {
		t.Fatalf("Use = %v, want the guard's error", err)
	}
	if called {
		t.Error("the function ran without a lease")
	}
}

func TestRegisterRefusesAKeyOrNameAlreadyRegistered(t *testing.T) {
	r := NewResources()
	guard := ResourceGuard[string](&testGuard{lease: newTestLease(time.Minute)})
	if err := Register(r, testResource, guard); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := Register(r, testResource, guard); !errors.Is(err, ErrResourceRegistered) {
		t.Errorf("Register of the same key = %v, want ErrResourceRegistered", err)
	}
	if err := Register(r, NewResourceKey[string]("client"), guard); !errors.Is(err, ErrResourceRegistered) {
		t.Errorf("Register of the same name = %v, want ErrResourceRegistered", err)
	}
}

func TestRegisterRefusesANilResourcesGuardOrZeroKey(t *testing.T) {
	guard := ResourceGuard[string](&testGuard{lease: newTestLease(time.Minute)})
	if err := Register(nil, testResource, guard); err == nil {
		t.Error("Register on nil Resources succeeded")
	}
	if err := Register(NewResources(), ResourceKey[string]{}, guard); err == nil {
		t.Error("Register of the zero key succeeded")
	}
	if err := Register(NewResources(), testResource, nil); err == nil {
		t.Error("Register of a nil guard succeeded")
	}
}

func TestUseCancelsTheFunctionsContextOnceItReturns(t *testing.T) {
	lease := newTestLease(time.Minute)
	ctx, _ := resourcesContext(t, &testGuard{lease: lease})

	var fnCtx context.Context
	if err := Use(ctx, testResource, func(ctx context.Context, _ string) error {
		fnCtx = ctx
		return nil
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}
	if !errors.Is(fnCtx.Err(), context.Canceled) {
		t.Fatalf("function's context after Use returned = %v, want context.Canceled", fnCtx.Err())
	}
	if cause := context.Cause(fnCtx); errors.Is(cause, ErrLeaseLost) {
		t.Errorf("cause = %v, want no lost lease", cause)
	}
}

func TestUseRenewsALeaseWhoseTTLIsBelowThreeAtItsTTL(t *testing.T) {
	for _, ttl := range []time.Duration{1, 2} {
		lease := newTestLease(ttl)
		ctx, clock := resourcesContext(t, &testGuard{lease: lease})
		if err := Use(ctx, testResource, func(context.Context, string) error { return nil }); err != nil {
			t.Fatalf("Use: %v", err)
		}
		if got := clock.ticker(t).interval; got != ttl {
			t.Errorf("TTL %s: keepalive interval = %s, want %s", ttl, got, ttl)
		}
	}
}

func TestSystemTickerDeliversNoTickOnceStopped(t *testing.T) {
	ticker := systemClock{}.NewTicker(time.Millisecond)
	ticker.Stop()
	select {
	case <-ticker.C():
		t.Fatal("a stopped ticker delivered a tick")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestResourceKeyZeroValueHasNoNameAndReachesNoGuard(t *testing.T) {
	var zero ResourceKey[string]
	if zero.Name() != "" {
		t.Errorf("Name() = %q, want empty", zero.Name())
	}
	ctx, _ := resourcesContext(t, &testGuard{lease: newTestLease(time.Minute)})
	err := Use(ctx, zero, func(context.Context, string) error { return nil })
	var notRegistered *ResourceNotRegisteredError
	if !errors.As(err, &notRegistered) || notRegistered.Resource != "" {
		t.Fatalf("Use with the zero key = %v, want a *ResourceNotRegisteredError naming nothing", err)
	}
	if got, want := err.Error(), `runner: resource "" is not registered`; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestLeaseLostErrorNamesTheResourceAndTheRenewError(t *testing.T) {
	for name, c := range map[string]struct {
		err  *LeaseLostError
		want string
	}{
		"revoked by its guard": {&LeaseLostError{Resource: "client"}, `runner: resource "client": lease lost`},
		"a failed renew":       {&LeaseLostError{Resource: "client", Err: errors.New("expired")}, `runner: resource "client": lease lost: expired`},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
	}
}

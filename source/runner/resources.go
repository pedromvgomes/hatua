package runner

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Errors Register and Use report.
var (
	// ErrResourceNotRegistered reports a Use of a key no Register call gave a
	// guard. It is returned wrapped in a *ResourceNotRegisteredError that
	// names the key.
	ErrResourceNotRegistered = errors.New("runner: resource is not registered")
	// ErrNoResources reports a Use on a context that carries no Resources: the
	// run was started by an Engine given none.
	ErrNoResources = errors.New("runner: no resources are available to the run")
	// ErrResourceRegistered reports a Register of a key, or of a key's name,
	// that already has a guard.
	ErrResourceRegistered = errors.New("runner: resource is already registered")
	// ErrLeaseLost reports a Lease that stopped holding its resource while
	// Use's function ran: its guard reported it lost, or a Renew failed. Every
	// *LeaseLostError matches it with errors.Is.
	ErrLeaseLost = errors.New("runner: resource lease lost")
)

// ResourceKey names one resource a Host registers and nodes reach, and the
// type of its value. A Host declares each key once, as a package-level
// variable, and both Register and every Use refer to that variable:
//
//	var Claude = runner.NewResourceKey[*ClaudeClient]("claude")
//
// A key is matched by identity, not by name: two NewResourceKey calls give two
// keys even under one name. Because T is part of the key's type, a Register or
// Use that disagrees with the key about T does not compile.
//
// The zero ResourceKey names no resource; Register refuses it and Use finds no
// guard for it.
type ResourceKey[T any] struct {
	id *resourceKeyID
}

// resourceKeyID is the identity a ResourceKey is matched by.
type resourceKeyID struct {
	name string
}

// NewResourceKey returns a new key for a resource of type T. name labels the
// resource in errors and must be unique among the keys registered with one
// Resources.
func NewResourceKey[T any](name string) ResourceKey[T] {
	return ResourceKey[T]{id: &resourceKeyID{name: name}}
}

// Name is the name the key was created with, or "" for the zero key.
func (k ResourceKey[T]) Name() string {
	if k.id == nil {
		return ""
	}
	return k.id.name
}

// ResourceGuard mediates every access to one resource. Acquire is the only way
// a node reaches the resource's value, so a node cannot use the resource
// without the guard's consent. Limiting how many holders a resource has at
// once is one policy a guard may apply; a guard may equally apply none.
//
// A guard is safe for concurrent use: every run of an Engine acquires through
// the same guard.
type ResourceGuard[T any] interface {
	// Acquire blocks until the guard admits the caller or ctx ends, and
	// returns the Lease the caller holds the resource under. It returns
	// ctx's error when ctx ends first.
	Acquire(ctx context.Context) (Lease[T], error)
}

// Lease is one holder's admission to a resource, given by
// ResourceGuard.Acquire. It holds the resource until Release, or until it is
// lost: its guard revokes it, or it goes unrenewed past its TTL.
//
// Use calls Renew from its keepalive concurrently with the function reading
// Value, so a Lease's methods are safe for concurrent use.
type Lease[T any] interface {
	// Value is the resource the Lease admits its holder to.
	Value() T
	// TTL is how long the Lease holds its resource without a Renew. Use
	// renews it about every TTL/3. A TTL of zero or less means the Lease
	// never lapses and Use does not renew it.
	TTL() time.Duration
	// Renew extends the Lease by its TTL from now. It returns an error when
	// the Lease is no longer held, and Use treats any error as the Lease
	// lost.
	Renew(ctx context.Context) error
	// Release gives the resource back. Use calls it exactly once, whether
	// or not the Lease was lost; on a lost Lease it frees whatever the
	// guard still keeps for it.
	Release(ctx context.Context) error
	// Lost is closed when the Lease stops holding its resource other than by
	// Release. A nil channel means the guard never revokes the Lease.
	Lost() <-chan struct{}
}

// LeaseLostError is the cause of the cancellation of a Use function's context
// when its Lease is lost, as context.Cause reports it. Resource names the
// key, and Err is the Renew error that lost the Lease, nil when its guard
// reported it lost.
type LeaseLostError struct {
	Resource string
	Err      error
}

// Error names the resource alongside the Renew error.
func (e *LeaseLostError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("runner: resource %q: lease lost", e.Resource)
	}
	return fmt.Sprintf("runner: resource %q: lease lost: %v", e.Resource, e.Err)
}

// Unwrap exposes ErrLeaseLost and the Renew error, so errors.Is matches
// either.
func (e *LeaseLostError) Unwrap() []error {
	if e.Err == nil {
		return []error{ErrLeaseLost}
	}
	return []error{ErrLeaseLost, e.Err}
}

// ResourceNotRegisteredError names the key a Use found no guard for. It
// unwraps to ErrResourceNotRegistered.
type ResourceNotRegisteredError struct {
	Resource string
}

// Error names the key.
func (e *ResourceNotRegisteredError) Error() string {
	return fmt.Sprintf("runner: resource %q is not registered", e.Resource)
}

// Unwrap exposes ErrResourceNotRegistered.
func (e *ResourceNotRegisteredError) Unwrap() error { return ErrResourceNotRegistered }

// Resources is the set of resources a Host makes reachable to nodes, each
// behind the guard Register gave it. It is safe for concurrent use.
type Resources struct {
	clock resourceClock

	mu     sync.RWMutex
	guards map[*resourceKeyID]any
	names  map[string]struct{}
}

// ResourcesOption configures a Resources.
type ResourcesOption func(*Resources)

// withResourceClock makes Use's keepalive tick on clock's tickers. A nil clock
// leaves the system clock in place.
func withResourceClock(clock resourceClock) ResourcesOption {
	return func(r *Resources) {
		if clock != nil {
			r.clock = clock
		}
	}
}

// NewResources returns a Resources with nothing registered.
func NewResources(opts ...ResourcesOption) *Resources {
	r := &Resources{
		clock:  systemClock{},
		guards: map[*resourceKeyID]any{},
		names:  map[string]struct{}{},
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Register puts the resource key names behind guard in r. Every Use of key on
// a run given r acquires through guard.
//
// It returns an error when r or guard is nil or key is the zero key, and one
// wrapping ErrResourceRegistered when key, or another key under its name, is
// already registered.
func Register[T any](r *Resources, key ResourceKey[T], guard ResourceGuard[T]) error {
	switch {
	case r == nil:
		return errors.New("runner: register resource: resources are nil")
	case key.id == nil:
		return errors.New("runner: register resource: key is the zero ResourceKey")
	case guard == nil:
		return fmt.Errorf("runner: register resource %q: guard is nil", key.id.name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.names[key.id.name]; taken {
		return fmt.Errorf("%w: %q", ErrResourceRegistered, key.id.name)
	}
	r.guards[key.id] = guard
	r.names[key.id.name] = struct{}{}
	return nil
}

// lookupGuard returns the guard registered under key, and whether there is one.
func lookupGuard[T any](r *Resources, key ResourceKey[T]) (ResourceGuard[T], bool) {
	if key.id == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	guard, ok := r.guards[key.id].(ResourceGuard[T])
	return guard, ok
}

// resourcesKey is the context key the run's Resources travel under.
type resourcesKey struct{}

// withResourcesContext returns ctx carrying r, which every Use on the returned
// context, or on one derived from it, reaches resources through. The engine
// puts its Resources on each Handler's context with it.
func withResourcesContext(ctx context.Context, r *Resources) context.Context {
	return context.WithValue(ctx, resourcesKey{}, r)
}

// resourcesFrom returns the Resources ctx carries, or nil.
func resourcesFrom(ctx context.Context) *Resources {
	r, _ := ctx.Value(resourcesKey{}).(*Resources)
	return r
}

// Use runs fn with the resource key names, holding a Lease on it for exactly
// as long as fn runs. It is the only way a node reaches a resource, and a
// Lease never outlives the Use that acquired it, so no Lease spans two steps.
//
// Use acquires through the key's guard, then calls fn with the Lease's value
// and a context derived from ctx. While fn runs, a keepalive renews the Lease
// about every TTL/3, whether or not ctx is cancelled: fn is expected to stop
// when its context is done, but until it returns it still holds the resource,
// so the Lease is renewed until it does. Without that, a SemaphoreGuard's
// Lease expires under an fn that ignores its context and frees its slot while
// the resource is still in use. When the Lease is lost — its guard closes
// Lost, or a Renew fails — fn's context is cancelled with a *LeaseLostError
// as its cause, and fn is expected to stop.
//
// Cancelling fn's context is all Use can do: nothing takes the value back
// from fn. A guard that frees a lost Lease's slot, as SemaphoreGuard does, may
// admit another holder while an fn that ignores its context is still using
// the resource, so a cap a guard enforces is advisory once a Lease is lost. A
// resource that needs hard exclusion enforces it itself.
//
// However fn ends — returning, failing or panicking — Use stops the keepalive
// and waits for it, so no Renew runs once Use returns, then releases the
// Lease. A panic continues once the Lease is released. Release runs on a
// context that ctx's cancellation does not reach, so a cancelled run still
// gives its resource back.
//
// Use returns fn's error, joined with Release's when that fails too. It
// returns ErrNoResources when ctx carries no Resources, a
// *ResourceNotRegisteredError when key has no guard, and Acquire's error,
// naming the key, when the guard refuses; fn is not called in those cases.
func Use[T any](ctx context.Context, key ResourceKey[T], fn func(ctx context.Context, v T) error) (err error) {
	r := resourcesFrom(ctx)
	if r == nil {
		return ErrNoResources
	}
	guard, ok := lookupGuard(r, key)
	if !ok {
		return &ResourceNotRegisteredError{Resource: key.Name()}
	}
	name := key.id.name
	lease, err := guard.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("runner: resource %q: acquire: %w", name, err)
	}

	fnCtx, cancel := context.WithCancelCause(ctx)
	stop := startKeepalive(ctx, r.clock, name, lease, cancel)
	defer func() {
		stop()
		cancel(nil)
		if releaseErr := lease.Release(context.WithoutCancel(ctx)); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("runner: resource %q: release: %w", name, releaseErr))
		}
	}()
	return fn(fnCtx, lease.Value())
}

// startKeepalive renews lease on a ticker of its TTL/3 and watches its Lost
// channel, cancelling fn's context through lost when either says the Lease is
// gone. The returned stop ends the keepalive and returns once its goroutine
// has exited, so no Renew is in flight or still to come.
func startKeepalive[T any](ctx context.Context, clock resourceClock, name string, lease Lease[T], lost context.CancelCauseFunc) (stop func()) {
	var ticks <-chan time.Time
	var ticker resourceTicker
	if ttl := lease.TTL(); ttl > 0 {
		interval := ttl / 3
		if interval <= 0 {
			interval = ttl
		}
		ticker = clock.NewTicker(interval)
		ticks = ticker.C()
	}

	// renewCtx ends when stop is called, so a Renew blocked in the guard does
	// not hold Use from returning, and only then: ctx's cancellation does not
	// reach it, so the Lease is renewed for as long as fn runs.
	renewCtx, endRenew := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-lease.Lost():
				lost(&LeaseLostError{Resource: name})
				return
			case <-ticks:
				if err := lease.Renew(renewCtx); err != nil {
					// A Renew cut short by stop is not a lost Lease: fn has
					// already returned.
					if renewCtx.Err() == nil {
						lost(&LeaseLostError{Resource: name, Err: err})
					}
					return
				}
			}
		}
	}()
	return func() {
		endRenew()
		<-done
		if ticker != nil {
			ticker.Stop()
		}
	}
}

// resourceClock makes the tickers Use's keepalive renews on.
type resourceClock interface {
	NewTicker(d time.Duration) resourceTicker
}

// resourceTicker delivers ticks on C until Stop.
type resourceTicker interface {
	C() <-chan time.Time
	Stop()
}

// systemClock is the resourceClock of the system's time.
type systemClock struct{}

func (systemClock) NewTicker(d time.Duration) resourceTicker {
	return systemTicker{time.NewTicker(d)}
}

// systemTicker is a resourceTicker over a *time.Ticker.
type systemTicker struct {
	t *time.Ticker
}

func (s systemTicker) C() <-chan time.Time { return s.t.C }
func (s systemTicker) Stop()               { s.t.Stop() }

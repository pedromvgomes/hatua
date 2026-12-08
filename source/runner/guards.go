package runner

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// SemaphoreGuard returns a guard that admits at most capacity concurrent
// holders of resource. Acquire blocks until a slot is free or its context
// ends.
//
// A Lease lapses maxLeaseTimeout after it was acquired or last renewed: its
// Lost channel closes, its slot is freed, and a later Renew fails with
// ErrLeaseLost while a later Release does nothing. A holder that crashes or
// stalls therefore cannot keep a slot forever. Use renews the Lease about
// every maxLeaseTimeout/3 while its function runs.
//
// The cap is advisory once a Lease is lost. Expiry frees the slot at once, and
// Use can only cancel its function's context, so a function that ignores its
// context may still be using the resource while a new holder is admitted to
// the slot: more than capacity holders use it at the same time. A resource
// that needs hard exclusion — one connection, a strict rate limit — enforces
// it itself rather than relying on the guard.
//
// It panics when capacity is less than 1 or maxLeaseTimeout is not positive:
// either is a programmer error, and a guard that admits nobody or whose Leases
// lapse at once would only show up as a run that never makes progress.
func SemaphoreGuard[T any](capacity int, maxLeaseTimeout time.Duration, resource T) ResourceGuard[T] {
	return newSemaphoreGuard(capacity, maxLeaseTimeout, resource, systemGuardClock{})
}

func newSemaphoreGuard[T any](capacity int, maxLeaseTimeout time.Duration, resource T, clock guardClock) *semaphoreGuard[T] {
	if capacity < 1 {
		panic(fmt.Sprintf("runner: SemaphoreGuard: capacity must be at least 1, got %d", capacity))
	}
	if maxLeaseTimeout <= 0 {
		panic(fmt.Sprintf("runner: SemaphoreGuard: max lease timeout must be positive, got %v", maxLeaseTimeout))
	}
	return &semaphoreGuard[T]{
		resource: resource,
		timeout:  maxLeaseTimeout,
		clock:    clock,
		slots:    make(chan struct{}, capacity),
	}
}

// semaphoreGuard is the ResourceGuard SemaphoreGuard returns. A held slot is a
// value in slots, so its length is the number of live Leases.
type semaphoreGuard[T any] struct {
	resource T
	timeout  time.Duration
	clock    guardClock
	slots    chan struct{}
}

// Acquire waits for a free slot. A context that has already ended is refused
// even when a slot is free.
func (g *semaphoreGuard[T]) Acquire(ctx context.Context) (Lease[T], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case g.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	l := &semaphoreLease[T]{guard: g, lost: make(chan struct{})}
	l.mu.Lock()
	l.arm()
	l.mu.Unlock()
	return l, nil
}

// semaphoreLease is one slot of a semaphoreGuard. Its slot is freed exactly
// once, by Release or by expiry, whichever comes first.
type semaphoreLease[T any] struct {
	guard *semaphoreGuard[T]
	lost  chan struct{}

	mu sync.Mutex
	// done is set when the slot has been freed.
	done bool
	// gen counts arms of the expiry timer. A timer that fires after a Renew
	// replaced it carries an older generation and does nothing, so a Renew that
	// races an expiry callback already waiting on mu still extends the Lease.
	gen   uint64
	timer guardTimer
}

// arm starts the expiry timer for a new generation. The caller holds mu.
func (l *semaphoreLease[T]) arm() {
	l.gen++
	gen := l.gen
	l.timer = l.guard.clock.AfterFunc(l.guard.timeout, func() { l.expire(gen) })
}

func (l *semaphoreLease[T]) expire(gen uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || gen != l.gen {
		return
	}
	l.free()
	close(l.lost)
}

// free gives the slot back. The caller holds mu and has checked done.
func (l *semaphoreLease[T]) free() {
	l.done = true
	l.timer.Stop()
	<-l.guard.slots
}

func (l *semaphoreLease[T]) Value() T              { return l.guard.resource }
func (l *semaphoreLease[T]) TTL() time.Duration    { return l.guard.timeout }
func (l *semaphoreLease[T]) Lost() <-chan struct{} { return l.lost }

// Renew restarts the expiry timeout, and returns ErrLeaseLost once the Lease
// has expired or been released.
func (l *semaphoreLease[T]) Renew(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return ErrLeaseLost
	}
	l.timer.Stop()
	l.arm()
	return nil
}

// Release frees the slot. It does nothing on a Lease that has expired or was
// already released.
func (l *semaphoreLease[T]) Release(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.done {
		l.free()
	}
	return nil
}

// PassThroughGuard returns a guard that admits every caller at once and hands
// each the same resource. Its Leases never lapse: their TTL is zero, so Use
// does not renew them, and their Lost channel is nil.
func PassThroughGuard[T any](resource T) ResourceGuard[T] {
	return passThroughGuard[T]{resource: resource}
}

type passThroughGuard[T any] struct {
	resource T
}

// Acquire returns at once, refusing only a context that has already ended.
func (g passThroughGuard[T]) Acquire(ctx context.Context) (Lease[T], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return passThroughLease[T]{resource: g.resource}, nil
}

type passThroughLease[T any] struct {
	resource T
}

func (l passThroughLease[T]) Value() T                    { return l.resource }
func (passThroughLease[T]) TTL() time.Duration            { return 0 }
func (passThroughLease[T]) Renew(context.Context) error   { return nil }
func (passThroughLease[T]) Release(context.Context) error { return nil }
func (passThroughLease[T]) Lost() <-chan struct{}         { return nil }

// guardClock makes the expiry timers a semaphoreGuard's Leases run on.
type guardClock interface {
	// AfterFunc calls f once, in its own goroutine, after d, unless the
	// returned timer is stopped first.
	AfterFunc(d time.Duration, f func()) guardTimer
}

// guardTimer is a pending AfterFunc.
type guardTimer interface {
	Stop() bool
}

// systemGuardClock is the guardClock of the system's time.
type systemGuardClock struct{}

func (systemGuardClock) AfterFunc(d time.Duration, f func()) guardTimer {
	return time.AfterFunc(d, f)
}

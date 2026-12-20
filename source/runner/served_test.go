package runner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	hatua "hatua.dev/go"
)

// awaitTimeout bounds how long a served Runner's Run and Resume wait for a run
// to end, so a run that never ends fails its test instead of hanging it.
const awaitTimeout = 5 * time.Second

// servedPollInterval is how often a served Runner asks its Store for due runs.
// A run queued while another call still holds its Session is not due until the
// next poll, so a short interval keeps a test from waiting for one.
const servedPollInterval = 10 * time.Millisecond

// served is a Runner whose Serve runs for the test's lifetime. It embeds the
// Runner's engine, so a test reads the configuration the Runner holds, and
// runs through Submit and Await: Run submits a definition and waits for the
// run to end, Resume queues a run again and waits for it to end once more.
//
// Serve starts when the first run is queued, so a Runner built over a Store
// that already holds a run, which a test queues itself, does not walk it
// before the test says to.
type served struct {
	*engine
	runner *Runner

	t *testing.T
	// refusals carries the errors the Runner's error hook is given.
	refusals chan error

	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	done   chan error
}

// newServed returns a served Runner over store that executes with reg's
// Handlers, validating against manifests, configured by opts.
func newServed(t *testing.T, reg *Registry, manifests []hatua.Manifest, store Store, opts ...Option) *served {
	t.Helper()
	refusals := make(chan error, 16)
	runnerOpts := []RunnerOption{WithPollInterval(servedPollInterval), WithErrorHook(func(_ string, err error) {
		select {
		case refusals <- err:
		default:
		}
	})}
	for _, opt := range opts {
		runnerOpts = append(runnerOpts, opt)
	}
	runner, err := NewRunner(reg, manifests, store, runnerOpts...)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	s := &served{engine: runner.engine, runner: runner, t: t, refusals: refusals}
	t.Cleanup(s.stop)
	return s
}

// serve starts Serve on the Runner unless it is running. A Serve that was
// halted is waited for first, so a run left running carries on under a new one.
func (s *served) serve() {
	s.mu.Lock()
	running := s.ctx != nil && s.ctx.Err() == nil
	s.mu.Unlock()
	if running {
		return
	}
	s.stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx, s.cancel = ctx, cancel
	done := make(chan error, 1)
	s.done = done
	go func() { done <- s.runner.Serve(ctx) }()
}

// halt cancels Serve, and every walk in flight, without waiting for it. A
// Handler or a Store stops its own run with it.
func (s *served) halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

// stop cancels Serve and returns once it has returned, every run it walked
// left running. It does nothing once Serve has returned.
func (s *served) stop() {
	s.halt()
	s.mu.Lock()
	done := s.done
	s.done = nil
	s.mu.Unlock()
	if done == nil {
		return
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		s.t.Errorf("Serve = %v, want context.Canceled", err)
	}
}

// interrupted starts Serve, submits def, waits for halt to be called and for Serve to return,
// and returns the run's id: a run whose walk was cancelled mid-way, which stays
// running for the next Serve to carry on.
func (s *served) interrupted(ctx context.Context, def hatua.Definition, in RunInput) (string, error) {
	s.serve()
	s.mu.Lock()
	serveCtx := s.ctx
	s.mu.Unlock()
	runID, err := s.runner.Submit(ctx, def, in)
	if err != nil {
		return "", err
	}
	select {
	case <-serveCtx.Done():
	case <-time.After(awaitTimeout):
		s.t.Fatalf("run %q was never halted", runID)
	}
	s.stop()
	return runID, nil
}

// Submit queues def as a run, starts Serve and returns the run's id.
func (s *served) Submit(ctx context.Context, def hatua.Definition, in RunInput) (string, error) {
	runID, err := s.runner.Submit(ctx, def, in)
	if err != nil {
		return "", err
	}
	s.serve()
	return runID, nil
}

// Await returns the Result of the run runID once the Runner has ended it, or
// the zero Result and the refusal the Runner reports when it cannot carry the
// run on.
func (s *served) Await(ctx context.Context, runID string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, awaitTimeout)
	defer cancel()
	type outcome struct {
		result Result
		err    error
	}
	ended := make(chan outcome, 1)
	go func() {
		result, err := s.runner.Await(ctx, runID)
		ended <- outcome{result, err}
	}()
	select {
	case o := <-ended:
		return o.result, o.err
	case err := <-s.refusals:
		return Result{}, err
	}
}

// Run submits def and returns the Result of the run once it has ended, with the
// error the Result carries. A run Submit refuses returns the zero Result and
// Submit's error.
func (s *served) Run(ctx context.Context, def hatua.Definition, in RunInput) (Result, error) {
	runID, err := s.Submit(ctx, def, in)
	if err != nil {
		return Result{}, err
	}
	result, err := s.Await(ctx, runID)
	if err != nil {
		return Result{}, err
	}
	return result, result.Err
}

// Resume queues the run runID again, starts a new Serve and returns the Result of
// the run once it has ended once more, with the error the Result carries. A run
// Runner.Resume refuses, or that the new Serve refuses to carry on, returns the
// zero Result and the refusal.
func (s *served) Resume(ctx context.Context, runID string) (Result, error) {
	s.stop()
	s.runner.forget(runID)
	for len(s.refusals) > 0 {
		<-s.refusals
	}
	if err := s.runner.Resume(ctx, runID); err != nil {
		return Result{}, err
	}
	s.serve()
	result, err := s.Await(ctx, runID)
	if err != nil {
		return Result{}, err
	}
	return result, result.Err
}

// forget drops the Result the Runner keeps for runID, so the next Await waits
// for the run to end again.
func (r *Runner) forget(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.results, runID)
	for i, id := range r.order {
		if id == runID {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

// walkRun runs def on the Runner's engine in the calling goroutine, without
// queueing it, and returns what the walk returns. It reaches what a Runner
// does not report: the Result of a run that was cancelled or lost its Session,
// the panic of a Handler, and the refusals of a run's own resume.
func (s *served) walkRun(ctx context.Context, def hatua.Definition, in RunInput) (Result, error) {
	return s.engine.run(ctx, def, in)
}

// walkResume is walkRun for the run runID, carried on from its stored Run State.
func (s *served) walkResume(ctx context.Context, runID string) (Result, error) {
	return s.engine.resume(ctx, runID, false)
}

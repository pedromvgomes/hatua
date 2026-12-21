package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ErrServing reports a Serve on a Runner another Serve is already running on.
var ErrServing = errors.New("runner: already serving")

// Serve runs the Runner's scheduler and its worker pool until ctx ends, then
// returns context.Cause(ctx). It asks the Store which runs are due every
// WithPollInterval on the Runner's Clock, at once when it starts, and at once
// when Submit or Resume queues a run on this Runner. Each due run is carried on
// from the Run State its last Commit stored, executing the definition it holds,
// with at most WithMaxConcurrentRuns runs executing at once.
//
// A worker takes the run's Session and commits it running before it walks, and
// commits it succeeded, or failed for a run that failed or ended by
// `core.stop`, or parked for one that reached a `core.wait` or `core.signal`,
// as it ends; Await then returns its Result. A parked run is listed by Due
// once its wake time has come or Runner.Signal has delivered the Signal it
// waits for, so Serve takes it again from the poll that follows: at its wake
// time, on a timer armed on the Runner's Clock when this Serve parked it, at
// the Signal's wake, or at a poll interval for a run another Runner parked.
//
// A run another worker holds, or that succeeded or failed between Due and taking its Session, is the
// losing side of a race and is skipped silently: a failed run is walked again
// only once Runner.Resume queues it. Any other refusal to carry a run on — a
// Run State it cannot resume, a definition this Runner's Handlers do not
// satisfy, a secret its Sealer cannot open — is given to the WithErrorHook hook
// once for as long as the run stays due, and the run is retried at each poll
// interval rather than at each wake, so a run that stays due without being
// resumable neither spins the scheduler nor crowds due runs out of a poll. Only
// the poll at each interval arms the next one: a wake, or a freed slot, polls
// without moving it, so wakes arriving faster than the interval never postpone
// the retry. An interval's retry waits for a free slot: when every slot is
// busy at the interval, the next poll — at a freed slot or a wake — is the
// retry poll in its place. A retry poll gives its first slot to the refused
// run this Serve attempted longest ago, then starts due runs it has not
// refused, then the other refused ones in the order it last attempted them, so
// each interval carries at least one refused run on however steadily fresh
// runs arrive, and one refused run cannot take every retry slot from the
// others.
//
// When ctx ends, Serve cancels every walk in flight and returns once each has
// made its final commit and released its Session: a cancelled run stays
// running, and is due again for the next worker. A run whose Session lapses or
// is taken over while it walks is left to whoever holds it now; this Runner
// commits nothing more of it, keeps no Result, and carries it on again only at
// a poll interval, as it does a refused run, so a Store that keeps rejecting a
// walk's commits is not handed the run again at the pace of its own failures.
//
// A panic out of a walk does not end the Host's process, and its slot is
// freed. A run not yet ended is committed failed, as a run whose Step failed
// is, Await returns a failed Result whose error says the run panicked, and the
// error hook is told. A panic out of Host code after the run's final commit —
// the recorder, an Observer — leaves Await the Result that commit stored, a
// succeeded one included, and is given to the error hook alone. A run whose
// Store holds it neither succeeded nor failed after the panic — the panic came
// before the run was committed running, or the failed commit was rejected —
// keeps no Result and is retried only at a poll interval, as a refused run is,
// with the panic reported once for as long as it stays due. The hook is called
// on its own goroutine, off the slot, and a Serve that returns does not wait
// for it. At most WithMaxConcurrentRuns hook calls are outstanding on a
// Runner: a report made while that many have not returned is dropped, and a
// warning naming the run and the error's type, never its text, is logged in
// its place, so a hook that stalls cannot pile up goroutines without bound.
//
// Serve returns ErrServing at once while another Serve of the same Runner is
// running. A Store whose Due fails is asked again at the next poll.
func (r *Runner) Serve(ctx context.Context) error {
	if !r.serving.CompareAndSwap(false, true) {
		return ErrServing
	}
	// Serve's return empties the woken set as it clears serving and stopping,
	// under the lock wakeFor reads both under: a set left holding the ids added
	// since the last wake was read would keep them for as long as the Runner
	// lives.
	defer func() {
		r.wokenMu.Lock()
		defer r.wokenMu.Unlock()
		r.serving.Store(false)
		r.stopping = false
		r.woken = nil
	}()
	s := &scheduler{
		runner:   r,
		inFlight: map[string]bool{},
		refused:  map[string]refusal{},
		ended:    make(chan string, r.maxRuns),
		timers:   map[string]wakeTimer{},
	}
	// tick carries the poll timer's firing. Only a retry poll — the first and
	// each tick's — arms the timer, so one is armed at a time and it is stopped
	// only as Serve returns. Re-arming it at a wake would let wakes arriving
	// faster than the interval postpone every retry poll indefinitely.
	tick := make(chan struct{}, 1)
	// stop is set by the first iteration's retry poll, before the loop first
	// waits.
	var stop func() bool
	// pending is a retry no poll with a free slot has yet made: a tick sets it,
	// and a poll that finds every slot busy leaves it set, so the next poll —
	// a freed slot's or a wake's — retries in its place. Without it, a tick
	// landing while every slot is busy is spent, and polls at freed slots under
	// a steady stream of fresh runs never attempt a refused run again.
	poll, retry, pending, full := true, true, true, false
	// missed is the runs a Signal's or a timer's wake named while they were in
	// flight. Such a wake is polled before that run's worker closes its
	// Session, so Due does not list the run, and a run still ending its walk
	// would wait for the next poll interval; the poll as its own slot frees
	// lists it. Each run is kept apart, so a different run's end neither spends
	// the poll nor clears it, and a wake marks only the runs it named, so it
	// costs one poll per run it was for rather than one per run in flight.
	missed := map[string]bool{}
	for {
		if poll {
			var served bool
			full, served = s.poll(ctx, retry || pending)
			if served {
				pending = false
			}
			if retry {
				stop = r.clock.AfterFunc(r.pollInterval, func() { signal(tick) })
			}
		}
		select {
		case <-ctx.Done():
			// The drain reads no wakes, so the set is emptied and kept empty
			// until Serve returns; serving stays set, so a second Serve is
			// still refused while the workers finish.
			r.wokenMu.Lock()
			r.woken = nil
			r.stopping = true
			r.wokenMu.Unlock()
			stop()
			for len(s.inFlight) > 0 {
				delete(s.inFlight, <-s.ended)
			}
			s.stopTimers()
			return context.Cause(ctx)
		case <-tick:
			poll, retry, pending = true, true, true
		case <-r.wake:
			for runID := range r.takeWoken() {
				if s.inFlight[runID] {
					missed[runID] = true
				}
			}
			poll, retry = true, false
		case runID := <-s.ended:
			// A freed slot is worth a poll only when the last one left due runs
			// behind for want of slots, a retry is pending, or a wake found this
			// run in flight; otherwise the timer keeps its period.
			delete(s.inFlight, runID)
			poll, retry = full || pending || missed[runID], false
			delete(missed, runID)
			if r.endHandled != nil {
				r.endHandled(runID, poll)
			}
		}
	}
}

// signal sends on ch without blocking: a signal already pending says the same.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// scheduler is the state of one Serve. inFlight is the runs a worker has been
// started for and has not ended, read and written by Serve's loop alone, so a
// run Due returns again before its worker has taken its Session is not started
// twice. ended carries each worker's run id as it ends; it holds WithMaxConcurrentRuns, the most
// workers there are, so a worker never blocks on it. attempts counts the
// workers Serve's loop has started, and numbers each one.
type scheduler struct {
	runner   *Runner
	inFlight map[string]bool
	ended    chan string
	attempts uint64

	// refused is the runs this Serve retries only at a retry poll — those whose
	// resume it refused, and those whose walk ended on its own lost Session —
	// guarded by mu: workers write it and Serve's loop reads it.
	mu      sync.Mutex
	refused map[string]refusal
	// timers is the timer armed for each run this Serve parked on a wake time,
	// by run id, also guarded by mu. gen numbers the timers armed, so a timer
	// already firing as it is replaced leaves its replacement in place.
	timers map[string]wakeTimer
	gen    uint64
}

// wakeTimer is one run's armed wake timer: its stop function, and the gen it
// was armed under.
type wakeTimer struct {
	stop func() bool
	gen  uint64
}

// arm wakes the scheduler when the run runID, which this Serve parked on park,
// is due on its wake time, so a timed wait resumes at its time rather than at
// the next poll interval. A run parked on a Signal alone has no time to arm;
// the Signal's own wake reaches the scheduler. A run parked again replaces its
// timer, a park with no wake time included, and the timer fires through the
// Runner's Clock, so a test that drives that Clock drives the wake.
func (s *scheduler) arm(runID string, park Park) {
	r := s.runner
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopTimer(runID)
	if park.Wake.IsZero() {
		return
	}
	s.gen++
	gen := s.gen
	stop := r.clock.AfterFunc(max(park.Wake.Sub(r.clock.Now()), 0), func() {
		s.mu.Lock()
		if s.timers[runID].gen == gen {
			delete(s.timers, runID)
		}
		s.mu.Unlock()
		r.wakeFor(runID)
	})
	s.timers[runID] = wakeTimer{stop: stop, gen: gen}
}

// disarm stops the run runID's wake timer, for a walk that ended without
// parking: the run is no longer waiting for the time it was armed for, and a
// timer left armed fires a wake for nothing at its old deadline.
func (s *scheduler) disarm(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopTimer(runID)
}

// stopTimer stops and forgets the run runID's wake timer, if it has one. The
// caller holds mu.
func (s *scheduler) stopTimer(runID string) {
	if timer, ok := s.timers[runID]; ok {
		timer.stop()
		delete(s.timers, runID)
	}
}

// stopTimers stops every wake timer, as Serve returns.
func (s *scheduler) stopTimers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for runID := range s.timers {
		s.stopTimer(runID)
	}
}

// refusal is the state of one run in scheduler.refused. missingSince is the
// time on the Runner's Clock since which short Due batches have omitted the
// run, zero while a batch lists it or none has yet omitted it. reported says
// whether the error hook has been given the run's refusal: a lost Session is
// not reported, so a run first entered by one is still reported at its first
// refusal. attempted is the number of the last worker this Serve started for
// the run, which orders refused runs at a retry poll.
type refusal struct {
	missingSince time.Time
	reported     bool
	attempted    uint64
}

// poll asks the Store for due runs and starts a worker for each that fits in
// a free slot, skipping a run already in flight and, unless retry is set, one
// whose resume was refused; a retry poll starts them in the order retryOrder
// gives. It reports whether it filled every free slot or Due returned as many
// runs as it was asked for, so there may be due runs it left behind, and
// whether it had a free slot to start a run on, so a retry it was asked for
// was made.
//
// The limit asked of Due counts the runs it may skip as well as the free
// slots: in-flight and refused runs sort first in Due, their Schedule
// unchanged, and would otherwise fill a batch on their own.
func (s *scheduler) poll(ctx context.Context, retry bool) (full, served bool) {
	r := s.runner
	free := r.maxRuns - len(s.inFlight)
	if free == 0 || ctx.Err() != nil {
		return free == 0, false
	}
	s.mu.Lock()
	limit := free + len(s.inFlight) + len(s.refused)
	s.mu.Unlock()
	now := r.clock.Now()
	// A Due that blocks until ctx ends would stall the loop for as long as Serve
	// runs, so each call is bounded by a Session ttl.
	dueCtx, cancel := context.WithTimeout(ctx, r.engine.sessionTTL)
	due, err := r.store.Due(dueCtx, now, limit)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			r.engine.logger.WarnContext(ctx, "due runs not listed", "error_type", fmt.Sprintf("%T", err))
		}
		return false, true
	}
	s.forgetRefused(due, now, len(due) < limit)
	order := due
	if retry {
		order = s.retryOrder(due)
	}
	for _, runID := range order {
		if free == 0 {
			break
		}
		if s.inFlight[runID] || (!retry && s.wasRefused(runID)) {
			continue
		}
		s.inFlight[runID] = true
		free--
		s.attempts++
		s.attempted(runID, s.attempts)
		go s.work(ctx, runID, s.attempts)
	}
	return free == 0 || len(due) == limit, true
}

// retryOrder returns due with the refused run this Serve attempted longest ago
// first, then the runs it has not refused, then the other refused runs, oldest
// attempt first. Leading with one refused run gives each retry poll at least
// one to service, even when fresh runs would fill every slot; leading with
// only one keeps the refused runs from taking every slot from the fresh ones.
// Due sorts a refused run by its unchanged Schedule, so ordering by attempt
// keeps the oldest refused run from taking the first slot at every retry
// poll: with one slot, a newer one would never be attempted again.
func (s *scheduler) retryOrder(due []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	order := make([]string, 0, len(due))
	var refused []string
	for _, runID := range due {
		if _, ok := s.refused[runID]; ok {
			refused = append(refused, runID)
		} else {
			order = append(order, runID)
		}
	}
	if len(refused) == 0 {
		return order
	}
	slices.SortStableFunc(refused, func(a, b string) int {
		return cmp.Compare(s.refused[a].attempted, s.refused[b].attempted)
	})
	return slices.Concat(refused[:1], order, refused[1:])
}

// attempted records attempt as the last worker started for runID, when runID
// is refused. A worker that ends on a race it lost leaves the entry as it is,
// so recording at the start keeps such a run from sorting first again.
func (s *scheduler) attempted(runID string, attempt uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, ok := s.refused[runID]; ok {
		entry.attempted = attempt
		s.refused[runID] = entry
	}
}

// forgetRefused clears the absence of every refused run that due lists and,
// when short is set, drops from refused every run that has been absent from
// short Due batches, and not in flight, for longer than a Session TTL as of now.
// A batch returned short of its limit lists every run due that no live Session
// holds, so a run it omits is either held by another Session or no longer due
// — stopped or finished by another Runner, or by stopUnresumable — and no worker
// of this Serve will resume it again to clear its entry. A full batch is cut at
// its limit, so its omission proves nothing: it neither starts the absence nor
// ends it, and only a run it lists is cleared. Forgetting at the first
// omission would report a refused run again whenever another worker holds it
// for a moment; waiting out the TTL tells a hold from a run that has left Due,
// because a worker that refuses a run holds its Session far shorter than a TTL.
// Without forgetting, refused keeps a run that left Due for as long as Serve
// runs, and each one widens the limit asked of Due. A run in flight keeps its
// entry: its worker is the one that clears or sets it. A forgotten run that
// becomes due and is refused again is reported again.
func (s *scheduler) forgetRefused(due []string, now time.Time, short bool) {
	listed := make(map[string]bool, len(due))
	for _, runID := range due {
		listed[runID] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for runID, entry := range s.refused {
		switch {
		case listed[runID]:
			entry.missingSince = time.Time{}
			s.refused[runID] = entry
		case !short || s.inFlight[runID]:
		case entry.missingSince.IsZero():
			entry.missingSince = now
			s.refused[runID] = entry
		case now.Sub(entry.missingSince) > s.runner.engine.sessionTTL:
			delete(s.refused, runID)
		}
	}
}

// wasRefused reports whether this Serve retries runID only at a retry poll.
func (s *scheduler) wasRefused(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, refused := s.refused[runID]
	return refused
}

// work carries the run runID on, then reports it ended on s.ended. attempt is
// the number poll gave this worker, kept in the run's refused entry.
//
// A Result reaches Await only for a run whose final commit stopped it: one
// that succeeded or failed of its own accord. A walk that was cancelled, or
// lost its Session, stopped nothing, and the run is due again; one that lost
// its Session enters refused without a report, so this Serve takes it again
// only at a retry poll rather than as soon as its slot frees. A resume
// refused before the walk is reported once, unless it is the losing side of a
// race — another worker holds the run, or stopped it — or Serve is shutting
// down. A refusal that stopped the run, a Run State holding no definition, is
// also kept as the run's failed Result, since no walk will end it.
//
// A panic out of the walk — a Handler's, or any other Host code the run
// calls — is recovered here, so it neither ends the Host's process nor keeps
// the slot, and what the run keeps follows the Schedule the run's last
// accepted Commit stored, which the persister reports. A run stored succeeded,
// failed or parked keeps the Result the walk built as its final commit returned,
// when the panic came after it, and otherwise a failed Result whose error
// matches errPanicked; it leaves refused, as a run that ended of its own
// accord does, so a Resume of it is taken at the next wake, and the error hook
// is given the panic, once for each one. A run stored as neither — the panic
// came before the running commit, or the walk's failed commit was rejected or
// its Session lost — is still due: it keeps no Result, since the Store may yet
// carry it on to another end, and enters refused as a lost Session's run does,
// so this Serve takes it again only at a retry poll rather than ahead of
// healthy runs as soon as its slot frees; the error hook is given its panic
// once for as long as it stays refused. The log names the panic's type, never
// its value, whose text can carry the data the run withholds.
//
// The walk takes a mark from the Runner, and hands over its persister, as it
// commits the run running, and a refusal that stopped the run takes one as it
// commits the run failed, each holding the run's Session so no Resume or
// Submit of the run interleaves; a Result is kept only while that mark is the
// run's latest.
func (s *scheduler) work(ctx context.Context, runID string, attempt uint64) {
	r := s.runner
	var mark uint64
	var persist *persister
	var report error
	// parked is set once the run's wake timer is armed for the park its walk
	// ended on, and halted once a refusal stopped the run. A worker that may
	// have changed the run's park — its walk began, so persist is set, or its
	// refusal halted the run — and did not park it disarms the run. One that
	// changed nothing — another worker held the Session, or the resume was
	// refused before the walk — leaves the timer armed for the park the Store
	// still holds; disarming it would leave the run unwoken at its deadline
	// until a poll interval.
	var parked, halted bool
	defer func() {
		if p := recover(); p != nil {
			r.engine.warnPanic(ctx, "run panicked", p)
			panicked := fmt.Errorf("runner: run %q: %w", runID, errPanicked)
			var schedule Schedule
			var kept Result
			if persist != nil {
				schedule, kept = persist.stored()
			}
			s.mu.Lock()
			switch schedule {
			case ScheduleSucceeded, ScheduleFailed, ScheduleParked:
				delete(s.refused, runID)
				s.mu.Unlock()
				if kept.Status == "" {
					kept = Result{Status: StatusFailed, Err: panicked}
				}
				if schedule == ScheduleParked {
					s.arm(runID, persist.parkedOn())
					parked = true
				}
				r.retain(runID, mark, kept)
				report = panicked
			default:
				first := !s.refused[runID].reported
				s.refused[runID] = refusal{reported: true, attempted: attempt}
				s.mu.Unlock()
				if first {
					report = panicked
				}
			}
		}
		if !parked && (halted || persist != nil) {
			s.disarm(runID)
		}
		if mark != 0 {
			r.abandon(runID, mark)
		}
		s.ended <- runID
		if report != nil && r.errorHook != nil {
			select {
			case r.hooks <- struct{}{}:
				go s.tell(ctx, runID, report)
			default:
				r.engine.warnDropped(ctx, runID, report)
			}
		}
	}()
	result, err := r.engine.resume(ctx, runID, true, func(p *persister) {
		persist = p
		mark = r.begin(runID)
	})
	if result.Status != "" {
		lost := lostSession(result.Err, runID)
		s.mu.Lock()
		if lost {
			s.refused[runID] = refusal{reported: s.refused[runID].reported, attempted: attempt}
		} else {
			delete(s.refused, runID)
		}
		s.mu.Unlock()
		if result.Status == StatusWaiting {
			s.arm(runID, persist.parkedOn())
			parked = true
		}
		if result.Status != StatusCancelled && !lost {
			r.retain(runID, mark, result)
		}
		return
	}
	var stopped *stoppedRefusal
	if errors.As(err, &stopped) {
		// The refusal stopped the run, so no later poll lists it and no worker
		// clears its entry; Await returns the refusal as the run's failure. It is
		// handled ahead of Serve's shutdown: the stop is committed on a detached
		// context, so a cancelled Serve has still ended the run, and this is its
		// only Result.
		halted = true
		s.mu.Lock()
		delete(s.refused, runID)
		s.mu.Unlock()
		r.retain(runID, mark, Result{Status: StatusFailed, Err: stopped.err})
		report = err
		return
	}
	if err == nil || ctx.Err() != nil || errors.Is(err, ErrSessionHeld) || errors.Is(err, ErrRunFinished) || errors.Is(err, errRunStopped) {
		return
	}
	s.mu.Lock()
	first := !s.refused[runID].reported
	s.refused[runID] = refusal{reported: true, attempted: attempt}
	s.mu.Unlock()
	if first {
		report = err
	}
}

// parkedOn is the wake condition the run's parking commit recorded.
func (p *persister) parkedOn() Park {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.park
}

// tell gives the error hook err for the run runID. It runs on its own
// goroutine, off the worker's slot, so a hook slow to return holds neither
// the next run nor Serve's return; a panic out of the hook is recovered and
// logged by its type alone. It holds a slot of the Runner's hooks, taken by
// whoever started it, and frees it as it returns.
func (s *scheduler) tell(ctx context.Context, runID string, err error) {
	defer func() {
		<-s.runner.hooks
		if p := recover(); p != nil {
			s.runner.engine.warnPanic(ctx, "error hook panicked", p)
		}
	}()
	s.runner.errorHook(runID, err)
}

// warnPanic logs msg at warn level with the type of what Host code panicked
// with, never its value. A panic out of the Host's log handler is recovered,
// so logging a contained panic never raises another.
func (e *engine) warnPanic(ctx context.Context, msg string, p any) {
	defer func() { _ = recover() }()
	e.logger.WarnContext(ctx, msg, "panic_type", fmt.Sprintf("%T", p))
}

// warnDropped logs at warn level that the error hook was not given err for the
// run runID, naming err's type, never its text, which can carry the data the
// run withholds. A panic out of the Host's log handler is recovered, as
// warnPanic's is.
func (e *engine) warnDropped(ctx context.Context, runID string, err error) {
	defer func() { _ = recover() }()
	e.logger.WarnContext(ctx, "error hook report dropped", "run_id", runID, "error_type", fmt.Sprintf("%T", err))
}

// lostSession reports whether err carries the run runID's own lost Session, the
// runLoss its walk ended on, rather than a Step failure that wraps another
// run's. A walk failing so made no final commit, so the run's Schedule is
// still running.
func lostSession(err error, runID string) bool {
	var loss *runLoss
	return errors.As(err, &loss) && loss.owner != nil && loss.owner.runID == runID
}

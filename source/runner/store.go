package runner

import (
	"context"
	"slices"
	"time"
)

// Store is where a Host keeps the runs a Runner executes: one Run State and
// one journal per run, and the Checkpoints its nodes save. It is the whole of
// what the engine asks of a backend, so a Host implements it over whatever it
// already runs — a database, a key-value store, memory.
//
// A run is written and loaded only through a Session, which owns one run's
// execution exclusively while it lives. Two workers never write the same run:
// the session fences the stale one out, and the version compare-and-set on
// Commit refuses its write even when the fence is late. Lookup and Due read
// without a Session, and what they say may be stale the instant they return.
// Deliver is the one write made without a Session: it only appends to a run's
// inbox of Signals, which a Commit consumes from.
//
// A Store is safe for concurrent use. Nothing in it encrypts: a Store keeps
// what it is given, and a caller handles the sensitivity of what it saves.
// The port that encrypts the values of `kind: secret` fields is the Sealer,
// which a Host supplies through WithSealer.
//
// The text of an error a Store or a Session returns reaches the Go error chain
// a run returns, and so whatever logs it: a run that fails a Commit, a Renew
// or a Load wraps the error as it was given. The run's record names a lost
// Session with a fixed message instead, but a Store still keeps what must not
// be logged — a hostname, a user, a credential, a query — out of its errors.
type Store interface {
	// StartSession takes exclusive ownership of the execution of runID for
	// ttl and returns the Session that holds it. ttl is greater than zero.
	//
	// It fails with ErrSessionHeld while another live Session holds runID. A
	// Session that has not renewed within its ttl, or that was closed, no
	// longer holds it, and StartSession takes ownership from it; every later
	// call through that older Session fails with ErrSessionLost.
	//
	// Starting a Session reads and writes no Run State: a run that has never
	// committed has a Session and no Run State until its first Commit.
	//
	// The ctx handed to StartSession may be cancelled as soon as the call
	// returns, so a Store must not tie the Session's lifetime to it.
	StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error)

	// Lookup reports whether a Run State is stored for runID, and the Schedule
	// its last Commit stored, without taking a Session: it reads through any
	// Session that holds the run and leaves it held. A run that has a Session
	// and has never committed has no Run State, and found is false. What it
	// reports may be stale the instant it returns, since a holder may commit
	// at any moment.
	//
	// A Submit that finds the run's Session held reads it to tell an existing
	// run from a concurrent Submit of the same id that has not committed, which
	// it reports as ErrSubmitContended rather than as a run it cannot vouch for.
	//
	// A Runner bounds each call by a Session ttl through ctx; the bound holds
	// only for a Store that honours its context.
	Lookup(ctx context.Context, runID string) (schedule Schedule, found bool, err error)

	// Due returns the ids of at most limit runs a worker may take, the run whose
	// Schedule changed longest ago first. A run is due when it has no live
	// Session and its Schedule is ScheduleQueued or ScheduleRunning, or it is
	// ScheduleParked and either its Park's Wake is set and not after now or its
	// inbox holds a SignalEntry whose Name is its Park's Signal; a stopped run
	// is never due. A Session is live until it is closed or its ttl passes on
	// the Store's own clock, so a crashed worker's lapsed Session and a clean
	// shutdown's closed one both leave a running run due.
	//
	// Due reads a parked run's inbox on each call rather than keeping a flag
	// that Deliver or Commit sets, so a Signal delivered after a walk read the
	// inbox and before its Commit parked the run still makes the run due.
	//
	// A run a worker cannot resume for a reason of its own — a missing Sealer
	// key or Handler, or a definition its SDK does not load — stays due until a
	// worker that can carries it on, so a Host's scheduler backs off from a run
	// it keeps failing to resume. The engine never stops such a run: one whose
	// stored definition no worker loads, damaged bytes or every worker on a
	// stricter SDK, stays due indefinitely and, since its Schedule never changes,
	// comes first in every Due batch. A Host's scheduler expires (marks failed in
	// its own Store) one it judges no worker will ever carry on, recognisable by
	// an *InvalidRunStateError with WorkerDependent set.
	//
	// A Runner bounds each call by a Session ttl through ctx; the bound holds
	// only for a Store that honours its context.
	//
	// now is the Runner's clock. It decides wake times only, never whether a
	// Session is live. limit is greater than zero; a smaller one returns none.
	Due(ctx context.Context, now time.Time, limit int) ([]string, error)

	// Deliver adds signal to the inbox of runID, without a Session: it neither
	// waits for nor disturbs one that holds the run. It is durable when it
	// returns nil, and the inbox keeps the order entries were delivered in.
	//
	// It is idempotent per signal.ID for as long as the run has not succeeded:
	// a signal whose id the run was delivered before, whether still in the
	// inbox or already consumed by a Commit, is ignored and Deliver returns
	// nil, so a caller retries a Deliver whose outcome it did not see without
	// a Signal being consumed twice. A signal with an empty ID or Name is
	// refused with an error.
	//
	// It fails with ErrRunNotFound when no Run State is stored for runID, and
	// with ErrRunFinished when the run's Schedule is ScheduleSucceeded, whose
	// inbox is dropped. A ScheduleFailed run keeps what is delivered, so a
	// Resume of it finds the Signal.
	//
	// A delivery id is scoped to runID for as long as the Store holds the
	// run. Whatever removes the run's state, such as a Forget, ends that scope:
	// a Deliver of the same id to a run stored again under runID is accepted.
	// A Host that reuses a run id makes its delivery ids unique across the
	// reuse, and does not retry a Deliver to a run id after the run was
	// removed.
	//
	// The Store keeps a copy of signal made as copyValue does: every map and
	// slice of the payload is new, and a value behind a pointer or inside a
	// struct is shared. A payload is immutable once delivered.
	Deliver(ctx context.Context, runID string, signal SignalEntry) error
}

// SignalEntry is one Signal in a run's inbox: a named message a Host sent the
// run, kept until a Commit consumes it or the run succeeds.
type SignalEntry struct {
	// ID identifies the delivery, and is what makes Deliver idempotent: a
	// second Deliver of the same ID to the same run is ignored for as long as
	// the Store holds the run.
	ID string `json:"id"`
	// Name is what a `core.signal` Step waits on.
	Name string `json:"name"`
	// Payload becomes the output of the Step that consumes the Signal. It is
	// immutable once delivered: a Store copies its maps and slices, and shares
	// a value behind a pointer or inside a struct.
	Payload map[string]any `json:"payload,omitempty"`
}

// clone copies e's Payload as copyValue does: every map and slice is new, and
// a value behind a pointer or inside a struct is shared.
func (e SignalEntry) clone() SignalEntry {
	e.Payload = copyMap(e.Payload)
	return e
}

// Schedule is where a run stands in the queue a Store keeps beside its Run
// State. A Store indexes it and never parses the Run State.
type Schedule string

const (
	// ScheduleQueued is a run waiting for a worker to take it.
	ScheduleQueued Schedule = "queued"
	// ScheduleRunning is a run a worker has taken and is walking, or was walking
	// when it stopped; it is due again once no live Session holds it.
	ScheduleRunning Schedule = "running"
	// ScheduleParked is a run waiting for a wake time or a Signal, which the
	// Park of the Commit that parked it names; it is due again once that
	// condition holds.
	ScheduleParked Schedule = "parked"
	// ScheduleSucceeded is a run that finished successfully. It is stopped.
	ScheduleSucceeded Schedule = "succeeded"
	// ScheduleFailed is a run that failed. It is stopped.
	ScheduleFailed Schedule = "failed"
)

// valid reports whether s is one of the Schedules above.
func (s Schedule) valid() bool {
	switch s {
	case ScheduleQueued, ScheduleRunning, ScheduleParked, ScheduleSucceeded, ScheduleFailed:
		return true
	}
	return false
}

// Change is what a Commit records beside the Run State.
type Change struct {
	// Schedule is the run's Schedule after the Commit.
	Schedule Schedule
	// Park is the wake condition of a run the Commit parks. It is set exactly
	// when Schedule is ScheduleParked.
	Park Park
	// Consumed is the IDs of the inbox entries the Commit removes, each a
	// SignalEntry the committing step read through Session.Inbox. Each names
	// an entry the inbox holds, at most once.
	Consumed []string
}

// Park is when a parked run is due again: once Wake is not after the
// Runner's now, or once its inbox holds a SignalEntry named Signal, whichever
// comes first. A `core.wait` parks with Wake alone; a `core.signal` with
// Signal, and with Wake as its deadline when it has a `timeout`. Wake is an
// absolute time, so a parked run's condition means the same to every worker
// and across a restart.
type Park struct {
	// Wake is the wake time or deadline, zero for none.
	Wake time.Time
	// Signal is the Name of the SignalEntry the run waits for, empty for none.
	Signal string
}

// IsZero reports whether p names no condition.
func (p Park) IsZero() bool {
	return p.Wake.IsZero() && p.Signal == ""
}

// ready reports whether a run parked on p is due at now with inbox.
func (p Park) ready(now time.Time, inbox []SignalEntry) bool {
	if !p.Wake.IsZero() && !p.Wake.After(now) {
		return true
	}
	return p.Signal != "" && slices.ContainsFunc(inbox, func(e SignalEntry) bool { return e.Name == p.Signal })
}

// Session is one worker's exclusive hold on one run's execution, given by
// Store.StartSession. Every method but Close fails with ErrSessionLost once
// the Session has expired, been taken over or been closed, and writes nothing
// when it does.
//
// A Session is used by one run at a time, but its keepalive calls Renew
// concurrently with that run's Commit and Checkpoint calls, so its methods
// are safe for concurrent use.
//
// What its methods' errors say reaches logs and the Go error chain, as for a
// Store: a Session keeps sensitive backend detail out of them.
//
// The engine makes Commit and Close on a context the run's cancellation and
// deadline do not reach, so a cancelled run still records what succeeded and
// lets its Session go. It bounds each of those calls, and each Renew, by the
// Session's ttl instead: the context it passes ends then, and a call that
// returns its error fails as any other — a Commit or a Renew loses the run's
// Session. That bound reaches only a Session that returns once its context is
// done, and it is as long as the ttl, so a Session still bounds its own calls
// to its backend: one that ignores its context holds the run's goroutine for
// as long as the backend stalls.
type Session interface {
	// Load returns the run's Run State and Schedule as its last Commit stored
	// them. It fails with ErrNoRunState when the run has never committed. A
	// worker reads the Schedule to tell a run it may walk from one that stopped
	// after a Due call listed it: a failed run's Run State is unfinished, and
	// only its Schedule says it is not due. The Run State's
	// RunID is the run this Session was started on: a resume refuses one naming
	// any other with a *RunIDMismatchError, because the run id is what every
	// idempotency key the resumed run hands a Handler is built from.
	//
	// The returned Run State shares nothing with the Store: changing it
	// changes nothing stored.
	Load(ctx context.Context) (RunState, Schedule, error)

	// Commit is the atomic unit of a run's persistence. In one indivisible
	// write it replaces the Run State with state, sets the run's Schedule to
	// change.Schedule and its Park to change.Park, removes from the inbox
	// every entry change.Consumed names, appends entries to the journal in the
	// order given, and deletes the Checkpoint saved under the Path of every
	// entry whose Status is succeeded. A Commit whose Schedule is
	// ScheduleSucceeded drops the whole inbox. Either all of it is stored or
	// none of it is.
	//
	// Consuming in the same write as the step's success is what keeps a
	// Signal from being lost or applied twice: a Commit the Store refuses
	// leaves the entry in the inbox for the next attempt, and one it accepts
	// leaves no entry for a resume to consume again. A Deliver made while the
	// Session holds the run lands in the inbox beside the entries the Commit
	// consumes and is kept.
	//
	// expectedVersion is the Version of the Run State the caller last loaded
	// or committed, NoRunStateVersion when it expects none to exist, and
	// state.Version is expectedVersion+1. Commit fails with ErrVersionConflict
	// when the stored Run State's version is not expectedVersion, or a Run
	// State exists when NoRunStateVersion is expected; that compare-and-set
	// is the guarantee no stale worker overwrites a newer one. It fails with
	// ErrSessionLost when this Session no longer holds the run. A state whose
	// Version is not expectedVersion+1, or whose RunID is not the run this
	// Session was started on, or a change whose Schedule is not one of the
	// constants above, whose Park is set when its Schedule is not
	// ScheduleParked or zero when it is, or whose Consumed names an ID the
	// inbox does not hold or names one twice, is refused with an error.
	//
	// The Store keeps a copy of state and entries: a caller may change either
	// once Commit returns without changing what was stored. A transactional
	// Store makes each Commit one transaction and holds none open between
	// calls.
	Commit(ctx context.Context, expectedVersion int64, state RunState, change Change, entries []JournalEntry) error

	// Inbox returns the entries Deliver has added to the run's inbox and no
	// Commit has consumed, oldest delivery first, so the first entry of a Name
	// is the one a step waiting on that Name consumes. It returns none for a
	// run with nothing delivered, and a Deliver may add an entry the instant
	// it returns.
	//
	// Every caller treats the entries as read-only: a Payload may be the map the
	// Store holds, which Deliver made immutable, so a change to it changes what a
	// later Step consumes. The Runner copies the one payload it consumes.
	Inbox(ctx context.Context) ([]SignalEntry, error)

	// SaveCheckpoint stores data as the Checkpoint of the step at path,
	// replacing any saved there before. It is durable when it returns nil. It
	// fails with ErrSessionLost when this Session no longer holds the run.
	//
	// The Store keeps a copy of data, as given and unencrypted.
	SaveCheckpoint(ctx context.Context, path Path, data []byte) error

	// LoadCheckpoint returns the Checkpoint last saved under path, and
	// whether there is one. A Checkpoint is gone once the Commit recording
	// its step's success returns; a step that failed or was interrupted
	// keeps it.
	LoadCheckpoint(ctx context.Context, path Path) (data []byte, found bool, err error)

	// Renew extends this Session's hold on the run by the ttl it was started
	// with, counted from the call. It fails with ErrSessionLost when the
	// hold has already lapsed or been taken over: a Session is never revived.
	Renew(ctx context.Context) error

	// Close gives up this Session's hold, so a new Session may start on the
	// run at once instead of waiting out the ttl. It is idempotent, and it
	// leaves the Run State, the journal and every Checkpoint as they are.
	// After Close every other method fails with ErrSessionLost.
	Close(ctx context.Context) error
}

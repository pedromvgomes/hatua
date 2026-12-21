# The Runner schedules its runs and replaces the Engine

A run that waits for a time or a **Signal** needs something to wake it, and a Host that restarts must
find it again. The runner owns that. A `Runner` is the only type a **Host** builds. It holds the whole
configuration, and a Host calls `Serve(ctx)` to start its scheduler and worker pool, `Submit(ctx, def,
input)` to hand it a run, `Signal(ctx, runID, name, payload)` to deliver a **Signal**,
`Resume(ctx, runID)` to retry a failed run and `Await(ctx, runID)` to wait in-process for a run to end
or park. `Engine` and its blocking `Run` and `Resume` are not part of the public API; the walk is the
Runner's own.

## One queue

`Submit` validates the definition against the Host's manifests, commits the run's initial **Run State**
with the definition inside it, and returns the run id: generated, or a Host's `RunInput.RunID` as an
idempotency key (an id that exists returns that run and compares nothing). A `Submit` that finds the
run's session held asks `Store.Lookup(ctx, runID)`, which reports whether a **Run State** is stored
and its **Schedule** without taking a session: a stored run is returned, and none means a `Submit` of
the same id on another Runner has not committed and may yet fail, so it returns the retryable
`ErrSubmitContended` rather than an id no **Run State** stands behind. A **Store** keeps a
**Schedule** beside the opaque **Run State**, and `Session.Commit` takes it in a `Change`, together
with the ids of the **Signals** the commit consumed. A `Schedule` is `queued`, `running`, `parked`
(a wake time, or a **Signal** name with an optional deadline), `succeeded` or `failed`; the last two
are *stopped*. The **Store** never parses the **Run State**: it indexes the **Schedule** it is handed.

`Store.Due(ctx, now, limit)` returns run ids, oldest schedule change first, of the runs that have **no
live session** and are `queued`, `running`, or `parked` with a wake time or deadline not after `now`
or a matching **Signal** in the inbox. A session is live until it is closed or its time to live passes
on the **Store**'s own clock; `now` decides only wake times and deadlines, and is the Runner's clock.
It never returns a stopped run. A worker takes the session, then commits `running` before it walks, so
a crashed worker's expired session and a clean shutdown's closed one both leave a `running` run that is
due. A run that succeeds is `succeeded`; one that fails, or ends by `core.stop`, is `failed`. `Serve`
shutting down cancels in-flight walks and leaves their runs `running`; there is no per-run cancel.

`Resume` re-queues a `failed` run with a fresh retry budget and refuses a `succeeded` one with
`ErrRunFinished`. `Deliver(ctx, runID, signal)` needs no session and ignores a repeated signal id; it
returns `ErrRunNotFound` for an unknown run and `ErrRunFinished` for a `succeeded` one, and it queues
for a `failed` one so a `Resume` still finds it. A `succeeded` run's inbox is dropped. `Session.Inbox`
reads it, and `Due` derives "holds a matching **Signal**" from the inbox on each call, so a **Signal**
delivered between a step's inbox check and its park is never missed.

## The definition travels with the run

The **Run State** holds the definition's source as authored, its secret values sealed
([ADR-0043](0043-a-secret-field-is-sealed-before-the-runner-persists-it.md)), in the form the SDK loads, so the
**Store** persists text and no SDK type needs a serialisation of its own. Every resume executes that
snapshot: no resume meets a different version, a Host supplies no definition to `Serve`, and a deploy
that lags a version cannot strand a waiting run. A definition is validated at `Submit` only. A snapshot
is replayed by whichever Runner resumes it: until verbs and handlers are versioned, a
behaviour-breaking change to one is unsafe for runs parked across a deploy. A **Run State** written
before the snapshot existed is an `InvalidRunStateError`.

## Configuration

`WithPollInterval` (default 30 seconds) is how often `Serve` asks `Due`; `Submit` and `Signal` wake it
in-process at once, and the Runner arms a timer for the earliest wake time it parked itself, through a
`Clock` with `Now` and `AfterFunc`. `WithMaxConcurrentRuns` (default 5) bounds whole runs executing at
once and is separate from the per-run branch budget. `WithErrorHook` receives resume-time refusals once
per run; a session held by another worker is the losing side of a race and is skipped silently. A
**Store** is required, and `NewMemoryStore` is passed explicitly. `Await` returns the `Result` of a
run this Runner ended or parked, kept for the `WithAwaitRetention` most recent runs (default 1024).

This supersedes [ADR-0035](0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)'s
"the Store is minimal" and its rule that **Resume** refuses a definition version other than the one a
run started with, which a snapshot makes unreachable.

## Considered options

- **The Host owns the timer** and calls `Resume` when it fires. Every Host would rebuild the same
  timing and signal-matching semantics, the conformance suite could not test them, and "not lost, not
  applied early" would depend on each Host.
- **A runner timer with no persisted wake time** needs a process that outlives a worker, which
  contradicts a waiting run surviving a restart.
- **Keeping `Engine` public beside `Runner`** leaves two ways to execute a run, one of which cannot
  wake a waiting one.
- **`Due` as "unfinished and unheld"** re-runs every failed run forever, because a failed run is
  unfinished in its **Run State**.
- **A Host-supplied definition resolver** lets a resume meet a different version and strands a
  waiting run whenever a deploy lags.
- **The snapshot as a serialised SDK `Definition`** needs JSON support in the SDK for a type that is
  YAML-tagged, and ties the persisted form to the SDK's struct layout.

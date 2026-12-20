# The runner persists a Run State and journal through a Host store

A **Host** that runs workflows needs a run to survive its worker: a crash, a deploy or a lost lease
must not repeat a step that already succeeded, and must not lose the run. The runner
(`hatua.dev/runner`, [ADR-0030](0030-the-runner-is-its-own-module.md)) does this with a **Store**
the **Host** supplies. Hatua has no storage of its own
([ADR-0005](0005-hatua-owns-versioning-hosts-own-storage.md)), so the port is small enough for a
second **Host** to implement over a different backend, and the runner ships an in-memory
implementation for tests and single-process use.

The engine is a recursive interpreter, so a run's counters and cursors are Go locals. Nothing about
that changes: after each step that succeeds, the engine commits a **Run State** and the journal
entries that step added, and **Resume** walks the definition again from the root, skipping what the
Run State says succeeded.

## The decisions

**Two persisted things, two names.** The **Run State** is what the engine persists and owns: step
outputs, root and **Block** variables, loop and `core.try` decisions, `Now`, the trigger payload and
the **Run Context**. A **Store** treats it as opaque beyond its version. A **Checkpoint** is what a
node persists and owns: whatever it needs to continue one long step, such as the index of the last
item whose API call succeeded. The engine never looks inside it. "Checkpoint" is not the name of the
engine's snapshot.

**Resume re-walks and memoizes by position.** A position is a path: `hatua.StepKey(board, id)`
segments joined with loop pass indexes and **Block** call indexes, because step ids are unique only
per **Board** and **Blocks** and loop passes repeat. A committed leaf is skipped by replaying its
recorded output into the scope; an uncommitted one runs. The walk reads stored data and never
re-applies recorded events. No cursor is stored, and re-walking committed steps costs a map lookup.

**Decisions are persisted, not recomputed**, because host functions may be impure: `Now`, the
**Branch** a **Fork** took, the resolved `core.for_each` list and next index, the `core.repeat` pass
count (the ceiling is not reset by a resume) and whether its `until` held, and each `core.try`'s
handling state with the error it caught, so a **Try** whose handler has started resumes in the
handler and never re-runs its body. A `core.repeat` commits that its `until` held before it commits
its own completion, so a resume between the two completes the loop without evaluating `until` again:
a host function there may not hold a second time, and the pass it would add re-runs the body's side
effects. Refusing host functions in `until` instead was rejected: it would make `until` the one
expression in a definition that cannot call what every other expression can.

**Commit points.** A leaf (a **Host** step, `core.set_var`, `core.map`) commits right after its
output is recorded. A loop pass boundary commits its counter, and a container or **Block** call
commits when its children finish. Each commit is one `Session.Commit` carrying the new Run State and
the journal entries it adds, and deletes the **Checkpoint** of each step it records as succeeded.
Variables are as of the last commit: a failed `core.try` attempt's writes persist in memory in an
uninterrupted run and are reverted to the last commit after a resume.

**The journal is append-only**, failures included, so a failed step and an interrupted one are
distinguishable. The **Workflow Execution** stays derived from the walk and is still emitted live
through `WithRecorder`.

**The Store is minimal.** `StartSession(ctx, runID, ttl)` takes exclusive ownership of an
execution. A **Session** has `Load`, `Commit(ctx, expectedVersion, state, entries)`,
`SaveCheckpoint`, `LoadCheckpoint`, `Renew` and `Close`. `Commit` is the atomic unit and fails with
`ErrVersionConflict` on a stale version and `ErrSessionLost` on a stale session. The compare-and-set
on the version is the safety guarantee; the **Execution Session** is what lets the engine stop early.
A transactional **Store** makes each `Commit` one transaction and never holds one open across the
run.

**A lost session ends the run.** The engine renews the session at about TTL/3, through an
injectable clock, until the walk has finished: the renewal does not follow the caller's
cancellation, so a cancelled run whose handler ignores its context still holds the session, and no
other worker takes the run and runs the same step beside it. A failed renewal cancels the run's
context and ends the run `failed` with code `session_lost`, an error wrapping a
`*SessionLostError` that no `core.try` catches, so none swallows the loss of the run's own
ownership. The Workflow Execution has no `cancelled` or `waiting` status to say it otherwise.

**Resources sit behind guards.** The **Host** declares a `ResourceKey[T]` once, as a package-level
variable, and registers a `ResourceGuard[T]` for it with `runner.Register`:

```go
var Claude = runner.NewResourceKey[*ClaudeClient]("claude")
```

A node reaches the resource only through `runner.Use(ctx, key, func(ctx, T) error) error`, which
acquires a **Lease**, keeps it alive at about TTL/3, calls the function with a context cancelled
when the lease is lost, and always stops the keepalive and releases, including on panic. The
keepalive does not follow the caller's cancellation: the function holds the resource until it
returns, so the lease is renewed until then. A lease never spans two steps. The runner ships `SemaphoreGuard` and a pass-through guard with no cap,
because registration always names a guard.

**Handlers get an idempotency key and an attempt number.** The key is the run id and the step path,
stable across retries and resumes, read through `runner.IdempotencyKey(ctx)`. `runner.Attempt(ctx)`
is 1-based and counted per path across retries and resumes. `Handler` and `Node` keep their
signatures.

**No port encrypts anything.** A caller that saves a **Checkpoint** assumes it is stored as given
and handles its sensitivity itself.

## What the implementation settled

The decisions above left these open.

- **An extra commit precedes every Host handler call.** It records the attempt, so an attempt that
  crashed before returning is still counted and the next one is numbered higher, and it makes the
  decisions taken so far durable before the call that cannot be undone.
- **A failed run leaves its Run State's `Status` empty.** Only a run that succeeded is marked, and a
  marked run is never resumed. A run that failed, was cancelled or lost its session is therefore
  resumable, which is how it retries what failed.
- **Every `Commit` failure ends the run `failed` with code `session_lost`**, whether the cause was a
  stale session, a version conflict or a backend error. After a failure the run cannot tell whether
  its Run State was stored, and another worker may own it; carrying on would build on a version it
  does not know. The error is uncatchable. That includes the final commit, whatever the run ended
  as: a run that had already failed or been cancelled, and whose end could not be recorded, ends
  `session_lost` too, with its own error joined to the loss. A **Checkpoint** call the session
  refuses as lost is the same loss.
- **A run's own session loss is told apart by identity, not by `ErrSessionLost`.** The engine marks
  the loss it raises with the run it belongs to. A handler that starts a run of its own and returns
  that run's `*SessionLostError` has failed its step, not lost this run's session: a `core.try`
  catches it, the journal records the failure, the record names the error's own type, and the run's
  final commit is made. Matching `ErrSessionLost` anywhere in the chain would let one run's loss end
  another.
- **Only the run's own session loss and a cancellation get fixed record messages.** The Workflow
  Execution is shown to whoever reads run history. The loss is recorded with the code
  `session_lost` and a fixed message, because a backend error may name a host, a user or a query. A
  cancellation is recorded with the code `cancelled` and a message naming only the step the run
  stopped at and whether it was cancelled or its deadline passed, read from `ctx.Err()`. The
  context's cause never reaches the record: `context.WithCancelCause` and
  `context.WithTimeoutCause` take any error, so a cause carries whatever the **Host** cancelled
  with. Every other error a handler returns reaches the record as the handler returned it, text
  included, and that covers a `SaveCheckpoint` or `LoadCheckpoint` failure the session did not
  report as lost: the runner hands it to the handler unchanged. The error the run returns wraps the
  Store's error and the context's cause, so both reach logs. A **Store** therefore keeps sensitive
  detail out of every error it returns, not only those of `Commit`, `Renew` and `Load`.
- **Resume refuses a Run State naming another run.** The run id is what every idempotency key a
  resumed run hands its handlers is built from, so a **Store** that returned another run's Run
  State would have this run send that run's keys, and a provider deduplicating by key could answer
  with that run's results. `Resume` checks the loaded Run State's run id against the one it was
  given, before anything else in it, and refuses a mismatch with `*RunIDMismatchError`.
  `MemoryStore` refuses a `Commit` whose Run State names a run other than its session's.
- **Resume refuses loop progress no walk can continue from.** A `core.for_each` indexes the list it
  stored by its next pass, so a **Store** that returned a pass below 0 would panic the walk, and
  every later resume of the same Run State would panic alike. `Resume` refuses a `core.repeat` or
  `core.for_each` whose next pass is below 0, and a `core.for_each` whose next pass is past the end
  of its stored list, with `*InvalidRunStateError` before any step runs. Which loop is a
  `core.for_each` is read from the definition, not the Run State: a list stored empty round-trips
  through `encoding/json` as none.
- **The engine refuses an id holding a path separator.** A path is unique only while no step,
  **Block** or trigger id holds `.`, `/` or `#`. The SDK's loader holds every id to an identifier,
  but a definition built in Go reaches the engine without passing through it, so `Run` and `Resume`
  check the ids themselves, with or without a **Store**, and refuse with `*UnsafeIDError`.
- **`SemaphoreGuard`'s cap is advisory once a lease is lost.** Expiry frees the slot at once, so a
  holder that crashes cannot keep it, but `Use` can only cancel its function's context: a function
  that ignores it may still be using the resource while a new holder is admitted. A resource that
  needs hard exclusion enforces it itself.
- **A lease lost while the function returns nil is not an error from `Use`.** The function finished
  its work; the loss is visible to it through the context's cause, a `*LeaseLostError`, and `Use`
  reports only what the function and the release returned.
- **The idempotency key names a position, not a request.** It is built from the run id and the
  path alone, so it is stable across retries and resumes, and so is the **Checkpoint**, keyed the
  same way. What a step resolves as its input at that position can differ between attempts: a
  `core.try` retry runs its body again with the variables the failed attempt left, so a loop inside
  it restarts at pass 0 and a step there may resolve another input under a key it already used. A
  handler whose input can differ between attempts folds its resolved input into the key it sends a
  provider, and validates a loaded **Checkpoint** against its current input before continuing from
  it.
- **`ErrLeaseLost` is catchable.** A `core.try` may handle it, unlike a lost session: losing one
  resource's lease says nothing about who owns the run, and retrying the step acquires a new one.
- **A resumed `core.try` body restarts at attempt 1** with a fresh retry budget. The retry count is
  Go-local state of the walk and is not persisted. The leaves already succeeded under it are
  skipped.
- **A resumed run's record lists a completed loop's passes without their body accounts.** The Run
  State carries each succeeded Step's record (resolved input, output, duration) and the run's start
  time, so the record of a resumed run is continuous. A loop in progress keeps its pass count and
  not its passes' accounts, so each `core.repeat` or `core.for_each` pass completed before the
  resume is listed as succeeded with no Steps, inputs, outputs or duration. A completed loop keeps
  each pass's index, status, duration and error, and none of its body's Steps. Passes run after the
  resume are recorded in full. A container in progress at the resume (a fork, a try or a loop)
  reports its duration from the resume, not from its original start. Keeping
  each completed pass's accounts in the Run State was rejected: every commit would grow with the
  passes run.
- **`core.end`, `core.fail`, `core.stop` and `core.return` always re-run.** None reaches outside the
  run, and a replay would return "continue" where one stops the run or the **Block** call
  (ADR-0036).
- **A resumed `core.repeat` already at or above the ceiling fails immediately** with the ceiling
  error, rather than running one more pass.
- **A handler's panic releases the session as it unwinds.** The engine recovers nothing: the panic
  reaches the **Host** as it was raised. On its way out the keepalive is stopped and the session
  closed, so a **Host** that recovers can resume the run at once instead of finding it held by a
  session renewed for as long as the process lives. No final commit is made, so the run resumes
  from its last one.
- **A Step's Checkpoint is deleted by the commit that records its success** and kept when it fails
  or is interrupted, so the next attempt loads it.
- **The engine bounds each `Commit`, `Renew` and `Close` by the session's TTL.** `Commit` and
  `Close` run on a context the caller's cancellation and deadline do not reach, so a cancelled run
  still records the step that succeeded and lets its session go; a context with no end at all would
  let a **Store** stalled on its backend hold the run's goroutine forever, out of reach of the
  **Host**'s own timeout. So each call's context ends one TTL after it is made, and a `Commit` or
  `Renew` that fails at that bound loses the session like any other failure. The bound reaches only
  a **Store** that returns once its context is done, and a TTL is long, so a **Store** still bounds
  its own calls to its backend.

## Considered options

- **Event replay.** Persist every event and rebuild state by re-applying them. It makes the
  Run State a derived value, at the price of a replay engine whose result must equal the original
  walk's for every future change to the engine, and whose events must be re-applied against host
  functions that may be impure. The runner reads stored data and never re-applies events.
- **A persisted cursor.** Store where the walk was. The interpreter's position is its Go stack, so
  a cursor is a serialised stack that must be rebuilt in every container, **Block** call and `try`.
  Memoizing by path needs none of it, and the cost of a re-walk is a map lookup per committed step.
- **A `Limiter` that only counts holders.** A resource guarded by a counter says how many may hold
  it, not that access is mediated, and a node author can reach the resource without asking. A
  `ResourceGuard` is how a resource is reached; limiting concurrency is one policy it may apply.
  Leases also expire, which a count does not: a holder that crashes cannot keep a slot forever.
- **Plain string resource names.** `Use(ctx, "claude", ...)` is checked at run time, so a typo or a
  wrong type is a failed run, and a rename is a search. A `ResourceKey[T]` makes a wrong type a
  compile error and a rename one edit.
- **Encrypting inside the port.** A `Store` or guard that encrypts would make the runner's
  guarantee depend on a backend it does not see. Each caller handles the sensitivity of what it
  saves.

## Consequences

- **Delivery is at-least-once.** A step that crashed after its effect and before its commit runs
  again on resume. The idempotency key and attempt number are how a handler applies it once.
- **A Host implements the Store once** and gets resume for every workflow. The compare-and-set
  on the version, not the session, is what it must get right.
- **Every Host handler call costs a commit.** That is the price of counting attempts durably.
- **Every commit carries the whole Run State**, so its cost grows with the size of the run: the
  outputs of every root step that succeeded stay in it to the end, because a resume replays them, and
  a `core.for_each` carries its list for as long as it runs. A long sequential workflow pays for its
  whole prefix on each commit. The port treats the Run State as opaque, so a **Store** implementer
  who needs less is free to store it by pieces, writing only what changed since the version it
  holds, without the engine knowing. A run without a **Store** snapshots and copies nothing.
- **A `core.try` around a long loop grows every commit with the loop's passes.** A retry runs the
  try's body again from pass 0 and numbers each attempt one higher than the last at that path, so
  the attempt number of every Step in every finished pass stays in the Run State until the try's
  body ends, one entry per pass per Step. Each commit inside that body carries them all, so its size
  grows with the passes run. Nothing bounds this short of the try ending; a **Store** that keeps the
  Run State in pieces writes only the entries a commit added.
- **`MemoryStore` keeps every run until it is forgotten.** It creates a run's data on its first
  write and holds it, journal included, until `Forget` removes it, so it is meant for tests and
  short-lived single-process **Hosts**.
- **Everything is in `hatua.dev/runner`.** The SDK gains nothing, and a **Host** that only reads
  definitions carries no persistence.

# A run reports to Observers and runs under an execution context

The runner reports a run, each of its Steps and each attempt of a Step to the Observers a Host
registers, and logs through the vipengele logger. Both read the vipengele **Execution context**
carried in the `context.Context`, so a record and a span of one run share an identity. The runner
([ADR-0030](0030-the-runner-is-its-own-module.md)) therefore requires `go.vipengele.org/commons`,
which has no dependencies of its own.

## Decisions

**A run is an execution context, and so is each Step.** `Run` and `Resume` start a child of the
context the Host passes, with `execctx.Entry`, and close it when the run ends. The node carries the
properties `run_id`, `workflow`, `workflow_version` and `trigger`. Each Step starts a child of its own, carrying `step`
and, once an attempt starts, `attempt`, so the branches of a concurrent fork
([ADR-0040](0040-a-concurrent-fork-is-bounded-per-fork-and-fails-on-its-first-outcome.md)) never
overwrite one another's `step`, and a Handler's own records name its Step. A Step replayed from the
journal on resume runs nothing and starts no node. The node's ID is new on a resume and `run_id` is
not, so `run_id` is what joins a run's records across a resume.

**Logs and Observer events carry identity, never data.** The runner never writes a trigger
payload, a Step's resolved input or its output to a log record at any level, and no Observer event
carries them. A failure is reported as the record reports it, its code, its message and its error
type, which the runner already withholds for a lost Session and a cancellation, and never as the
raw Go error, whose text can quote a Store's error or a resolved input. A Host reads that data from its own Store and Workflow Execution record by `run_id`.
The logger's redaction is a backstop for secrets under known keys and patterns, which Host data
does not reliably match.

**The logger is a Host's `*logging.Logger`, `Discard` by default.** `WithLogger` takes the vipengele
`*logging.Logger` and nothing else, and the runner calls only its methods that take a context.
A library that writes through a logger nobody configured chooses the Host's destination for it.

**An Observer is one interface with an embeddable no-op base.** `Observer` has `RunStarted`,
`RunFinished`, `StepStarted`, `StepFinished`, `AttemptStarted`, `AttemptFinished` and
`Checkpointed`. A `Started` method returns the context its work runs under, which is how the
adapter's spans nest run, Step, attempt and the Handler's own calls. `NopObserver` implements every
method, so an Observer embeds it and overrides the events it wants. `WithObserver` is additive and
calls Observers in registration order. A Step replayed on resume fires no event. Run State commits
are not events: they are the Store's.

**An Observer cannot change a run.** Events are emitted outside the persister's lock and the
recorder's serialisation, so a slow Observer delays only the goroutine that emitted the event. A
panic in an Observer is recovered and logged at warn level, and the remaining Observers still run.

## Considered options

- **A wrapping form, `Step(ctx, info, next)`.** Rejected: an Observer that never calls `next`
  changes the run's outcome, and the form has no place for a retry or a checkpoint.
- **Callbacks that return nothing.** Rejected: an adapter would keep a map of open spans and its
  spans could not parent a Handler's calls.
- **One node per run, with `step` passed as a log attribute.** Rejected: a Handler's own records
  would name the run and no Step.
- **Smaller interfaces per event group joined by a union.** Rejected: registration becomes untyped
  or four options, for no gain a Host writing an Observer needs over embedding `NopObserver`.
- **Trigger payload and Step data at debug level through the Host's logger.** Rejected: the logs
  would hold Host data wherever debug is switched on.

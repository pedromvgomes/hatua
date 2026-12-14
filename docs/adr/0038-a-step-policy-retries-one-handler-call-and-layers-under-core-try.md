# A Step's Policy retries one handler call and layers under `core.try`

A Host **Component** **Step** may declare `policy: { attempts, backoff_ms, timeout_ms }`. The runner
retries the handler call in place, with the same idempotency key and a rising attempt number, and
cancels an attempt whose deadline expires. `core.try` keeps its own retry under `with:`
(ADR-0013): the two are different units of work and both stay.

## Decisions

- **A structural `policy:` key, valid on Host Component Steps only.** `core.*` and `block.*` Steps are not Host Component Steps. `with:` belongs to the
  Component Manifest, so a reserved field there would collide with Host-declared ones. A `core.*` or
  `block.*` Step carrying a Policy is a diagnostic: outcome nodes and containers are not retried in place, and
  `core.try` already owns the retry of a region.
- **Layered, budgets multiply.** A Step's failure reaches an enclosing `core.try` only once its
  Policy is spent; the try then re-runs its body, whose Steps each get a fresh Policy budget. A try
  of N attempts around a Step of M attempts runs the handler up to N × M times.
- **`timeout_ms` bounds each attempt.** Total time is derivable from the definition, and nothing
  about elapsed time has to be persisted. Expiry is a `*TimeoutError` (`error.type` `timeout`),
  distinct from the run's own cancellation, which stays uncatchable; it is retried within the Policy
  and catchable by a `core.try` once the Policy is spent. A handler that ignores its context is not
  preempted.
- **A handler marks an error non-retryable by wrapping it** (`runner.NonRetryable(err)`). The
  wrapped error reaches `core.try` and the record unchanged, so `error.type` and the message are
  the handler's own. Whether an error is catchable is a separate question and is unaffected.
- **The retry budget is not persisted.** As with `core.try`, a resume restarts the Step at attempt
  budget 1 of M while its attempt number keeps rising from `RunState.Attempts` (ADR-0035).
- **Accounting is `core.try`'s.** `Result.Steps` lists Steps in the order they completed and never a failed attempt, so a Step that fails twice and then succeeds is one entry; the record keeps the last attempt. The attempt number a handler sees is what shows the retries.

## Considered Options

- Separate `retry:` and `timeout_ms:` keys: a Step key per policy field.
- Retiring `core.try`'s retry: loses retrying a multi-step region and breaks ADR-0013.
- Step policy as an implicit `core.try`: hides the nesting and ties attempt accounting to a body scope.
- A deadline over the whole Step: needs a persisted start time to survive a resume.

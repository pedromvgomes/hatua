---
about: "A lost Execution Session ends the run failed (session_lost) only because it is recognised by the run's own identity and every cancellation path reads context.Cause, not ctx.Err(); a foreign SessionLostError from a Handler is an ordinary step failure"
saw:
  - source/runner/board.go
  - source/runner/engine.go
  - source/runner/record.go
  - source/runner/errors.go
  - source/runner/runstate.go
---
- `persister.lose` wraps a session loss in an unexported `*runLoss` that carries a per-run owner
  token, cancels the run's context with it as the cause and returns it from the refused commit or
  renewal. `persister.ownsLoss(err)` is the one test for "this run's own loss"; walk's status
  switch, the `core.try` catch check, the journal's interrupted/failed split and the record all
  use it. A `*SessionLostError` a Handler returns from another run (a child workflow on another
  Engine) carries no matching owner, so it is an ordinary, catchable step failure.
- board.go builds its `cancelError` from `context.Cause(ctx)` at each cancellation check, so the
  loss stays in the error chain. A check that reads `ctx.Err()` yields `context.Canceled`, the loss
  is invisible, and the run ends `cancelled` instead of `failed`.
- The record shows a fixed `session_lost` message for the run's own loss, never the Store's error
  text, which stays in the Go error chain only.
- The keepalive derives from `context.WithoutCancel` and ends only through `stop()`, so a caller's
  cancel does not let the session lapse while an uncooperative Handler is still running.

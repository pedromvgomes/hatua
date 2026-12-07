---
about: "A lost Execution Session ends the run failed (session_lost) only because every cancellation path reads context.Cause, not ctx.Err(); a new cancellation path that reads ctx.Err() turns a lost session into a cancelled run"
saw:
  - source/runner/board.go
  - source/runner/engine.go
  - source/runner/record.go
  - source/runner/errors.go
---
- The engine cancels a run's context with a `*SessionLostError` as its cause when a keepalive
  `Renew` or a `Commit` finds the session gone (engine.go, `Run` wraps ctx in
  `context.WithCancelCause`). board.go builds its `cancelError` from `context.Cause(ctx)` at each
  cancellation check (board.go:75, :366, :656), so the loss stays in the error chain.
- `Run`'s status switch tests `errors.Is(err, ErrSessionLost)` before the cancelled case and maps it
  to `StatusFailed`; record.go's `errorCode` does the same check first and returns `session_lost`.
  A cancellation check that reads `ctx.Err()` instead yields `context.Canceled`, the loss is
  invisible, and the run ends `cancelled` rather than `failed`.
- `isCatchable` (errors.go) refuses anything matching `ErrSessionLost`, so no `core.try` catches a
  loss and keeps a worker running that no longer owns its run.

---
about: "A Step policy's per-attempt deadline lives on a derived context, so invoke classifies cancellation by the run's own ctx before it looks at the attempt's, and a core.try never sees a run cancellation as a timeout"
saw:
  - source/runner/board.go
  - source/runner/errors.go
  - source/runner/policy_test.go
---
- `invoke` in board.go runs the handler on `context.WithTimeout(ctx, timeout)` and, on a handler error,
  checks `ctx.Err() != nil` (the run's context) first and only then `bounded.Err()`. Reversing the
  order turns a cancelled run whose attempt also had a deadline into a catchable `*TimeoutError`, which
  a `core.try` handler then swallows. The tests in policy_test.go cancel the run with a deadline set.
- `*NonRetryableError` is transparent (its `Error`, `Unwrap` and error type are the handler's own) and
  `isCatchable` (errors.go) does not know it: it stops the policy loop only, so an enclosing
  `core.try` still catches the handler's error and its body retries. Conflating the marker with
  uncatchability would make a refused request end the run instead of reaching the try's handler.
- `milliseconds` in board.go saturates: `time.Duration(ms) * time.Millisecond` wraps negative above
  ~9.2e12 ms, and a negative backoff fires the timer at once, retrying with no wait.

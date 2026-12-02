---
about: "A core.try catches a failure only if no uncatchable error is anywhere in its chain; a StepError means catchable, so the repeat-ceiling error is returned bare and a cancel is wrapped in cancelError"
saw:
  - source/runner/errors.go
  - source/runner/board.go
  - source/runner/engine.go
---
- `isCatchable` (errors.go) is `!errors.As(err, &uncatchable)`, where `uncatchable` is an unexported marker interface. `*cancelError` and `*RepeatCeilingError` implement it, so wrapping them in a `*StepError` does not make them catchable.
- `boardRun.repeat` returns `*RepeatCeilingError` itself, never inside a `*StepError`, because a `*StepError` is what a try's `failureOf` reads `error.step` and `error.message` from. `Engine.Run` therefore fills `FailedStep` from either type.
- `boardRun.try` passes any non-error flow (`flowEnd`, `flowReturn`) straight through before it counts an attempt, so a `core.return` or `core.end` inside a try is never retried and never reaches the handler.
- A host error names its `error.type` by implementing `TypedError` (`ErrorType() string`); `errorType` maps a `*FieldError` to "decode" by name, because FieldError in node.go has no `ErrorType` method.

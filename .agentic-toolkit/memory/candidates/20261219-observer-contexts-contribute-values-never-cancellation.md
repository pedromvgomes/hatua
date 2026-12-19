---
about: "An Observer's Started method contributes only context values: the runner keeps its own Done, Err, Deadline and cancel cause, and the Session keepalive starts before RunStarted so a slow Observer cannot let the lease lapse"
saw:
  - source/runner/observer.go
  - source/runner/engine.go
  - source/runner/observer_test.go
---
- `started` (observer.go) wraps the context an Observer returns in an `observedContext`. Done, Err
  and Deadline come from the context the runner gave the Observer; `Value` reads the Observer's
  context. A returned context built on `context.Background()` therefore cannot detach a Handler
  from the caller's cancel or from a lost-Session cancel (`persist.lose`).
- `observedContext.Value` routes the `context` package's unexported cancelCtx key to the runner's
  own context, so `context.Cause` and `WithCancel` / `WithTimeout` on the result attach to the
  run's cancel. The key is captured at package init by probing `context.Cause`; the cause tests in
  observer_test.go fail if a Go release changes how `Cause` resolves it.
- Each Observer is handed a context marked with a token under `derivedKey{}`; a returned context
  that lacks the token is detached and falls back to the context it was given. A derived one is
  read once, so an absent key walks the chain once per wrapping level and not (k+1)^depth.
- `Engine.walk` (engine.go) starts the Session keepalive before `RunStarted`, on the context walk
  was given; only commits and the detached Close derive from the context `RunStarted` returned.
  The Run State creation Commit and `StartSession` happen before `RunStarted` (a refused run fires
  no run event), so their contexts do not derive from it.

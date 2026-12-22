---
about: "A parked run's wake condition and a core.try's attempt count live in the Run State (Waits, TryState.Attempt), because Session.Load never returns the Store's Park"
saw:
  - source/runner/store.go
  - source/runner/runstate.go
  - source/runner/resume.go
  - source/runner/board.go
---
- `Change.Park` (store.go) is what the Store keeps to answer `Due`, and `Session.Load` does not
  return it. The walk therefore keeps the same wake time or Signal name in `RunState.Waits`
  (runstate.go), and resume.go's `dueSchedule` re-derives readiness from `state.Waits` plus
  `Session.Inbox`. A change that stores a wake condition only in `Park` leaves a resumed walk
  unable to tell whether its wait has passed.
- `persister.retry` prunes everything beneath a `core.try`, `Waits` included, so a retried body's
  `core.wait` parks again on a new wake time. `TryState.Attempt` (runstate.go) is what stops
  `try()` (board.go) restarting at attempt 1 on every resume; without it a try with attempts >= 2
  around a wait and a failing Step never reaches its handler.
- `Store.Deliver` is idempotent per signal id for as long as the run has not succeeded, and
  `Runner.Signal` generates an id unless the caller passes `WithSignalID`; a Host that retries a
  Signal call must reuse its id.

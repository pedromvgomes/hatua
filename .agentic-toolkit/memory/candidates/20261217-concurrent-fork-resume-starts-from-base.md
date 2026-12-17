---
about: "a concurrent fork resumes from Base, never from a per-Branch variable snapshot, because a snapshot can be ahead of the outputs committed with it"
saw:
  - source/runner/board.go
  - source/runner/resume.go
  - source/runner/runstate.go
  - docs/adr/0040-a-concurrent-fork-is-bounded-per-fork-and-fails-on-its-first-outcome.md
---
- A commit reads the live variables of every registered Branch, so a Branch's variable snapshot can
  already hold a `core.set_var` write whose success is not yet committed: another Branch's commit
  took the snapshot between the write and its own commit. Resuming from that snapshot and
  replaying the `set_var` applies a self-referential write twice. `forkConcurrently` (board.go)
  therefore stores no per-Branch variables and starts every Branch from `Base`; `reapply`
  re-executes a committed `core.set_var` from the replayed outputs.
- Re-deriving is only sound when each `set_var` is a function of `Base` and replayed outputs. A
  Branch whose Run State holds progress at or beneath a `repeat`, `for_each`, `try`, nested fork or
  Block call that contains a `core.set_var` makes `rederivable` (resume.go) return
  `UnresumableBranchError`; the refusal is permanent for that Run State. The same ahead-of-commits
  race holds for a Block call's `Frame.Vars` inside a concurrent Branch, which is why that case is
  refused too.
- A concurrent `ForkState` has `Concurrent: true`, `Branches` and `Base` and never `Next` or
  `Vars`: Branches finish out of order. Each Branch Step's success is its own Output and journal
  entry at `<fork>.<id>`.

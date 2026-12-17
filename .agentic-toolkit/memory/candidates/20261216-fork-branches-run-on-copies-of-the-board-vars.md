---
about: "A sequential fork's branches each run on a copy of the Board's variables and merge their writes only when they finish; the Run State stores the selected branches and the running branch's copy, so a resume never re-evaluates a `when`"
saw:
  - source/runner/board.go
  - source/runner/scope.go
  - source/runner/runstate.go
---
- `boardRun.fork` (board.go) evaluates every `when` once, at fork entry, and stores the selected
  indices in `RunState.Forks` (`ForkState`, runstate.go). A resume runs `Branches[Next:]` and
  evaluates no `when`: a condition calling an impure function could answer differently the
  second time.
- Each branch runs in `scope.branch(branchVariables(base, …))` (scope.go), a copy of the Board's
  variables at fork entry that records the keys it writes. `mergeInto` copies only those keys
  into the Board when the branch finishes, so siblings never read each other's writes and the
  last write in declaration order wins. A branch that fails merges nothing; one ending in
  `core.end` or `core.return` merges.
- A finished branch other than the last commits `Next` and the merged Board variables in one
  commit (`branched`), so a resume neither re-runs it nor applies its writes twice.
- The runner executes only forks with `concurrent: false`; `executable` (engine.go) refuses a
  fork that `RunsConcurrently()`, which includes every fork the editor creates (`bornRegionsOf` in
  model/src/authoring.ts writes no `concurrent` key).

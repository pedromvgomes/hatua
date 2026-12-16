---
about: "RETURN_IN_CONCURRENT_BRANCH reads one Board at a time but follows a block call to find a `core.end`, because `core.end` ends the whole run through any depth of block calls while `core.return` only leaves its own block"
saw:
  - source/sdk/go/validity.go
  - source/packages/model/src/validity.ts
  - source/runner/board.go
  - source/conformance/definition/rules/fork-concurrency.yaml
---
- A `core.return` in a block a concurrent branch calls returns from that block, so the walk in
  `ReturnsInConcurrentBranches` (Go) and `returnsInConcurrentBranches` (TypeScript) stays on the
  branch's own Board and reports nothing for it.
- A `core.end` ends the run, and the runner passes `flowEnd` up through every block call
  (board.go), so two concurrent branches calling blocks that end would race for the outcome. The
  validators therefore search the called block, transitively and with a per-call visited set,
  and report on the CALL, never on the `core.end` itself: the same block is legal when called
  outside a concurrent branch.
- Go and TypeScript must agree; the shared scenarios are in
  `source/conformance/definition/rules/fork-concurrency.yaml`.

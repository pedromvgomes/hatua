---
about: "Scope rule: after a container, none of its body Steps are readable, and for_each/try are not readable either; only fork/repeat/map/ordinary steps stay in scope"
saw:
  - source/packages/model/src/scope.ts
  - docs/adr/0013-control-flow-nests.md
  - source/runner/scope.go
  - source/schemas/workflow-definition.schema.yaml
---
`collectUpstream` (scope.ts:~104-148) descends into a container's regions with `above` as ancestry but only pushes the container itself onto `earlier` when `!binds(step)`; `binds` = try or for_each (scope.ts:162). Children never join `earlier`. So the static contract is: a Step after a loop/fork/try cannot read any Step inside it (no "last iteration" or "array of iterations"); after for_each/try even the container is out of scope (item and error have no meaning after). Repeat declares no outputs ("binds nothing", ADR-0013). The runner holds the same line: each pass of a loop and each try attempt runs in `Scope.nested()` (source/runner/scope.go), which copies the step outputs and shares the Board's variables, so body outputs are re-recorded per pass and unreachable afterwards, while variable writes persist. A fork branch runs in `Scope.branch()` instead, on its own copy of the Board's variables that merges back when the branch finishes. Handler sees the try Step (error) plus everything above it, not the body (scope.ts:~137).

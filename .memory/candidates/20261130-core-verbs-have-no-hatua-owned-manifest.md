---
about: "The SDKs ship the core verb manifests from one YAML source, a Host's own core.* manifest still wins, and the React builder's lists still read only the Host's manifests"
saw:
  - source/schemas/core-manifests.yaml
  - source/sdk/go/core.go
  - source/packages/model/src/connections.ts
  - source/packages/react/src/layouts/Components.tsx
  - source/packages/react/src/layouts/Workflow.tsx
  - docs/adr/0014-namespace-roots-are-closed.md
  - docs/adr/0031-core-trigger-contracts.md
---
- `core-manifests.yaml` is the single source; `pnpm codegen` emits `sdk/go/core.gen.go` and `packages/schema/src/generated/core.ts`. The validators add the SDK entry for each core verb the caller does not declare (`withCoreManifests` in core.go and connections.ts); a caller's own entry wins.
- Only `validateDefinition`/`expressionRules` (and Go's `ValidateDefinition`/`ExpressionRules`) merge the set. `scopeFor`, `slotsFor`, `BoardScope`, `SlotsForStep` read whatever catalogue they are handed, so a UI reader calling them directly sees no core manifests.
- Components.tsx and Workflow.tsx render only the Host's manifest list, so a core step or trigger shows in the builder only if the Host declares it.
- `core.manual`/`core.schedule` contracts are in ADR-0031. The schema has no field `default` (placeholder + hint carry it) and `core.manual`'s `inputs` is a `map`-kind field whose entries are declarations.

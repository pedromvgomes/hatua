---
about: "The SDKs ship the core verb manifests from one YAML source, a Host's own core.* manifest still wins, and the React builder reads them merged in the manifest store"
saw:
  - source/schemas/core-manifests.yaml
  - source/sdk/go/core.go
  - source/packages/model/src/connections.ts
  - source/packages/services/src/manifests.ts
  - docs/adr/0014-namespace-roots-are-closed.md
  - docs/adr/0031-core-trigger-contracts.md
---
- `core-manifests.yaml` is the single source; `pnpm codegen` emits `sdk/go/core.gen.go` and `packages/schema/src/generated/core.ts`. A caller's own entry for a core verb wins (`undeclaredCoreManifests` in connections.ts).
- Two TS merges exist: `withCoreManifests` (validators) and `withCore` in services/src/manifests.ts (the builder's catalogue). `scopeFor`, `slotsFor`, `BoardScope`, `SlotsForStep` read whatever catalogue they are handed.
- The builder's manifest store appends the core set, so a React region reads one catalogue and merges nothing itself.
- `core.manual`/`core.schedule` contracts are in ADR-0031. The schema has no field `default` (placeholder + hint carry it).

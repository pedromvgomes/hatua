---
about: "A reachable Block's id is checked against the reference grammar by ValidateDefinition before the runner's checkIDs runs, so checkIDs holds only Step-id and Trigger-id checks and a Block id with a path separator is refused as COMPONENT_MALFORMED"
saw:
  - source/sdk/go/definition.go
  - source/sdk/go/load.go
  - source/sdk/go/validity.go
  - source/runner/engine.go
  - source/runner/errors_test.go
  - source/runner/engine_store_test.go
---
- `Engine.check` (engine.go) calls `hatua.ValidateDefinition` first and returns an
  `InvalidDefinitionError` when it reports anything; only then does it call `checkIDs`.
- A Block is reachable only through a `block.<id>` call. `ParseUse` (definition.go) accepts that
  verb only when `<id>` matches `identifierPattern` (load.go, `[A-Za-z_][A-Za-z0-9_]*`), and
  `UnknownComponents` (validity.go) raises `COMPONENT_MALFORMED` for any other.
- So a reachable Block id holding a path separator, such as `gr/eet`, is refused as
  `COMPONENT_MALFORMED` during validation, and `checkIDs` has no Block-id check: it covers Step
  ids and Trigger ids only, whose `UnsafeIDError` kinds are `step` and `trigger`.
- The Step-id and Trigger-id checks stay reachable, because a Go-built Definition skips the
  loader, and are tested in engine_store_test.go.

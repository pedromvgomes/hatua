---
about: "A Host-declared core.* manifest at a version the runner does not implement is refused as COMPONENT_UNKNOWN by the SDK validator, so the runner's UnsupportedStepError is not reached for it"
saw:
  - source/sdk/go/validity.go
  - source/runner/engine.go
  - source/runner/engine_test.go
---
- `UnknownComponents` (sdk/go/validity.go:416) accepts a Step whose manifest is held only when the
  verb is not under `core.`, or is in `coreStepVerbs`. A Host manifest `core.try@2` therefore does
  not make a Step at `core.try@2` known: `Run` and `Resume` return `InvalidDefinitionError`
  carrying `COMPONENT_UNKNOWN`.
- The runner's `UnsupportedStepError` (runner/engine.go:867) is raised after validation, so it
  never sees that Step. The `versionRefusals` table in runner/engine_test.go pins the actual
  refusal.

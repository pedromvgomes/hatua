---
about: "The SDK validator never validates variable values and SlotsFor returns flat per-entry slots for map fields, so the runner resolves variables itself and rebuilds the keyed map"
saw:
  - source/sdk/go/validity.go
  - source/sdk/go/slots.go
  - source/runner/engine.go
  - source/runner/scope.go
---
- `ValidateDefinition` runs `UnknownComponents`, which reports COMPONENT_UNKNOWN for any `use` with no
  manifest. The SDK adds its own manifest for each `core.*` verb the caller does not declare
  (core.go, `withCoreManifests`), so a runner need not declare them. `NewEngine` seeds its per-verb
  field lookup from `hatua.CoreManifests()` and overlays the Host's manifests, so a Host's entry
  wins there as it does in the validator (engine.go).
- `ExpressionRules` checks Steps only (validity.go), so a variable's `value` template is never
  validated. `hatua.VariableSlot` (slots.go) is the typed Slot for it, and `Engine.Run` resolves
  variables through it in declaration order before any Step (engine.go, `seedValue`). A literal that
  does not match its `t` is therefore refused at run time, not at validation.
- `hatua.SlotsFor` returns one flat Slot per map entry, named `<field>.<key>`, and never the keyed
  object a `kind: map` field promises. `Scope.ResolveStep` rebuilds the object itself (scope.go). It
  also resolves a template in a `kind: text` field as text, which `expressions.Resolve` coerces
  only when the expected type is text; resolving with `TypeUnknown` hands a handler a float64 where
  a typed Node expects a string.

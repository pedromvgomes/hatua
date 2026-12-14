---
about: "Go's Policy.UnmarshalYAML checks keys, the !!int tag and the minimums itself because a yaml.Node's Decode does not inherit KnownFields(true) and truncates floats into ints"
saw:
  - source/sdk/go/definition.go
  - source/schemas/workflow-definition.schema.yaml
  - source/conformance/definition/invalid/step-policy-attempts-below-one.yaml
---
- `Policy.UnmarshalYAML` (definition.go) walks `node.Content` by hand. `node.Decode` runs a fresh
  decoder without `KnownFields(true)`, so an unknown key under `policy:` would be dropped silently;
  and yaml.v3 decodes `1.5` into an int as `1`, so the `!!int` tag is checked first.
- The bounds are checked at decode, not in `Definition.Validate`, because a decoded zero field is
  indistinguishable from an absent one: `attempts: 0` would otherwise load as one attempt. The schema's
  `minimum`s are the same bounds for the TS side (zod).
- The loader truncates a float into any other integer field too (`version: 1.5` loads as 1) while the
  TS schema rejects it; only `policy` is guarded.

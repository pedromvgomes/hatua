---
about: "Step.With in the Go SDK retags unquoted YAML timestamps to strings so Go and the TS core-schema parse see the same value for core.wait's until"
saw:
  - source/sdk/go/definition.go
  - source/sdk/go/validity.go
---
- yaml.v3 resolves an unquoted `until: 2030-01-31T09:00:00Z` to a `time.Time`, while the TS
  document parse (YAML core schema) keeps it a string. `With.UnmarshalYAML`
  (sdk/go/definition.go:167) retags untagged plain `!!timestamp` scalars under a Step's `with:` as
  strings (`timestampsAsText`, definition.go:180), so the validators judge the source text in both
  languages. An explicit `!!timestamp` tag is left alone.
- The retag lives on the `With` type rather than in `LoadDefinition` because the conformance runner
  decodes a `Definition` with `yaml.Unmarshal` directly. `Trigger.With` and `Variable.Value` are
  still plain maps and still decode a timestamp as `time.Time`.
- A date-only `2030-01-31` stays invalid for `until` in both languages: the shared instant
  predicate (`ValidInstantText` in sdk/go/expressions, `isInstantText` in packages/expressions)
  requires a time and an offset.

---
about: "The Go SDK's Step.With decodes through its own yaml.v3 decoder per Step, so yaml.v3's per-document alias check does not cover it and LoadDefinition's node budget is what bounds alias expansion"
saw:
  - source/sdk/go/definition.go
  - source/sdk/go/load.go
  - source/sdk/go/policy_test.go
---
- `With.UnmarshalYAML` (sdk/go/definition.go:167) calls `node.Decode`, which in yaml.v3 builds a
  fresh decoder with its own alias counters. The outer decoder never descends into a Step's `with`,
  so yaml.v3's alias-ratio check (a ratio per decoder, scaling from 0.99 at 400k decodes to 0.10 at
  4M, with no hard ceiling) restarts for every Step. A definition aliasing one anchor from many
  Steps' `with` could expand far past what one shared decoder would allow.
- `LoadDefinition` (sdk/go/load.go:35) therefore counts expansion first, in `withinNodeBudget`
  (load.go:76): only nodes reached through an alias are charged, against `maxDefinitionNodes`
  (load.go:65). Charging every node would refuse a large alias-free definition the TS side loads,
  which breaks the rule that Go rejects exactly what TS rejects. `rejectIntegerSpellings` follows
  aliases with no seen-set and relies on this guard.
- The tests that pin the boundary are in sdk/go/policy_test.go (an aliased document exactly at the
  budget loads, one alias over is refused, a 500,000-scalar alias-free `with` loads).

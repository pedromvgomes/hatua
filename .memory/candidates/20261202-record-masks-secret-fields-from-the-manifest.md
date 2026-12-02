---
about: "The run record replaces the value of every manifest field of kind secret with SecretPlaceholder in resolved_input; the masking keys off Engine.byUse, so only values passed through a manifest-declared secret field are hidden"
saw:
  - source/runner/record.go
  - source/runner/engine.go
  - source/runner/record_test.go
---
- `record.input` passes the resolved `with:` map through `masked(resolved, r.byUse[step.Use])`; the
  Handler still receives the real map. `byUse` is the manifest map `ResolveStep` types fields by,
  so a Host manifest overriding a core verb is the one consulted.
- A secret a Handler puts in its own error message or output is recorded verbatim: the record
  cannot recognise it. `node.go`'s `outOfRange` error prints a numeric value that does not fit its
  Go field, so a secret field given a numeric literal can surface there.

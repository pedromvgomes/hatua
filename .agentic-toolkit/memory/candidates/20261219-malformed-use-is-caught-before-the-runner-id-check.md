---
about: "A block id the runner would refuse as unsafe never reaches UnsafeIDError: ParseUse rejects it as COMPONENT_MALFORMED first, so the runner's block-id check has no test"
saw:
  - source/sdk/go/definition.go
  - source/sdk/go/validity.go
  - source/runner/engine.go
---
- `ParseUse` accepts `block.<id>` only when the id matches `identifierPattern`
  (`[A-Za-z_][A-Za-z0-9_]*`) in definition.go, and `UnknownComponents` in validity.go raises
  `COMPONENT_MALFORMED` for anything else before any block lookup.
- A block call such as `block.gr/eet` is therefore refused at validation. The runner's
  `UnsafeIDError` (engine.go) can still fire for a Step id or a Block declared and referenced
  under an identifier-shaped name, but a block id with a path separator is no longer a case a
  runner test can build.

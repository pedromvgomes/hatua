---
about: "A Host-function collision diagnostic's blocks value is hard-coded to publish, because definition-diagnostics.yaml has no EXPR_* rows"
saw:
  - "source/sdk/go/validity.go"
  - "source/packages/model/src/validity.ts"
---

`DefinitionDiagnostics` (generated from `schemas/definition-diagnostics.yaml`) has no entry for
`EXPR_FUNCTION_COLLISION` or for any other `EXPR_*` code. Every expression code that
`ExpressionRules` carries into definition diagnostics therefore sets `Blocks` to `BlocksPublish`
by hand rather than reading the table, and `functionDeclarations` follows that for the collision
(`source/sdk/go/validity.go`). The TypeScript twin does the same with `blocks: 'publish'`
(`source/packages/model/src/validity.ts`). Routing a new `EXPR_*` code through the table's `raise()`
would yield an empty `Blocks`.

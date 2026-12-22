---
description: A new generated Go file is listed in the Makefile's GENERATED and in codegen's gofmt call.
---

# List every new generated Go file in the Makefile's `GENERATED` and codegen's `gofmt` call

Both name Go outputs file by file. A file missing from `GENERATED` can be stale without
`make codegen-check` failing, and one missing from the `gofmt` call is committed unformatted.

## Applies to

A new `source/sdk/go/*.gen.go` written by `source/tools/codegen/src/index.js`.

## Example

A new `foo.gen.go` goes in `GENERATED` as `sdk/go/foo.gen.go`, and in the list of names
`index.js` passes to `gofmt -w`.

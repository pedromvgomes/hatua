# Hatua

An embeddable workflow designer. Read `CONTEXT.md` for the domain language,
`docs/adr/` for the decisions that constrain the code, and `docs/handoff.md` for
the design of record — what each region is, and why it is that shape.

## Go modules

`source/sdk/go` (`hatua.dev/go`) reads and validates Workflow Definitions; `source/runner`
(`hatua.dev/runner`) executes them and imports the SDK, never the reverse
(`docs/adr/0030-the-runner-is-its-own-module.md`). The runner's `go.mod` requires a released `hatua.dev/go` and carries no `replace`; the committed
`go.work` builds it against `source/sdk/go` locally and in CI. A change that spans both modules is
two pull requests: the SDK first and released, then the runner with its `require` set to that
release (`docs/adr/0034-go-modules-are-released-by-toleo.md`). CI holds every `go.mod` to that shape
with `.github/scripts/go-siblings/verify.sh`.

## Releases

Merging a pull request that adds `docs/release-notes/vX.Y.Z.md` is the release: the release workflow
tags the merge commit, publishes the npm packages and writes the GitHub Release
(`docs/adr/0032-a-release-is-the-merge-of-its-notes.md`). Nobody pushes a tag or edits a manifest's
`version`. The Go modules are released by toleo under their own `go/vX.Y.Z` and `runner/vX.Y.Z`
tags and mirrored to `hatua-go` and `hatua-runner`, never by the notes flow.

# Hatua

An embeddable workflow designer. Read `CONTEXT.md` for the domain language,
`docs/adr/` for the decisions that constrain the code, and `docs/handoff.md` for
the design of record — what each region is, and why it is that shape.

## Go modules

`source/sdk/go` (`hatua.dev/go`) reads and validates Workflow Definitions; `source/runner`
(`hatua.dev/runner`) executes them and imports the SDK, never the reverse
(`docs/adr/0030-the-runner-is-its-own-module.md`). The runner's `go.mod` requires a released
`hatua.dev/go` and replaces it with `../sdk/go`, so a change that spans both modules is one pull
request and never waits for an SDK release (`docs/adr/0033-the-runner-develops-against-the-sdk-beside-it.md`).
CI holds every `go.mod` to that shape with `.github/scripts/go-siblings/verify.sh`, and builds the
runner both inside the root `go.work` and with `GOWORK=off`, which builds it from its own `go.mod`.

## Releases

Merging a pull request that adds `docs/release-notes/vX.Y.Z.md` is the release: the release workflow
tags the merge commit, publishes the npm packages, mirrors the Go SDK and writes the GitHub Release
(`docs/adr/0032-a-release-is-the-merge-of-its-notes.md`). Nobody pushes a tag or edits a manifest's
`version`.

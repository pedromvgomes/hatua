# Hatua

An embeddable workflow designer. Read `CONTEXT.md` for the domain language,
`docs/adr/` for the decisions that constrain the code, and `docs/handoff.md` for
the design of record — what each region is, and why it is that shape.

## Go modules

`source/sdk/go` (`hatua.dev/go`) reads and validates Workflow Definitions; `source/runner`
(`hatua.dev/runner`) executes them and imports the SDK, never the reverse
(`docs/adr/0030-the-runner-is-its-own-module.md`). The runner's `go.mod` requires a released `hatua.dev/go` and carries no `replace`; the committed
`go.work` builds it against `source/sdk/go` locally and in CI. A change that spans both modules is one pull
request and one release: the runner declares `bump_on: [source/sdk/go]`, and toleo moves its `require`
to the SDK's planned version (`docs/adr/0034-go-modules-are-released-by-toleo.md`). CI holds every `go.mod` to that shape
with `.github/scripts/go-siblings/verify.sh`.

## Operations

Every operation is a target of the root `Makefile`: `make help` lists them, `make ci` is what a pull
request is held to, and `make go-check MODULE=source/runner` builds one Go module. Workflows install
a toolchain and call a target; they do not spell a command a developer could not run. A new check is
a new target, called by `ci-build` or `ci-test`. It needs GNU make 4.3 or newer (`brew install make`,
then `gmake`, on macOS).

## Releases

Merging toleo's release pull request is the release. toleo releases every module under its own
version and tag: the Go modules as `go/vX.Y.Z` and `runner/vX.Y.Z`, mirrored to `hatua-go` and
`hatua-runner` (`docs/adr/0034-go-modules-are-released-by-toleo.md`), and each `@hatua/*` npm
package as `npm/<name>/vX.Y.Z`, published with provenance
(`docs/adr/0036-the-npm-packages-are-released-by-toleo.md`). Nobody pushes a tag, creates a GitHub
Release or edits a manifest's `version`.

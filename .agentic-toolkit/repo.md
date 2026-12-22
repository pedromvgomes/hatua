# Hatua

An embeddable workflow designer. Read `CONTEXT.md` for the domain language,
`docs/adr/` for the decisions that constrain the code, and `docs/handoff.md` for
the design of record — what each region is, and why it is that shape.

## Go modules

`source/sdk/go` (`hatua.dev/go`) reads and validates Workflow Definitions; `source/runner`
(`hatua.dev/runner`) executes them and imports the SDK, never the reverse
(`docs/adr/0030-the-runner-is-its-own-module.md`); `source/runner/otel` (`hatua.dev/runner-otel`)
reports a runner's runs as OpenTelemetry traces, so that the runner requires nothing of
OpenTelemetry (`docs/adr/0041-the-opentelemetry-adapter-is-a-third-go-module.md`). A module's
`go.mod` requires a released version of each sibling it imports and carries no `replace`; the
committed `go.work` builds it against the sibling's source locally and in CI. A change that spans
modules is one pull request and one release: the runner declares `bump_on: [source/sdk/go]` and the
adapter `bump_on: [source/runner, source/sdk/go]`, and toleo moves each `require` to the sibling's
planned version (`docs/adr/0034-go-modules-are-released-by-toleo.md`). CI holds every `go.mod` to
that shape with `.github/scripts/go-siblings/verify.sh`.

## Operations

Every operation is a target of the root `Makefile`: `make help` lists them, `make ci` is what a pull
request is held to, and `make go-check MODULE=source/runner` builds one Go module. Workflows install
a toolchain and call a target; they do not spell a command a developer could not run. A new check is
a new target, called by `ci-build` or `ci-test`. It needs GNU make 4.3 or newer (`brew install make`,
then `gmake`, on macOS).

## Releases

Merging toleo's release pull request is the release. toleo releases every module under its own
version and tag: the Go modules as `source/sdk/go/vX.Y.Z`, `source/runner/vX.Y.Z` and
`source/runner/otel/vX.Y.Z`, served by go-vanity
(`docs/adr/0034-go-modules-are-released-by-toleo.md`), and each `@hatua/*` npm
package as `npm/<name>/vX.Y.Z`, published with provenance
(`docs/adr/0036-the-npm-packages-are-released-by-toleo.md`). Nobody pushes a tag, creates a GitHub
Release or edits a manifest's `version`.

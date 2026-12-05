# The runner develops against the SDK beside it

**Status: superseded** by [ADR-0034](0034-go-modules-are-released-by-toleo.md), which drops the
`replace` and releases both Go modules with toleo.

The runner (`hatua.dev/runner`, `source/runner`) requires the SDK (`hatua.dev/go`,
`source/sdk/go`) at a released version and replaces it with the SDK's own directory:

```
// source/runner/go.mod
require hatua.dev/go v0.1.1

replace hatua.dev/go => ../sdk/go
```

So the runner always builds against the SDK in the same commit. A change that needs new SDK surface
and the runner change that uses it are one pull request, and the SDK is never released so that the
runner can proceed. A release is for a version a Host should receive, never for unblocking
development.

This replaces the rule [ADR-0030](0030-the-runner-is-its-own-module.md) stated, that the runner
requires a released SDK and that work spanning both is an SDK change, an SDK release, then a runner
change. Everything else in ADR-0030 stands: the runner is its own module, it versions on its own,
and the SDK never imports it.

## The rules

- **A sibling is required at a tag and replaced by its directory.** The required version is one of
  the sibling's tags — a pseudo-version never — and `v0.0.0` only while the sibling has never been
  released. The `replace` names no version on either side and points at the sibling's directory.
  `.github/scripts/go-siblings/verify.sh` holds every `go.mod` in the repository to this, in CI.
- **CI keeps `GOWORK=off` and a tidy gate.** A `require` beside a directory `replace` resolves with
  no network and no `go.sum` entry for the sibling, so the runner builds from its own `go.mod`
  without `go.work`, and `go mod tidy -diff` fails a `go.mod` or `go.sum` the module alone would not
  produce.
- **A runner tag carries no `replace`.** Every consumer ignores a `replace` in a published `go.mod`,
  so one left in place builds here and fails for every Host. The runner is released from a
  **release commit**: the merge commit with only the runner's `go.mod` and `go.sum` changed — the
  `replace` dropped, `hatua.dev/go` required at the SDK tag the release needs, and the module tidied
  against it. The release commit is on no branch; only its tag is pushed, and the release builds and
  tests it with `GOWORK=off` before tagging, which compiles the runner against the released SDK as a
  Host will.
- **Release order is dependency-first, and only at release time.** A runner release that uses SDK
  code no SDK tag carries releases the SDK first — and the SDK's release is the whole lockstep of
  [ADR-0028](0028-one-tag-one-version.md). Both are notes in one pull request; the SDK is tagged
  before the runner's release commit is built.

## Considered options

- **Release before use** — ADR-0030's rule. It keeps every `go.mod` on `main` consumer-ready, at the
  price of splitting every change that spans the two modules into two pull requests with a release
  between them. Because the SDK releases with the eight npm packages, each split also publishes the
  whole npm surface for a change no Host asked for.
- **`go.work` alone, with no `replace`.** The workspace resolves the sibling locally, but a
  `GOWORK=off` build and `go mod tidy` then ask the module proxy for a version that does not exist
  yet and fail, so CI would have to drop both.
- **CI in workspace mode only.** It builds the runner against the SDK on the branch, but says
  nothing about the module on its own — a `go.mod` that builds only because `go.work` fills it in
  passes.
- **A pseudo-version of the SDK.** It names a commit rather than a release, so a runner tag would
  depend on an SDK nobody released.

## Consequences

- **`main` never proves the runner builds against a released SDK.** Both CI passes build it against
  the SDK source through the `replace`. That proof is made once, by the runner's release, against
  the tag it is about to depend on.
- **The runner's SDK requirement on `main` is a floor, not a build input.** The `replace` wins at
  every version, so raising the requirement — by hand or by Dependabot — changes no build. The
  version a Host gets is the one the runner's release commit sets.
- **`go.work` stays, and changes nothing.** It joins both modules for editor tooling and local
  commands; the `replace` already resolves the SDK to the same directory.
- **A tagged `go.mod` differs from `main`'s.** What a Host fetches at a runner tag requires the SDK
  tag with no `replace`, while `main` keeps the `replace` for as long as the two are developed
  together — which is always.

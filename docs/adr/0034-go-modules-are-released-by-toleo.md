# Go modules are released by toleo

The two Go modules, `hatua.dev/go` (`source/sdk/go`) and `hatua.dev/runner` (`source/runner`), are
released by [toleo](https://github.com/pedromvgomes/toleo) as modules of their own. `.toleo.yaml`
lists both, and the `toleo*.yml` workflows plan, tag, build, validate and ship them. The npm
packages are modules of the same release ([ADR-0036](0036-the-npm-packages-are-released-by-toleo.md)),
and a Go module is shipped by the `go-mirror` job where an npm package is shipped by the
`npm-release` job.

This replaces [ADR-0033](0033-the-runner-develops-against-the-sdk-beside-it.md), which kept a
`replace` in the runner's `go.mod`. Everything else in
[ADR-0029](0029-the-go-module-resolves-through-the-apex.md) and
[ADR-0030](0030-the-runner-is-its-own-module.md) stands: each module is served through the apex from
a read-only mirror, and the runner imports the SDK and never the reverse.

## The rules

- **Each module is a `registry` module, and the release ships its exported files to a mirror.**
  The go command resolves `hatua.dev/go` and `hatua.dev/runner` through the apex to a mirror, so
  toleo treats them as it does any Go module of a monorepo: the release pull request moves a
  dependent's `require` to the planned version and writes its `go.sum` lines before the tag exists,
  and the build stage builds and tests each module before it is tagged, with `GOWORK=off`
  against a proxy serving the planned versions (`toleo init --release`). Building a Go module is
  defined once, as `make go-check` in the root `Makefile`: a developer runs it locally, CI runs it
  in the workspace, and the build stage runs it from the module's own go.mod, so a release does not
  rebuild the module by its own recipe. The ship stage (`toleo-ship.yml`) commits what
  `toleo go mirror export` writes to the mirror's `main`, which is exactly the files toleo hashed,
  and tags the mirror with the module's tag less its prefix: `go/v0.2.0` is `v0.2.0` in `hatua-go`,
  and `runner/v0.1.0` is `v0.1.0` in `hatua-runner`. Nothing in a mirror is ever force-pushed, and a
  re-run converges: a mirror that already has the version is left alone, and a mirror tag whose tree
  is not the exported one fails the run before `main` moves.
- **The ship job runs in the `go-mirror` environment**, because that is where the mirror App's
  credentials live (the `WORKFLOWS_BOT_APP_ID` variable and the `WORKFLOWS_BOT_PRIVATE_KEY`
  secret), and it holds `contents: read` alone. The token it mints is scoped to the one mirror
  repository the module ships to. The npm packages ship in a separate environment, `npm-release`,
  which holds no mirror credential.
- **No `replace` on `main`.** toleo's `release-guardrails` check refuses a `replace` in a releasing
  module's `go.mod`, and a published `go.mod`'s `replace` is ignored by every consumer in any case.
  The runner's `go.mod` carries none. The committed `go.work` makes the runner build against
  `source/sdk/go` locally and in CI's workspace build.
- **A change spanning both modules is one pull request and one release.** The runner declares
  `bump_on: [source/sdk/go]`, so every SDK release is a runner release, and toleo rewrites the
  runner's `require hatua.dev/go` and its `go.sum` lines to the SDK's planned version in the release
  pull request. The runner's `go.mod` on `main` names the last released SDK, and nobody edits it.
- **Prefixed tags.** SDK tags are `go/vX.Y.Z` and runner tags are `runner/vX.Y.Z`. They share no
  namespace with the npm packages' `npm/<name>/vX.Y.Z` or with a bare `vX.Y.Z`, so two modules can
  never claim one tag.
- **The first toleo versions are greenfield.** The SDK's `initial_version` is `v0.2.0` and the
  runner's is `v0.1.0`. `verify.sh` accepts exactly two bare tags as versions of a Go module,
  `hatua.dev/go` `v0.1.0` and `v0.1.1` (`bare_versions`), as versions the runner's `require` may
  name.
- **CI verifies shape, not release.** `.github/scripts/go-siblings/verify.sh` holds every `go.mod`
  between releases: a sibling is required at one of its tags, `v0.0.0` only while it has none, and
  nothing is replaced. Ordinary CI builds the runner in workspace mode only; it does not build it
  with `GOWORK=off`, because no released SDK carries what the runner on `main` uses. toleo's build
  stage builds each module from its own `go.mod`, which is where that proof is made.
  `toleo check` is not part of ordinary pull-request CI. A release pull request names a sibling
  version that is tagged only once it merges, so the sibling check accepts the versions in
  `.toleo/release.yaml`, and `go-tidy` resolves them from the proxy `toleo init --release` serves.

## Operations are make targets

The root `Makefile` is the one place a command on this repository is spelled: installing, building,
testing, checking, generating and deploying, for the packages (which it runs through pnpm and turbo)
and for the Go modules alike. Workflows install a toolchain and call a target, and a developer runs
the same target. The Makefile needs GNU make 4.3 or newer, which the ubuntu runners ship, and says so
when it is older. A release that built by its own recipe would drift from what CI builds, and an
adopter of toleo would have a second place to keep in step.

## The first release

Both modules have no tag, so the first release pull request plans `go/v0.2.0` and `runner/v0.1.0`
together and sets the runner's `require` to `v0.2.0`. The SDK ships to `hatua-go` before the
runner's build, tag and ship stages run, so the runner is never published ahead of what it
requires.

## Considered options

- **Keep the `replace` and patch it at release time.** `release-guardrails` refuses a `replace` in a
  releasing module, and a release commit that exists on no branch is a second `go.mod` nobody
  reviewed.
- **Reuse a version the proxy has seen for the SDK's first toleo release.** The Go proxy and the
  checksum database remember every version of `hatua.dev/go` they served, `v0.1.0` and `v0.1.1`.
  Content published under a remembered version differs from its recorded checksum and fails every
  consumer's build. The existing bare tags and GitHub Releases are therefore never deleted, and the
  SDK's first toleo version is new.
- **A bare tag shared with the npm packages.** One `vX.Y.Z` would have to mean an npm release and a
  Go module release at once.
- **`distribution: assets`.** It leaves a dependent's `require` unbumped and writes no `go.sum`
  lines, which makes a change spanning both modules two releases with a hand-made edit between
  them. A module the go command resolves through a mirror is `registry`.
- **`git subtree split` for the mirror.** It keeps the module's history in the mirror, but its
  files are not the ones toleo hashed (the root `LICENSE` fallback differs), so a dependent's
  `go.sum` line would not match what the go command downloads.

## Consequences

- **A Go module releases on its own.** An SDK fix is not an npm release, and an npm release is not an
  SDK version.
- **The managed toleo pins are not excluded from Dependabot.** `.github/dependabot.yml` is rendered
  by gt, which has no per-path exclusion, so a bump of an action pinned in a managed toleo file is
  `toleo repo check` drift, resolved in toleo's template or by closing the bump. Tracked as
  pedromvgomes/hatua#199, blocked by pedromvgomes/gt#111.

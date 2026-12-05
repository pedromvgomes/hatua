# Go modules are released by toleo

The two Go modules, `hatua.dev/go` (`source/sdk/go`) and `hatua.dev/runner` (`source/runner`), are
released by [toleo](https://github.com/pedromvgomes/toleo) as modules of their own. `.toleo.yaml`
lists both, and the `toleo*.yml` workflows plan, tag, build, validate and ship them. The npm
packages stay with the notes flow ([ADR-0032](0032-a-release-is-the-merge-of-its-notes.md)), and
`release.yml` neither tags a Go module nor pushes to a mirror.

This replaces [ADR-0033](0033-the-runner-develops-against-the-sdk-beside-it.md), which kept a
`replace` in the runner's `go.mod`, and takes the Go module out of the lockstep of
[ADR-0028](0028-one-tag-one-version.md). Everything else in
[ADR-0029](0029-the-go-module-resolves-through-the-apex.md) and
[ADR-0030](0030-the-runner-is-its-own-module.md) stands: each module is served through the apex from
a read-only mirror, and the runner imports the SDK and never the reverse.

## The rules

- **The release ships to a mirror, and toleo does nothing else to make a module fetchable.** Both
  modules use `distribution: assets`. The ship stage (`toleo-ship.yml`) moves the mirror's `main`
  to `git subtree split --prefix <module dir>` of the release commit, so the mirror's `main`
  fast-forwards, and tags the mirror with the module's tag less its prefix: `go/v0.2.0` is `v0.2.0`
  in `hatua-go`, and `runner/v0.1.0` is `v0.1.0` in `hatua-runner`. Nothing in a mirror is ever
  force-pushed, and a re-run converges: a mirror that already has the version at the same commit is
  left alone, and a mirror tag naming another commit fails the run before `main` moves.
- **The ship job runs in the `npm-release` environment**, because that is where the mirror App's
  credentials live (the `WORKFLOWS_BOT_APP_ID` variable and the `WORKFLOWS_BOT_PRIVATE_KEY`
  secret). The token it mints is scoped to the one mirror repository the module ships to.
- **No `replace` on `main`.** toleo's `release-guardrails` check refuses a `replace` in a releasing
  module's `go.mod`, and a published `go.mod`'s `replace` is ignored by every consumer in any case.
  The runner's `go.mod` carries none. The committed `go.work` makes the runner build against
  `source/sdk/go` locally and in CI's workspace build.
- **A change spanning both modules is two pull requests.** The SDK change merges and is released
  first; the runner's `require hatua.dev/go` is then set to that release by hand, in the pull
  request that uses the new surface. toleo leaves the requires of an `assets` module unbumped, so
  nothing rewrites it. Both modules are onboarded so the guard can judge the runner's `require`
  against a module whose tags toleo knows.
- **Prefixed tags.** SDK tags are `go/vX.Y.Z` and runner tags are `runner/vX.Y.Z`. They never share
  a namespace with the notes flow's bare `vX.Y.Z`, so a notes release and a module release can
  never claim one tag.
- **The first toleo versions are greenfield.** The SDK's `initial_version` is `v0.2.0` and the
  runner's is `v0.1.0`. `verify.sh` accepts exactly two bare tags as versions of a Go module,
  `hatua.dev/go` `v0.1.0` and `v0.1.1` (`bare_versions`), as versions the runner's `require` may
  name.
- **CI verifies shape, not release.** `.github/scripts/go-siblings/verify.sh` holds every `go.mod`
  between releases: a sibling is required at one of its tags, `v0.0.0` only while it has none, and
  nothing is replaced. Ordinary CI builds the runner in workspace mode only; it does not build it
  with `GOWORK=off`, because no released SDK carries what the runner on `main` uses. toleo's build
  and validate stages build each module from its own `go.mod`, which is where that proof is made.
  `toleo check` is not part of ordinary pull-request CI.

## The first release

1. Release the SDK alone with `toleo release --skip source/runner`. A plan releasing both is
   refused with `unreleased-dependency` for the runner's `require`.
2. Once `go/v0.2.0` is tagged and the mirror serves `v0.2.0`, change the runner's `require` to
   `v0.2.0` in an ordinary pull request and run `GOWORK=off go mod tidy`.
3. Release the runner.

The runner declares no `bump_on`, so an SDK release does not plan a runner release: the runner
releases when its own files change, and the hand-made move of its `require` is such a change.
`bump_on` would plan a runner release for every SDK release, and the guard accepts it as long as the
`require` names any tagged SDK version, so it would ship a runner version that carries none of the
SDK change. The first release is a person's step.

## Considered options

- **Keep the `replace` and patch it at release time.** `release-guardrails` refuses a `replace` in a
  releasing module, and a release commit that exists on no branch is a second `go.mod` nobody
  reviewed.
- **Reuse a version the proxy has seen for the SDK's first toleo release.** The Go proxy and the
  checksum database remember every version of `hatua.dev/go` they served, `v0.1.0` and `v0.1.1`.
  Content published under a remembered version differs from its recorded checksum and fails every
  consumer's build. The existing bare tags and GitHub Releases are therefore never deleted, and the
  SDK's first toleo version is new.
- **A bare tag shared with the notes flow.** One `vX.Y.Z` would have to mean an npm release and a
  Go module release at once, and the notes flow refuses a notes file whose tag exists.

## Consequences

- **A Go module releases on its own.** An SDK fix is not an npm release, and an npm release is not an
  SDK version.
- **The managed toleo pins are not excluded from Dependabot.** `.github/dependabot.yml` is rendered
  by gt, which has no per-path exclusion, so a bump of an action pinned in a managed toleo file is
  `toleo repo check` drift, resolved in toleo's template or by closing the bump. Tracked as
  pedromvgomes/hatua#199, blocked by pedromvgomes/gt#111.

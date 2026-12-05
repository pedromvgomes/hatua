---
about: "The runner's go.mod carries no replace and toleo leaves a dependent's require of an assets module unbumped, so a change spanning the SDK and the runner is two releases, SDK first"
saw:
  - .toleo.yaml
  - source/runner/go.mod
  - .github/scripts/go-siblings/verify.sh
  - docs/adr/0034-go-modules-are-released-by-toleo.md
---
- `.toleo.yaml` declares both Go modules with `distribution: assets`; toleo's guard refuses a plan
  that releases the runner while its `require hatua.dev/go` names a version with no `go/` tag
  (`unreleased-dependency`). `toleo release --skip source/runner` releases the SDK alone.
- toleo never rewrites a require of an `assets` module, so after the SDK is tagged the runner's
  require is moved by hand in an ordinary pull request. `bump_on: [source/sdk/go]` makes every SDK
  release cascade a runner release that stays refused while that require is stale.
- Until the runner requires a `go/` tag, `verify.sh`'s `bare_versions` (hatua.dev/go v0.1.0 and
  v0.1.1, the notes flow's bare tags the proxy remembers) are the only bare versions it accepts.
- `GOWORK=off` builds of the runner cannot pass between releases: the published v0.1.1 lacks the
  SDK API the runner on main uses.

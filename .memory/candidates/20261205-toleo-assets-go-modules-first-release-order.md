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
  require is moved by hand in an ordinary pull request. The runner declares no `bump_on`: with it,
  every SDK release plans a runner release, and the guard accepts that while the require names any
  tagged SDK version, so it ships a runner that carries none of the SDK change.
- Until the runner requires a `go/` tag, `verify.sh`'s `bare_versions` (hatua.dev/go v0.1.0 and
  v0.1.1, the notes flow's bare tags the proxy remembers) are the only bare versions it accepts.
- `GOWORK=off` builds of the runner cannot pass between releases: the published v0.1.1 lacks the
  SDK API the runner on main uses.

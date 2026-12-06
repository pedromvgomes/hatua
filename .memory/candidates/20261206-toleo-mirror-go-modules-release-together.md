---
about: "The Go modules are registry modules whose mirror holds toleo's exported files, so an SDK and runner change is one release in which toleo rewrites the runner's require and go.sum"
saw:
  - .toleo.yaml
  - .github/workflows/toleo-ship.yml
  - .github/workflows/toleo-build.yml
  - docs/adr/0034-go-modules-are-released-by-toleo.md
---
- `.toleo.yaml` declares both Go modules with the default `registry` distribution. `distribution:
  assets` would leave the runner's `require hatua.dev/go` unbumped and write no `go.sum` lines, so
  a plan releasing both is refused (`stale-dependency`).
- The runner declares `bump_on: [source/sdk/go]`: every SDK release plans a runner release, and the
  release pull request rewrites the runner's require and `go.sum` to the SDK's planned version.
- The runner is validated before the SDK is published because `toleo init --release` (GOWORK=off, a local
  proxy serving the planned versions) is the environment of toleo-validate.yml, the only stage that builds; toleo-build.yml builds nothing.
- A mirror must hold exactly what `toleo go mirror export` writes, so toleo-ship.yml commits the
  exported tree on the mirror's main and tags it; `git subtree split` would not reproduce the zip
  hashes in the dependents' `go.sum`.

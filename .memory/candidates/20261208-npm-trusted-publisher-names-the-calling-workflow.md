---
about: "npm trusted publishing for @hatua/* names toleo.yml (the caller) and the npm-release environment, because a reusable workflow's OIDC token names its caller; provenance and the publish live in toleo-ship.yml's npm job"
saw:
  - .github/workflows/toleo-ship.yml
  - .github/workflows/toleo.yml
  - docs/adr/0036-the-npm-packages-are-released-by-toleo.md
---
- The npm job in toleo-ship.yml runs in environment `npm-release` with `id-token: write`. The OIDC
  token of a reusable workflow names the workflow that called it, so the trusted publisher each
  `@hatua/*` name binds on npmjs.com is `toleo.yml`, not `toleo-ship.yml`. A publisher still bound
  to a workflow that no longer exists is refused at publish.
- `pipeline.stages.ship.permissions` in `.toleo.yaml` is a ceiling every ship caller receives, so
  each job in toleo-ship.yml declares the narrower grant it uses; the Go mirror job runs in
  `go-mirror` with `contents: read`.
- The ship job has no checkout and runs no repository code while the OIDC token can be minted.
  The tarball is built in toleo-build.yml (where dependency code runs), so the ship job re-checks
  its manifest against the tagged commit and publishes a tarball it re-packs from the verified
  tree: GNU tar and node-tar disagree on where an archive ends, and publishing the artifact's own
  bytes would let a member behind a lone zero block through.

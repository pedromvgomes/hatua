# The npm packages are released by toleo

**Status: accepted.** Supersedes [ADR-0028](0028-one-tag-one-version.md) and
[ADR-0032](0032-a-release-is-the-merge-of-its-notes.md).

The eight `@hatua/*` packages that reach npm, `@hatua/document`, `@hatua/expressions`,
`@hatua/layout`, `@hatua/model`, `@hatua/react`, `@hatua/schema`, `@hatua/services` and
`@hatua/sdk`, are released by [toleo](https://github.com/pedromvgomes/toleo) as modules of their
own, beside the two Go modules of [ADR-0034](0034-go-modules-are-released-by-toleo.md). `.toleo.yaml`
lists all ten, and the `toleo*.yml` workflows plan, tag, build, validate and ship them. Each
package has its own version and its own tag, and a release pull request that toleo opens is the
only place a version is written.

## The rules

- **Versions are independent.** A release lists the packages that changed and the packages a
  `bump_on` cascade reaches, and no others. `@hatua/sdk` has consumers that never install
  `@hatua/react`, so a fix confined to `@hatua/react` does not move its version. The argument of
  ADR-0028 was that a package published alone strands every Host that pins it exactly. The cascade
  answers it: a package's release is a release of every package that depends on it, so a pinned
  dependent always has a version that names what was just released.
- **The cascade follows each manifest's direct `@hatua/*` dependencies.** Every module in
  `.toleo.yaml` declares `bump_on` for each `@hatua/*` package its manifest depends on directly.
  toleo follows those edges to a fixed point, so a transitive dependent is reached through the
  modules between. A dependent is packed against the version just released: pnpm rewrites each
  `workspace:*` to that exact version at pack time. Deselecting a changed dependency from a plan
  breaks the chain, and is the releaser's deliberate choice. A dependency added to a manifest
  without a `bump_on` line is not caught until toleo checks dependency edges
  ([pedromvgomes/toleo#163](https://github.com/pedromvgomes/toleo/issues/163)).
- **Tags are prefixed.** A package's tag is `npm/<name>/vX.Y.Z`, with `npm/sdk` for `@hatua/sdk`,
  and shares no namespace with `go/`, `runner/` or any bare `vX.Y.Z`. The first version of every
  package is `v0.2.0`: a published version is permanent, and the registry holds `0.1.1` as
  `latest` and `0.0.0` as well, so a first toleo version has to be above both. `bootstrap_sha` is
  the commit of the `v0.1.1` tag, so a package's first changelog covers what follows that release.
- **Publishing runs in `toleo-ship.yml`, and toleo never runs `npm publish`.** The build stage
  packs each tarball and checks it with `make npm-check RELEASE=1`: it builds and tests the package,
  packs it and its siblings, and installs the tarballs in an empty project. The tarball is built
  where dependency code runs, so the ship stage does not publish its bytes: it checks the tarball's
  manifest against the tagged commit's and its members against an allowlist, extracts it, and
  publishes a tarball it packs again from the extracted tree with `--provenance --access public`,
  because GNU tar and node-tar do not agree on where an archive ends. A version the registry already holds
  is skipped, so a re-run converges, and a pre-release suffix publishes under the `next` dist-tag.
  The build hands the tarball on as an artifact named `npm-` and the tag with `/` as `-`, not
  through toleo's `artifact` input, which is what the tag stage attaches to the draft GitHub
  Release.
- **Two environments, one per credential.** `go-mirror` holds the mirror App's credentials and its
  job has `contents: read`. `npm-release` holds no secret and its job has `id-token: write`, the
  one permission trusted publishing needs. `pipeline.stages.ship.permissions` is a ceiling shared by
  every ship job, and each job declares the narrower grant it needs within it.
- **Trusted publishers name `toleo.yml` and the environment `npm-release`.** The OIDC token of a
  reusable workflow names its caller, so the workflow file npm checks is `toleo.yml`, not
  `toleo-ship.yml`. No npm secret exists in the repository.
- **There is no notes flow.** Neither `release.yml` nor `docs/release-notes/` exists. Each
  module's `CHANGELOG.md` and the GitHub Releases are the release notes, and merging toleo's
  release pull request is the release.
- **Private workspace packages are not released.** `@hatua/apex`, the playground and `tools/*` are
  not listed in `.toleo.yaml`, and no tag, version or tarball is made for them.

## Considered options

- **Lockstep, one version for all eight.** It moves an SDK consumer's version for a fix confined
  to `@hatua/react`, and publishes six packages whose content did not change.
- **A cascade derived from the manifests.** The set of releasing packages would change with a
  manifest edit nobody declared in `.toleo.yaml`, and a release plan could not be read from the
  file that configures it.
- **Publishing from a second workflow beside toleo.** It is a second path to the registry, run
  against a commit toleo did not tag, with its own trusted publisher to keep in step.
- **One environment for both kinds of shipping.** The mirror App's credentials would be readable
  by the job that holds the OIDC token, and the other way round, so each job would hold a
  credential it never uses.
- **Publishing from a directory checked out in the ship job.** It runs the repository's code, a
  package's lifecycle scripts among it, while the OIDC token can be minted.

## Consequences

- **A package releases on its own.** A change to `@hatua/react` is not a release of `@hatua/sdk`,
  and a change to `@hatua/schema` is a release of every package that depends on it, directly or not.
- **The manifests do not say what is published.** `0.0.0` on `main` is a placeholder, and toleo's
  release pull request writes the version into the manifests it releases.
- **Only `@hatua/react` and `@hatua/sdk` are supported surfaces.** The other six are published
  because `@hatua/react`'s build treats them as externals, and an export only one of them has is
  free to change on any release.
- **A published version cannot be taken back.** A tag and an npm version are permanent.

# A release is the merge of its notes

**Status: superseded** by [ADR-0036](0036-the-npm-packages-are-released-by-toleo.md), which releases
the npm packages with toleo.

A version is released when a pull request that adds `docs/release-notes/vX.Y.Z.md` merges to
`main`. `.github/workflows/release.yml` runs on every push to `main`, finds the version whose notes
exist and whose tag does not, and releases it from that merge commit: it tags the commit `vX.Y.Z`,
publishes the eight `@hatua/*` packages at that version, and announces the GitHub Release with the merged notes as its body. The only human
act is merging the notes.

This keeps [ADR-0028](0028-one-tag-one-version.md) whole — one version for the eight packages,
one tag naming it — and changes where the version comes from and who makes the tag.

## The rules

- **The notes file names the version.** Its filename is the version, and it is the one place the
  repository states one. The publishable manifests on `main` carry `0.0.0`; the release writes the
  version into each of them in the job that packs them, before anything is packed, so `pnpm`
  rewrites every `workspace:*` to the same exact version, and reads them back before publishing.
- **The notes are the release notes.** The GitHub Release body is the merged file and no generated
  text. A version without notes cannot be released, and the review of the notes is the review of
  the release.
- **The workflow makes the tag.** An annotated tag, made with `GITHUB_TOKEN` as
  `github-actions[bot]`, carrying the URL of the run that made it. A tag pushed with
  `GITHUB_TOKEN` starts no workflow, and nothing triggers on a tag, so a tag pushed by hand
  releases nothing.
- **Every run sweeps.** A run releases the pending version; when none is pending, it finishes the
  oldest tag the workflow made that has notes and no GitHub Release — a release whose publication
  failed part-way. Every publishing step converges: a package already on the registry is skipped,
  and an existing GitHub Release is edited rather than created.
  More than one pending version fails the plan, because releasing both would tag the older notes at
  the newer commit.
- **One workflow file.** The sweep, the tag and the publish are jobs of `release.yml`, not a sweep
  calling a reusable workflow. npm's trusted publisher names a workflow file, and the OIDC token a
  reusable workflow presents names its caller; one file keeps the binding npm holds — `release.yml`
  in environment `npm-release` — true for every run. The environment's deployment policy admits
  `main` alone.
- **The permission seam.** `plan` and `verify` hold `contents: read` and persist no credential;
  `verify` is the only job that runs the repository's code, and hands `dist/` on as an artefact.
  `tag` holds `contents: write` and runs no project code. `publish` holds the OIDC token and
  `contents: write`, and publishes only at the commit `verify` validated, while the tag
  still names it.
- **Pre-releases go out under `next`.** A version with a pre-release suffix is published with the
  `next` dist-tag and marked a pre-release on GitHub, so `latest` never moves to a candidate.

## Considered options

- **A tag pushed by hand.** It is a second path to a release, run against whatever commit its
  author chose, and it needs a person to write the GitHub Release besides. The merge of the notes is
  the commit a reviewer approved.
- **The release pull request bumps the eight manifests.** It keeps the published version visible in
  the source, at the price of stating it nine times — the notes and eight manifests — and a release
  that refuses whenever they disagree. Writing the version at pack time from the notes states it
  once.
- **A reusable release workflow called by a sweep.** The shape the toolkit's other repositories use.
  Here it would put the caller's filename in the token npm checks, and a dispatch of the reusable
  workflow to finish a release would present a different one, so one of the two paths could never
  publish.
- **Release notes generated from commit history.** Text no reviewer read before the tag existed.

## Consequences

- **Merging the notes cannot be undone by the workflow.** A tag and an npm version are permanent.
- **A release is a pull request.** Cutting one is choosing the version, writing its notes and
  merging them; nothing else changes.
- **The manifests do not say what is published.** `0.0.0` on `main` is a placeholder, and
  `docs/release-notes/` is where the released versions are listed.
- **Every push to `main` runs `plan`.** A push that adds no notes finds nothing pending and
  releases nothing.
- **A failed publication is retried by the next push**, or by dispatching the workflow on `main`.
  The tag exists, its commit carries the notes, and the GitHub Release does not.
- **The plan has an offline test.** `.github/scripts/release/test/pending_test.sh` runs in CI and in
  the release's `plan`.

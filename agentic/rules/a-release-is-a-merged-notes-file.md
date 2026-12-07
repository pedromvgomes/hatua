# A release is a merged notes file — never a tag, a GitHub Release or a manifest version

Merging a pull request that adds `docs/release-notes/vX.Y.Z.md` to `main` releases `vX.Y.Z`.
`.github/workflows/release.yml` tags the merge commit, writes the version into the eight
publishable manifests, publishes them to npm and announces the GitHub Release with the notes as its
body. See `docs/adr/0032-a-release-is-the-merge-of-its-notes.md`. The Go modules are not part of
it: toleo releases them under `go/vX.Y.Z` and `runner/vX.Y.Z` tags
(`docs/adr/0034-go-modules-are-released-by-toleo.md`).

So none of these is ever done by hand:

- **Pushing a `v*` tag.** (Likewise a `go/v*` or `runner/v*` tag, which toleo makes.) Nothing triggers on one, so it releases nothing — and a later notes
  file for that version is then refused, because its tag already exists.
- **Creating a GitHub Release.** The workflow writes it from the merged notes.
- **Editing `version` in a published `@hatua/*` manifest.** The eight packages — `@hatua/document`,
  `@hatua/expressions`, `@hatua/layout`, `@hatua/model`, `@hatua/react`, `@hatua/schema`,
  `@hatua/services` and `@hatua/sdk` — carry `0.0.0` on `main`, and the release overwrites it.
  They move in lockstep because every internal dependency is a bare `workspace:*`, which pnpm
  rewrites to an exact pin at pack time (`docs/adr/0028-one-tag-one-version.md`), so a version
  stated in one manifest and not the others is meaningless at best.

## Applies to

`docs/release-notes/`, `v*` tags, GitHub Releases, and the `version` field in
`source/packages/*/package.json` and `source/sdk/js/package.json`.

## Example

```
✗ bump source/packages/model/package.json to "0.1.2" and push a v0.1.2 tag
✓ open a pull request adding docs/release-notes/v0.1.2.md; merging it is the release
```

One version is pending at a time: a notes file for a second version merged before the first is
released fails the release, because both would be tagged at the newer commit.

# A release is toleo's merged release pull request — never a tag, a GitHub Release or a manifest version

toleo plans the releases and opens a release pull request that writes each released module's
version into its manifest and its changelog. Merging that pull request to `main` releases the
modules it lists: toleo tags each one, builds and validates it, ships it (the `@hatua/*` packages to npm; a Go
module is released by its tag) and announces the GitHub Release. See
`docs/adr/0034-go-modules-are-released-by-toleo.md` and
`docs/adr/0036-the-npm-packages-are-released-by-toleo.md`.

So none of these is ever done by hand:

- **Pushing a tag.** That is a `v*`, `source/sdk/go/v*`, `source/runner/v*`, `source/runner/otel/v*` or `npm/*/v*` tag. toleo makes every one
  of them, from the release commit it built and validated, and a tag pushed by hand names a
  commit nothing checked.
- **Creating a GitHub Release.** toleo drafts it with the module's changelog and publishes it
  when the ship stage succeeds.
- **Editing `version` in a published `@hatua/*` manifest.** The eight packages — `@hatua/document`,
  `@hatua/expressions`, `@hatua/layout`, `@hatua/model`, `@hatua/react`, `@hatua/schema`,
  `@hatua/services` and `@hatua/sdk` — carry `0.0.0` on `main`, and toleo's release pull request
  stamps the version. Each package has its own version, so a version written by hand in one
  manifest is meaningless at best.

## Applies to

`v*`, `source/sdk/go/v*`, `source/runner/v*`, `source/runner/otel/v*` and `npm/*/v*` tags, GitHub Releases, each module's `CHANGELOG.md`, and
the `version` field in `source/packages/*/package.json` and `source/sdk/js/package.json`.

## Example

```
✗ bump source/packages/model/package.json to "0.2.1" and push an npm/model/v0.2.1 tag
✓ merge toleo's release pull request, which carries the version and the changelog
```

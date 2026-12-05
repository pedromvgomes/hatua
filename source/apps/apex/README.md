# @hatua/apex

The Cloudflare Worker behind `hatua.dev`. It serves the `go-import` tags that make
`go get hatua.dev/go` (the SDK) and `go get hatua.dev/runner` (the runner) resolve, and redirects everything else to the marketing site.

Not published. It is deployed, and `private: true` keeps it out of a release.

## Why the apex and not a subdomain

The import paths are `hatua.dev/go` and `hatua.dev/runner`, so Go fetches exactly
`https://hatua.dev/go?go-get=1` and `https://hatua.dev/runner?go-get=1`. No subdomain can
answer for them, and a path cannot be moved once a `go.mod` anywhere depends on it. That is why the apex belongs to this Worker and the Storybook lives at
`storybook.hatua.dev` instead.

## Modules

Each module path maps to the generated mirror Go clones it from:

| Import path        | Mirror                                         | Source in this repository |
| ------------------ | ---------------------------------------------- | ------------------------- |
| `hatua.dev/go`     | `https://github.com/pedromvgomes/hatua-go`     | `source/sdk/go`           |
| `hatua.dev/runner` | `https://github.com/pedromvgomes/hatua-runner` | `source/runner`           |

A module path owns its own segment and everything under it, so `/runner/anything` is
answered like `/runner`; `/runnerx` is not.

## What lives outside this repository

Three things the Worker depends on and no diff can show:

- **The apex DNS record is proxied.** A "DNS only" record never reaches Cloudflare, so
  the route never fires. The record is an `AAAA` to `100::` — a discard address that
  exists only to give the route something to attach to.
- **The route** `hatua.dev/*`, declared in `wrangler.jsonc` and applied on deploy.
- **`CLOUDFLARE_API_TOKEN`**, needing account `Workers Scripts: Edit` _and_ zone
  `Workers Routes: Edit`. With only the first, the upload succeeds and the Worker is
  never invoked.

`verify-go-import.sh` is the guard: it fetches each deployed tag and compares it with the
module path in that module's `go.mod` (`source/sdk/go/go.mod` and `source/runner/go.mod`). The `apex` workflow runs it after every deploy and
once a day.

## Locally

```sh
pnpm --filter @hatua/apex test
pnpm --filter @hatua/apex exec wrangler dev
```

`wrangler dev` serves on localhost; paths behave as they do in production, so
`/go?go-get=1` and `/runner?go-get=1` return their tags and anything else returns a 302.

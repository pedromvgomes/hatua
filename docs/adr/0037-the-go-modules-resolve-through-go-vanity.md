# The Go modules resolve through go-vanity

The Go SDK is imported as `hatua.dev/go` and the runner as `hatua.dev/runner`. Those paths are
served by [go-vanity](https://github.com/vipengele/go-vanity), one Cloudflare Worker that answers
`go-get=1` for every vanity host in its registry. The registry lists `hatua.dev` with two modules,
`go` at `source/sdk/go` and `runner` at `source/runner` of this repository, and each answer is a
`go-import` tag carrying that directory as its fourth field. The go command clones this
repository, finds the module in the directory and reads its versions from tags named after it:
`source/sdk/go/v0.2.0`, `source/runner/v0.1.0`.

This replaces [ADR-0029](0029-the-go-module-resolves-through-the-apex.md), which served the same
paths from a Worker of this repository that pointed at a read-only mirror repository per module.

## Why the import path is still the apex

An import path is a module's identity, written into every dependent's `go.mod` and into the
checksum database, so it cannot follow the code to another host. go-vanity is the one place that
says where `hatua.dev/go` is fetched from, and a move of this repository is a one-line change to
its registry.

## What the rules are

- **A Go module is released by its tag.** There is nothing to push: toleo tags the release commit
  with `<module path>/vX.Y.Z`, which is the tag the go command reads, and a module's `.toleo.yaml`
  entry declares no `tag_prefix`, so it defaults to the module's path. `toleo-ship.yml` has no job
  for a Go module, and `verify.sh` refuses a `tag_prefix` that is not the path.
- **The module's files are the module's directory.** The module zip the go command builds from a
  subdirectory tag is the files toleo hashed for a dependent's `go.sum`, so no export step stands
  between the two.
- **Hosts need Go 1.25 or later.** go-vanity's four-field `go-import` tag is read by that
  toolchain onwards, and these modules declare a later one.
- **The versions already served stay served.** `hatua.dev/go` v0.1.0 and v0.1.1 were fetched from a
  mirror whose tags this repository does not have under the new names, so they resolve from the
  module proxy and a consumer's cache and from nowhere else. `bare_versions` in `verify.sh` keeps
  the runner's `require` of them valid, and the first toleo versions, v0.2.0 and v0.1.0, are new.
- **Nobody maintains the apex.** The registry is go-vanity's, the Worker is go-vanity's, and a
  request to `hatua.dev` that is not a `go-get` is redirected to pkg.go.dev.

## Considered options

- **Keep the mirrors and point go-vanity at them.** It keeps a repository, a GitHub App, an
  environment and a ship job per module to answer a question go-vanity answers without them.
- **A Worker of this repository, without the mirrors.** It would carry the same four-field tag
  go-vanity already serves for every other Go library of the author's.

// Package hatua is the Go SDK for Hatua workflows.
//
// It exists mainly so a runner does not have to reimplement the contract or the
// expression language. A runner that evaluates a reference differently from the
// builder produces the worst possible failure: a workflow that looks correct in
// the editor and does the wrong thing in production.
//
// # Where this code lives
//
// The source of truth is github.com/pedromvgomes/hatua, under source/sdk/go/.
// It is developed there alongside the schemas so that a contract change and its
// SDK update land in one commit.
//
// github.com/pedromvgomes/hatua-go is a generated, read-only mirror. It exists
// only so hatua.dev/go resolves: Go locates a module by subtracting the import
// path from the repository root, which means a module named hatua.dev/go has to
// sit at the root of the repository it is fetched from. Each release moves the
// mirror's main to the git subtree split of source/sdk/go at the release
// commit, so main only fast-forwards, and tags it with the release's go/vX.Y.Z
// tag less its prefix.
//
// Issues and pull requests belong on the monorepo. A commit pushed directly to
// the mirror stops its main from fast-forwarding, and so blocks the next
// release.
package hatua

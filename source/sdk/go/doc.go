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
// hatua.dev/go resolves through go-vanity to that directory, so a version is a
// source/sdk/go/vX.Y.Z tag of the repository and issues and pull requests
// belong there.
package hatua

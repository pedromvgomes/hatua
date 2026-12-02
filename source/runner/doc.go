// Package runner executes a Hatua Workflow Definition.
//
// A Host registers a handler for each Component it offers, and the runner walks
// a Workflow Definition Step by Step, calling the handler registered for each
// Step's Component. Loading, validation, Reference resolution and expression
// evaluation all come from the Go SDK (hatua.dev/go), so a Workflow runs with
// exactly the semantics the builder shows: the runner adds execution, not a
// second reading of the contract.
//
// Control flow runs in the runner itself. The engine takes the Host's manifests
// only and resolves the core verbs through hatua.CoreManifests, so a Host
// registers handlers for its own Components and nothing else. core.fork,
// core.set_var, core.map, core.repeat, core.for_each, core.try, block calls and
// core.return execute by walking Boards recursively. A core.repeat stops with
// an uncatchable error once a single entry into the loop runs its body past the
// engine's repeat ceiling (DefaultRepeatCeiling unless WithRepeatCeiling says
// otherwise).
//
// The dependency runs one way. The runner imports the SDK; the SDK never
// imports the runner, so a program that only reads or validates Workflow
// Definitions carries none of the execution machinery.
//
// # Where this code lives
//
// The source of truth is github.com/pedromvgomes/hatua, under source/runner/.
// It is its own Go module, hatua.dev/runner. In that repository it builds
// against the hatua.dev/go sources beside it; each tagged release requires a
// released hatua.dev/go, and is built and tested against exactly that version
// before it is tagged.
package runner

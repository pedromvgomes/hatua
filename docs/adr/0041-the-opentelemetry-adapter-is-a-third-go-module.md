# The OpenTelemetry adapter is a third Go module

The runner ([ADR-0030](0030-the-runner-is-its-own-module.md)) reports a run to the Observers a
Host registers, and a Host that wants those reports as OpenTelemetry traces registers an adapter.
The adapter is its own Go module, `hatua.dev/runner-otel`, in `source/runner/otel`, so the runner's
`go.mod` gains no OpenTelemetry dependency and a Host that does not trace never resolves one.

## Decisions

**A module, not a package of the runner.** A build tag keeps the adapter's code out of a build but
not its requirements out of the runner's module graph: `go mod tidy` and the module's `go.sum`
cover every file whatever its tags. Only a module of its own keeps `go.opentelemetry.io/otel` and
the vipengele telemetry module out of the runner's requirements.

**It requires `go.vipengele.org/telemetry/core`, not the OpenTelemetry API alone.** That module is
the one place that decides what the platform sends to OpenTelemetry, including the execution
context's ID and properties on each span. An adapter that took a bare `trace.TracerProvider` would
have to decide those itself and drift from it. The adapter starts its spans through the telemetry
module's start and end form, and adds only the attributes that belong to a run: run id, workflow id
and version, trigger id, Step id and attempt, status.

**Its directory is `source/runner/otel` and its import path `hatua.dev/runner-otel`.** The directory sits beside the code it adapts. The import path is a sibling of `hatua.dev/runner` and not nested in it, because go-vanity refuses a registry key nested inside another. The go command excludes a
nested module's directory from the runner's module zip. It declares `bump_on: [source/runner]` in
`.toleo.yaml`, so a runner release is an adapter release whose `require` names it, as an SDK
release is a runner release ([ADR-0034](0034-go-modules-are-released-by-toleo.md)). Its tag is
`source/runner/otel/vX.Y.Z`, served by go-vanity ([ADR-0037](0037-the-go-modules-resolve-through-go-vanity.md))
once the `hatua.dev` registry lists `runner-otel` at that directory.

## Considered options

- **The adapter as a package of the runner module behind a build tag.** Rejected for the reason
  above: the requirements stay in the runner's `go.mod`.
- **An adapter over the OpenTelemetry API alone, taking a `trace.TracerProvider`.** Rejected: it
  decides for itself what reaches OpenTelemetry, where the platform keeps that decision in one
  module.
- **A sibling of the SDK and the runner, such as `source/otel/go`.** Rejected: it reads as
  independent of the runner, which it is released with and cannot be built without.

## Consequences

- A third module is held by `.github/scripts/go-siblings/verify.sh`, the root `Makefile`'s
  `GO_MODULES`, `go.work` and `.toleo.yaml`, which name the modules they know.
- The adapter cannot be released before `go.vipengele.org/telemetry/core` has released the start
  and end form it requires, and a `go.mod` here carries no `replace`.

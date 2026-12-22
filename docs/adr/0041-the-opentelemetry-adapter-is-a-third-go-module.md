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
module's start and end form, which carries the execution context's run
id, workflow id and version, trigger, Step id and attempt, and adds only what that context does not
hold: status, failure and where a Step sits.

**Its directory is `source/runner/otel` and its import path `hatua.dev/runner-otel`.** The directory sits beside the code it adapts. The import path is a sibling of `hatua.dev/runner` and not nested in it, because go-vanity refuses a registry key nested inside another. The go command excludes a
nested module's directory from the runner's module zip. It declares `bump_on: [source/runner, source/sdk/go]` in
`.toleo.yaml`, since its `go.mod` requires both, so a runner or SDK release is an adapter release
whose `require` names it, as an SDK release is a runner release
([ADR-0034](0034-go-modules-are-released-by-toleo.md)). Its tag is
`source/runner/otel/vX.Y.Z`, served by go-vanity ([ADR-0037](0037-the-go-modules-resolve-through-go-vanity.md))
once the `hatua.dev` registry lists `runner-otel` at that directory. Until it does, the build stage (`.github/workflows/toleo-build.yml`) refuses the release, so no tag exists for an import path that does not resolve.

**One trace per walk.** A run that parks, fails and is resumed, or is taken over after a crash is walked more than once, possibly by different processes. Each walk's spans belong to the trace of the context the walk runs under, and `run_id` joins the walks of one run. The Host's parent span and sampling decision hold, and nothing about tracing enters the Run State.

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
- The adapter is released with the runner whenever its code or tests use runner API that no runner
  tag carries. toleo selects both by default and moves the adapter's `require`; a release that leaves
  `source/runner` out keeps the `require` at the last released runner, and the build stage
  (`make go-check` with `GOWORK=off`) refuses the adapter before it is tagged.

## Trace identity

- **A trace ID derived from `run_id`.** Rejected: it needs a parent span that is never exported, and it overrides the Host's parent span and sampling.
- **The first walk's trace context stored in the Run State.** Rejected: the runner would persist tracing state for one Observer, and the trace of a parked run would stay open for as long as the run waits.

// Package runnerotel reports the runs of a Hatua runner as OpenTelemetry
// traces.
//
// New returns a runner.Observer, which a Host registers with
// runner.WithObserver. Each run is a span `run <workflow id>`, each Step a span
// `step <step id>` under it and each attempt of a Step a span `attempt` under
// that. A Handler's context carries the attempt's span and the Telemetry, so a
// telemetry.Span in a Handler is a child of its attempt, exported by the same
// providers. A Checkpoint is a `checkpoint` event on the span it is saved in.
//
// The spans carry the execution context the run executes under (run_id,
// workflow, workflow_version, trigger, step and attempt) and, as `hatua.*`
// attributes, the status, where a Step sits and, for a failure, its code and
// error type. No trigger payload, Step input or output or Checkpoint value
// reaches a span.
//
// Each walk of a run belongs to the trace of the context the walk runs under,
// and run_id joins the walks of one run: a run that parks ends its spans with
// the status `waiting`, and the walk that resumes it opens new ones. A process
// that dies mid-walk ends no span, so the spans it had open are never exported.
//
// The package is its own Go module, hatua.dev/runner-otel, so the runner's
// requirements hold nothing of OpenTelemetry.
package runnerotel

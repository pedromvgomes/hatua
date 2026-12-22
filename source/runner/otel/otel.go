package runnerotel

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.vipengele.org/telemetry/core"

	"hatua.dev/runner"
)

// New returns an Observer that traces every run it is told of with t's
// providers. A nil t leaves in place the Telemetry the context of a walk
// already carries, and without one the provider of the span it carries.
func New(t *telemetry.Telemetry) runner.Observer {
	return observer{t: t}
}

// observer holds no state of a run: each span travels in the context its
// Started method returns, so concurrent Branches share nothing.
type observer struct {
	t *telemetry.Telemetry
}

// The keys a span is found under name the level and the position in the run.
// With one key for every level, a Finished method whose Started method left no
// span would find an enclosing level's and end it.
type (
	runKey     struct{}
	stepKey    struct{ path string }
	attemptKey struct{ path string }
)

// opened is a span a Started method opened and the function that ends it.
type opened struct {
	span trace.Span
	end  func(error)
}

func (o observer) start(ctx context.Context, key any, name string, attrs ...attribute.KeyValue) context.Context {
	// A nil Telemetry in the context would hide the one ctx already carries.
	if o.t != nil {
		ctx = telemetry.NewContext(ctx, o.t)
	}
	ctx, end := telemetry.Start(ctx, name, trace.WithAttributes(attrs...))
	return context.WithValue(ctx, key, opened{span: trace.SpanFromContext(ctx), end: end})
}

// finish ends the span ctx holds under key, if any. status is empty for a span
// that has none.
func finish(ctx context.Context, key any, status string, failure *runner.Failure) {
	s, ok := ctx.Value(key).(opened)
	if !ok {
		return
	}
	if status != "" {
		s.span.SetAttributes(attribute.String("hatua.status", status))
	}
	var err error
	if failure != nil {
		s.span.SetAttributes(
			attribute.String("hatua.error_code", failure.Code),
			attribute.String("hatua.error_type", failure.ErrorType),
		)
		text := failure.Code
		if failure.Message != "" {
			text += ": " + failure.Message
		}
		err = errors.New(text)
	}
	s.end(err)
}

// position is the attributes that say where a Step sits.
func position(use, path, board string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("hatua.use", use),
		attribute.String("hatua.path", path),
		attribute.String("hatua.board", board),
	}
}

func (o observer) RunStarted(ctx context.Context, info runner.RunInfo) context.Context {
	return o.start(ctx, runKey{}, "run "+info.Workflow, attribute.Bool("hatua.resumed", info.Resumed))
}

func (o observer) RunFinished(ctx context.Context, end runner.RunEnd) {
	finish(ctx, runKey{}, string(end.Status), end.Failure)
}

func (o observer) StepStarted(ctx context.Context, info runner.StepInfo) context.Context {
	return o.start(ctx, stepKey{info.Path}, "step "+info.StepID, position(info.Use, info.Path, info.Board)...)
}

func (o observer) StepFinished(ctx context.Context, end runner.StepEnd) {
	finish(ctx, stepKey{end.Path}, string(end.Status), end.Failure)
}

func (o observer) AttemptStarted(ctx context.Context, info runner.AttemptInfo) context.Context {
	attrs := position(info.Use, info.Path, info.Board)
	if info.PreviousFailure != nil {
		attrs = append(attrs,
			attribute.String("hatua.previous_error_code", info.PreviousFailure.Code),
			attribute.Int64("hatua.retry_delay_ms", info.Delay.Milliseconds()),
		)
	}
	return o.start(ctx, attemptKey{info.Path}, "attempt", attrs...)
}

func (o observer) AttemptFinished(ctx context.Context, end runner.AttemptEnd) {
	finish(ctx, attemptKey{end.Path}, "", end.Failure)
}

func (o observer) Checkpointed(ctx context.Context, _ runner.CheckpointInfo) {
	trace.SpanFromContext(ctx).AddEvent("checkpoint")
}

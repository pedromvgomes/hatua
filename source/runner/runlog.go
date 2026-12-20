package runner

import (
	"context"
	"time"

	hatua "hatua.dev/go"
)

// The methods below write the engine's own log records, whether or not an
// Observer is registered. Each is written under the context the run or Step
// executes under, so the record carries that context's run_id, workflow, step
// and attempt without repeating them. A record carries identity, status, timing
// and a failure's code and error type, and never the data the run handled: not
// a trigger payload, a Step's input or output, a Checkpoint's value, or the
// text of an error, which can quote any of them. A Failure's message is for an
// Observer and is not logged.

// logRunStarted records that a run starts, with resumed as RunInfo.Resumed
// reports it.
func (e *engine) logRunStarted(ctx context.Context, resumed bool) {
	e.logger.InfoContext(ctx, "run started", "resumed", resumed)
}

// logRunFinished records that a run ended or parked with status, at error
// level when it failed.
func (e *engine) logRunFinished(ctx context.Context, status hatua.RunStatus, took time.Duration, failure *Failure) {
	args := append([]any{"status", string(status), "duration", took}, failureArgs(failure)...)
	if failure != nil {
		e.logger.ErrorContext(ctx, "run failed", args...)
		return
	}
	e.logger.InfoContext(ctx, "run finished", args...)
}

// logStepFinished records that the Step at path ended with status.
func (e *engine) logStepFinished(ctx context.Context, path Path, use string, status hatua.StepStatus, took time.Duration, failure *Failure) {
	args := append([]any{"path", string(path), "use", use, "status", string(status), "duration", took}, failureArgs(failure)...)
	e.logger.InfoContext(ctx, "step finished", args...)
}

// logRetry records that an attempt failed and its Policy retries the Step
// after delay.
func (e *engine) logRetry(ctx context.Context, path Path, failure *Failure, delay time.Duration) {
	args := append([]any{"path", string(path), "delay", delay}, failureArgs(failure)...)
	e.logger.InfoContext(ctx, "step attempt failed, retrying", args...)
}

// failureArgs is the log attributes naming f: its code and error type.
func failureArgs(f *Failure) []any {
	if f == nil {
		return nil
	}
	return []any{"code", f.Code, "error_type", f.ErrorType}
}

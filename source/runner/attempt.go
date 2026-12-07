package runner

import (
	"context"
	"strconv"
)

// attemptKey is the context key a Handler's idempotency key and attempt number
// travel under.
type attemptKey struct{}

// attemptInfo is what a Handler's context carries about the attempt it runs.
type attemptInfo struct {
	key     string
	attempt int
}

// idempotencyKey builds the key of the Step at path in the run runID:
// the decimal byte length of runID, ":", runID, "/", path. The length prefix
// makes the encoding injective whatever characters runID holds, so two
// (runID, path) pairs never share a key. The key does not depend on the
// attempt, so every retry and every resume of the Step presents the same one.
func idempotencyKey(runID string, path Path) string {
	return strconv.Itoa(len(runID)) + ":" + runID + "/" + string(path)
}

// withAttempt returns ctx carrying the idempotency key of the Step at path in
// run runID and its 1-based attempt number, which IdempotencyKey and Attempt
// read. The engine calls it where it builds a Handler's context, with the
// attempt number counted per path across retries and resumes.
func withAttempt(ctx context.Context, runID string, path Path, attempt int) context.Context {
	return context.WithValue(ctx, attemptKey{}, attemptInfo{key: idempotencyKey(runID, path), attempt: attempt})
}

// IdempotencyKey returns the key a Handler passes to an external system so a
// repeated call is applied once. It identifies the run and the Step's position
// in it and is the same on every retry and resume of that Step. It is "" on a
// context the engine did not build for a Handler.
//
// The key names a position, not a request: what the Step resolves as its input
// at that position can differ between attempts. A `core.try` retry runs its
// body again with the variables the failed attempt left, so a loop inside it
// restarts at pass 0 and a Step there may resolve another input under a key
// already used. A Checkpoint is keyed by position the same way. A Handler whose
// resolved input can differ between attempts folds that input into the key it
// sends a provider, and checks a Checkpoint it loads against its current input
// before continuing from it.
func IdempotencyKey(ctx context.Context) string {
	info, _ := ctx.Value(attemptKey{}).(attemptInfo)
	return info.key
}

// Attempt returns the 1-based number of the attempt the Handler is running,
// counted per Step across retries and resumes. It is 0 on a context the engine
// did not build for a Handler.
func Attempt(ctx context.Context) int {
	info, _ := ctx.Value(attemptKey{}).(attemptInfo)
	return info.attempt
}

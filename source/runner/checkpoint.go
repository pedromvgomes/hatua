package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrNoStore reports a SaveCheckpoint on a context that carries no Session: the
// run has no Store, or the context is not one the engine built for a Handler.
// There is nowhere to keep the Checkpoint, so the save is refused rather than
// silently dropped.
var ErrNoStore = errors.New("runner: no store to save a checkpoint to")

// checkpointKey is the context key a Handler's Session and Step path travel
// under.
type checkpointKey struct{}

// checkpointScope is what a Handler's context carries to reach its Checkpoint.
type checkpointScope struct {
	session Session
	path    Path
}

// withCheckpointScope returns ctx carrying the run's Session and the path of
// the Step being run, which LoadCheckpoint and SaveCheckpoint read. The engine
// calls it where it builds a Handler's context, and only when the run has a
// Store.
func withCheckpointScope(ctx context.Context, session Session, path Path) context.Context {
	return context.WithValue(ctx, checkpointKey{}, checkpointScope{session: session, path: path})
}

// LoadCheckpoint returns the Checkpoint the Handler's Step last saved, decoded
// from JSON into a T, and whether there is one. A Step that has not saved one,
// or whose last attempt succeeded, finds none and gets T's zero value.
//
// Each loop iteration and Block call has its own Checkpoint, keyed by the
// Step's path. A context without a Store finds none. A stored Checkpoint that
// does not decode into T fails with an error and reports found == false.
func LoadCheckpoint[T any](ctx context.Context) (T, bool, error) {
	var zero T
	scope, ok := ctx.Value(checkpointKey{}).(checkpointScope)
	if !ok {
		return zero, false, nil
	}
	data, found, err := scope.session.LoadCheckpoint(ctx, scope.path)
	if err != nil {
		return zero, false, err
	}
	if !found {
		return zero, false, nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return zero, false, fmt.Errorf("runner: decode checkpoint of %q: %w", scope.path, err)
	}
	return v, true, nil
}

// SaveCheckpoint stores v, encoded as JSON, as the Checkpoint of the
// Handler's Step, replacing any saved before. It is durable when it returns
// nil. A Checkpoint survives a failure or interruption of the Step and is
// deleted once the Step's success is committed.
//
// It fails with ErrNoStore on a context without a Store, with the Session's
// error, ErrSessionLost among them, when the Store refuses the write, and with
// the encoder's error when v has no JSON form. Nothing encrypts v: it is
// stored as given.
func SaveCheckpoint[T any](ctx context.Context, v T) error {
	scope, ok := ctx.Value(checkpointKey{}).(checkpointScope)
	if !ok {
		return ErrNoStore
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("runner: encode checkpoint of %q: %w", scope.path, err)
	}
	return scope.session.SaveCheckpoint(ctx, scope.path, data)
}

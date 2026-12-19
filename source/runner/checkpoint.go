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
	// lose, when set, is what a Checkpoint call the Session refuses with
	// ErrSessionLost returns instead: the run's own loss, which also ends the
	// run.
	lose func(error) error
	// saved, when set, is told of each Checkpoint SaveCheckpoint stores, on
	// the context the save was made on.
	saved func(context.Context)
}

// failed is err, a Checkpoint call's error, as the Handler sees it: the run's
// own loss when the Session reports itself lost and the scope can lose the
// run, err itself otherwise.
func (s checkpointScope) failed(err error) error {
	if s.lose != nil && errors.Is(err, ErrSessionLost) {
		return s.lose(err)
	}
	return err
}

// withCheckpointScope returns ctx carrying session and the path of the Step
// being run, which LoadCheckpoint and SaveCheckpoint read.
func withCheckpointScope(ctx context.Context, session Session, path Path) context.Context {
	return withRunCheckpointScope(ctx, session, path, nil, nil)
}

// withRunCheckpointScope is withCheckpointScope for a Handler the engine
// runs, where a Session refusing a Checkpoint call as lost is the run's own
// loss, raised through lose, and each Checkpoint saved is told to saved when
// it is set. The engine calls it where it builds a Handler's context, and only
// when the run has a Store.
func withRunCheckpointScope(ctx context.Context, session Session, path Path, lose func(error) error, saved func(context.Context)) context.Context {
	return context.WithValue(ctx, checkpointKey{}, checkpointScope{session: session, path: path, lose: lose, saved: saved})
}

// LoadCheckpoint returns the Checkpoint the Handler's Step last saved, decoded
// from JSON into a T, and whether there is one. A Step that has not saved one,
// or whose last attempt succeeded, finds none and gets T's zero value.
//
// Each loop iteration and Block call has its own Checkpoint, keyed by the
// Step's path. A context without a Store finds none. A stored Checkpoint that
// does not decode into T fails with an error and reports found == false. A
// Session that refuses the read as lost ends the run, as it does for
// SaveCheckpoint. Any other error the Session returns reaches the Handler as
// the Session returned it, and so does its text: a Handler that returns it
// fails its Step with it, and the Workflow Execution records that text.
func LoadCheckpoint[T any](ctx context.Context) (T, bool, error) {
	var zero T
	scope, ok := ctx.Value(checkpointKey{}).(checkpointScope)
	if !ok {
		return zero, false, nil
	}
	data, found, err := scope.session.LoadCheckpoint(ctx, scope.path)
	if err != nil {
		return zero, false, scope.failed(err)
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
// error when the Store refuses the write, and with the encoder's error when v
// has no JSON form. A Session that refuses it as lost ends the run, and the
// error, matching ErrSessionLost, is the run's own loss: returned from the
// Handler, it fails the Step uncaught, and the Workflow Execution records it
// with a fixed message. Any other Session error is returned as the Session
// returned it, so a Handler that returns it puts its text in the Workflow
// Execution. Nothing encrypts v: it is stored as given.
func SaveCheckpoint[T any](ctx context.Context, v T) error {
	scope, ok := ctx.Value(checkpointKey{}).(checkpointScope)
	if !ok {
		return ErrNoStore
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("runner: encode checkpoint of %q: %w", scope.path, err)
	}
	if err := scope.session.SaveCheckpoint(ctx, scope.path, data); err != nil {
		return scope.failed(err)
	}
	if scope.saved != nil {
		scope.saved(ctx)
	}
	return nil
}

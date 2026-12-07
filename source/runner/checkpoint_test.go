package runner

import (
	"context"
	"errors"
	"testing"
	"time"
)

type cursorCheckpoint struct {
	Next  int      `json:"next"`
	Done  []string `json:"done"`
	Token string   `json:"token"`
}

func checkpointCtx(session Session, path Path) context.Context {
	return withCheckpointScope(context.Background(), session, path)
}

func TestCheckpointRoundTrip(t *testing.T) {
	store, _ := newTestStore()
	ctx := checkpointCtx(startSession(t, store, "run-1"), "s#0")
	want := cursorCheckpoint{Next: 3, Done: []string{"a", "b"}, Token: "t"}
	if err := SaveCheckpoint(ctx, want); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	got, found, err := LoadCheckpoint[cursorCheckpoint](ctx)
	if err != nil || !found {
		t.Fatalf("LoadCheckpoint = found %v, err %v", found, err)
	}
	if got.Next != want.Next || got.Token != want.Token || len(got.Done) != 2 || got.Done[1] != "b" {
		t.Fatalf("LoadCheckpoint = %+v, want %+v", got, want)
	}
}

func TestCheckpointSaveReplaces(t *testing.T) {
	store, _ := newTestStore()
	ctx := checkpointCtx(startSession(t, store, "run-1"), "s")
	for _, n := range []int{1, 2} {
		if err := SaveCheckpoint(ctx, n); err != nil {
			t.Fatalf("SaveCheckpoint: %v", err)
		}
	}
	got, _, _ := LoadCheckpoint[int](ctx)
	if got != 2 {
		t.Fatalf("LoadCheckpoint = %d, want 2", got)
	}
}

func TestCheckpointNotFound(t *testing.T) {
	store, _ := newTestStore()
	ctx := checkpointCtx(startSession(t, store, "run-1"), "s")
	got, found, err := LoadCheckpoint[cursorCheckpoint](ctx)
	if err != nil || found || got.Next != 0 || got.Done != nil {
		t.Fatalf("LoadCheckpoint = %+v, %v, %v; want zero, false, nil", got, found, err)
	}
}

func TestCheckpointIsKeyedByPath(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	a := checkpointCtx(session, "s#0")
	b := checkpointCtx(session, "s#1")
	if err := SaveCheckpoint(a, "first"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := LoadCheckpoint[string](b); found {
		t.Fatal("a Checkpoint saved under one path is visible under another")
	}
	if err := SaveCheckpoint(b, "second"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := LoadCheckpoint[string](a); got != "first" {
		t.Fatalf("path s#0 = %q, want first", got)
	}
	if got, _, _ := LoadCheckpoint[string](b); got != "second" {
		t.Fatalf("path s#1 = %q, want second", got)
	}
}

func TestCheckpointAfterSessionLossFails(t *testing.T) {
	store, clock := newTestStore()
	ctx := checkpointCtx(startSession(t, store, "run-1"), "s")
	if err := SaveCheckpoint(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(testTTL + time.Second)
	if err := SaveCheckpoint(ctx, 2); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("SaveCheckpoint = %v, want ErrSessionLost", err)
	}
	if _, _, err := LoadCheckpoint[int](ctx); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("LoadCheckpoint = %v, want ErrSessionLost", err)
	}
}

func TestCheckpointWithoutStore(t *testing.T) {
	ctx := context.Background()
	got, found, err := LoadCheckpoint[cursorCheckpoint](ctx)
	if err != nil || found || got.Next != 0 {
		t.Fatalf("LoadCheckpoint = %+v, %v, %v; want zero, false, nil", got, found, err)
	}
	if err := SaveCheckpoint(ctx, 1); !errors.Is(err, ErrNoStore) {
		t.Fatalf("SaveCheckpoint = %v, want ErrNoStore", err)
	}
}

func TestCheckpointDecodeFailure(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	if err := session.SaveCheckpoint(context.Background(), "s", []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	got, found, err := LoadCheckpoint[cursorCheckpoint](checkpointCtx(session, "s"))
	if err == nil || found || got.Next != 0 {
		t.Fatalf("LoadCheckpoint = %+v, %v, %v; want zero, false, error", got, found, err)
	}
}

func TestCheckpointSaveUnencodableValue(t *testing.T) {
	store, _ := newTestStore()
	session := startSession(t, store, "run-1")
	ctx := checkpointCtx(session, "s")
	if err := SaveCheckpoint(ctx, make(chan int)); err == nil {
		t.Fatal("SaveCheckpoint of a channel = nil, want an error")
	}
	if _, found, _ := LoadCheckpoint[int](ctx); found {
		t.Fatal("a failed save stored a Checkpoint")
	}
}

func TestLoadCheckpointOnALostSessionReportsNoneFound(t *testing.T) {
	store, clock := newTestStore()
	ctx := checkpointCtx(startSession(t, store, "run-1"), "s")
	if err := SaveCheckpoint(ctx, 7); err != nil {
		t.Fatal(err)
	}
	clock.Advance(testTTL)
	got, found, err := LoadCheckpoint[int](ctx)
	if !errors.Is(err, ErrSessionLost) || found || got != 0 {
		t.Fatalf("LoadCheckpoint = %d, %t, %v; want 0, false, ErrSessionLost", got, found, err)
	}
}

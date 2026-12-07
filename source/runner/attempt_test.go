package runner

import (
	"context"
	"testing"
)

func TestAttemptAbsentOnPlainContext(t *testing.T) {
	ctx := context.Background()
	if got := IdempotencyKey(ctx); got != "" {
		t.Fatalf("IdempotencyKey = %q, want empty", got)
	}
	if got := Attempt(ctx); got != 0 {
		t.Fatalf("Attempt = %d, want 0", got)
	}
}

func TestAttemptRoundTrips(t *testing.T) {
	ctx := withAttempt(context.Background(), "run-1", Path("a"), 3)
	if got, want := IdempotencyKey(ctx), idempotencyKey("run-1", Path("a")); got != want {
		t.Fatalf("IdempotencyKey = %q, want %q", got, want)
	}
	if got := Attempt(ctx); got != 3 {
		t.Fatalf("Attempt = %d, want 3", got)
	}
}

func TestIdempotencyKeyIgnoresAttempt(t *testing.T) {
	first := IdempotencyKey(withAttempt(context.Background(), "run-1", Path("a"), 1))
	retry := IdempotencyKey(withAttempt(context.Background(), "run-1", Path("a"), 2))
	if first != retry {
		t.Fatalf("key changed across attempts: %q vs %q", first, retry)
	}
}

func TestIdempotencyKeyDistinguishesPositions(t *testing.T) {
	keys := map[string][2]string{}
	cases := []struct {
		runID string
		path  Path
	}{
		{"run", "a"},
		{"run", "b"},
		{"run", "a#2"},
		{"run", ""},
		{"run/a", "b"},
		{"run", "a/b"},
		{"run/", "a"},
		{"run1", "a"},
		{"1:r", "a"},
		{"", "run/a"},
		{"", "0:/run/a"},
	}
	for _, c := range cases {
		k := idempotencyKey(c.runID, c.path)
		if prev, dup := keys[k]; dup {
			t.Fatalf("(%q, %q) collides with (%q, %q) on key %q", c.runID, c.path, prev[0], prev[1], k)
		}
		keys[k] = [2]string{c.runID, string(c.path)}
	}
}

func TestAttemptSurvivesDerivedContexts(t *testing.T) {
	ctx := withAttempt(context.Background(), "run-1", Path("a"), 2)
	type other struct{}
	derived, cancel := context.WithCancel(context.WithValue(ctx, other{}, 1))
	defer cancel()
	if got, want := IdempotencyKey(derived), idempotencyKey("run-1", Path("a")); got != want {
		t.Fatalf("IdempotencyKey = %q, want %q", got, want)
	}
	if got := Attempt(derived); got != 2 {
		t.Fatalf("Attempt = %d, want 2", got)
	}
}

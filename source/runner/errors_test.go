package runner

import (
	"errors"
	"testing"

	hatua "hatua.dev/go"
)

func TestSessionLostErrorNamesTheRunAndWhatTheSessionReported(t *testing.T) {
	cause := errors.New("lease expired")
	for name, c := range map[string]struct {
		err  *SessionLostError
		want string
	}{
		"nothing reported": {&SessionLostError{RunID: "run_1"}, `runner: run "run_1": execution session lost`},
		"an error":         {&SessionLostError{RunID: "run_1", Err: cause}, `runner: run "run_1": execution session lost: lease expired`},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
		if !errors.Is(c.err, ErrSessionLost) {
			t.Errorf("%s: does not match ErrSessionLost", name)
		}
	}
}

func TestVersionMismatchErrorNamesTheRunAndBothDefinitions(t *testing.T) {
	err := &VersionMismatchError{
		RunID:  "run_1",
		Stored: hatua.WorkflowRef{ID: "wf", Version: 1},
		Given:  hatua.WorkflowRef{ID: "wf", Version: 2},
	}
	if got, want := err.Error(), `runner: run "run_1" executes workflow "wf" version 1, not "wf" version 2`; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestUnsafeIDErrorNamesTheIDItsKindAndItsBlock(t *testing.T) {
	for name, c := range map[string]struct {
		err  *UnsafeIDError
		want string
	}{
		"a root step":     {&UnsafeIDError{Kind: "step", ID: "do.ne"}, `runner: step "do.ne": id holds a path separator (none of ".#/" may appear in an id)`},
		"a step in block": {&UnsafeIDError{Kind: "step", ID: "no.te", Board: "greet"}, `runner: step "no.te" on block "greet": id holds a path separator (none of ".#/" may appear in an id)`},
		"a block":         {&UnsafeIDError{Kind: "block", ID: "gr/eet"}, `runner: block "gr/eet": id holds a path separator (none of ".#/" may appear in an id)`},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
	}
}

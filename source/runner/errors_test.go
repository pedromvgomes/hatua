package runner

import (
	"errors"
	"fmt"
	"reflect"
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

func TestIsCatchableReadsTheGoTypeAndNeverTheNamedType(t *testing.T) {
	stop := &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted"}
	fail := &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}}
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"a core.fail":                     {fail, true},
		"a core.stop":                     {stop, false},
		"a core.stop wrapped":             {fmt.Errorf("outer: %w", stop), false},
		"a core.stop inside a Step error": {&StepError{StepID: "call", Use: "block.halting", Err: stop}, false},
		"a Host error typed stop":         {&StepError{StepID: "lookup", Use: "crm.lookup", Err: &typedTestError{kind: ErrorCodeStop}}, true},
		"a Host error typed fail":         {&StepError{StepID: "lookup", Use: "crm.lookup", Err: &typedTestError{kind: ErrorTypeFail}}, true},
		"a repeat ceiling":                {&RepeatCeilingError{StepID: "loop", Ceiling: 2}, false},
	} {
		if got := isCatchable(c.err); got != c.want {
			t.Errorf("%s: isCatchable(%v) = %t, want %t", name, c.err, got, c.want)
		}
	}
}

func TestRecordedCodeNamesAFailAndAStopAndAHostsOwnTypeAlike(t *testing.T) {
	stop := &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted"}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a core.fail":             {&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}}, ErrorTypeFail},
		"a core.stop":             {stop, ErrorCodeStop},
		"a core.stop wrapped":     {fmt.Errorf("outer: %w", stop), ErrorCodeStop},
		"a Host error typed stop": {&StepError{StepID: "lookup", Use: "crm.lookup", Err: &typedTestError{kind: ErrorCodeStop}}, ErrorCodeStop},
		"a Host error typed fail": {&StepError{StepID: "lookup", Use: "crm.lookup", Err: &typedTestError{kind: ErrorTypeFail}}, ErrorTypeFail},
		"a cancelled core.stop":   {&cancelError{err: stop}, ErrorCodeCancelled},
	} {
		if got := recordedCode(c.err, false); got != c.want {
			t.Errorf("%s: recordedCode = %q, want %q", name, got, c.want)
		}
	}
	if got := recordedCode(stop, true); got != ErrorCodeSessionLost {
		t.Errorf("recordedCode of the run's own loss = %q, want %q", got, ErrorCodeSessionLost)
	}
}

func TestOutcomeRecordsAFailAndAStopByTheirOwnMessageAndPayload(t *testing.T) {
	payload := map[string]any{"code": 42.0}
	for name, c := range map[string]struct {
		err  error
		want hatua.RunError
	}{
		"a core.fail": {
			&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload}},
			hatua.RunError{Message: "refused", Code: ErrorTypeFail, Payload: payload},
		},
		"a core.stop": {
			&stopError{stepID: "halt", board: hatua.RootBoard, message: "halted", payload: payload},
			hatua.RunError{Message: "halted", Code: ErrorCodeStop, Payload: payload},
		},
		"a core.fail declaring no payload": {
			&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}},
			hatua.RunError{Message: "refused", Code: ErrorTypeFail},
		},
	} {
		status, runErr := outcome(c.err, false)
		if status != hatua.StepFailed || runErr == nil || !reflect.DeepEqual(*runErr, c.want) {
			t.Errorf("%s: outcome = %s, %+v; want failed with %+v", name, status, runErr, c.want)
		}
	}
	_, runErr := outcome(&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload}}, false)
	runErr.Payload["code"] = 0.0
	if payload["code"] != 42.0 {
		t.Fatal("the recorded payload shares its map with the fail's")
	}
}

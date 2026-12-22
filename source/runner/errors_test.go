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

func TestInvalidRunStateErrorNamesTheRunTheFieldAndWhy(t *testing.T) {
	for name, c := range map[string]struct {
		err  *InvalidRunStateError
		want string
	}{
		"a field of the run": {
			&InvalidRunStateError{RunID: "run_1", Field: "definition", Reason: "is empty: there is no definition to resume"},
			`runner: resume run "run_1": run state definition is empty: there is no definition to resume`,
		},
		"an entry at a Path": {
			&InvalidRunStateError{RunID: "run_1", Path: "each", Field: "loops.next", Value: -1, Reason: "is below 0"},
			`runner: resume run "run_1": run state loops.next at "each" is -1, which is below 0`,
		},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
		if !errors.Is(c.err, ErrInvalidRunState) {
			t.Errorf("%s: does not match ErrInvalidRunState", name)
		}
	}
}

func TestUnsafeIDErrorNamesTheIDItsKindAndItsBlock(t *testing.T) {
	for name, c := range map[string]struct {
		err  *UnsafeIDError
		want string
	}{
		"a root step":     {&UnsafeIDError{Kind: "step", ID: "do.ne"}, `runner: step "do.ne": id holds a path separator (none of ".#/" may appear in an id)`},
		"a step in block": {&UnsafeIDError{Kind: "step", ID: "no.te", Board: "greet"}, `runner: step "no.te" on block "greet": id holds a path separator (none of ".#/" may appear in an id)`},
		"a trigger":       {&UnsafeIDError{Kind: "trigger", ID: "other#1"}, `runner: trigger "other#1": id holds a path separator (none of ".#/" may appear in an id)`},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
	}
}

func TestSecretFieldErrorNamesTheFieldItsPositionAndWhichWayItFailed(t *testing.T) {
	cause := errors.New("key service unavailable")
	for name, c := range map[string]struct {
		err      *SecretFieldError
		want     string
		sentinel error
		other    error
	}{
		"sealing": {
			&SecretFieldError{Position: "triggers[0]", Field: "signing_key", Err: cause},
			`runner: secret field "signing_key" of triggers[0] cannot be sealed: key service unavailable`,
			ErrSecretUnsealable, ErrSecretUnopenable,
		},
		"opening": {
			&SecretFieldError{Position: "steps[2].branches[0].steps[1]", Field: "token", Opening: true, Err: cause},
			`runner: secret field "token" of steps[2].branches[0].steps[1] cannot be opened: key service unavailable`,
			ErrSecretUnopenable, ErrSecretUnsealable,
		},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", name, got, c.want)
		}
		if !errors.Is(c.err, c.sentinel) || !errors.Is(c.err, cause) {
			t.Errorf("%s: does not match %v and its cause", name, c.sentinel)
		}
		if errors.Is(c.err, c.other) {
			t.Errorf("%s: matches %v", name, c.other)
		}
	}
}

// raiserOf is the run that raised the first `core.fail` or `core.stop` in
// err's chain, so a test reads a run's returned error as that run reads it.
func raiserOf(err error) *runOwner {
	var owner *runOwner
	inChain(err, func(e error) bool {
		switch raised := e.(type) {
		case *stopError:
			owner = raised.owner
			return true
		case *failError:
			owner = raised.owner
			return true
		}
		return false
	})
	return owner
}

func TestInChainFindsAMatchAtAnyDepthOfAWrappedOrJoinedChain(t *testing.T) {
	target := errors.New("target")
	isTarget := func(e error) bool { return e == target }
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"no error":                       {nil, false},
		"the error itself":               {target, true},
		"wrapped":                        {fmt.Errorf("outer: %w", target), true},
		"first of a join":                {errors.Join(target, errors.New("other")), true},
		"last of a join":                 {errors.Join(errors.New("other"), target), true},
		"wrapped inside a join":          {errors.Join(errors.New("other"), fmt.Errorf("outer: %w", target)), true},
		"a join inside a wrap":           {fmt.Errorf("outer: %w", errors.Join(errors.New("other"), target)), true},
		"a join nested in a join":        {errors.Join(errors.New("a"), errors.Join(errors.New("b"), target)), true},
		"absent from a wrap":             {fmt.Errorf("outer: %w", errors.New("other")), false},
		"absent from a join":             {errors.Join(errors.New("a"), errors.New("b")), false},
		"absent from a join in a wrap":   {fmt.Errorf("outer: %w", errors.Join(errors.New("a"), errors.New("b"))), false},
		"a chain ending without a match": {&StepError{StepID: "call", Use: "component.crm.run@1"}, false},
	} {
		if got := inChain(c.err, isTarget); got != c.want {
			t.Errorf("%s: inChain = %t, want %t", name, got, c.want)
		}
	}
}

func TestOutcomeErrorReadsTheRunsOwnFailFromAJoinedChain(t *testing.T) {
	own := &runOwner{runID: "run_1"}
	payload := map[string]any{"code": 42.0}
	fail := &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload, owner: own}}
	message, entries, raised := outcomeError(errors.Join(errors.New("commit"), fail), own)
	if !raised || message != "refused" || !reflect.DeepEqual(entries, payload) {
		t.Errorf("outcomeError = %q, %#v, %t; want %q, %#v and raised", message, entries, raised, "refused", payload)
	}
}

func TestIsCatchableReadsTheGoTypeAndNeverTheNamedType(t *testing.T) {
	fail := &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}}
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"a core.fail":              {fail, true},
		"a Host error typed stop":  {&StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorCodeStop}}, true},
		"a Host error typed fail":  {&StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorTypeFail}}, true},
		"a repeat ceiling":         {&RepeatCeilingError{StepID: "loop", Ceiling: 2}, false},
		"attempts above the limit": {&StepError{StepID: "guard", Use: hatua.TryVerb, Err: &attemptsLimitError{attempts: 1001}}, false},
	} {
		if got := isCatchable(c.err); got != c.want {
			t.Errorf("%s: isCatchable(%v) = %t, want %t", name, c.err, got, c.want)
		}
	}
}

func TestOwnsStopIsTrueOnlyForTheRunsOwnStopAtAnyDepth(t *testing.T) {
	own := &runOwner{runID: "run_1"}
	p := &persister{owner: own}
	stop := &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted", owner: own}
	foreign := &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted", owner: &runOwner{runID: "run_1"}}
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"its own core.stop":                     {stop, true},
		"its own core.stop wrapped":             {fmt.Errorf("outer: %w", stop), true},
		"its own core.stop inside a Step error": {&StepError{StepID: "call", Use: "block.halting", Err: stop}, true},
		"its own core.stop joined":              {errors.Join(errors.New("commit"), stop), true},
		"another run's core.stop":               {&StepError{StepID: "nested", Use: "component.crm.run@1", Err: foreign}, false},
		"a Host error typed stop":               {&StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorCodeStop}}, false},
	} {
		if got := p.ownsStop(c.err); got != c.want {
			t.Errorf("%s: ownsStop(%v) = %t, want %t", name, c.err, got, c.want)
		}
	}
}

func TestAnotherRunsFailOrStopIsAnOrdinaryFailure(t *testing.T) {
	own := &runOwner{runID: "run_1"}
	other := &runOwner{runID: "run_1"}
	payload := map[string]any{"secret": "inner"}
	for name, err := range map[string]error{
		"a core.fail": &StepError{StepID: "nested", Use: "component.crm.run@1", Err: &StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload, owner: other}}},
		"a core.stop": &StepError{StepID: "nested", Use: "component.crm.run@1", Err: &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted", payload: payload, owner: other}},
	} {
		if code := recordedCode(err, false, own); code != ErrorTypeError {
			t.Errorf("%s: recordedCode = %q, want %q", name, code, ErrorTypeError)
		}
		if message, entries, raised := outcomeError(err, own); raised || message != "" || entries != nil {
			t.Errorf("%s: outcomeError = %q, %#v, %t; want no message, no payload and not raised", name, message, entries, raised)
		}
		_, runErr := outcome(err, false, own)
		want := hatua.RunError{Message: err.Error(), Code: ErrorTypeError}
		if runErr == nil || !reflect.DeepEqual(*runErr, want) {
			t.Errorf("%s: outcome = %+v, want %+v", name, runErr, want)
		}
		caught := failureOf(err, own)
		if caught["type"] != ErrorTypeError || !reflect.DeepEqual(caught["payload"], map[string]any{}) {
			t.Errorf("%s: failureOf = %#v, want type %q and an empty payload", name, caught, ErrorTypeError)
		}
	}
}

func TestRecordedCodeNamesAFailAndAStopAndAHostsOwnTypeAlike(t *testing.T) {
	stop := &stopError{stepID: "halt", board: hatua.RootBoard, message: "halted"}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a core.fail":              {&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused"}}, ErrorTypeFail},
		"a core.stop":              {stop, ErrorCodeStop},
		"a core.stop wrapped":      {fmt.Errorf("outer: %w", stop), ErrorCodeStop},
		"a Host error typed stop":  {&StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorCodeStop}}, ErrorCodeStop},
		"a Host error typed fail":  {&StepError{StepID: "lookup", Use: "component.crm.lookup@1", Err: &typedTestError{kind: ErrorTypeFail}}, ErrorTypeFail},
		"a cancelled core.stop":    {&cancelError{err: stop}, ErrorCodeCancelled},
		"attempts above the limit": {&StepError{StepID: "guard", Use: hatua.TryVerb, Err: &attemptsLimitError{attempts: 1001}}, ErrorCodeAttemptsLimit},
	} {
		if got := recordedCode(c.err, false, nil); got != c.want {
			t.Errorf("%s: recordedCode = %q, want %q", name, got, c.want)
		}
	}
	if got := recordedCode(stop, true, nil); got != ErrorCodeSessionLost {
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
		status, runErr := outcome(c.err, false, nil)
		if status != hatua.StepFailed || runErr == nil || !reflect.DeepEqual(*runErr, c.want) {
			t.Errorf("%s: outcome = %s, %+v; want failed with %+v", name, status, runErr, c.want)
		}
	}
	_, runErr := outcome(&StepError{StepID: "refuse", Use: hatua.FailVerb, Err: &failError{message: "refused", payload: payload}}, false, nil)
	runErr.Payload["code"] = 0.0
	if payload["code"] != 42.0 {
		t.Fatal("the recorded payload shares its map with the fail's")
	}
}

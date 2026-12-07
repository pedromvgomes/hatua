package runner

import (
	"errors"
	"fmt"
	"strings"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// The error types the runner names for its own failures, read as
// `error.type` by a `core.try`'s handler. A Host's error names its own type
// by implementing TypedError.
const (
	// ErrorTypeError is the type of an error that names none.
	ErrorTypeError = "error"
	// ErrorTypeExpression is the type of a Template that did not resolve, or
	// resolved to a value its position cannot use: a *TemplateError.
	ErrorTypeExpression = "expression"
	// ErrorTypeDecode is the type of a Step's fields or output that do not
	// fit the types a Node declares: a *FieldError.
	ErrorTypeDecode = "decode"
	// ErrorTypeList is the type of a `core.for_each` list that is not a list:
	// a *ListError.
	ErrorTypeList = "list"
)

// The codes a run's record gives the failures no `core.try` catches, in place
// of the error's type. Every other failure's code is its type, as errorType
// reads it.
const (
	// ErrorCodeCancelled is the code of a run stopped because its context was
	// cancelled or its deadline passed.
	ErrorCodeCancelled = "cancelled"
	// ErrorCodeRepeatCeiling is the code of a *RepeatCeilingError.
	ErrorCodeRepeatCeiling = "repeat_ceiling"
	// ErrorCodeSessionLost is the code of a run stopped because its Execution
	// Session was lost: a *SessionLostError.
	ErrorCodeSessionLost = "session_lost"
)

// Errors a Store and its Sessions report, and the engine reports when it
// finds no run to resume.
var (
	// ErrVersionConflict reports a Session.Commit whose expected version is
	// not the stored Run State's: another writer committed since the caller
	// last read it.
	ErrVersionConflict = errors.New("runner: run state version conflict")
	// ErrSessionLost reports a call through a Session that no longer holds
	// its run: it expired, was taken over or was closed. Every
	// *SessionLostError matches it with errors.Is.
	ErrSessionLost = errors.New("runner: execution session lost")
	// ErrSessionHeld reports a Store.StartSession on a run another live
	// Session holds.
	ErrSessionHeld = errors.New("runner: execution is held by another session")
	// ErrNoRunState reports a run that has never committed a Run State, so
	// there is nothing to load or resume.
	ErrNoRunState = errors.New("runner: no run state is stored for the run")
)

// SessionLostError reports a run stopped because its Execution Session was
// lost: a renewal failed, or a Commit or Checkpoint call found the Session no
// longer holding the run. It fails the run with the code
// ErrorCodeSessionLost, and is uncatchable: a worker that has lost its run
// must stop writing to it, and a `core.try` that caught the loss would keep
// it running.
//
// RunID names the run, and Err is what the Session reported, nil when there
// is nothing beyond the loss itself.
type SessionLostError struct {
	RunID string
	Err   error
}

// Error names the run alongside what the Session reported.
func (e *SessionLostError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("runner: run %q: execution session lost", e.RunID)
	}
	return fmt.Sprintf("runner: run %q: execution session lost: %v", e.RunID, e.Err)
}

// Unwrap exposes ErrSessionLost and the Session's error, so errors.Is matches
// either.
func (e *SessionLostError) Unwrap() []error {
	if e.Err == nil {
		return []error{ErrSessionLost}
	}
	return []error{ErrSessionLost, e.Err}
}

// ErrorType is ErrorCodeSessionLost, so a run's record names the loss by its
// code wherever it reads the error's type.
func (e *SessionLostError) ErrorType() string { return ErrorCodeSessionLost }

// VersionMismatchError reports a resume given a Workflow Definition other than
// the one the run started with: its id or version differs from the Run
// State's. Nothing of the run is executed against it.
type VersionMismatchError struct {
	RunID string
	// Stored is the Workflow Definition the Run State names, and Given the
	// one the resume was handed.
	Stored hatua.WorkflowRef
	Given  hatua.WorkflowRef
}

// Error names the run and both definitions.
func (e *VersionMismatchError) Error() string {
	return fmt.Sprintf("runner: run %q executes workflow %q version %d, not %q version %d",
		e.RunID, e.Stored.ID, e.Stored.Version, e.Given.ID, e.Given.Version)
}

// TypedError is an error that names its type. A Handler returns one to make
// the failure's `error.type` something a `core.fork` in a `core.try`'s
// handler can branch on; any other error's type is "error".
type TypedError interface {
	error
	ErrorType() string
}

// errorType is the type err names: the ErrorType of the first TypedError in
// its chain, "decode" for a *FieldError, and "error" otherwise.
func errorType(err error) string {
	var typed TypedError
	if errors.As(err, &typed) {
		return typed.ErrorType()
	}
	var field *FieldError
	if errors.As(err, &field) {
		return ErrorTypeDecode
	}
	return ErrorTypeError
}

// isCatchable reports whether a `core.try` may catch err: every Step error
// is, unless a *cancelError, a *RepeatCeilingError or ErrSessionLost is
// anywhere in its chain. Those end the run wherever they are raised: no
// `core.try` catches one, and none retries the region it came from, because a
// handler that caught one would keep running a run that has been told to
// stop. ErrSessionLost is matched by errors.Is, so a *SessionLostError and a
// Session's own ErrSessionLost, returned through a Handler's Checkpoint call,
// are both uncatchable.
func isCatchable(err error) bool {
	var cancelled *cancelError
	var ceiling *RepeatCeilingError
	return !errors.As(err, &cancelled) && !errors.As(err, &ceiling) && !errors.Is(err, ErrSessionLost)
}

// cancelError is a run stopped because its context was cancelled or its
// deadline passed. It is uncatchable, and the run that returns it is
// StatusCancelled. Engine.Run returns the error it carries, not the wrapper.
type cancelError struct {
	err error
}

func (e *cancelError) Error() string { return e.err.Error() }
func (e *cancelError) Unwrap() error { return e.err }

// RepeatCeilingError reports a `core.repeat` whose `until` still did not hold
// after Ceiling passes of its body, the most one entry into the loop may run.
// It fails the run and is uncatchable: a `core.try` that caught it would only
// run the loop again, which is what the ceiling exists to stop.
//
// StepID is the repeat's id on its Board, and Board the Block it sits on, or
// hatua.RootBoard.
type RepeatCeilingError struct {
	StepID  string
	Board   hatua.BoardID
	Ceiling int
}

// Error names the Step, as hatua.StepKey names it, and the ceiling it
// reached.
func (e *RepeatCeilingError) Error() string {
	return fmt.Sprintf("runner: step %q (%s): until did not hold after %d passes, the repeat ceiling",
		hatua.StepKey(e.Board, e.StepID), hatua.RepeatVerb, e.Ceiling)
}

// ConditionError reports a condition that resolved to a value that is not a
// boolean. It reaches a caller as the Err of a *TemplateError naming the
// condition, so its type is "expression".
type ConditionError struct {
	// Actual is the type the condition resolved to: null when it resolved to
	// nothing.
	Actual expressions.ValueType
}

// Error names the type the condition produced.
func (e *ConditionError) Error() string {
	return fmt.Sprintf("condition resolved to %s, not a boolean", e.Actual)
}

// ListError reports a `core.for_each` whose list resolved to a value that is
// not a list.
type ListError struct {
	// Actual is the type the list resolved to.
	Actual expressions.ValueType
}

// Error names the type the list resolved to.
func (e *ListError) Error() string {
	return fmt.Sprintf("runner: list resolved to %s, not a list", e.Actual)
}

// ErrorType is ErrorTypeList.
func (e *ListError) ErrorType() string { return ErrorTypeList }

// PayloadError reports a run of a `core.manual` Trigger whose payload does not
// carry what the Trigger declares as its inputs. The run is refused before
// any Step runs. Inputs lists every input that does not fit, in declaration
// order, nested ones after their parent's position.
type PayloadError struct {
	Trigger string
	Inputs  []PayloadInput
}

// PayloadInput is one declared input a payload does not fit.
type PayloadInput struct {
	// Path names the input from the top of the payload: `name`,
	// `customer.email`, `lines[2].sku`.
	Path string
	// Want is the type the input declares.
	Want string
	// Got is the type the payload gives it, or "" when the payload has no
	// value for it. A value of null counts as no value: every declared input
	// is required.
	Got expressions.ValueType
}

// Error names every input that does not fit.
func (e *PayloadError) Error() string {
	parts := make([]string, 0, len(e.Inputs))
	for _, input := range e.Inputs {
		if input.Got == "" {
			parts = append(parts, fmt.Sprintf("input %q (%s) is missing", input.Path, input.Want))
			continue
		}
		parts = append(parts, fmt.Sprintf("input %q is %s, want %s", input.Path, input.Got, input.Want))
	}
	return fmt.Sprintf("runner: trigger %q payload: %s", e.Trigger, strings.Join(parts, "; "))
}

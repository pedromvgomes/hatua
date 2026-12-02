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
)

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
// is, unless a *cancelError or a *RepeatCeilingError is anywhere in its chain.
// Those two end the run wherever they are raised: no `core.try` catches
// either, and none retries the region it came from, because a handler that
// caught one would keep running a run that has been told to stop.
func isCatchable(err error) bool {
	var cancelled *cancelError
	var ceiling *RepeatCeilingError
	return !errors.As(err, &cancelled) && !errors.As(err, &ceiling)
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

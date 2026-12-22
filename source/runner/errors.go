package runner

import (
	"context"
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
	// ErrorTypeFail is the type of the failure a `core.fail` raises.
	ErrorTypeFail = "fail"
	// ErrorTypeTimeout is the type of a Handler call that failed once the
	// deadline its Step's Policy sets had passed: a *TimeoutError.
	ErrorTypeTimeout = "timeout"
	// ErrorTypeSignalTimeout is the type of a `core.signal` whose `timeout`
	// passed before the Signal it waits for arrived: a *SignalTimeoutError.
	ErrorTypeSignalTimeout = "signal_timeout"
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
	// ErrorCodeAttemptsLimit is the code of a `core.try` whose `attempts` is
	// above the most attempts a try runs.
	ErrorCodeAttemptsLimit = "attempts_limit"
	// ErrorCodeSessionLost is the code of a run stopped because its own
	// Execution Session was lost.
	ErrorCodeSessionLost = "session_lost"
	// ErrorCodeStop is the code of a run a `core.stop` ended.
	ErrorCodeStop = "stop"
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
	// ErrRunNotFound reports a Store.Deliver to a run with no Run State
	// stored: there is no run to keep the Signal for.
	ErrRunNotFound = errors.New("runner: run not found")
)

// SessionLostError reports a run stopped because its Execution Session was
// lost: a renewal failed, or a Commit or Checkpoint call found the Session no
// longer holding the run.
//
// RunID names the run, and Err is what the Session reported, nil when there
// is nothing beyond the loss itself. Err is a Store's own error, whose text
// reaches the Go error chain and whatever logs it, but not the record of the
// run it ended, which names the loss with sessionLostMessage.
//
// A *SessionLostError ends a run only as that run's own loss — see runLoss.
// One a Handler returns, from a run it started itself, is an ordinary Step
// failure of the run that called the Handler.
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

// sessionLostMessage is the message a run's record gives its own Session
// loss, in place of the error's text, which carries the Store's error and so
// whatever a backend put in it.
const sessionLostMessage = "the execution session was lost"

// runLoss is one run's own Execution Session loss: the *SessionLostError the
// run's persister cancelled the run with, or returned from a Commit or
// Checkpoint call the Session refused, marked with the run it belongs to.
//
// A run tells its own loss from any other by owner, never by ErrSessionLost:
// a Handler that starts a run of its own, on another Runner, may return that
// run's loss, marked or not, and that is a failure of the Step, not a loss of
// this run's Session. Only the run's own runLoss fails it uncaught, leaves
// the Step out of the journal, skips its final commit and is recorded as
// ErrorCodeSessionLost.
//
// It unwraps to the *SessionLostError, so a caller matches the loss with
// errors.Is(err, ErrSessionLost) or errors.As into a *SessionLostError.
type runLoss struct {
	lost  *SessionLostError
	owner *runOwner
}

// runOwner is the identity a run marks its own losses, `core.fail`s and
// `core.stop`s with. It is never zero-sized, so two runs' owners are never
// the same pointer.
type runOwner struct {
	runID string
}

func (e *runLoss) Error() string { return e.lost.Error() }
func (e *runLoss) Unwrap() error { return e.lost }

// Is matches another runLoss of the same run, so errors.Is finds a run's own
// loss anywhere in a chain by a target carrying only its owner.
func (e *runLoss) Is(target error) bool {
	other, ok := target.(*runLoss)
	return ok && other.owner == e.owner
}

// RunIDMismatchError reports a resume whose Session loaded a Run State naming
// another run: the Store returned the record of Stored for a Session started on
// RunID. Nothing of the run is executed against it, because every idempotency
// key a resumed run hands its Handlers is built from the run id, and one built
// from another run's would let a provider deduplicating by key return that
// run's results. It matches ErrRunIDMismatch with errors.Is.
type RunIDMismatchError struct {
	RunID  string
	Stored string
}

// Error names both runs.
func (e *RunIDMismatchError) Error() string {
	return fmt.Sprintf("runner: resume run %q: the store returned the run state of run %q", e.RunID, e.Stored)
}

// Unwrap exposes ErrRunIDMismatch.
func (e *RunIDMismatchError) Unwrap() error { return ErrRunIDMismatch }

// InvalidRunStateError reports a resume whose Session loaded a Run State the
// engine never writes: one holding no definition, or a definition the SDK
// refuses, or a value no walk can continue from, such as a loop's Next pass
// below 0 or past the end of the list a `core.for_each` stored. Nothing of the
// run is executed against it. A Run State holding no definition or invalid
// loop progress is refused alike by every worker until the Store's record is
// repaired; a definition the SDK refuses is refused by the workers whose SDK
// does not load it (see WorkerDependent). It matches ErrInvalidRunState with
// errors.Is.
type InvalidRunStateError struct {
	RunID string
	// Path is the position the invalid entry is stored under, empty for a
	// field of the whole run, and Field the entry's field, as its JSON names
	// it: "definition", "loops.next".
	Path  Path
	Field string
	// Value is what a numeric Field at a Path holds, and Reason why no walk
	// continues from it.
	Value  int
	Reason string
	// WorkerDependent is true when the refusal depends on the resuming worker's
	// SDK: the definition does not load there, and another worker may load it.
	// Resume then commits nothing and the run stays due for a worker that can
	// load it. When false every worker refuses the Run State alike, and Resume
	// commits the Schedule failed.
	WorkerDependent bool
}

// Error names the run, the entry and why it is refused.
func (e *InvalidRunStateError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("runner: resume run %q: run state %s %s", e.RunID, e.Field, e.Reason)
	}
	return fmt.Sprintf("runner: resume run %q: run state %s at %q is %d, which %s", e.RunID, e.Field, e.Path, e.Value, e.Reason)
}

// Unwrap exposes ErrInvalidRunState.
func (e *InvalidRunStateError) Unwrap() error { return ErrInvalidRunState }

// Errors a *SecretFieldError matches with errors.Is, by which way the value
// was being turned.
var (
	// ErrSecretUnsealable reports a `kind: secret` field whose value could not
	// be sealed, so the definition holding it cannot be persisted.
	ErrSecretUnsealable = errors.New("runner: secret field cannot be sealed")
	// ErrSecretUnopenable reports a `kind: secret` field whose value could not
	// be opened: it was sealed for another run or another field, or under a
	// key the Sealer does not hold, was tampered with, or was never sealed at
	// all.
	ErrSecretUnopenable = errors.New("runner: secret field cannot be opened")
)

// errSecretNotYAML is the Err of a *SecretFieldError whose field holds a value
// that is not a string and does not encode as YAML, such as one whose
// MarshalYAML fails, or whose value sealed as YAML opens to bytes that are not
// YAML. It stands in for the encoder's and decoder's own errors, which may
// quote the value.
var errSecretNotYAML = errors.New("the value is not representable as YAML")

// errSecretNotSealed is the Err of a *SecretFieldError whose field, being
// opened, holds a value that is not a string, so it cannot be one sealSecrets
// wrote.
var errSecretNotSealed = errors.New("the value is not a sealed value")

// errSealedEmpty is the Err of a *SecretFieldError whose value a Sealer sealed
// to nothing: an empty field reads as blank when opened, so the Handler would
// receive an empty secret without Open ever being called.
var errSealedEmpty = errors.New("the sealer returned an empty sealed value")

// SecretFieldError reports a `kind: secret` field whose value could not be
// sealed or opened. Position names the Step or Trigger holding it from the
// top of the definition — `triggers[0]`, `steps[2].branches[0].steps[1]`,
// `blocks[1].steps[0].handler[0]` — and Field the field's key. Err is why:
// the Sealer's error, the encoding's, errSecretNotYAML or errSecretNotSealed.
//
// Its text never carries the value, its sealed form or its plaintext, because
// it reaches the Go error chain and whatever logs it. Err is held to the same:
// a Sealer's errors carry none of them, and an encoding error names only an
// offset.
type SecretFieldError struct {
	Position string
	Field    string
	// Opening is true when the value was being opened, false when it was
	// being sealed.
	Opening bool
	Err     error
}

// Error names the field, where it sits and why it could not be turned.
func (e *SecretFieldError) Error() string {
	verb := "sealed"
	if e.Opening {
		verb = "opened"
	}
	return fmt.Sprintf("runner: secret field %q of %s cannot be %s: %v", e.Field, e.Position, verb, e.Err)
}

// Unwrap exposes ErrSecretUnopenable or ErrSecretUnsealable, by Opening, and
// Err.
func (e *SecretFieldError) Unwrap() []error {
	sentinel := ErrSecretUnsealable
	if e.Opening {
		sentinel = ErrSecretUnopenable
	}
	return []error{sentinel, e.Err}
}

// TypedError is an error that names its type. A Handler returns one to make
// the failure's `error.type` something a `core.fork` in a `core.try`'s
// handler can branch on; any other error's type is "error".
type TypedError interface {
	error
	ErrorType() string
}

// errorType is the type err names: the ErrorType of the first TypedError in
// its chain, "decode" for a *FieldError, and "error" otherwise. A *failError
// that owner did not raise names no type: it is another run's `core.fail`,
// which a Handler returned, and an ordinary failure of this one.
func errorType(err error, owner *runOwner) string {
	var typed TypedError
	if errors.As(err, &typed) {
		if failed, ok := typed.(*failError); !ok || failed.owner == owner {
			return typed.ErrorType()
		}
		// The first TypedError is another run's `core.fail`; the type is the
		// next one's, past every failError owner did not raise.
		if inChain(err, func(e error) bool {
			if failed, ok := e.(*failError); ok && failed.owner != owner {
				return false
			}
			t, ok := e.(TypedError)
			typed = t
			return ok
		}) {
			return typed.ErrorType()
		}
	}
	var field *FieldError
	if errors.As(err, &field) {
		return ErrorTypeDecode
	}
	return ErrorTypeError
}

// isCatchable reports whether a `core.try` may catch err, as far as err alone
// says: every Step error is, unless a *cancelError, a *RepeatCeilingError or an
// *attemptsLimitError is anywhere in its chain. Those end the run wherever they
// are raised: no `core.try` catches one, and none retries the region it came
// from, because a handler that caught one would keep running a run that has
// been told to stop.
//
// The run's own lost Session and the run's own `core.stop` are uncatchable
// too, but only the run can tell its own from another's, so a try asks its
// persister as well (see persister.ownsLoss and persister.ownsStop). A
// *SessionLostError or a *stopError that is not the run's own — one a Handler
// returns from a run it started itself — is caught like any other failure.
//
// Catchability is read from the Go type alone, never from the type an error
// names: a Host error naming its type "stop" is caught like any other, and
// only the runner raises a *stopError.
func isCatchable(err error) bool {
	var cancelled *cancelError
	var ceiling *RepeatCeilingError
	var limit *attemptsLimitError
	return !errors.As(err, &cancelled) && !errors.As(err, &ceiling) && !errors.As(err, &limit)
}

// attemptsLimitError reports a `core.try` whose `attempts` is above
// maxTryAttempts. No `core.try` catches it (see isCatchable).
type attemptsLimitError struct {
	attempts float64
}

// Error names the attempts declared and the most a try runs.
func (e *attemptsLimitError) Error() string {
	return fmt.Sprintf("runner: attempts %v is above the most attempts of %d", e.attempts, maxTryAttempts)
}

// TimeoutError reports a Handler call that failed once the deadline its Step's
// Policy sets on each attempt had passed, while the run itself was live. Err
// is what the Handler returned. It is an ordinary failure: the Step's Policy
// retries it, and a `core.try` catches it once the Policy is spent. A run
// whose own context ends is cancelled, never timed out.
//
// Its text is what the run's record shows, so it names only the Step's
// failure; the Handler's error reaches the Go error chain through Unwrap.
type TimeoutError struct {
	Err error
}

// Error is the fixed message of a timed-out attempt.
func (e *TimeoutError) Error() string { return "The step took too long and was stopped." }

// Unwrap exposes the Handler's error.
func (e *TimeoutError) Unwrap() error { return e.Err }

// ErrorType is ErrorTypeTimeout.
func (e *TimeoutError) ErrorType() string { return ErrorTypeTimeout }

// SignalTimeoutError reports a `core.signal` whose deadline, its `timeout`
// counted from when the Step first waited, passed with no Signal named Signal
// in the run's inbox. It is an ordinary failure: a `core.try` around the Step
// catches it, its handler reading the type ErrorTypeSignalTimeout.
type SignalTimeoutError struct {
	Signal string
}

// Error names the Signal that did not arrive.
func (e *SignalTimeoutError) Error() string {
	return fmt.Sprintf("The signal %q did not arrive in time.", e.Signal)
}

// ErrorType is ErrorTypeSignalTimeout.
func (e *SignalTimeoutError) ErrorType() string { return ErrorTypeSignalTimeout }

// NonRetryableError marks a Handler's error as one its Step's Policy does not
// retry: the Step fails at once, whatever attempts remain. It changes nothing
// else. Its text, its type as errorType reads it and what errors.Is and
// errors.As find are Err's, so a `core.try` and the record see the Handler's
// own error, and whether a `core.try` catches it is decided by Err alone. A
// `core.try` around the Step still retries its body.
type NonRetryableError struct {
	Err error
}

// NonRetryable wraps err so that its Step's Policy does not retry it, and is
// nil for a nil err. A Handler returns it for a failure no further attempt
// can change, such as a request its provider refused as invalid.
func NonRetryable(err error) error {
	if err == nil {
		return nil
	}
	return &NonRetryableError{Err: err}
}

// Error is Err's text.
func (e *NonRetryableError) Error() string { return e.Err.Error() }

// Unwrap exposes Err.
func (e *NonRetryableError) Unwrap() error { return e.Err }

// failError is the failure a `core.fail` raises, reaching a caller as the Err
// of the Step's *StepError: the Step's resolved `message` and its `outcome`
// entries as the payload, nil when it declares none. Its type is
// ErrorTypeFail, so a `core.try` catches it and its handler reads the payload
// as `error.payload`.
//
// owner is the run that raised it. Only the run's own failError is a
// `core.fail` to it: one a Handler returns, from a run it started itself, is
// an ordinary Step failure of type "error", recorded under its own text and
// handed to a `core.try`'s handler with no payload, so another run's outcome
// entries never reach this run's `error.payload` or its record.
//
// The type is unexported so that a Handler cannot raise one: a Host error that
// names its type "fail" is recorded with that code and carries no payload.
type failError struct {
	message string
	payload map[string]any
	owner   *runOwner
}

func (e *failError) Error() string { return e.message }

// ErrorType is ErrorTypeFail.
func (e *failError) ErrorType() string { return ErrorTypeFail }

// stopError is the failure a `core.stop` raises: the Step's resolved `message`
// and its `outcome` entries as the payload, nil when it declares none. It
// fails the run that raised it, owner, and is uncatchable there (see
// isCatchable), and that run's record names it with ErrorCodeStop.
//
// Only the run's own stopError stops it. One a Handler returns, from a run it
// started itself, is an ordinary Step failure of the run that called the
// Handler: a `core.try` retries and handles it like any other, and the record
// gives it type "error", its own text and no payload.
//
// StepID is the Step's id on its Board, and Board the Block it sits on, or
// hatua.RootBoard. The type is unexported so that only a `core.stop` raises
// one: a Handler returning an error that the runner treats as uncatchable
// would turn any Host failure into one no `core.try` can handle.
type stopError struct {
	stepID  string
	board   hatua.BoardID
	message string
	payload map[string]any
	owner   *runOwner
}

// Error names the Step, as hatua.StepKey names it, and its message.
func (e *stopError) Error() string {
	return fmt.Sprintf("runner: step %q (%s): %s", hatua.StepKey(e.board, e.stepID), hatua.StopVerb, e.message)
}

// ownedStop is the *stopError owner raised, anywhere in err's chain, or nil
// when owner raised none.
func ownedStop(err error, owner *runOwner) *stopError {
	var stopped *stopError
	inChain(err, func(e error) bool {
		s, ok := e.(*stopError)
		if ok && s.owner == owner {
			stopped = s
		}
		return stopped != nil
	})
	return stopped
}

// outcomeError is the message and payload of the `core.fail` or `core.stop`
// that owner raised, anywhere in err's chain, and whether one did. Another
// run's is none of them.
func outcomeError(err error, owner *runOwner) (message string, payload map[string]any, ok bool) {
	if stopped := ownedStop(err, owner); stopped != nil {
		return stopped.message, stopped.payload, true
	}
	var failed *failError
	if inChain(err, func(e error) bool {
		f, ok := e.(*failError)
		if ok && f.owner == owner {
			failed = f
		}
		return failed != nil
	}) {
		return failed.message, failed.payload, true
	}
	return "", nil, false
}

// inChain reports whether match holds for err or any error it wraps, visited
// depth first in the order errors.As visits them.
func inChain(err error, match func(error) bool) bool {
	for err != nil {
		if match(err) {
			return true
		}
		switch wrapped := err.(type) {
		case interface{ Unwrap() error }:
			err = wrapped.Unwrap()
		case interface{ Unwrap() []error }:
			for _, e := range wrapped.Unwrap() {
				if inChain(e, match) {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

// cancelError is a run stopped because its context was cancelled or its
// deadline passed. It is uncatchable, and the run that returns it is
// StatusCancelled. Runner.Submit returns the error it carries, not the wrapper.
//
// err carries the context's cause, which is whatever the Host cancelled the
// context with — context.WithCancelCause and context.WithTimeoutCause take any
// error, text included. recorded is what the run's record says instead, built
// by newCancelError from where the run stopped and the context's own error, so
// the cause's text reaches the Go error chain and never the record.
type cancelError struct {
	err      error
	recorded string
}

func (e *cancelError) Error() string { return e.err.Error() }
func (e *cancelError) Unwrap() error { return e.err }

// newCancelError is the *cancelError of a run whose context ctx is done,
// stopped where at says — `before step "x"` — carrying err. Its recorded
// message says whether the run was cancelled or its deadline passed, read from
// ctx.Err(), never from the context's cause.
func newCancelError(ctx context.Context, at string, err error) *cancelError {
	reason := "the run was cancelled"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		reason = "the run's deadline passed"
	}
	return &cancelError{err: err, recorded: reason + " " + at}
}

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
// carry what the Trigger declares as its inputs, or of a `core.schedule`
// Trigger whose payload has no `at` datetime. The run is refused before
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

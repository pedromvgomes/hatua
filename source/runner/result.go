package runner

import hatua "hatua.dev/go"

// Status says how a run finished, or that it is parked.
type Status string

const (
	// StatusWaiting is a run parked at a `core.wait` or `core.signal`: it has
	// not finished, holds no Session, and carries on once its wake time passes
	// or the Signal it waits for arrives. Its Err is nil.
	StatusWaiting Status = "waiting"
	// StatusSucceeded is a run that ran out of Steps on the root Board, or
	// stopped at a `core.end`, which carries its outcome.
	StatusSucceeded Status = "succeeded"
	// StatusFailed is a run stopped by a Step whose fields or condition did
	// not resolve, whose Handler returned an error, or that is a `core.fail`
	// no `core.try` caught or a `core.stop`.
	StatusFailed Status = "failed"
	// StatusCancelled is a run stopped because its context was cancelled or
	// its deadline passed.
	StatusCancelled Status = "cancelled"
)

// StepResult is one Step that completed: its id, the verb it used, and the
// output it recorded under `steps.<id>` — what its Handler returned, or a
// `core.map`'s keyed entries. A `core.end`, `core.fork` or `core.set_var`
// records none, so its Output is nil.
type StepResult struct {
	ID     string
	Use    string
	Output map[string]any
}

// Result describes one run that started executing Steps.
//
// Execution is the record of the run: every Step the run reached, with its
// status, inputs, output and failure, and each pass of a loop on its own. It
// is the copy WithRecorder hands out last, and shares nothing with the run.
//
// Steps is the order Steps completed in, nested ones and those inside a Block
// included, each attempt of a `core.try` and each pass of a loop counted
// again. A container completes when its children do, so it is listed after
// them; one whose children stopped the run, at a `core.end` or by failing,
// did not complete and is not listed. A Step that failed, or that was running
// when the context was cancelled, is not among them: FailedStep names it
// instead.
type Result struct {
	Status    Status
	Execution hatua.Execution
	Steps     []StepResult
	// Vars is the root Board's variables as the run stopped, keyed by
	// variable key, with every number a float64. It is nil when the workflow
	// declares no variables.
	Vars map[string]any
	// FailedStep is the id of the Step that stopped the run: the one that
	// failed — a `core.fail` or `core.stop` included — or the one running when
	// the context was cancelled. It is empty
	// when the run succeeded or was cancelled between Steps.
	FailedStep string
	// Err is why the run did not succeed. It is nil when Status is
	// StatusSucceeded or StatusWaiting.
	Err error
	// Ended reports that the run stopped at a `core.end` rather than by
	// running out of Steps.
	Ended bool
	// Outcome is the entries of the `core.end` that stopped the run, keyed by
	// their keys and each resolved against the type it declares, with every
	// number a float64. It is nil when the run did not succeed, ran out of
	// Steps, or stopped at a `core.end` declaring no entries.
	Outcome map[string]any
}

// clone is a copy of the Result whose maps and slices, including those nested
// in Step outputs, Vars, Outcome and Execution, are new, so one Await caller
// changing them cannot change another's. Err is shared: an error is not meant to be
// mutated. A Handler output holding a pointer is shared between the copies, so
// a Handler that puts a pointer in its output treats it as immutable once
// returned.
func (r Result) clone() Result {
	r.Execution = cloneExecution(r.Execution)
	r.Steps = cloneEach(r.Steps, func(s StepResult) StepResult {
		s.Output = copyMap(s.Output)
		return s
	})
	r.Vars = copyMap(r.Vars)
	r.Outcome = copyMap(r.Outcome)
	return r
}

func cloneExecution(x hatua.Execution) hatua.Execution {
	if x.Trigger != nil {
		trigger := *x.Trigger
		trigger.Payload = copyMap(trigger.Payload)
		x.Trigger = &trigger
	}
	x.Steps = cloneEach(x.Steps, cloneStepRun)
	x.Log = cloneEach(x.Log, func(e hatua.LogEntry) hatua.LogEntry { return e })
	x.Outcome = copyMap(x.Outcome)
	x.Error = copyError(x.Error)
	return x
}

func cloneStepRun(s hatua.StepRun) hatua.StepRun {
	s.ResolvedInput = copyValue(s.ResolvedInput)
	s.Output = copyValue(s.Output)
	s.Metadata = copyMap(s.Metadata)
	s.Error = copyError(s.Error)
	s.Iterations = cloneEach(s.Iterations, func(i hatua.Iteration) hatua.Iteration {
		i.Steps = cloneEach(i.Steps, cloneStepRun)
		i.Error = copyError(i.Error)
		return i
	})
	return s
}

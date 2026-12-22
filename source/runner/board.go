package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/commons/execctx"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// flow is how a Step, or a Step list, hands control back to whatever ran it.
type flow int

const (
	// flowNext continues with the next Step.
	flowNext flow = iota
	// flowEnd stops the run as succeeded: a `core.end` was reached, however
	// deeply nested, and its outcome entered in the Run State.
	flowEnd
	// flowReturn ends the Block call it was reached in: a `core.return` was
	// reached, however deeply nested on the Block's Board. It is not an error,
	// so every container hands it back untouched — a loop runs no further
	// pass, and a `core.try` neither retries its body nor runs its handler.
	flowReturn
	// flowPark ends the walk with the run waiting: a `core.wait` or
	// `core.signal` was reached, however deeply nested, and parked the run on
	// its condition. It is not an error and not a success: every container
	// hands it back untouched and completes nothing — a loop runs no further
	// pass, a `core.try` neither retries nor handles, a fork merges nothing, and
	// a Block call records no output — so a resume finds each of them in
	// progress where the park left it.
	flowPark
)

// boardRun executes the Steps of one Board in one run. It is the one
// executor every Step list on that Board goes through, the Board's own and
// every list a container on it owns, so a nested Step runs exactly as a root
// one does. A Block call runs the Block's Board with a boardRun of its own.
type boardRun struct {
	engine   *engine
	def      hatua.Definition
	board    hatua.BoardID
	handlers map[string]Handler
	// trace is every Step that completed, in the order it completed, on this
	// Board and every Board it called.
	trace []StepResult
	// returned is what the `core.return` that ended this Block call bound,
	// keyed by the Block's declared outputs.
	returned map[string]any
	// record is the run's record, told of every Step this Board starts and
	// ends. It is nil on a Block's Board: a call is one entry in the record,
	// and the Steps of the Block are not listed.
	record *record
	// at is the Path this Board's Steps are children of: empty on the root
	// Board, and the call's Path on a Block's.
	at Path
	// persist keeps the run's Run State and journal, shared by the boardRun of
	// every Board the run reaches. It is nil on a boardRun built outside
	// Runner.Submit, which persists nothing.
	persist *persister
	// walk is the walk this boardRun's Steps run on: nil for the run's root
	// walk, and a Branch's own for the Steps of a fork's Branch. A Block call
	// runs on its caller's.
	walk *walk
	// runBranches holds a token for every Branch goroutine the run has alive,
	// shared by the boardRun of every Board the run reaches; its capacity is the
	// Runner's maxRunBranches. It is nil on a boardRun built outside
	// Runner.Submit, whose every concurrent Branch gets a goroutine.
	runBranches chan struct{}
}

// walk names one sequential walk of a run's definition, the handle the record
// and the persister key what is particular to it by: the position the record
// enters a Step's account at, the `core.try` bodies it is running, and the
// variables of the Branch it runs. The run's root walk is the nil *walk, and
// each Branch a fork runs walks on one of its own, so a loop, a try or a Block
// call inside one Branch never moves where a sibling's Steps are recorded or
// how their attempt numbers are pruned.
//
// A walk starts where the walk it branched from stands: inside the loop passes
// and try bodies that walk is inside, which do not change until the fork
// joins.
type walk struct {
	// from is the walk the fork that runs this Branch is on, nil when that is
	// the root walk.
	from *walk
	// fork is the Path of the fork whose Branch this walk runs.
	fork Path
	// concurrent reports that the fork runs its Branches at the same time. A
	// re-walk of such a Branch starts from the fork's Base and executes each
	// `core.set_var` whose success is committed again rather than replaying it
	// (see boardRun.step).
	concurrent bool
}

// branch is the walk a Branch of the fork at path runs on, started from w.
func (w *walk) branch(path Path) *walk {
	return &walk{from: w, fork: path}
}

// steps runs list in order against scope. It stops at the first Step that
// fails, returning that Step's error, or that ends the run or the Block call,
// returning flowEnd or flowReturn, or that parks the run, returning flowPark.
//
// The context is checked before each Step: a run cancelled between Steps
// stops with a *cancelError naming the Step it did not start, which the record
// marks failed with it. The error wraps the context's cause, so a run whose
// context its lost Session cancelled carries that loss; the record names only
// the Step and whether the run was cancelled or its deadline passed.
func (b *boardRun) steps(ctx context.Context, scope *Scope, list []hatua.Step) (flow, error) {
	return b.stepsAt(ctx, scope, list, b.at)
}

// stepsAt is steps for a list whose Steps are children of parent: the Board's
// own list, or one a container at parent owns.
func (b *boardRun) stepsAt(ctx context.Context, scope *Scope, list []hatua.Step, parent Path) (flow, error) {
	for _, step := range list {
		if ctx.Err() != nil {
			at := fmt.Sprintf("before step %q", hatua.StepKey(b.board, step.ID))
			err := interruption(ctx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(ctx)))
			b.record.cancelBefore(b.walk, step, err)
			return flowNext, err
		}
		next, err := b.step(ctx, scope, step, parent.child(b.board, step.ID))
		if err != nil || next != flowNext {
			return next, err
		}
	}
	return flowNext, nil
}

// step runs one Step against scope and, when it completes, appends it to the
// trace; a Step that produces an output records it under `steps.<id>` in
// scope.
//
// A container is traced after its children, because it completes when they
// do: a loop's body Steps are traced as each pass completes them, and the
// loop once, after its last pass. A container whose children end the run or
// the Block call did not complete, so it is not traced, and neither is a Step
// that fails. A Block call is traced once its Block completes, after the
// Block's own Steps.
//
// The record marks step running before it runs and, once it hands control
// back, succeeded — a `core.end` or `core.return` included — or failed with
// its error, or waiting when it parked the run or holds the Step that did. The
// journal is told of a success or a failure, at path; a parked Step has neither.
//
// A Step whose success the Run State holds at path does not run: it is
// replayed instead, unless alwaysRuns holds for it. A `core.set_var` so held
// on the walk of a concurrent fork's Branch writes its variable again instead
// (see reapply). Neither tells the Runner's Observers anything.
//
// A Step that runs does so under its own execution context, and under the
// context StepStarted returned from it. StepFinished follows on every way out,
// a panic unwinding through the Step included, once the record has marked the
// Step ended.
func (b *boardRun) step(ctx context.Context, scope *Scope, step hatua.Step, path Path) (next flow, err error) {
	if output, done := b.persist.committedOutput(path); done && !alwaysRuns[step.Use] {
		if step.Use == hatua.SetVarVerb && b.walk != nil && b.walk.concurrent {
			return flowNext, b.reapply(scope, step, path)
		}
		b.replay(scope, step, path, output)
		return flowNext, nil
	}
	ctx, end := execctx.Entry(ctx)
	defer end()
	stepKey.Set(ctx, step.ID)
	ctx, finish := b.startStep(ctx, step, path)
	returned := false
	defer func() {
		if !returned {
			b.record.finish(b.walk, step, errPanicked)
		}
		finish(err, next == flowPark, !returned)
	}()
	if ctx.Err() != nil {
		at := fmt.Sprintf("before step %q", hatua.StepKey(b.board, step.ID))
		err = interruption(ctx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(ctx)))
		b.record.cancelBefore(b.walk, step, err)
		returned = true
		return flowNext, err
	}
	b.record.start(b.walk, step)
	b.persist.start(path)
	next, err = b.execute(ctx, scope, step, path)
	b.persist.ended(step, path, err)
	if next == flowPark {
		b.record.park(b.walk, step)
	} else {
		b.record.finish(b.walk, step, err)
	}
	returned = true
	return next, err
}

// startStep tells the Runner's Observers that step starts at path, and
// returns the context it runs under and the function telling them it ended:
// with err, waiting when parked, or unwound by a panic when panicking. The
// Step's end is logged either way; nothing is told, and the clock is not read,
// when the Runner has no Observer.
func (b *boardRun) startStep(ctx context.Context, step hatua.Step, path Path) (context.Context, func(err error, parked, panicking bool)) {
	observed := b.engine.observed()
	began := time.Now()
	var info StepInfo
	var own []context.Context
	if observed {
		info = StepInfo{RunID: b.persist.run(), Path: string(path), StepID: step.ID, Board: b.board, Use: step.Use, StartedAt: b.engine.clock()}
		ctx, own = b.engine.stepStarted(ctx, info)
	}
	return ctx, func(err error, parked, panicking bool) {
		failure := observedFailure(err, b.persist)
		if panicking {
			failure = panicFailure()
		}
		status := hatua.StepSucceeded
		switch {
		case failure != nil:
			status = hatua.StepFailed
		case parked:
			status = hatua.StepWaiting
		}
		if observed {
			end := StepEnd{StepInfo: info, Status: status, FinishedAt: b.engine.clock(), Failure: failure}
			end.Duration = max(0, end.FinishedAt.Sub(info.StartedAt))
			b.engine.stepFinished(own, end)
		}
		b.engine.logStepFinished(ctx, path, step.Use, status, time.Since(began), failure)
	}
}

// observedFailure is the Failure an Observer is told for err, carrying the
// code the record gives it (recordedCode); nil when err is nil. A lost Session
// and a cancellation report ErrorTypeError: the chain they wrap holds a Store's
// error or the caller's cancel cause, either of which can be a TypedError
// naming a type of its own. Its Message is
// the record's only where the runner fixes that text — a lost Session and a
// cancellation — and empty otherwise: every other record quotes the Go error
// or a `core.fail`'s resolved message, either of which can carry a Store's
// error or a resolved input.
func observedFailure(err error, p *persister) *Failure {
	if err == nil {
		return nil
	}
	owner := p.runOwner()
	lost := p.ownsLoss(err)
	failure := &Failure{Code: recordedCode(err, lost, owner), ErrorType: errorType(err, owner)}
	var cancelled *cancelError
	switch {
	case lost:
		failure.Message = sessionLostMessage
		failure.ErrorType = ErrorTypeError
	case errors.As(err, &cancelled):
		failure.Message = cancelled.recorded
		failure.ErrorType = ErrorTypeError
	}
	return failure
}

// errPanicked is the failure the record holds for a run or a Step a panic
// unwound. It carries no panic value: that text can carry the data records
// withhold.
var errPanicked = errors.New("the run panicked")

// panicFailure is the Failure an Observer is told for a run, a Step or an
// attempt a panic unwound. The panic's value is not told, as in errPanicked.
func panicFailure() *Failure {
	return &Failure{Code: ErrorTypeError, Message: errPanicked.Error(), ErrorType: ErrorTypeError}
}

// outcomeField is the `map` field of `core.end`, `core.fail` and `core.stop`
// holding the entries the run ends with.
const outcomeField = "outcome"

// alwaysRuns is the verbs a re-walk runs again even where the Run State holds
// their success: `core.end`, `core.fail`, `core.stop` and `core.return`. None
// reaches outside the run, each evaluates what it carries from the variables
// as restored, and a replay would hand back flowNext where each stops the run
// or the call.
var alwaysRuns = map[string]bool{
	EndVerb:          true,
	hatua.FailVerb:   true,
	hatua.StopVerb:   true,
	hatua.ReturnVerb: true,
}

// execute runs step, at path, by its verb.
func (b *boardRun) execute(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	if blockID, ok := hatua.BlockIDOf(step.Use); ok {
		return b.call(ctx, scope, step, path, blockID)
	}
	switch step.Use {
	case EndVerb:
		return b.end(scope, step, path)
	case hatua.FailVerb, hatua.StopVerb:
		return flowNext, b.raise(scope, step)
	case hatua.ReturnVerb:
		return b.ret(scope, step, path)
	case hatua.ForkVerb:
		return b.fork(ctx, scope, step, path)
	case hatua.RepeatVerb:
		return b.repeat(ctx, scope, step, path)
	case hatua.ForEachVerb:
		return b.forEach(ctx, scope, step, path)
	case hatua.TryVerb:
		return b.try(ctx, scope, step, path)
	case hatua.SetVarVerb:
		return flowNext, b.setVar(ctx, scope, step, path)
	case hatua.MappingVerb:
		return flowNext, b.mapping(ctx, scope, step, path)
	case hatua.WaitVerb:
		return b.waitUntil(ctx, scope, step, path)
	case hatua.SignalVerb:
		return b.awaitSignal(ctx, scope, step, path)
	}
	return flowNext, b.component(ctx, scope, step, path)
}

// complete commits step's success at path with output, then traces it and
// records the output. A Step whose success is not committed did not complete:
// a commit that fails fails step with the run's own loss it ended the run
// with.
func (b *boardRun) complete(ctx context.Context, step hatua.Step, path Path, output map[string]any) error {
	b.persist.succeeded(b.record, b.walk, step, path, output)
	if err := b.persist.commit(ctx); err != nil {
		return b.fail(step, err)
	}
	b.traced(step, output)
	return nil
}

// replay stands in for running step, whose success the Run State holds at
// path with output: the output is recorded under `steps.<id>` in scope,
// exactly as the Step recorded it when it ran, and step is traced. The record
// takes back the account the Step was given as it succeeded, and that of each
// Step listed flat after it, so it shows what the Step resolved and recorded
// when it ran. Nothing is journaled or committed: both happened when it ran.
//
// A container or Block call replayed is skipped whole. The Run State keeps
// nothing beneath a completed one, so its children are neither traced nor
// replayed. A Step the Run State holds no account of is marked succeeded, and
// the Steps the record lists after it skipped.
func (b *boardRun) replay(scope *Scope, step hatua.Step, path Path, output map[string]any) {
	account := b.persist.recordAt(path)
	if account == nil {
		b.record.start(b.walk, step)
	}
	if recordsOutput(step) {
		scope.RecordOutput(step.ID, output)
	}
	b.traced(step, output)
	if account == nil {
		b.record.finish(b.walk, step, nil)
		return
	}
	b.record.restore(b.walk, account)
}

// reapply stands in for running the `core.set_var` step, whose success the Run
// State holds, on the walk of a concurrent fork's Branch: it writes the
// variable again, against scope, and is traced and marked succeeded in the
// record as a replayed Step is. Nothing is journaled or committed.
//
// A `core.set_var` records no output, so its write is held only in the
// Branch's variables, and a concurrent Branch's snapshot of those is no record
// of which writes committed: a sibling's commit snapshots it between a write
// and the commit of that write's success. A re-walk of such a Branch therefore
// starts from the fork's Base and writes each variable again, in order, from
// the outputs replayed before it.
//
// The record takes back the account the Run State holds at path, as a replayed
// Step's does, so the Step keeps the duration and input it was given when it
// ran; a Step the Run State holds no account of is timed and marked succeeded.
// A write that fails is marked failed either way.
func (b *boardRun) reapply(scope *Scope, step hatua.Step, path Path) error {
	account := b.persist.recordAt(path)
	if account == nil {
		b.record.start(b.walk, step)
	}
	err := b.assign(scope, step)
	if err != nil {
		if account != nil {
			b.record.start(b.walk, step)
		}
		b.record.finish(b.walk, step, err)
		return err
	}
	b.traced(step, nil)
	if account == nil {
		b.record.finish(b.walk, step, nil)
		return nil
	}
	b.record.restore(b.walk, account)
	return nil
}

// recordsOutput reports whether step records its output under `steps.<id>` in
// the Scope it runs in: a Host Step, a `core.map`, a `core.signal` and a Block
// call do; every other core verb does not.
func recordsOutput(step hatua.Step) bool {
	if _, call := hatua.BlockIDOf(step.Use); call {
		return true
	}
	return step.Use == hatua.MappingVerb || step.Use == hatua.SignalVerb || !strings.HasPrefix(step.Use, corePrefix)
}

// traced traces step as completed with output, and records the output.
func (b *boardRun) traced(step hatua.Step, output map[string]any) {
	b.trace = append(b.trace, StepResult{ID: step.ID, Use: step.Use, Output: output})
	b.record.output(b.walk, step, output)
}

// fail is the *StepError for step, on this Board, failing with err.
func (b *boardRun) fail(step hatua.Step, err error) *StepError {
	return &StepError{StepID: step.ID, Use: step.Use, Board: b.board, Err: err}
}

// call runs a Block call: the Block's Steps on their own Board, in a Scope of
// their own, and its output recorded under `steps.<id>` in scope.
//
// The Block's Scope holds its parameters — the call's `with:` map resolved
// against scope and typed by the Block's declared params — the Run Context,
// the run's instant, and the Block's own variables, seeded afresh on every
// call. It holds no Trigger and none of the caller's variables or Step
// outputs, so nothing one call writes is read by the caller or by a later
// call.
//
// The call's output is what the `core.return` that ended it bound, or an
// empty object when the Block ran out of Steps without reaching one. A
// `core.end` in the Block ends the run, and a failure in it fails the call
// with the inner Step's own error, so the innermost *StepError names the
// Step in the Block that failed.
//
// A parameter that does not resolve fails the call with a *StepError whose
// Err is a *TemplateError naming the parameter, and a Block variable whose
// Template does not resolve fails it with one whose Err is a *VariableError;
// either way no Step of the Block runs.
//
// A call the Run State holds in progress at path is re-entered with the params
// and variables it stored, resolving and seeding nothing.
func (b *boardRun) call(ctx context.Context, scope *Scope, step hatua.Step, path Path, blockID string) (flow, error) {
	block := hatua.BlockOf(b.def, blockID)
	if block == nil {
		// The validator refuses a call to an undeclared Block, so only a
		// definition validated against something else reaches here.
		return flowNext, b.fail(step, fmt.Errorf("runner: no block is named %q", blockID))
	}
	var inner *Scope
	var params map[string]any
	if frame, ok := b.persist.frameAt(path); ok {
		params = frame.Params
		b.record.input(b.walk, step, params)
		inner = scope.callee(params)
		for key, value := range frame.Vars {
			inner.SetVar(key, value)
		}
	} else {
		resolved, err := declaredValues(scope, step, hatua.CallSlots(step, *block), block.Params)
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		params = resolved
		b.record.input(b.walk, step, params)
		inner = scope.callee(params)
		for _, v := range block.Vars {
			value, err := seedValue(inner, v)
			if err != nil {
				return flowNext, b.fail(step, err)
			}
			inner.SetVar(v.Key, value)
		}
	}
	b.persist.enterFrame(path, block.ID, params, inner.vars)

	callee := &boardRun{engine: b.engine, def: b.def, board: block.ID, handlers: b.handlers, trace: b.trace, at: path, persist: b.persist, walk: b.walk, runBranches: b.runBranches}
	next, err := callee.steps(ctx, inner, block.Steps)
	b.trace = callee.trace
	if err != nil || next == flowEnd || next == flowPark {
		return next, err
	}
	output := callee.returned
	if output == nil {
		output = map[string]any{}
	}
	scope.RecordOutput(step.ID, output)
	return flowNext, b.complete(ctx, step, path, output)
}

// end runs a `core.end`: it resolves its `outcome` entries against scope, each
// typed by the type it declares, enters them in the Run State as the run's
// outcome, and stops the run. It is traced with no output: nothing after it
// runs to read one. The run's final commit carries the end; a re-walk that
// reaches it uncommitted resolves the outcome again and ends the run again.
//
// An entry that does not resolve fails the end with a *StepError whose Err is
// a *TemplateError naming `outcome.<key>`, and the run fails.
func (b *boardRun) end(scope *Scope, step hatua.Step, path Path) (flow, error) {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	b.record.input(b.walk, step, fields)
	outcome, _ := fields[outcomeField].(map[string]any)
	b.persist.outcome(outcome)
	b.persist.succeeded(b.record, b.walk, step, path, nil)
	b.traced(step, nil)
	return flowEnd, nil
}

// raise runs a `core.fail` or a `core.stop`: it resolves its `message` and its
// `outcome` entries against scope, each typed by the type it declares, and
// fails the run with them. A `core.fail` returns a *StepError whose Err is a
// *failError, which a `core.try` around it catches; a `core.stop` returns a
// *stopError, which nothing in this run catches. Either is marked with the
// run's owner, so a run a Handler returns it to tells it from its own. Either
// is journaled as the Step's failure and enters nothing in the Run State, so a
// re-walk that reaches it resolves both again and fails the run again.
//
// A field that does not resolve fails the Step with a *StepError whose Err is
// a *TemplateError naming it, as for any other Step.
func (b *boardRun) raise(scope *Scope, step hatua.Step) error {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return b.fail(step, err)
	}
	b.record.input(b.walk, step, fields)
	message, _ := fields["message"].(string)
	var payload map[string]any
	if entries, _ := fields[outcomeField].(map[string]any); len(entries) > 0 {
		payload = copyMap(normalizeMap(entries))
	}
	if step.Use == hatua.StopVerb {
		return &stopError{stepID: step.ID, board: b.board, message: message, payload: payload, owner: b.persist.runOwner()}
	}
	return b.fail(step, &failError{message: message, payload: payload, owner: b.persist.runOwner()})
}

// ret runs a `core.return`: it binds the Block's declared outputs from its
// `with:` map, each resolved against scope and typed by its declaration, and
// ends the Block call. It is traced with no output: nothing after it on the
// Board runs to read one, and the call Step carries what it bound. Its success
// is committed with the call's, which follows it at once.
//
// An output that does not resolve fails the return with a *StepError whose
// Err is a *TemplateError naming the output.
func (b *boardRun) ret(scope *Scope, step hatua.Step, path Path) (flow, error) {
	block := hatua.BlockOf(b.def, b.board)
	if b.board == hatua.RootBoard || block == nil {
		// The validator refuses a return on the root Board, and the engine
		// refuses one up front; only a definition validated against something
		// else reaches here.
		return flowNext, b.fail(step, fmt.Errorf("runner: %s is not inside a block", hatua.ReturnVerb))
	}
	output, err := declaredValues(scope, step, hatua.ReturnSlots(step, *block), block.Outputs)
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	b.returned = output
	b.persist.succeeded(b.record, b.walk, step, path, nil)
	b.traced(step, nil)
	return flowReturn, nil
}

// declaredValues binds step's `with:` map to declarations: a declared key
// holding a Template resolves through its Slot in slots, against scope and
// typed by its declaration, and one holding any other value is bound as
// written. A key the declarations do not name is not bound.
//
// Every failing Slot is reported, as ResolveStep reports a field: a
// *TemplateError named by the declaration's key, alone or joined with the
// others in key order.
func declaredValues(scope *Scope, step hatua.Step, slots []expressions.Slot, declarations []hatua.Declaration) (map[string]any, error) {
	ctx := scope.Context()
	resolved := make(map[string]any, len(slots))
	var failures []error
	for _, slot := range slots {
		value, err := resolveSlot(ctx, slot)
		if err != nil {
			failures = append(failures, &TemplateError{Field: slot.Name, Err: err})
			continue
		}
		resolved[slot.Name] = value
	}
	switch len(failures) {
	case 0:
	case 1:
		return nil, failures[0]
	default:
		slices.SortStableFunc(failures, func(a, b error) int {
			return strings.Compare(a.(*TemplateError).Field, b.(*TemplateError).Field)
		})
		return nil, errors.Join(failures...)
	}

	out := make(map[string]any, len(declarations))
	for _, declaration := range declarations {
		if value, ok := resolved[declaration.K]; ok {
			out[declaration.K] = value
			continue
		}
		if value, present := step.With[declaration.K]; present {
			out[declaration.K] = value
		}
	}
	return out, nil
}

// milliseconds is ms as a Duration, saturating at the longest Duration instead
// of overflowing: a wrapped negative backoff would fire at once and a wrapped
// timeout could become a tiny deadline.
func milliseconds(ms int64) time.Duration {
	if ms > math.MaxInt64/int64(time.Millisecond) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms) * time.Millisecond
}

// component runs a Step whose verb is the Host's: its fields resolved against
// scope and typed by the verb's manifest, its Handler called, and its output
// recorded.
//
// The Step's Policy calls the Handler up to `attempts` times, waiting
// `backoff_ms` between calls, and bounds each call by `timeout_ms`; a Step
// with no Policy calls it once with no deadline. Each attempt is counted and
// committed before the Handler is called, and the Handler's context carries
// the Step's idempotency key, the same on every attempt, its attempt number,
// its Checkpoint when the run has a Store, and the Runner's Resources.
//
// The budget of `attempts` is local to this call, as a `core.try`'s is: a
// resumed Step starts a fresh budget while its attempt number keeps rising
// from the Run State. Only the attempt that ran last reaches the record and
// the trace, so a Step that fails and then succeeds is traced once.
//
// The retrying stops early, handing the last failure back, where a `core.try`
// would stop retrying: on an uncatchable error, the run's own `core.stop` or
// lost Session, and also on an error a Handler marked with NonRetryable. An
// attempt that cannot be committed fails the Step at once, as does a run
// cancelled during the wait between attempts, with the *cancelError the wait
// returns.
func (b *boardRun) component(ctx context.Context, scope *Scope, step hatua.Step, path Path) error {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return b.fail(step, err)
	}
	if err := b.persist.recordable(fields, b.engine.byUse[step.Use]); err != nil {
		return b.fail(step, err)
	}
	b.record.input(b.walk, step, fields)
	attempts, backoff, timeout := 1, time.Duration(0), time.Duration(0)
	if policy := step.Policy; policy != nil {
		attempts = max(1, policy.Attempts)
		backoff = milliseconds(int64(policy.BackoffMs))
		timeout = milliseconds(int64(policy.TimeoutMs))
	}
	// retried is the error of the attempt before this one in this walk, nil
	// on the first.
	var retried error
	for budget := 1; ; budget++ {
		// The copy is taken before the attempt is committed and the
		// cancellation check, so nothing slow sits between that check and
		// the Handler call.
		in := copyMap(fields)
		attempt, err := b.persist.beginAttempt(ctx, path)
		if err != nil {
			return b.fail(step, err)
		}
		// The attempt is committed on a context detached from the run's
		// cancellation, so it can succeed after ctx is done. Without this
		// check the Handler would run an attempt the caller already
		// cancelled. The attempt is uncounted, so a resume numbers the
		// Handler's next call as the attempt it is.
		if ctx.Err() != nil {
			b.persist.abandonAttempt(path)
			at := fmt.Sprintf("while step %q began an attempt", step.ID)
			return interruption(ctx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(ctx)))
		}
		attemptProp.Set(ctx, attempt)
		out, err := b.attempt(ctx, step, path, attempt, in, timeout, retried, backoff)
		if err == nil {
			scope.RecordOutput(step.ID, out)
			return b.complete(ctx, step, path, out)
		}
		var marked *NonRetryableError
		if budget >= attempts || !isCatchable(err) || b.persist.ownsLoss(err) || b.persist.ownsStop(err) || errors.As(err, &marked) {
			return err
		}
		retried = err
		b.engine.logRetry(ctx, path, observedFailure(err, b.persist), backoff)
		if err := wait(ctx, step, backoff); err != nil {
			return err
		}
	}
}

// attempt is invoke, telling the Runner's Observers that the attempt started
// and that it ended, a panic unwinding out of the Handler included. It is
// called only once the attempt has begun, so an attempt the run abandons
// before AttemptStarted tells them nothing. AttemptStarted is synchronous, so
// the run can be cancelled or its Session lost while it runs: the Handler is
// then never called, and the attempt is told as finished with that
// cancellation. A cancelled run does not count the attempt in its next commit;
// a run whose Session was lost makes no next commit, so the count already
// committed stands, as after a crash (see persister.abandonAttempt). retried
// is the failure of the attempt before it in this walk, nil for the first,
// after which the Policy waited delay.
func (b *boardRun) attempt(ctx context.Context, step hatua.Step, path Path, attempt int, fields map[string]any, timeout time.Duration, retried error, delay time.Duration) (out map[string]any, err error) {
	if !b.engine.observed() {
		return b.invoke(ctx, step, path, attempt, fields, timeout)
	}
	info := AttemptInfo{RunID: b.persist.run(), Path: string(path), StepID: step.ID, Board: b.board, Use: step.Use, Attempt: attempt, StartedAt: b.engine.clock()}
	if retried != nil {
		info.PreviousFailure, info.Delay = observedFailure(retried, b.persist), delay
	}
	var own []context.Context
	ctx, own = b.engine.attemptStarted(ctx, info)
	returned := false
	defer func() {
		end := AttemptEnd{AttemptInfo: info, FinishedAt: b.engine.clock()}
		end.Duration = max(0, end.FinishedAt.Sub(info.StartedAt))
		end.Failure = observedFailure(err, b.persist)
		if !returned {
			end.Failure = panicFailure()
		}
		b.engine.attemptFinished(own, end)
	}()
	// Without this check a Handler would run, and act outside the run, after
	// the caller cancelled it or its Session was lost during AttemptStarted.
	if ctx.Err() != nil {
		b.persist.abandonAttempt(path)
		returned = true
		at := fmt.Sprintf("while step %q began an attempt", step.ID)
		return nil, interruption(ctx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(ctx)))
	}
	out, err = b.invoke(ctx, step, path, attempt, fields, timeout)
	returned = true
	return out, err
}

// invoke calls step's Handler once, as attempt number attempt, bounded by
// timeout when it is above 0.
//
// The deadline is on a context derived from ctx, so its expiry is never the
// run's own cancellation: a Handler that fails once its deadline has passed,
// while ctx is live, fails with a *TimeoutError wrapping its error. A Handler
// that returns success after its deadline has succeeded, and one that ignores
// its context runs until it returns.
//
// A Handler that fails after the run's context is done stops the run as
// cancelled rather than failed, carrying both the context's cause and the
// Step's error; a Session lost while the Handler ran is that cause.
//
// Each Checkpoint the Handler saves is told to the Runner's Observers, on the
// context the Handler saved it on without the Checkpoint or the Resources:
// an Observer that could load or overwrite the Checkpoint, or lease a
// resource, would change the run it only watches.
func (b *boardRun) invoke(ctx context.Context, step hatua.Step, path Path, attempt int, fields map[string]any, timeout time.Duration) (map[string]any, error) {
	bounded := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		bounded, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var saved func(context.Context)
	if b.engine.observed() {
		saved = func(ctx context.Context) {
			b.engine.checkpointed(ctx, CheckpointInfo{RunID: b.persist.run(), Path: string(path), StepID: step.ID, Board: b.board, Use: step.Use, SavedAt: b.engine.clock()})
		}
	}
	out, err := b.handlers[step.Use](b.persist.handlerContext(bounded, path, attempt, saved), fields)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		stepErr := b.fail(step, err)
		at := fmt.Sprintf("while step %q ran", hatua.StepKey(b.board, step.ID))
		cause := context.Cause(ctx)
		if errors.Is(err, cause) {
			return nil, interruption(ctx, at, fmt.Errorf("runner: run cancelled: %w", stepErr))
		}
		return nil, interruption(ctx, at, fmt.Errorf("runner: run cancelled: %w: %w", cause, stepErr))
	}
	if bounded.Err() != nil {
		return nil, b.fail(step, &TimeoutError{Err: err})
	}
	return nil, b.fail(step, err)
}

// fork runs a `core.fork`: every Branch whose `when` holds, and every Branch
// with none — one after another in declaration order when the fork says
// `concurrent: false`, and at the same time otherwise (see forkConcurrently).
// Every `when` is evaluated against scope as the fork starts, before any
// Branch runs, so no Branch's work decides whether another runs. A fork that
// selects no Branch runs nothing and the run continues after it.
//
// A `when` that does not resolve, or resolves to anything but a boolean,
// fails the fork with a *StepError whose Err is a *TemplateError naming the
// Branch's condition, and no Branch runs.
//
// Each Branch runs in a Scope nested in scope, so its Steps read the fork's
// ancestors and earlier siblings and nothing they record is readable after
// the fork. It holds its own copy of the Board's variables as they stood when
// the fork started, so it never reads a sibling's write; what it writes is
// merged into the Board's variables once it finishes, so siblings writing one
// variable leave the last one's write in declaration order. A Branch that
// fails merges nothing. A `core.end` or `core.return` in a Branch merges its
// writes and ends the fork, and the run or the Block call, at once.
//
// A fork the Run State holds progress for at path runs the Branches it stored,
// evaluating no `when`: a condition calling an impure function may hold
// differently the second time. In a fork with `concurrent: false` a finished
// Branch other than the last commits that it finished, with the Board's
// variables it merged into, so a resumed one runs its Branches from the first
// that had not finished, and that Branch starts from the variables its last
// commit stored, or from the fork's starting ones when it committed none, the
// record holding the accounts of the Branches it finished as that commit left
// them. A resumed concurrent fork runs every Branch it stored, each from the
// fork's starting variables (see forkConcurrently).
func (b *boardRun) fork(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	progress, resumed := b.persist.forkAt(path)
	base := progress.Base
	if !resumed {
		selected, err := b.selectBranches(scope, step)
		if err != nil {
			return flowNext, err
		}
		base = scope.currentVars()
		progress = ForkState{Branches: selected, Concurrent: step.RunsConcurrently()}
		b.persist.forked(path, selected, base, progress.Concurrent)
	}
	b.record.restore(b.walk, progress.Record)
	if step.RunsConcurrently() {
		return b.forkConcurrently(ctx, scope, step, path, progress, base)
	}
	// The floor keeps a Next below 0, which only a Store's own corruption
	// stores, from indexing Branches out of range.
	for k := max(progress.Next, 0); k < len(progress.Branches); k++ {
		vars := branchVariables(base, nil)
		if k == progress.Next && progress.Vars != nil {
			vars = branchVariables(progress.Vars, progress.Wrote)
		}
		// A Run State naming a Branch the fork does not have runs nothing
		// for it.
		if i := progress.Branches[k]; i >= 0 && i < len(step.Branches) {
			// The Branch runs on a walk of its own; what it traces, and what a
			// `core.return` in it bound, are the fork's.
			branch := *b
			branch.walk = b.walk.branch(path)
			b.persist.enterBranch(branch.walk, vars)
			next, err := branch.stepsAt(ctx, scope.branch(vars), step.Branches[i].Steps, path)
			b.trace, b.returned = branch.trace, branch.returned
			// A parked Branch merges nothing: its variables stay its own, in the
			// fork's Vars, until a resume finishes it.
			if err != nil || next == flowPark {
				return next, err
			}
			vars.mergeInto(scope.vars)
			if next != flowNext {
				return next, nil
			}
		}
		if k+1 < len(progress.Branches) {
			if err := b.persist.branched(ctx, b.record, b.walk, step, path, k+1); err != nil {
				return flowNext, b.fail(step, err)
			}
		}
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// forkConcurrently runs the Branches progress selected for the concurrent fork
// step at path, each on a goroutine of its own and at most the Runner's
// maxConcurrentBranches at once. The bound is the fork's own: a Branch waiting
// for a slot is never held up by a nested fork's Branches, and a nested fork's
// never by an enclosing one's. Branches take slots in declaration order.
//
// The run as a whole keeps at most the Runner's maxRunBranches Branch
// goroutines alive, however many forks it nests through Block calls. A Branch
// that finds that budget spent does not wait for it: it runs on the goroutine
// walking the fork, holding its slot, and the Branches after it start once it
// returns. A nested fork under a spent budget therefore runs its Branches
// itself, one after another, and always progresses. Waiting for the budget
// instead would deadlock once every token is held by a Branch whose nested
// fork waits for one.
//
// Each Branch runs on a walk of its own, in a Scope nested in scope, on its own
// copy of base, the Board's variables as the fork started. It never reads a
// sibling's writes.
//
// The first Branch to fail, by time, fails the fork with its own error and
// cancels the context its siblings run on with a *siblingFailed: a sibling's
// Step stopped by it ends with a *cancelError the record and the journal name
// as stopped by a sibling, never as a cancelled run, and a Branch still waiting
// for a slot never starts, its Steps left for the record to skip. A later error,
// a sibling's cancellation included, is discarded, unless it is uncatchable and
// a Branch raised it itself (see raisedUncatchable) while the error the fork
// holds is not: the fork then fails with the later one, because a `core.try`
// around it would otherwise retry or handle a run that has been told to stop.
// Of two such errors the first stays. A failed fork merges
// nothing, not even the writes of the Branches that had finished: a `core.try`
// around it continues from the variables as they stood before the fork.
//
// The fork returns once every Branch it started has returned. A Branch that
// panics cancels its siblings as a failure does, and its panic is raised again
// on the goroutine walking the fork once they have all returned; the engine
// recovers nothing. On success each Branch's writes are merged into the
// Board's variables in declaration order, last wins, and the trace each Branch
// built is appended to the fork's in declaration order.
//
// The validator refuses a `core.end` or a `core.return` that would end a
// concurrent Branch, since which ended the run would depend on timing; one
// that reaches here fails the fork.
//
// Each Branch's Steps commit their successes as any walk's do. Nothing records
// how many Branches have finished, since they finish in no order, and nothing
// records a Branch's variables: a sibling's commit could snapshot them between
// a write and the commit of its success. The Run State holds the outputs each
// Branch's Steps committed. Every Branch a resumed fork stored walks again from
// base, a finished one included: a Step whose success is committed is
// replayed, and a `core.set_var` so held writes its variable again (see
// reapply). Resume refuses, before the walk, a Branch holding progress whose
// writes this cannot re-derive (see resume).
func (b *boardRun) forkConcurrently(ctx context.Context, scope *Scope, step hatua.Step, path Path, progress ForkState, base map[string]any) (flow, error) {
	forkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		mu sync.Mutex
		// failure is the error the fork fails with: the first a Branch
		// reported, or the first raisedUncatchable one when there is any.
		// panicked is the first panic a Branch raised, with raised telling a nil
		// panic value from none.
		failure  error
		panicked any
		raised   bool
	)
	stop := func() { cancel(&siblingFailed{fork: path}) }
	report := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case failure == nil && !raised:
			failure = err
			stop()
		case failure != nil && b.raisedUncatchable(err) && !b.raisedUncatchable(failure):
			failure = err
		}
	}

	// runBranch walks one Branch's steps on run, reporting its failure and
	// recovering its panic for the fork to raise once every Branch has returned.
	runBranch := func(run *boardRun, vars *variables, steps []hatua.Step) {
		defer func() {
			if r := recover(); r != nil {
				mu.Lock()
				defer mu.Unlock()
				if !raised {
					panicked, raised = r, true
					stop()
				}
			}
		}()
		next, err := run.stepsAt(forkCtx, scope.branch(vars), steps, path)
		if err == nil && next != flowNext {
			err = b.fail(step, fmt.Errorf("runner: a branch of a concurrent %s ended the run or its block call", hatua.ForkVerb))
		}
		if err != nil {
			report(err)
		}
	}

	runs := make([]*boardRun, len(progress.Branches))
	vars := make([]*variables, len(progress.Branches))
	slots := make(chan struct{}, b.engine.maxConcurrentBranches)
	var wg sync.WaitGroup
	for k, i := range progress.Branches {
		// A Run State naming a Branch the fork does not have runs nothing for
		// it.
		if i < 0 || i >= len(step.Branches) {
			continue
		}
		if !acquire(forkCtx, slots) {
			at := fmt.Sprintf("before branch %d of step %q", i, hatua.StepKey(b.board, step.ID))
			report(interruption(forkCtx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(forkCtx))))
			break
		}
		vars[k] = branchVariables(base, nil)
		branch := *b
		branch.walk = b.walk.branch(path)
		branch.walk.concurrent = true
		branch.trace, branch.returned = nil, nil
		runs[k] = &branch

		// With the run's budget spent the Branch runs here, so the loop starts
		// the next Branch only once it returns.
		if !b.takeRunBranch() {
			runBranch(runs[k], vars[k], step.Branches[i].Steps)
			<-slots
			continue
		}
		wg.Add(1)
		go func(run *boardRun, vars *variables, steps []hatua.Step) {
			defer wg.Done()
			defer func() { <-slots }()
			defer b.releaseRunBranch()
			runBranch(run, vars, steps)
		}(runs[k], vars[k], step.Branches[i].Steps)
	}
	wg.Wait()

	for _, run := range runs {
		if run != nil {
			b.trace = append(b.trace, run.trace...)
		}
	}
	if raised {
		panic(panicked)
	}
	if failure != nil {
		return flowNext, failure
	}
	for _, v := range vars {
		if v != nil {
			v.mergeInto(scope.vars)
		}
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// raisedUncatchable reports whether err is one no `core.try` catches that the
// walk raised itself. A Step a sibling Branch's failure stopped is not one: its
// *cancelError is uncatchable within the Branch, but the failure that stopped
// it may be catchable around the fork.
func (b *boardRun) raisedUncatchable(err error) bool {
	uncatchable := !isCatchable(err) || b.persist.ownsLoss(err) || b.persist.ownsStop(err)
	return uncatchable && !stoppedBySibling(err)
}

// takeRunBranch takes a token for one Branch goroutine from the run's budget,
// and reports whether it did. It never waits: a spent budget reports false at
// once. A boardRun with no budget always takes one.
func (b *boardRun) takeRunBranch() bool {
	if b.runBranches == nil {
		return true
	}
	select {
	case b.runBranches <- struct{}{}:
		return true
	default:
		return false
	}
}

// releaseRunBranch returns the token takeRunBranch took.
func (b *boardRun) releaseRunBranch() {
	if b.runBranches != nil {
		<-b.runBranches
	}
}

// acquire takes one of slots for a Branch about to start, and reports whether
// it did: it gives up, holding none, once ctx is done, so a Branch waiting for
// a slot when its fork is stopped never starts.
func acquire(ctx context.Context, slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil {
		<-slots
		return false
	}
	return true
}

// siblingFailed is the cause a concurrent fork cancels its Branches' context
// with once one of them has failed. A Step it stops ends with a *cancelError,
// which nothing in the Branch catches or retries, and which the fork discards:
// the fork's error is the first failure, or an uncatchable error a Branch
// raised after it, never a sibling's cancellation.
type siblingFailed struct {
	fork Path
}

func (e *siblingFailed) Error() string {
	return fmt.Sprintf("runner: a sibling branch of fork %q failed", e.fork)
}

// siblingFailedReason is what the record says of a Step a sibling Branch's
// failure stopped, in place of saying the run was cancelled.
const siblingFailedReason = "a sibling branch failed"

// interruption is the *cancelError of a walk whose context ctx is done,
// stopped where at says, carrying err. When a concurrent fork stopped the
// walk because a sibling Branch failed, the record says so; otherwise it says
// the run was cancelled or its deadline passed, as newCancelError does.
func interruption(ctx context.Context, at string, err error) *cancelError {
	stopped := newCancelError(ctx, at, err)
	var sibling *siblingFailed
	if errors.As(context.Cause(ctx), &sibling) {
		stopped.recorded = siblingFailedReason + " " + at
	}
	return stopped
}

// stoppedBySibling reports whether err stopped a Step because a sibling Branch
// of a concurrent fork failed: a *cancelError whose cause is a
// *siblingFailed. The run itself was not interrupted, so the Step failed.
func stoppedBySibling(err error) bool {
	var cancelled *cancelError
	var sibling *siblingFailed
	return errors.As(err, &cancelled) && errors.As(err, &sibling)
}

// selectBranches is the index of every Branch the fork step selects against
// scope, in declaration order — each whose `when` holds, and each with none —
// or the *StepError of the first `when` that does not resolve to a boolean.
func (b *boardRun) selectBranches(scope *Scope, step hatua.Step) ([]int, error) {
	var selected []int
	for i, branch := range step.Branches {
		if branch.Conditional() {
			holds, err := condition(scope, fmt.Sprintf("branches[%d].when", i), hatua.WhenSlot(branch.When))
			if err != nil {
				return nil, b.fail(step, err)
			}
			if !holds {
				continue
			}
		}
		selected = append(selected, i)
	}
	return selected, nil
}

// repeat runs a `core.repeat`: its body, then its `until`, and the body again
// for as long as `until` does not hold, so the body runs at least once.
//
// `until` is resolved against scope, the Scope the repeat itself reads, so it
// addresses variables and the repeat's ancestors and earlier siblings, never
// a Step in the body. One that does not resolve, or resolves to anything but
// a boolean, fails the repeat with a *StepError whose Err is a *TemplateError
// naming `until`.
//
// Each entry into the loop runs the body at most the engine's repeat ceiling
// times. When `until` still does not hold after the last of those passes the
// run fails with a *RepeatCeilingError, which no `core.try` catches.
//
// Each pass is one iteration in the record, indexed from 0, holding its
// body's own values. A pass after which `until` does not hold commits the
// number of passes run, which the ceiling is held against; the pass after
// which it holds commits that it held, before the repeat completes.
//
// A repeat the Run State holds progress for at path continues at the pass it
// stored, after the passes before it in the record, still counting them
// against the ceiling; one that has already run the ceiling's passes fails at
// once. One whose `until` the Run State holds as having held completes at
// once, running no pass and evaluating nothing: `until` may call an impure
// function, which need not hold a second time. A completed repeat restores
// every pass it ran, whatever the ceiling is now; one still running restores
// at most the ceiling, because it cannot run past it.
func (b *boardRun) repeat(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	ceiling := b.engine.repeatCeiling
	progress, _ := b.persist.loopAt(path, ceiling)
	if progress.Done {
		progress, _ = b.persist.loopAt(path, math.MaxInt)
	}
	b.record.restore(b.walk, progress.Record)
	// Resume refuses a Next below 0 before the walk; the floor keeps any that
	// reaches here from numbering a pass below 0.
	ran := max(progress.Next, 0)
	if progress.Done {
		return flowNext, b.complete(ctx, step, path, nil)
	}
	if ran >= ceiling {
		return flowNext, &RepeatCeilingError{StepID: step.ID, Board: b.board, Ceiling: ceiling}
	}
	for pass := ran + 1; ; pass++ {
		next, err := b.runPass(ctx, scope.nested(), step, path, pass-1)
		if err != nil || next != flowNext {
			return next, err
		}
		done, err := condition(scope, "until", hatua.RepeatSlot(step.Until))
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		if done {
			if err := b.persist.untilHeld(ctx, b.record, b.walk, step, path, pass); err != nil {
				return flowNext, b.fail(step, err)
			}
			break
		}
		if err := b.persist.passed(ctx, b.record, b.walk, step, path, pass); err != nil {
			return flowNext, b.fail(step, err)
		}
		if pass >= ceiling {
			return flowNext, &RepeatCeilingError{StepID: step.ID, Board: b.board, Ceiling: ceiling}
		}
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// forEach runs a `core.for_each`: its body once per element of its `list`, in
// order, with `steps.<id>.item` bound to that element. An empty list runs the
// body no times.
//
// A `list` that does not resolve fails the loop with a *StepError whose Err is
// a *TemplateError; one that resolves to anything but a list — null included —
// fails it with a *StepError whose Err is a *ListError. Either way the body
// does not run.
//
// `item` is bound in the Scope each pass's body runs in, and nowhere else, so
// nothing reads it after the loop, and the loop is traced with no output.
// Each pass is one iteration in the record, indexed from 0, holding its
// body's own values. The resolved list is entered in the Run State as the
// loop starts, and each pass but the last commits the number of passes run.
//
// A loop the Run State holds progress for at path iterates the list it stored,
// resolving nothing, from the pass it stored, after the passes before it in the
// record: a list calling an impure function may resolve to another the second
// time.
func (b *boardRun) forEach(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	progress, resumed := b.persist.loopAt(path, math.MaxInt)
	list := progress.Items
	if resumed {
		b.record.input(b.walk, step, map[string]any{hatua.ForEachListField: list})
		b.record.restore(b.walk, progress.Record)
	} else {
		fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		b.record.input(b.walk, step, fields)
		resolved, ok := expressions.Normalize(fields[hatua.ForEachListField]).([]any)
		if !ok {
			actual := expressions.TypeOf(fields[hatua.ForEachListField])
			return flowNext, b.fail(step, &ListError{Actual: actual})
		}
		list = resolved
		b.persist.enterLoop(path, list)
	}
	// Resume refuses a Next below 0 before the walk; the floor keeps any that
	// reaches here from indexing the list out of range.
	for i := max(progress.Next, 0); i < len(list); i++ {
		item := list[i]
		pass := scope.nested()
		pass.RecordOutput(step.ID, map[string]any{"item": item})
		next, err := b.runPass(ctx, pass, step, path, i)
		if err != nil || next != flowNext {
			return next, err
		}
		if i+1 < len(list) {
			if err := b.persist.passed(ctx, b.record, b.walk, step, path, i+1); err != nil {
				return flowNext, b.fail(step, err)
			}
		}
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// runPass runs the loop step's body once as the pass at index, held in the
// record as an iteration. A panic unwinding through the body ends the pass
// failed: left open, the pass hides the loop step from the record's finish, and
// the pass and the loop both stay running in a failed run's record.
func (b *boardRun) runPass(ctx context.Context, scope *Scope, step hatua.Step, path Path, index int) (flow, error) {
	pass := b.record.beginPass(b.walk, step, index)
	returned := false
	defer func() {
		if !returned {
			b.record.endPass(b.walk, pass, errPanicked)
		}
	}()
	b.record.announce()
	next, err := b.stepsAt(ctx, scope, step.Steps, path.pass(index))
	if next == flowPark {
		b.record.parkPass(b.walk, pass)
	} else {
		b.record.endPass(b.walk, pass, err)
	}
	returned = true
	return next, err
}

// maxTryAttempts is the most `attempts` a `core.try` runs, whatever
// WithRepeatCeiling says: it keeps the conversion to int defined and every
// retry budget, resolved or restored from a Store, finite.
const maxTryAttempts = 1000

// try runs a `core.try`: its body, again after a wait of `backoff_ms` for as
// long as it fails and `attempts` allows, and its handler once the last
// attempt has failed. `attempts` counts every run of the body, the first
// included, and is 1 when left empty; `backoff_ms` is 0 when left empty. A
// value below either default counts as the default, so the body always runs
// once and a wait is never negative.
//
// Each attempt runs the whole body in a fresh Scope nested in scope, so an
// attempt reads nothing an earlier one recorded, and nothing the body records
// is readable after the try. A variable written in a failed attempt keeps its
// value: variables are the Board's, and a try resets nothing.
//
// The handler runs in its own Scope nested in scope, the only one in which
// `steps.<id>.error` is bound: the failure's `message`, its `type` as
// errorType reads it, the id of the innermost Step that failed, and the
// `payload` failureOf gives it. A handler
// that completes handles the failure, and the run continues after the try; a
// handler that fails fails the try with its own error.
//
// An uncatchable error — a cancelled run, a breached repeat ceiling, a nested
// try's `attempts` above maxTryAttempts, the run's own `core.stop` at any
// depth of the body or of a Block it calls, the run's own lost Session — is
// never retried and never handled: it leaves the try at once, as does anything
// the body or the handler hands back that is not a failure — a `core.end`, or
// a `core.return` ending the Block call the try sits in. A `core.stop` or a lost Session a Handler returns from a run
// it started itself is a failure like any other. A run cancelled during a
// wait between attempts stops with a *cancelError naming the try.
//
// `attempts` or `backoff_ms` that do not resolve, or resolve to NaN or to
// something other than a number or nothing, `attempts` above maxTryAttempts,
// or an input the Run State cannot record, fail the try before its body runs,
// with a *StepError naming the try. No `core.try` catches `attempts` above
// maxTryAttempts; this try does not catch the others either, but one enclosing
// it may.
//
// The try is traced once, after the region that completed it, with no output:
// its failure is a binding for the handler, not something a later Step reads.
// The record returns the body to pending before each attempt after the first,
// so it holds the body of the attempt that ran last. The Run State drops what
// a failed attempt committed beneath the try before the next one starts, and
// enters the caught failure as the handler starts.
//
// A try the Run State holds as handling at path runs its handler again with
// the failure it stored, resolving nothing and never running its body, the
// record holding the try and its body as the handler started. Any other try
// carries on at the attempt the Run State stores for it, the first when it
// stores none; what its body already committed is replayed rather than run.
// `attempts` and `backoff_ms` are entered in the Run State as the try starts,
// and a try the Run State holds them for runs against them, resolving neither:
// a body that writes a variable either reads would otherwise retry against
// another budget than the one the try started with.
func (b *boardRun) try(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	state, stored := b.persist.tryAt(path)
	if stored && state.Handling {
		b.record.restore(b.walk, state.Record)
		return b.handle(ctx, scope, step, path, state.Error)
	}
	attempts, backoffMS := min(state.Attempts, maxTryAttempts), state.BackoffMS
	if attempts > 0 {
		// A try resolves no fields to an empty map, which round-trips through
		// encoding/json as none at all; without the empty map the resumed
		// record's input differs from the uninterrupted run's.
		input := state.Input
		if input == nil {
			input = map[string]any{}
		}
		b.record.input(b.walk, step, input)
	} else {
		fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		// maxTryAttempts bounds how long one try may hold its worker, and keeps
		// the conversion to int defined on every platform. It is checked before
		// recordable, whose error an enclosing try catches: the Run State cannot
		// record an infinite `attempts`, which is above the limit too.
		n, err := numberField(fields, "attempts")
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		if n > maxTryAttempts {
			return flowNext, b.fail(step, &attemptsLimitError{attempts: n})
		}
		backoffField, err := numberField(fields, "backoff_ms")
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		if err := b.persist.recordable(fields, b.engine.byUse[step.Use]); err != nil {
			return flowNext, b.fail(step, err)
		}
		b.record.input(b.walk, step, fields)
		attempts = int(max(1, n))
		backoffMS = min(max(0, backoffField), 1e18)
		b.persist.enterTry(path, attempts, backoffMS, masked(fields, b.engine.byUse[step.Use]))
	}
	backoff := milliseconds(int64(backoffMS))

	b.persist.enterBody(b.walk, path)
	defer b.persist.leaveBody(b.walk, path)
	var failure error
	start := max(1, state.Attempt)
	for attempt := start; ; attempt++ {
		if attempt > start {
			b.persist.retry(b.walk, path, attempt)
		}
		b.record.attempt(b.walk, step)
		next, err := b.stepsAt(ctx, scope.nested(), step.Steps, path)
		if err == nil {
			if next != flowNext {
				return next, nil
			}
			b.persist.leaveBody(b.walk, path)
			return flowNext, b.complete(ctx, step, path, nil)
		}
		if !isCatchable(err) || b.persist.ownsLoss(err) || b.persist.ownsStop(err) {
			return next, err
		}
		failure = err
		if attempt >= attempts {
			break
		}
		if err := wait(ctx, step, backoff); err != nil {
			return flowNext, err
		}
	}

	// The validator refuses a try with no handler, so only a definition
	// validated against something else reaches here; the failure has nowhere
	// to go but out.
	if len(step.Handler) == 0 {
		return flowNext, failure
	}
	b.persist.leaveBody(b.walk, path)
	caught := failureOf(failure, b.persist.runOwner())
	b.persist.handling(b.record, b.walk, step, path, caught)
	return b.handle(ctx, scope, step, path, caught)
}

// handle runs the handler of the try step at path, in a Scope nested in scope
// binding caught as `steps.<id>.error`, and completes the try when it does.
func (b *boardRun) handle(ctx context.Context, scope *Scope, step hatua.Step, path Path, caught map[string]any) (flow, error) {
	handler := scope.nested()
	handler.RecordOutput(step.ID, map[string]any{"error": caught})
	next, err := b.stepsAt(ctx, handler, step.Handler, path)
	if err != nil || next != flowNext {
		return next, err
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// numberField is the number a resolved field holds, or 0 when it is absent or
// resolves to nil, as a blank Template does. NaN or a value of any other type
// is an error naming the field, not a field left empty. The type is checked
// before Normalize, which walks the whole of a list or an object.
func numberField(fields map[string]any, key string) (float64, error) {
	value := fields[key]
	if value == nil {
		return 0, nil
	}
	if t := expressions.TypeOf(value); t != expressions.TypeNumber {
		return 0, fmt.Errorf("runner: %s is %s, not a number", key, t)
	}
	n := expressions.Normalize(value).(float64)
	if math.IsNaN(n) {
		return 0, fmt.Errorf("runner: %s is not a number", key)
	}
	return n, nil
}

// wait blocks for d, the wait between a try's attempts or a Step's, or until
// ctx is done.
// When ctx is done as the wait ends it returns a *cancelError naming step,
// whichever ended it, so a zero wait in a cancelled run reports the
// cancellation rather than racing the timer for it.
func wait(ctx context.Context, step hatua.Step, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		at := fmt.Sprintf("while step %q waited to retry", step.ID)
		return interruption(ctx, at, fmt.Errorf("runner: run cancelled %s: %w", at, context.Cause(ctx)))
	}
	return nil
}

// failureOf is the `error` a try's handler reads for err: the cause's text,
// its type, the id of the innermost Step of this run's own chain that failed,
// and its payload. An error carrying no *StepError names no Step, and its
// message is its whole text. Another run's `core.fail` or `core.stop` a
// Handler returned names the Step that called the Handler and that Step's
// whole error text, never the other run's Step or message (see
// innermostStepError).
//
// The payload is the `outcome` entries of the `core.fail` that owner, the
// run the try is in, raised as err, and an empty object for any other failure
// — another run's `core.fail` a Handler returned included: `payload` is
// declared an object, so it is one whatever was caught, and
// `error.payload.<key>` naming no entry is a missing path like any other.
func failureOf(err error, owner *runOwner) map[string]any {
	payload := map[string]any{}
	if _, entries, ok := outcomeError(err, owner); ok && entries != nil {
		payload = copyMap(entries)
	}
	failure := map[string]any{"message": err.Error(), "type": errorType(err, owner), "step": "", "payload": payload}
	if stepErr := innermostStepError(err, owner); stepErr != nil {
		failure["step"] = stepErr.StepID
		if stepErr.Err != nil {
			failure["message"] = stepErr.Err.Error()
		}
	}
	return failure
}

// innermostStepError is the deepest *StepError in err's chain that owner's
// run can name, or nil when there is none. It does not descend into a
// *StepError whose chain holds a `core.fail` or `core.stop` another run
// raised: that Step and its message belong to the run a Handler started, so
// the deepest one owner can name is the Step whose Handler returned it.
// Without the check, a try's handler reads the other run's Step id as
// `error.step`. Any other failure a nested run returns is descended into, so
// its innermost Step is named.
func innermostStepError(err error, owner *runOwner) *StepError {
	var found *StepError
	for {
		var stepErr *StepError
		if !errors.As(err, &stepErr) {
			return found
		}
		if found != nil && raisedByAnotherRun(stepErr, owner) {
			return found
		}
		found = stepErr
		err = stepErr.Err
	}
}

// raisedByAnotherRun reports whether err's chain holds a `core.fail` or
// `core.stop` that a run other than owner's raised.
func raisedByAnotherRun(err error, owner *runOwner) bool {
	return inChain(err, func(e error) bool {
		switch outcome := e.(type) {
		case *failError:
			return outcome.owner != owner
		case *stopError:
			return outcome.owner != owner
		}
		return false
	})
}

// condition resolves a boolean Slot against scope. A Template that does not
// resolve, or resolves to anything but a boolean — null included — is a
// *TemplateError named field, and the condition does not hold.
func condition(scope *Scope, field string, slot expressions.Slot) (bool, error) {
	value, err := expressions.Resolve(scope.Context(), slot)
	holds, ok := value.(bool)
	if err == nil && !ok {
		err = &ConditionError{Actual: expressions.TypeOf(value)}
	}
	if err != nil {
		err = &TemplateError{Field: field, Err: err}
	}
	return holds, err
}

// setVar runs a `core.set_var`: it writes the variable its `key` names on
// this Board. A string `value` is a Template, resolved against scope and typed
// by the variable's declaration; any other value is written as given, as a
// variable's initial value is. The write is the Board's, so every Step on the
// Board reads it from then on, wherever the write sat; nothing resets it. A
// write inside a fork's Branch is the one exception until the Branch finishes:
// it lands in the Branch's own copy of the variables, and reaches the Board
// when fork merges it.
//
// A `core.set_var` records no output; its success is committed with the
// variables as it left them.
func (b *boardRun) setVar(ctx context.Context, scope *Scope, step hatua.Step, path Path) error {
	if err := b.assign(scope, step); err != nil {
		return err
	}
	return b.complete(ctx, step, path, nil)
}

// assign resolves the value of the `core.set_var` step against scope and
// writes it, committing nothing.
func (b *boardRun) assign(scope *Scope, step hatua.Step) error {
	key, _ := step.With["key"].(string)
	if hatua.VariableOf(b.def, b.board, key) == nil {
		// The validator refuses a key naming no variable on the Board, so
		// only a definition validated against another Board reaches here.
		return b.fail(step, fmt.Errorf("runner: no variable on this board is named %q", key))
	}
	value := step.With["value"]
	if slot, ok := hatua.SetVarSlot(b.def, b.board, step); ok {
		resolved, err := resolveSlot(scope.Context(), slot)
		if err != nil {
			return b.fail(step, &TemplateError{Field: slot.Name, Err: err})
		}
		value = resolved
	}
	b.record.input(b.walk, step, map[string]any{"key": key, "value": value})
	scope.SetVar(key, value)
	return nil
}

// mapping runs a `core.map`: its output is the keyed object of its entries,
// each resolved against the type it declares, so `steps.<id>.<key>` reads one
// entry.
func (b *boardRun) mapping(ctx context.Context, scope *Scope, step hatua.Step, path Path) error {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return b.fail(step, err)
	}
	b.record.input(b.walk, step, fields)
	out, _ := fields["entries"].(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	scope.RecordOutput(step.ID, out)
	return b.complete(ctx, step, path, out)
}

// waitUntil runs a `core.wait`: it parks the run until its wake time, its
// `for` milliseconds after the Runner's clock as the Step first runs, or its
// `until` instant. A wake time not after the Runner's clock completes the Step
// at once, recording no output; a later one is entered in the Run State and
// parks the run on it.
//
// A wait the Run State holds as parked at path reads its wake time as stored,
// resolving nothing, so the wake time is computed once however often the run
// resumes: it completes once the Runner's clock has reached that time, and
// parks the run again on the same time otherwise.
//
// A field that does not resolve fails the Step with a *StepError whose Err is
// a *TemplateError naming it, and a `for` that is not a number above zero, or
// an `until` that is not a date and time with an offset, with a *StepError
// saying so.
func (b *boardRun) waitUntil(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	now := b.engine.wakeClock()
	wait, parked := b.persist.waitAt(path)
	if !parked {
		fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		b.record.input(b.walk, step, fields)
		wake, err := wakeTime(fields, now)
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		wait = WaitState{Wake: wake, Input: masked(fields, b.engine.byUse[step.Use])}
	} else {
		b.record.input(b.walk, step, wait.Input)
	}
	if wait.Wake.After(now) {
		b.persist.parkAt(path, wait)
		return flowPark, nil
	}
	return flowNext, b.complete(ctx, step, path, nil)
}

// wakeTime is the instant a `core.wait` whose fields resolved to fields wakes
// at, its `for` counted from now: its `until` when that is set, and its `for`
// otherwise.
func wakeTime(fields map[string]any, now time.Time) (time.Time, error) {
	switch until := fields["until"].(type) {
	case time.Time:
		return until, nil
	case string:
		if until != "" {
			if !expressions.ValidInstantText(until) {
				return time.Time{}, fmt.Errorf("runner: until %q is not a date and time with an offset", until)
			}
			// ValidInstantText accepts a lower-case "t" and "z", which
			// time.Parse refuses; upper-casing touches nothing else in RFC 3339.
			return time.Parse(time.RFC3339, strings.ToUpper(until))
		}
	}
	return after(now, fields["for"], "for")
}

// after is now plus value, a number of milliseconds above zero, or an error
// naming field when value is anything else.
func after(now time.Time, value any, field string) (time.Time, error) {
	ms, ok := expressions.Normalize(value).(float64)
	if !ok || !(ms > 0) {
		return time.Time{}, fmt.Errorf("runner: %s is %s, not a number of milliseconds above zero", field, expressions.TypeOf(value))
	}
	// Nanosecond precision rounded up: a fractional millisecond is a wait of
	// that length, never none. The clamp, the largest float64 below 2^63,
	// saturates at the longest Duration and keeps the conversion defined.
	d := time.Duration(math.Ceil(min(ms*float64(time.Millisecond), math.Nextafter(float64(math.MaxInt64), 0))))
	return now.Add(d), nil
}

// awaitSignal runs a `core.signal`: it consumes the oldest Signal in the run's
// inbox named by its `name`, recording `{payload: …}`, the Signal's payload or
// an empty object, under `steps.<id>`, or parks the run until one arrives. The
// Signal is consumed by the commit of the Step's success, so a commit the
// Store refuses leaves it for the next attempt and one it accepts leaves
// nothing for a resume to consume again.
//
// A `timeout` sets a deadline, that many milliseconds after the Runner's clock
// as the Step first runs. The name and the deadline are entered in the Run
// State as the Step parks, and a signal the Run State holds as parked at path
// reads them as stored, resolving nothing. Once the deadline has passed with
// no matching Signal in the inbox the Step fails with a *StepError whose Err
// is a *SignalTimeoutError, which a `core.try` catches; a Signal in the inbox
// wins over a deadline that has passed. A resume finding neither parks the run
// again on the same condition.
//
// A field that does not resolve fails the Step with a *StepError whose Err is
// a *TemplateError naming it, and an empty name, or a `timeout` that is not a
// number above zero, with a *StepError saying so. An inbox the Session cannot
// read loses the run's Session.
func (b *boardRun) awaitSignal(ctx context.Context, scope *Scope, step hatua.Step, path Path) (flow, error) {
	now := b.engine.wakeClock()
	wait, parked := b.persist.waitAt(path)
	if !parked {
		fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		b.record.input(b.walk, step, fields)
		name, _ := fields["name"].(string)
		if name == "" {
			return flowNext, b.fail(step, errors.New("runner: the signal name is empty"))
		}
		wait = WaitState{Signal: name, Input: masked(fields, b.engine.byUse[step.Use])}
		if timeout := fields["timeout"]; timeout != nil {
			if wait.Wake, err = after(now, timeout, "timeout"); err != nil {
				return flowNext, b.fail(step, err)
			}
		}
	} else {
		b.record.input(b.walk, step, wait.Input)
	}
	inbox, err := b.persist.inbox(ctx)
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	for _, entry := range inbox {
		if entry.Name != wait.Signal {
			continue
		}
		payload := copyMap(normalizeMap(entry.Payload))
		if payload == nil {
			payload = map[string]any{}
		}
		output := map[string]any{"payload": payload}
		b.persist.consume(entry.ID)
		scope.RecordOutput(step.ID, output)
		return flowNext, b.complete(ctx, step, path, output)
	}
	if !wait.Wake.IsZero() && !wait.Wake.After(now) {
		b.persist.dropWait(path)
		return flowNext, b.fail(step, &SignalTimeoutError{Signal: wait.Signal})
	}
	b.persist.parkAt(path, wait)
	return flowPark, nil
}

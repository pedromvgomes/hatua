package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// flow is how a Step, or a Step list, hands control back to whatever ran it.
type flow int

const (
	// flowNext continues with the next Step.
	flowNext flow = iota
	// flowEnd stops the run: a `core.end` was reached, however deeply nested.
	flowEnd
	// flowReturn ends the Block call it was reached in: a `core.return` was
	// reached, however deeply nested on the Block's Board. It is not an error,
	// so every container hands it back untouched — a loop runs no further
	// pass, and a `core.try` neither retries its body nor runs its handler.
	flowReturn
)

// boardRun executes the Steps of one Board in one run. It is the one
// executor every Step list on that Board goes through, the Board's own and
// every list a container on it owns, so a nested Step runs exactly as a root
// one does. A Block call runs the Block's Board with a boardRun of its own.
type boardRun struct {
	engine   *Engine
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
}

// steps runs list in order against scope. It stops at the first Step that
// fails, returning that Step's error, or that ends the run or the Block call,
// returning flowEnd or flowReturn.
//
// The context is checked before each Step: a run cancelled between Steps
// stops with a *cancelError naming the Step it did not start, which the record
// marks failed with it.
func (b *boardRun) steps(ctx context.Context, scope *Scope, list []hatua.Step) (flow, error) {
	for _, step := range list {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err := &cancelError{err: fmt.Errorf("runner: run cancelled before step %q: %w", hatua.StepKey(b.board, step.ID), ctxErr)}
			b.record.cancelBefore(step, err)
			return flowNext, err
		}
		next, err := b.step(ctx, scope, step)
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
// its error.
func (b *boardRun) step(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	b.record.start(step)
	next, err := b.execute(ctx, scope, step)
	b.record.finish(step, err)
	return next, err
}

// execute runs step by its verb.
func (b *boardRun) execute(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	if blockID, ok := hatua.BlockIDOf(step.Use); ok {
		return b.call(ctx, scope, step, blockID)
	}
	switch step.Use {
	case EndVerb:
		b.complete(step, nil)
		return flowEnd, nil
	case hatua.ReturnVerb:
		return b.ret(scope, step)
	case hatua.ForkVerb:
		return b.fork(ctx, scope, step)
	case hatua.RepeatVerb:
		return b.repeat(ctx, scope, step)
	case hatua.ForEachVerb:
		return b.forEach(ctx, scope, step)
	case hatua.TryVerb:
		return b.try(ctx, scope, step)
	case hatua.SetVarVerb:
		return flowNext, b.setVar(scope, step)
	case hatua.MappingVerb:
		return flowNext, b.mapping(scope, step)
	}
	return flowNext, b.component(ctx, scope, step)
}

// complete traces step as completed with output, and records the output.
func (b *boardRun) complete(step hatua.Step, output map[string]any) {
	b.trace = append(b.trace, StepResult{ID: step.ID, Use: step.Use, Output: output})
	b.record.output(step, output)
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
func (b *boardRun) call(ctx context.Context, scope *Scope, step hatua.Step, blockID string) (flow, error) {
	block := hatua.BlockOf(b.def, blockID)
	if block == nil {
		// The validator refuses a call to an undeclared Block, so only a
		// definition validated against something else reaches here.
		return flowNext, b.fail(step, fmt.Errorf("runner: no block is named %q", blockID))
	}
	params, err := declaredValues(scope, step, hatua.CallSlots(step, *block), block.Params)
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	b.record.input(step, params)
	inner := scope.callee(params)
	for _, v := range block.Vars {
		value, err := seedValue(inner, v)
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		inner.SetVar(v.Key, value)
	}

	callee := &boardRun{engine: b.engine, def: b.def, board: block.ID, handlers: b.handlers, trace: b.trace}
	next, err := callee.steps(ctx, inner, block.Steps)
	b.trace = callee.trace
	if err != nil || next == flowEnd {
		return next, err
	}
	output := callee.returned
	if output == nil {
		output = map[string]any{}
	}
	scope.RecordOutput(step.ID, output)
	b.complete(step, output)
	return flowNext, nil
}

// ret runs a `core.return`: it binds the Block's declared outputs from its
// `with:` map, each resolved against scope and typed by its declaration, and
// ends the Block call. It is traced with no output: nothing after it on the
// Board runs to read one, and the call Step carries what it bound.
//
// An output that does not resolve fails the return with a *StepError whose
// Err is a *TemplateError naming the output.
func (b *boardRun) ret(scope *Scope, step hatua.Step) (flow, error) {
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
	b.complete(step, nil)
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

// component runs a Step whose verb is the Host's: its fields resolved against
// scope and typed by the verb's manifest, its Handler called, and its output
// recorded.
//
// A Handler that fails after the run's context is done stops the run as
// cancelled rather than failed, carrying both the context's error and the
// Step's.
func (b *boardRun) component(ctx context.Context, scope *Scope, step hatua.Step) error {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return b.fail(step, err)
	}
	b.record.input(step, fields)
	out, err := b.handlers[step.Use](ctx, fields)
	if err != nil {
		stepErr := b.fail(step, err)
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(err, ctxErr) {
				return &cancelError{err: fmt.Errorf("runner: run cancelled: %w", stepErr)}
			}
			return &cancelError{err: fmt.Errorf("runner: run cancelled: %w: %w", ctxErr, stepErr)}
		}
		return stepErr
	}
	scope.RecordOutput(step.ID, out)
	b.complete(step, out)
	return nil
}

// fork runs a condition fork: the first Branch, in order, whose `when` holds,
// or the unconditional last Branch when none before it does. A fork no Branch
// matches runs nothing and the run continues after it.
//
// A `when` that does not resolve, or resolves to anything but a boolean,
// fails the fork with a *StepError whose Err is a *TemplateError naming the
// Branch's condition, and no Branch runs.
//
// The chosen Branch runs in a Scope nested in scope, so its Steps read the
// fork's ancestors and earlier siblings and nothing they record is readable
// after the fork.
func (b *boardRun) fork(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	for i, branch := range step.Branches {
		if branch.When != "" {
			holds, err := condition(scope, fmt.Sprintf("branches[%d].when", i), hatua.WhenSlot(branch.When))
			if err != nil {
				return flowNext, b.fail(step, err)
			}
			if !holds {
				continue
			}
		}
		next, err := b.steps(ctx, scope.nested(), branch.Steps)
		if err != nil || next != flowNext {
			return next, err
		}
		break
	}
	b.complete(step, nil)
	return flowNext, nil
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
// body's own values.
func (b *boardRun) repeat(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	ceiling := b.engine.repeatCeiling
	for pass := 1; ; pass++ {
		b.record.beginPass(step, pass-1)
		next, err := b.steps(ctx, scope.nested(), step.Steps)
		b.record.endPass(err)
		if err != nil || next != flowNext {
			return next, err
		}
		done, err := condition(scope, "until", hatua.RepeatSlot(step.Until))
		if err != nil {
			return flowNext, b.fail(step, err)
		}
		if done {
			break
		}
		if pass >= ceiling {
			return flowNext, &RepeatCeilingError{StepID: step.ID, Board: b.board, Ceiling: ceiling}
		}
	}
	b.complete(step, nil)
	return flowNext, nil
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
// body's own values.
func (b *boardRun) forEach(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	b.record.input(step, fields)
	list, ok := expressions.Normalize(fields[hatua.ForEachListField]).([]any)
	if !ok {
		actual := expressions.TypeOf(fields[hatua.ForEachListField])
		return flowNext, b.fail(step, &ListError{Actual: actual})
	}
	for i, item := range list {
		pass := scope.nested()
		pass.RecordOutput(step.ID, map[string]any{"item": item})
		b.record.beginPass(step, i)
		next, err := b.steps(ctx, pass, step.Steps)
		b.record.endPass(err)
		if err != nil || next != flowNext {
			return next, err
		}
	}
	b.complete(step, nil)
	return flowNext, nil
}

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
// errorType reads it, and the id of the innermost Step that failed. A handler
// that completes handles the failure, and the run continues after the try; a
// handler that fails fails the try with its own error.
//
// An uncatchable error — a cancelled run, a breached repeat ceiling — is never
// retried and never handled: it leaves the try at once, as does anything the
// body or the handler hands back that is not a failure — a `core.end`, or a
// `core.return` ending the Block call the try sits in. A run cancelled
// during a wait between attempts stops with a *cancelError naming the try.
//
// `attempts` or `backoff_ms` that do not resolve fail the try before its body
// runs, with a *StepError naming the try, which this try does not catch.
//
// The try is traced once, after the region that completed it, with no output:
// its failure is a binding for the handler, not something a later Step reads.
// The record returns the body to pending before each attempt after the first,
// so it holds the body of the attempt that ran last.
func (b *boardRun) try(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return flowNext, b.fail(step, err)
	}
	b.record.input(step, fields)
	attempts := max(1, int(numberField(fields, "attempts")))
	backoff := time.Duration(max(0, numberField(fields, "backoff_ms")) * float64(time.Millisecond))

	var failure error
	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			b.record.attempt(step)
		}
		next, err := b.steps(ctx, scope.nested(), step.Steps)
		if err == nil {
			if next != flowNext {
				return next, nil
			}
			b.complete(step, nil)
			return flowNext, nil
		}
		if !isCatchable(err) {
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
	handler := scope.nested()
	handler.RecordOutput(step.ID, map[string]any{"error": failureOf(failure)})
	next, err := b.steps(ctx, handler, step.Handler)
	if err != nil || next != flowNext {
		return next, err
	}
	b.complete(step, nil)
	return flowNext, nil
}

// numberField is the number a resolved field holds, or 0 when it holds none.
func numberField(fields map[string]any, key string) float64 {
	n, _ := expressions.Normalize(fields[key]).(float64)
	return n
}

// wait blocks for d, the wait between a try's attempts, or until ctx is done.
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
	if err := ctx.Err(); err != nil {
		return &cancelError{err: fmt.Errorf("runner: run cancelled while step %q waited to retry: %w", step.ID, err)}
	}
	return nil
}

// failureOf is the `error` a try's handler reads for err: the cause's text,
// its type, and the id of the innermost Step that failed. An error carrying no
// *StepError names no Step, and its message is its whole text.
func failureOf(err error) map[string]any {
	failure := map[string]any{"message": err.Error(), "type": errorType(err), "step": ""}
	if stepErr := innermostStepError(err); stepErr != nil {
		failure["step"] = stepErr.StepID
		if stepErr.Err != nil {
			failure["message"] = stepErr.Err.Error()
		}
	}
	return failure
}

// innermostStepError is the deepest *StepError in err's chain, or nil when
// there is none.
func innermostStepError(err error) *StepError {
	var found *StepError
	for {
		var stepErr *StepError
		if !errors.As(err, &stepErr) {
			return found
		}
		found = stepErr
		err = stepErr.Err
	}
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
// Board reads it from then on, wherever the write sat; nothing resets it.
//
// A `core.set_var` records no output.
func (b *boardRun) setVar(scope *Scope, step hatua.Step) error {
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
	b.record.input(step, map[string]any{"key": key, "value": value})
	scope.SetVar(key, value)
	b.complete(step, nil)
	return nil
}

// mapping runs a `core.map`: its output is the keyed object of its entries,
// each resolved against the type it declares, so `steps.<id>.<key>` reads one
// entry.
func (b *boardRun) mapping(scope *Scope, step hatua.Step) error {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return b.fail(step, err)
	}
	b.record.input(step, fields)
	out, _ := fields["entries"].(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	scope.RecordOutput(step.ID, out)
	b.complete(step, out)
	return nil
}

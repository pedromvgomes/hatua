package runner

import (
	"context"
	"errors"
	"fmt"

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
)

// boardRun executes the Steps of one Board in one run. It is the one
// executor every Step list goes through, the Board's own and every list a
// container on it owns, so a nested Step runs exactly as a root one does.
type boardRun struct {
	engine   *Engine
	def      hatua.Definition
	board    hatua.BoardID
	handlers map[string]Handler
	// trace is every Step that completed, in the order it completed.
	trace []StepResult
}

// steps runs list in order against scope. It stops at the first Step that
// fails, returning that Step's error, or that ends the run, returning flowEnd.
//
// The context is checked before each Step: a run cancelled between Steps
// stops with a *cancelError naming the Step it did not start.
func (b *boardRun) steps(ctx context.Context, scope *Scope, list []hatua.Step) (flow, error) {
	for _, step := range list {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return flowNext, &cancelError{err: fmt.Errorf("runner: run cancelled before step %q: %w", step.ID, ctxErr)}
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
// loop once, after its last pass. A container whose children end the run did
// not complete, so it is not traced, and neither is a Step that fails.
func (b *boardRun) step(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	switch step.Use {
	case EndVerb:
		b.complete(step, nil)
		return flowEnd, nil
	case hatua.ForkVerb:
		return b.fork(ctx, scope, step)
	case hatua.RepeatVerb:
		return b.repeat(ctx, scope, step)
	case hatua.ForEachVerb:
		return b.forEach(ctx, scope, step)
	case hatua.SetVarVerb:
		return flowNext, b.setVar(scope, step)
	case hatua.MappingVerb:
		return flowNext, b.mapping(scope, step)
	}
	return flowNext, b.component(ctx, scope, step)
}

// complete traces step as completed with output.
func (b *boardRun) complete(step hatua.Step, output map[string]any) {
	b.trace = append(b.trace, StepResult{ID: step.ID, Use: step.Use, Output: output})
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
		return &StepError{StepID: step.ID, Use: step.Use, Err: err}
	}
	out, err := b.handlers[step.Use](ctx, fields)
	if err != nil {
		stepErr := &StepError{StepID: step.ID, Use: step.Use, Err: err}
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
				return flowNext, &StepError{StepID: step.ID, Use: step.Use, Err: err}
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
func (b *boardRun) repeat(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	ceiling := b.engine.repeatCeiling
	for pass := 1; ; pass++ {
		next, err := b.steps(ctx, scope.nested(), step.Steps)
		if err != nil || next != flowNext {
			return next, err
		}
		done, err := condition(scope, "until", hatua.RepeatSlot(step.Until))
		if err != nil {
			return flowNext, &StepError{StepID: step.ID, Use: step.Use, Err: err}
		}
		if done {
			break
		}
		if pass >= ceiling {
			return flowNext, &RepeatCeilingError{StepID: step.ID, Ceiling: ceiling}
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
func (b *boardRun) forEach(ctx context.Context, scope *Scope, step hatua.Step) (flow, error) {
	fields, err := scope.ResolveStep(step, b.engine.byUse[step.Use])
	if err != nil {
		return flowNext, &StepError{StepID: step.ID, Use: step.Use, Err: err}
	}
	list, ok := expressions.Normalize(fields[hatua.ForEachListField]).([]any)
	if !ok {
		actual := expressions.TypeOf(fields[hatua.ForEachListField])
		return flowNext, &StepError{StepID: step.ID, Use: step.Use, Err: &ListError{Actual: actual}}
	}
	for _, item := range list {
		pass := scope.nested()
		pass.RecordOutput(step.ID, map[string]any{"item": item})
		next, err := b.steps(ctx, pass, step.Steps)
		if err != nil || next != flowNext {
			return next, err
		}
	}
	b.complete(step, nil)
	return flowNext, nil
}

// condition resolves a boolean Slot against scope. A Template that does not
// resolve, or resolves to anything but a boolean — null included — is a
// *TemplateError named field.
func condition(scope *Scope, field string, slot expressions.Slot) (bool, error) {
	value, err := expressions.Resolve(scope.Context(), slot)
	if err != nil {
		return false, &TemplateError{Field: field, Err: err}
	}
	holds, ok := value.(bool)
	if !ok {
		return false, &TemplateError{Field: field, Err: &ConditionError{Actual: expressions.TypeOf(value)}}
	}
	return holds, nil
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
		return &StepError{StepID: step.ID, Use: step.Use, Err: fmt.Errorf("runner: no variable on this board is named %q", key)}
	}
	value := step.With["value"]
	if slot, ok := hatua.SetVarSlot(b.def, b.board, step); ok {
		resolved, err := resolveSlot(scope.Context(), slot)
		if err != nil {
			return &StepError{StepID: step.ID, Use: step.Use, Err: &TemplateError{Field: slot.Name, Err: err}}
		}
		value = resolved
	}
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
		return &StepError{StepID: step.ID, Use: step.Use, Err: err}
	}
	out, _ := fields["entries"].(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	scope.RecordOutput(step.ID, out)
	b.complete(step, out)
	return nil
}

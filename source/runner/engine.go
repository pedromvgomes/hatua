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

// EndVerb is the core verb that stops a run. It has no Handler: the engine
// interprets it, and a run that reaches it succeeds without running the Steps
// after it.
const EndVerb = "core.end"

// corePrefix is the root of every verb Hatua interprets itself.
const corePrefix = "core."

// DefaultRepeatCeiling is the most passes of its body a `core.repeat` runs
// per entry into the loop, unless WithRepeatCeiling sets another.
const DefaultRepeatCeiling = 1000

// Errors an Engine reports before it runs anything.
var (
	// ErrNilRegistry reports an Engine constructed without a Registry.
	ErrNilRegistry = errors.New("runner: registry is nil")
	// ErrRepeatCeiling reports a repeat ceiling below 1 given through
	// WithRepeatCeiling.
	ErrRepeatCeiling = errors.New("runner: repeat ceiling must be at least 1")
	// ErrUnsupportedStep reports a Step the engine cannot execute. It is
	// returned wrapped in an *UnsupportedStepError that names the Step.
	ErrUnsupportedStep = errors.New("step is not executable by this engine")
	// ErrUnknownTrigger reports a run started by a Trigger the Workflow
	// Definition does not declare.
	ErrUnknownTrigger = errors.New("runner: trigger is not declared by the workflow")
	// ErrNoRunID reports a run started without a RunInput.RunID, which its
	// record needs to name it.
	ErrNoRunID = errors.New("runner: run id is empty")
)

// InvalidDefinitionError reports a Workflow Definition the SDK's validator
// rejects. Diagnostics holds every diagnostic it raised, in the order the
// rules ran. A definition with any diagnostic is refused, publish-blocking
// ones included, so no Step of it runs.
type InvalidDefinitionError struct {
	Diagnostics []hatua.Diagnostic
}

// Error summarises the diagnostics, naming the first.
func (e *InvalidDefinitionError) Error() string {
	if len(e.Diagnostics) == 0 {
		return "runner: workflow definition is not valid"
	}
	first := e.Diagnostics[0]
	subject := ""
	switch {
	case first.StepID != "":
		subject = fmt.Sprintf(" (step %q)", hatua.StepKey(first.BlockID, first.StepID))
	case first.TriggerID != "":
		subject = fmt.Sprintf(" (trigger %q)", first.TriggerID)
	case first.BlockID != "":
		subject = fmt.Sprintf(" (block %q)", first.BlockID)
	case first.ConnectionID != "":
		subject = fmt.Sprintf(" (connection %q)", first.ConnectionID)
	}
	return fmt.Sprintf("runner: workflow definition is not valid: %d diagnostic(s), first %s%s: %s",
		len(e.Diagnostics), first.Code, subject, first.Message)
}

// MissingHandlersError reports the verbs on the root Board, and on every Block
// it calls, that the Registry has no Handler for. Verbs lists each once, in ascending order. It unwraps
// to ErrUnregisteredVerb, so errors.Is matches it as a Registry lookup's
// error would.
type MissingHandlersError struct {
	Verbs []string
}

// Error lists the missing verbs.
func (e *MissingHandlersError) Error() string {
	return fmt.Sprintf("runner: no handler is registered for %s", strings.Join(quoteAll(e.Verbs), ", "))
}

// Unwrap exposes ErrUnregisteredVerb.
func (e *MissingHandlersError) Unwrap() error { return ErrUnregisteredVerb }

// UnsupportedStepError names a Step the engine cannot execute: a parallel
// `core.fork`, a `core.return` on the root Board, or a Step holding a region
// its verb does not own. StepID is the Step's id on its Board, and Board the
// Block it sits on, or hatua.RootBoard.
type UnsupportedStepError struct {
	StepID string
	Board  hatua.BoardID
	Use    string
}

// Error names the Step, as hatua.StepKey names it, and its verb.
func (e *UnsupportedStepError) Error() string {
	return fmt.Sprintf("runner: step %q (%s): %v", hatua.StepKey(e.Board, e.StepID), e.Use, ErrUnsupportedStep)
}

// Unwrap exposes ErrUnsupportedStep.
func (e *UnsupportedStepError) Unwrap() error { return ErrUnsupportedStep }

// VariableError reports a root variable whose Template value did not resolve
// when the run seeded it. Key names the variable, and Err is the error the
// evaluator returned.
type VariableError struct {
	Key string
	Err error
}

// Error names the variable alongside the reason.
func (e *VariableError) Error() string {
	return fmt.Sprintf("runner: variable %q: %v", e.Key, e.Err)
}

// Unwrap exposes the evaluator's error, so errors.As recovers its diagnostics.
func (e *VariableError) Unwrap() error { return e.Err }

// StepError reports a Step that failed while the run executed it: its fields
// or a condition did not resolve, or its Handler returned an error. Err is
// that error, as it was returned; errorType reads the failure's type from it.
// A StepError is catchable by a `core.try` (see isCatchable).
//
// StepID is the Step's id on its Board, and Board the Block it sits on, or
// hatua.RootBoard. A Step in a Block fails the call that ran it with this
// same error, unwrapped, so the innermost StepError names the Step in the
// Block rather than the call.
type StepError struct {
	StepID string
	Board  hatua.BoardID
	Use    string
	Err    error
}

// Error names the Step, as hatua.StepKey names it, alongside the reason.
func (e *StepError) Error() string {
	return fmt.Sprintf("runner: step %q (%s): %v", hatua.StepKey(e.Board, e.StepID), e.Use, e.Err)
}

// Unwrap exposes the cause.
func (e *StepError) Unwrap() error { return e.Err }

// Option configures an Engine.
type Option func(*Engine)

// WithFunctions makes the Host's expression functions callable from every
// Template the engine resolves, alongside Hatua's core functions. A Host
// builds host with expressions.HostFunctions.
func WithFunctions(host expressions.Registry) Option {
	return func(e *Engine) { e.host = host }
}

// WithRunContext declares the Run Context keys the Host supplies, so the
// validator accepts a `{{run.<k>}}` Reference to them. Without it every
// `run.*` Reference names nothing and the definition is refused.
func WithRunContext(keys []hatua.ContextKey) Option {
	return func(e *Engine) { e.context = slices.Clone(keys) }
}

// WithRepeatCeiling sets the most passes of its body a `core.repeat` runs per
// entry into the loop; DefaultRepeatCeiling when not given. A loop whose
// `until` still does not hold after that many passes fails the run with an
// uncatchable *RepeatCeilingError. NewEngine refuses a ceiling below 1 with
// ErrRepeatCeiling.
func WithRepeatCeiling(n int) Option {
	return func(e *Engine) { e.repeatCeiling = n }
}

// Engine runs Workflow Definitions against the Handlers a Host registered.
//
// An Engine executes the root Board's Steps in order, descending into each
// container it reaches and running each Block a Step calls. Every Step on the
// root Board and on every Block it reaches, however deeply nested, must be one
// the engine interprets — a condition `core.fork`, `core.repeat`,
// `core.for_each`, `core.try`, `core.set_var`, `core.map`, `core.end`, a Block
// call or, inside a Block, `core.return` — or a Host Step whose verb has a
// Handler; a definition holding any other Step there is refused before
// anything runs, so a run never stops halfway because it reached something it
// cannot execute.
//
// An Engine is safe for concurrent use: each Run builds its own Scope, and
// every Scope shares the Engine's function registry, which nothing writes to
// once NewEngine returns.
type Engine struct {
	registry  *Registry
	manifests []hatua.Manifest
	byUse     map[string]hatua.Manifest
	// host is the Host's functions as WithFunctions gave them; functions is
	// host merged with the core functions, the registry every Scope calls.
	host      expressions.Registry
	functions expressions.Registry
	context   []hatua.ContextKey
	// repeatCeiling is the most body passes per entry into a `core.repeat`.
	repeatCeiling int
	// emit is the Host's recorder, as WithRecorder gave it, or nil.
	emit func(hatua.Execution)
	// clock is the wall clock a run's record reads.
	clock func() time.Time
}

// NewEngine returns an Engine that executes Steps with reg's Handlers and
// validates every definition against manifests, the Host's own, which must
// declare every non-core verb a definition uses. The core verbs resolve
// through hatua.CoreManifests; a Host manifest under a core verb wins over
// the SDK's, as it does in the SDK's validator.
//
// It returns ErrNilRegistry when reg is nil, an error wrapping
// ErrRepeatCeiling when WithRepeatCeiling is given a ceiling below 1, and an
// error when a Host function given through WithFunctions shares a name with a
// core function.
func NewEngine(reg *Registry, manifests []hatua.Manifest, opts ...Option) (*Engine, error) {
	if reg == nil {
		return nil, ErrNilRegistry
	}
	e := &Engine{
		registry:      reg,
		manifests:     slices.Clone(manifests),
		byUse:         make(map[string]hatua.Manifest, len(manifests)),
		repeatCeiling: DefaultRepeatCeiling,
	}
	// The last manifest declaring a verb wins, Host manifests after the core
	// ones, as in the SDK's validator, so a Step's fields are typed by the
	// manifest they were checked against.
	for _, manifest := range hatua.CoreManifests() {
		e.byUse[manifest.Use] = manifest
	}
	for _, manifest := range e.manifests {
		e.byUse[manifest.Use] = manifest
	}
	for _, opt := range opts {
		opt(e)
	}
	if e.clock == nil {
		e.clock = time.Now
	}
	if e.repeatCeiling < 1 {
		return nil, fmt.Errorf("%w: %d", ErrRepeatCeiling, e.repeatCeiling)
	}
	functions, err := mergeFunctions(e.host)
	if err != nil {
		return nil, err
	}
	e.functions = functions
	return e, nil
}

// RunInput is what starts one run.
type RunInput struct {
	// RunID names the run, as the `run_id` of its record. It is required.
	RunID string
	// Trigger is the id of the Trigger that fired, which the definition must
	// declare.
	Trigger string
	// Payload is what the Trigger delivered, addressed as
	// `triggers.<Trigger>.…`.
	Payload map[string]any
	// Run is the Host's Run Context, addressed as `run.<k>`.
	Run map[string]any
	// Now is the instant dt.now() reads throughout the run. The zero value
	// means the system clock, read once when the run starts.
	Now time.Time
}

// Run executes def's root Board once.
//
// Before any Step runs, Run refuses the definition, returning a zero Result
// and an error, when:
//
//   - in.RunID is empty: ErrNoRunID;
//   - the SDK's validator raises any diagnostic: *InvalidDefinitionError;
//   - a Step on the root Board, or on a Block it reaches, is not executable:
//     *UnsupportedStepError;
//   - a verb on the root Board, or on a Block it reaches, has no Handler:
//     *MissingHandlersError;
//   - in.Trigger is not a Trigger the definition declares: ErrUnknownTrigger;
//   - the Trigger is a `core.manual` and in.Payload lacks one of its declared
//     inputs, or gives one a value of another type: *PayloadError;
//   - a root variable's Template value does not resolve: *VariableError.
//
// The Scope starts with the fired Trigger, the Run Context and the run's
// instant, then takes each root variable in declaration order. A string
// `value` is a Template, resolved against the type the variable declares and
// the Scope as it stands, so it may address the Trigger, the Run Context and
// any variable declared before it, but no Step; any other value is set as
// written.
//
// Each Step then runs in order. A Host Step has its `with:` map resolved
// against the Scope, typed by the Component Manifest declaring its verb (see
// Scope.ResolveStep), its Handler called, and its output recorded under
// `steps.<id>`. A condition `core.fork` runs the first Branch whose `when`
// holds, or its unconditional last Branch, or none; a `core.repeat` runs its
// body, then again until its `until` holds, at most the engine's repeat
// ceiling times per entry; a `core.for_each` runs its body once per element of
// its list, binding `steps.<id>.item`; a `core.try` runs its body up to its
// `attempts`, waiting `backoff_ms` between them, and when the last attempt
// fails runs its handler with the failure bound as `steps.<id>.error`; a
// `core.set_var` writes a Board variable; a `core.map` records its entries as
// its output; a `core.end`, at any depth and on any Board, stops the run.
//
// A Block call runs the Block's Steps in a Scope of their own: the call's
// `with:` map resolved against the caller's Scope and typed by the Block's
// params, the Run Context, and the Block's variables, seeded afresh on every
// call — never the Trigger, the workflow's variables or the caller's Steps. A
// `core.return` binds the Block's declared outputs and ends the call,
// wherever in the Block it sits: no loop around it runs another pass, and no
// `core.try` around it retries or handles anything, because a return is not a
// failure. What it bound is the call's output, an empty object when the Block
// ran out of Steps without one, recorded under `steps.<call id>`. A Step in a
// Block that fails fails the call with the inner Step's own *StepError.
//
// A Step reads exactly its ancestors and the Steps that completed before it
// beside one of them: a container's children run in a Scope nested in the
// container's, so what they record is not readable after it. Each pass of a
// loop's body starts from a fresh nested Scope, so a pass reads nothing an
// earlier pass recorded. Variables belong to the Board, so a write anywhere on
// it is read everywhere after, by later passes of a loop included.
//
// Once Steps have started, Run always returns a Result, and returns its Err
// as the error: nil for StatusSucceeded; a *StepError, a *RepeatCeilingError,
// or an error matching ErrSessionLost, for StatusFailed — a lost Execution
// Session fails the run even when it stopped the run by cancelling its
// context; and for StatusCancelled an error that wraps ctx.Err(), checked
// before each Step, after a Handler fails and throughout a `core.try`'s wait
// between attempts.
//
// Once Steps have started, the run also builds its Workflow Execution, the
// record of the run, and returns it as Result.Execution. Its `run_id` is
// in.RunID, its `workflow` def's id and version, and its `trigger` in.Trigger
// with in.Payload. Its `started_at`, `finished_at` and every `duration_ms`
// read the clock WithClock gives, time.Now otherwise — never in.Now. Its
// status is `running` until the run ends, then `succeeded`, or `failed` for a
// run that failed or was cancelled; a cancelled one names the code
// ErrorCodeCancelled on the Step it stopped at and on each container around
// it. A Step's `resolved_input` is its `with:` map as the Scope resolved it,
// and its `output` what it recorded under `steps.<id>`; each pass of a loop
// records its body's own values in its iteration. With WithRecorder, the
// Host's recorder receives a copy of the record at every change while the
// run proceeds.
func (e *Engine) Run(ctx context.Context, def hatua.Definition, in RunInput) (Result, error) {
	if in.RunID == "" {
		return Result{}, ErrNoRunID
	}
	handlers, err := e.check(def)
	if err != nil {
		return Result{}, err
	}
	at := slices.IndexFunc(def.Triggers, func(t hatua.Trigger) bool { return t.ID == in.Trigger })
	if at < 0 {
		return Result{}, fmt.Errorf("%w: %q", ErrUnknownTrigger, in.Trigger)
	}
	if err := checkPayload(def.Triggers[at], in.Payload); err != nil {
		return Result{}, err
	}

	scope := newScope(e.functions)
	scope.SetTrigger(in.Trigger, in.Payload)
	scope.SetRun(in.Run)
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	scope.SetNow(now)
	for _, v := range def.Vars {
		value, err := seedValue(scope, v)
		if err != nil {
			return Result{}, err
		}
		scope.SetVar(v.Key, value)
	}

	rec := newRecord(e, def, in)
	run := &boardRun{engine: e, def: def, board: hatua.RootBoard, handlers: handlers, trace: []StepResult{}, record: rec}
	next, err := run.steps(ctx, scope, def.Steps)

	result := Result{Steps: run.trace, Vars: scope.currentVars(), Ended: next == flowEnd}
	var cancelled *cancelError
	var stepErr *StepError
	var ceiling *RepeatCeilingError
	switch {
	case err == nil:
		result.Status = StatusSucceeded
	case errors.Is(err, ErrSessionLost):
		result.Status = StatusFailed
		if errors.As(err, &cancelled) {
			err = cancelled.err
		}
	case errors.As(err, &cancelled):
		result.Status, err = StatusCancelled, cancelled.err
	default:
		result.Status = StatusFailed
	}
	switch {
	case err == nil:
	case errors.As(err, &stepErr):
		result.FailedStep = stepErr.StepID
	case errors.As(err, &ceiling):
		result.FailedStep = ceiling.StepID
	}
	result.Err = err
	rec.end(result.Status)
	result.Execution = rec.execution()
	return result, err
}

// seedValue is the value variable v starts the run with: its Template value
// resolved against scope, or its literal value when that is not a string.
func seedValue(scope *Scope, v hatua.Variable) (any, error) {
	slot, ok := hatua.VariableSlot(v)
	if !ok {
		return v.Value, nil
	}
	value, err := resolveSlot(scope.Context(), slot)
	if err != nil {
		return nil, &VariableError{Key: v.Key, Err: err}
	}
	return value, nil
}

// check refuses a definition the engine must not start: one the validator
// rejects, one holding a Step the engine cannot execute, or one using a verb
// with no Handler. The last two are checked on the root Board and on every
// Block it reaches through calls, at any depth; a Block nothing reaches never
// runs, so it is not checked.
//
// It returns the Handler for every Host verb on those Boards, looked up once,
// so the run executes exactly the Handlers it checked.
func (e *Engine) check(def hatua.Definition) (map[string]Handler, error) {
	validity := hatua.ValidateDefinition(def, e.manifests, hatua.Inputs{Context: e.context})
	if len(validity.All) > 0 {
		return nil, &InvalidDefinitionError{Diagnostics: validity.All}
	}

	boards := reachableBoards(def)

	var unsupported *UnsupportedStepError
	for _, board := range boards {
		hatua.WalkSteps(board.Steps, func(step hatua.Step) {
			if unsupported == nil && !executable(board.ID, step) {
				unsupported = &UnsupportedStepError{StepID: step.ID, Board: board.ID, Use: step.Use}
			}
		})
	}
	if unsupported != nil {
		return nil, unsupported
	}

	handlers := map[string]Handler{}
	var missing []string
	for _, board := range boards {
		hatua.WalkSteps(board.Steps, func(step hatua.Step) {
			if _, call := hatua.BlockIDOf(step.Use); call {
				return
			}
			if strings.HasPrefix(step.Use, corePrefix) || handlers[step.Use] != nil || slices.Contains(missing, step.Use) {
				return
			}
			h, err := e.registry.Lookup(step.Use)
			if err != nil {
				missing = append(missing, step.Use)
				return
			}
			handlers[step.Use] = h
		})
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, &MissingHandlersError{Verbs: missing}
	}
	return handlers, nil
}

// reachableBoards is the root Board followed by every Block a call reaches
// from it, directly or through other Blocks, each once, in the order a
// depth-first walk of the calls first reaches it. A call naming no declared
// Block reaches nothing.
func reachableBoards(def hatua.Definition) []hatua.Board {
	boards := []hatua.Board{*hatua.BoardOf(def, hatua.RootBoard)}
	seen := map[string]bool{}
	var visit func(steps []hatua.Step)
	visit = func(steps []hatua.Step) {
		hatua.WalkSteps(steps, func(step hatua.Step) {
			id, call := hatua.BlockIDOf(step.Use)
			if !call || id == hatua.RootBoard || seen[id] {
				return
			}
			seen[id] = true
			board := hatua.BoardOf(def, id)
			if board == nil {
				return
			}
			boards = append(boards, *board)
			visit(board.Steps)
		})
	}
	visit(def.Steps)
	return boards
}

// executable reports whether the engine can run step on board: a condition
// `core.fork` holding only Branches, a `core.repeat` or `core.for_each`
// holding only a body, a `core.try` holding only a body and a handler, or a
// leaf that is a `core.end`, `core.set_var`, `core.map`, a Block call, a
// `core.return` on a Block's Board, or a Host verb.
//
// A fork is a condition fork when any Branch carries a `when`; one where
// none does is a parallel fork, which the engine does not run. A
// `core.return` on the root Board has no Block call to end.
func executable(board hatua.BoardID, step hatua.Step) bool {
	if step.Use == hatua.ForkVerb {
		return len(step.Steps) == 0 && len(step.Handler) == 0 &&
			slices.ContainsFunc(step.Branches, func(b hatua.Branch) bool { return b.When != "" })
	}
	if step.Use == hatua.RepeatVerb || step.Use == hatua.ForEachVerb {
		return len(step.Branches) == 0 && len(step.Handler) == 0
	}
	if step.Use == hatua.TryVerb {
		return len(step.Branches) == 0
	}
	if len(step.Branches) > 0 || len(step.Steps) > 0 || len(step.Handler) > 0 {
		return false
	}
	switch step.Use {
	case EndVerb, hatua.SetVarVerb, hatua.MappingVerb:
		return true
	case hatua.ReturnVerb:
		return board != hatua.RootBoard
	}
	if _, call := hatua.BlockIDOf(step.Use); call {
		return true
	}
	return !strings.HasPrefix(step.Use, corePrefix)
}

// checkPayload refuses a payload that does not carry what trigger declares,
// when trigger is a `core.manual`: every declared input must be present, not
// null, and of its declared type, at every level of `of`. Any other Trigger
// declares no inputs, and its payload is taken as given.
func checkPayload(trigger hatua.Trigger, payload map[string]any) error {
	if trigger.Use != hatua.ManualVerb {
		return nil
	}
	var misfits []PayloadInput
	checkInputs(hatua.ManualInputs(trigger), normalizeMap(payload), "", &misfits)
	if len(misfits) > 0 {
		return &PayloadError{Trigger: trigger.ID, Inputs: misfits}
	}
	return nil
}

// checkInputs appends to misfits each declaration in declared that values
// does not fit, naming it from prefix. An object's `of` is checked against
// its members, and a list's `of` against each element, which must be an
// object.
func checkInputs(declared []hatua.Declaration, values map[string]any, prefix string, misfits *[]PayloadInput) {
	for _, declaration := range declared {
		path := prefix + declaration.K
		value := values[declaration.K]
		if value == nil {
			*misfits = append(*misfits, PayloadInput{Path: path, Want: declaration.T})
			continue
		}
		actual := expressions.TypeOf(value)
		if string(actual) != declaration.T {
			*misfits = append(*misfits, PayloadInput{Path: path, Want: declaration.T, Got: actual})
			continue
		}
		if len(declaration.Of) == 0 {
			continue
		}
		switch v := value.(type) {
		case map[string]any:
			checkInputs(declaration.Of, v, path+".", misfits)
		case []any:
			for i, item := range v {
				element := fmt.Sprintf("%s[%d]", path, i)
				object, ok := item.(map[string]any)
				if !ok {
					*misfits = append(*misfits, PayloadInput{Path: element, Want: string(expressions.TypeObject), Got: expressions.TypeOf(item)})
					continue
				}
				checkInputs(declaration.Of, object, element+".", misfits)
			}
		}
	}
}

func quoteAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = fmt.Sprintf("%q", v)
	}
	return out
}

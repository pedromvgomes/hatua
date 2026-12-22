package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"

	"go.vipengele.org/commons/logging"
)

// EndVerb is the core verb that stops a run. It has no Handler: the engine
// interprets it, and a run that reaches it succeeds without running the Steps
// after it.
const EndVerb = hatua.EndVerb

// corePrefix is the root of every verb Hatua interprets itself.
const corePrefix = "core."

// DefaultRepeatCeiling is the most passes of its body a `core.repeat` runs
// per entry into the loop, unless WithRepeatCeiling sets another.
const DefaultRepeatCeiling = 1000

// DefaultMaxConcurrentBranches is the most Branches of one fork that run at
// once, unless WithMaxConcurrentBranches sets another. It is a constant, not
// GOMAXPROCS: a Branch spends its time waiting on a Handler's I/O, and a
// default that follows the machine makes the same run behave differently
// between hosts.
const DefaultMaxConcurrentBranches = 8

// DefaultMaxRunBranches is the most Branch goroutines one run keeps alive at
// once, across every concurrent fork it reaches, unless WithMaxRunBranches
// sets another.
const DefaultMaxRunBranches = 64

// DefaultSessionTTL is how long a run's Execution Session holds the run
// without a renewal, unless WithSessionTTL sets another. The run renews it
// about every third of that.
const DefaultSessionTTL = 30 * time.Second

// Errors a Runner reports before it runs anything.
var (
	// ErrNilRegistry reports a Runner constructed without a Registry.
	ErrNilRegistry = errors.New("runner: registry is nil")
	// ErrNilLogger reports a nil logger given through WithLogger.
	ErrNilLogger = errors.New("runner: logger is nil")
	// ErrNilObserver reports a nil Observer given through WithObserver.
	ErrNilObserver = errors.New("runner: observer is nil")
	// ErrNilSealer reports a nil Sealer given through WithSealer.
	ErrNilSealer = errors.New("runner: sealer is nil")
	// ErrRepeatCeiling reports a repeat ceiling below 1, or above the 1048576
	// passes a completed repeat is resumed with, given through
	// WithRepeatCeiling.
	ErrRepeatCeiling = fmt.Errorf("runner: repeat ceiling must be from 1 to %d", maxRestoredPasses)
	// ErrMaxConcurrentBranches reports a concurrency bound below 1 given
	// through WithMaxConcurrentBranches.
	ErrMaxConcurrentBranches = errors.New("runner: max concurrent branches must be at least 1")
	// ErrMaxRunBranches reports a run-wide Branch budget below 1 given through
	// WithMaxRunBranches.
	ErrMaxRunBranches = errors.New("runner: max run branches must be at least 1")
	// ErrSessionTTL reports a session ttl of zero or less given through
	// WithSessionTTL.
	ErrSessionTTL = errors.New("runner: session ttl must be greater than zero")
	// ErrDuplicateManifest reports two of the Host's manifests declaring the
	// same use. The error names it.
	ErrDuplicateManifest = errors.New("runner: more than one manifest declares the use")
	// ErrSecretControlField reports a Host manifest under a core verb that
	// declares `kind: secret` on a field. The runner interprets every core
	// verb itself and uses or persists its fields directly, so none can stay
	// sealed. The error names the use and the field.
	ErrSecretControlField = errors.New("runner: a core verb's field cannot be secret")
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

// UnsupportedStepError names a Step the engine cannot execute: a `core.return`
// on the root Board, or a Step holding a region its verb does not own. StepID is the Step's id on its Board, and Board the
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

// ErrUnsafeID reports a Step or Trigger id holding one of the
// characters a Path joins its segments with — ".", "/" or "#" — under which
// two positions of a run could share a Path, and with it an idempotency key, a
// Checkpoint, a committed output and an attempt count. It is returned wrapped
// in an *UnsafeIDError that names the id.
var ErrUnsafeID = errors.New("id holds a path separator")

// pathSeparators are the characters a Path joins its segments with, which no
// id it is built from may hold.
const pathSeparators = ".#/"

// UnsafeIDError names an id the engine refuses because it holds a Path
// separator. Kind is "step" or "trigger"; Board is the Block a Step sits on,
// or hatua.RootBoard, and is empty for a Trigger.
type UnsafeIDError struct {
	Kind  string
	ID    string
	Board hatua.BoardID
}

// Error names the id, its kind, and the characters it may not hold.
func (e *UnsafeIDError) Error() string {
	where := ""
	if e.Kind == "step" && e.Board != hatua.RootBoard {
		where = fmt.Sprintf(" on block %q", e.Board)
	}
	return fmt.Sprintf("runner: %s %q%s: %v (none of %q may appear in an id)", e.Kind, e.ID, where, ErrUnsafeID, pathSeparators)
}

// Unwrap exposes ErrUnsafeID.
func (e *UnsafeIDError) Unwrap() error { return ErrUnsafeID }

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
// A StepError is catchable by a `core.try` unless its chain holds an error
// isCatchable refuses.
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

// Option configures a Runner. NewRunner takes every Option as a RunnerOption.
type Option func(*engine)

// WithFunctions makes the Host's expression functions callable from every
// Template the engine resolves, alongside Hatua's core functions. A Host
// builds host with expressions.HostFunctions, which refuses a name declared
// twice: a registry is a map, so a duplicate would otherwise collapse before the
// engine could report it. A function may be called from several Branches of a
// concurrent fork at once, so it guards any state it keeps.
func WithFunctions(host expressions.Registry) Option {
	return func(e *engine) { e.host = host }
}

// WithRunContext declares the Run Context keys the Host supplies, so the
// validator accepts a `{{run.<k>}}` Reference to them. Without it every
// `run.*` Reference names nothing and the definition is refused.
func WithRunContext(keys []hatua.ContextKey) Option {
	return func(e *engine) { e.context = slices.Clone(keys) }
}

// WithRepeatCeiling sets the most passes of its body a `core.repeat` runs per
// entry into the loop; DefaultRepeatCeiling when not given. A loop whose
// `until` still does not hold after that many passes fails the run with an
// uncatchable *RepeatCeilingError. NewRunner refuses a ceiling below 1 or
// above 1048576 with ErrRepeatCeiling: a Run State holding a completed repeat
// of more passes than that is refused on resume, so no Runner may complete one.
func WithRepeatCeiling(n int) Option {
	return func(e *engine) { e.repeatCeiling = n }
}

// WithMaxConcurrentBranches sets how many Branches of one fork run at once;
// DefaultMaxConcurrentBranches when not given. The bound applies per fork:
// the Branches beyond it wait for a slot, so Branches of a fork may overlap
// but are never guaranteed to, and a Branch must not wait on a sibling's
// progress: one that does blocks until the run's context ends. NewRunner
// refuses a bound below 1 with ErrMaxConcurrentBranches.
func WithMaxConcurrentBranches(n int) Option {
	return func(e *engine) { e.maxConcurrentBranches = n }
}

// WithMaxRunBranches sets how many Branch goroutines one run keeps alive at
// once, across every concurrent fork it reaches however deeply nested;
// DefaultMaxRunBranches when not given. It bounds what the per-fork bound
// cannot: forks nested through Block calls multiply, one fork's Branches each
// reaching another. Nothing waits for it. A Branch that finds the run's budget
// spent runs on the goroutine walking its fork instead, after the Branches
// started before it and before its later siblings start, so a nested fork
// always progresses and the bound cannot deadlock. For the same reason a
// Branch must not wait on a sibling's progress (a Handler polling for an
// effect a sibling's Handler produces, or a rendezvous between siblings): one
// that does blocks until the run's context ends. NewRunner refuses a budget below 1 with ErrMaxRunBranches.
func WithMaxRunBranches(n int) Option {
	return func(e *engine) { e.maxRunBranches = n }
}

// WithLogger sets the logger the engine writes its own diagnostics to;
// logging.Discard() when not given. NewRunner refuses a nil logger with
// ErrNilLogger.
func WithLogger(logger *logging.Logger) Option {
	return func(e *engine) { e.logger = logger }
}

// WithStore makes every run persist its Run State and journal through store,
// under an Execution Session it holds for the length of the run. Without it a
// run persists nothing, and a Handler's LoadCheckpoint finds nothing and its
// SaveCheckpoint fails with ErrNoStore.
func WithStore(store Store) Option {
	return func(e *engine) { e.store = store }
}

// WithSealer gives the engine the Sealer for the values of `kind: secret`
// fields. NewRunner refuses a nil Sealer, including a typed nil pointer held in
// the interface, with ErrNilSealer.
func WithSealer(s Sealer) Option {
	return func(e *engine) {
		if holdsNil(s) {
			e.nilSealer = true
			return
		}
		e.sealer = s
	}
}

// holdsNil reports whether v is a nil interface or holds a nil pointer, map,
// func, chan or slice. A typed nil passes a plain `== nil` check and panics
// on first use.
func holdsNil(v any) bool {
	if v == nil {
		return true
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// WithSessionTTL sets how long a run's Execution Session holds the run
// without a renewal; DefaultSessionTTL when not given. The run renews it about
// every ttl/3. NewRunner refuses a ttl of zero or less with ErrSessionTTL.
func WithSessionTTL(ttl time.Duration) Option {
	return func(e *engine) { e.sessionTTL = ttl }
}

// withSessionClock makes the Execution Session's keepalive tick on clock's
// tickers. A nil clock leaves the system clock in place.
func withSessionClock(clock resourceClock) Option {
	return func(e *engine) {
		if clock != nil {
			e.sessionClock = clock
		}
	}
}

// WithResources makes the resources registered in r reachable to every
// Handler the engine calls, through Use. Without it Use fails with
// ErrNoResources.
func WithResources(r *Resources) Option {
	return func(e *engine) { e.resources = r }
}

// engine executes Workflow Definitions against the Handlers a Host registered,
// on behalf of a Runner.
//
// An engine executes the root Board's Steps in order, descending into each
// container it reaches and running each Block a Step calls. Every Step on the
// root Board and on every Block it reaches, however deeply nested, must be one
// the engine interprets — `core.fork`, `core.repeat`,
// `core.for_each`, `core.try`, `core.set_var`, `core.map`, `core.end`,
// `core.fail`, `core.stop`, `core.wait`, `core.signal`, a Block call or, inside
// a Block, `core.return` — or
// a Host Step whose verb has a Handler; a definition holding any other Step
// there is refused before anything runs, so a run never stops halfway because
// it reached something it cannot execute.
//
// An engine is safe for concurrent use: each run builds its own Scope, and
// every Scope shares the engine's function registry, which nothing writes to
// once newEngine returns.
type engine struct {
	registry  *Registry
	manifests []hatua.Manifest
	byUse     map[string]hatua.Manifest
	// host is the Host's functions as WithFunctions gave them; functions is
	// host merged with the core functions, the registry every Scope calls.
	host      expressions.Registry
	functions expressions.Registry
	// hostSpecs are the declarations of host's functions, handed to the
	// validator so a Template calling one names something in scope. The core
	// declarations are not among them; the validator adds those itself.
	hostSpecs []expressions.FunctionSpec
	context   []hatua.ContextKey
	// repeatCeiling is the most body passes per entry into a `core.repeat`.
	repeatCeiling int
	// maxConcurrentBranches is the most Branches of one fork that run at once.
	maxConcurrentBranches int
	// maxRunBranches is the most Branch goroutines one run keeps alive at once.
	maxRunBranches int
	// emit is the Host's recorder, as WithRecorder gave it, or nil.
	emit func(hatua.Execution)
	// clock is the wall clock a run's record and journal read.
	clock func() time.Time
	// wakeClock is the Runner's Clock, which a `core.wait`'s wake time and a
	// `core.signal`'s deadline are counted from and judged against, as Store.Due
	// judges a parked run's.
	wakeClock func() time.Time
	// store is where each run persists, as WithStore gave it, or nil.
	store Store
	// sealer is the Sealer WithSealer gave, or nil, and nilSealer records
	// that it was given a nil one.
	sealer    Sealer
	nilSealer bool
	// sessionTTL is how long a run's Session holds the run unrenewed, and
	// sessionClock makes the tickers its keepalive renews on.
	sessionTTL   time.Duration
	sessionClock resourceClock
	// resources is what every Handler reaches through Use, or nil.
	resources *Resources
	// logger is where the engine writes its own diagnostics, as WithLogger
	// gave it; never nil once newEngine returns.
	logger *logging.Logger
	// observers are the Observers WithObserver registered, in order, and
	// nilObserver records that it was given a nil one.
	observers   []Observer
	nilObserver bool
}

// checkControlFields refuses a manifest under a core verb that declares any
// field `kind: secret`: the runner is the verb's Handler, so it uses or
// persists the opened value directly as routing, scheduling, loop items,
// variables, outputs or errors.
func checkControlFields(manifest hatua.Manifest) error {
	if !strings.HasPrefix(manifest.Use, corePrefix) {
		return nil
	}
	for _, f := range manifest.Fields {
		if f.Kind == "secret" {
			return fmt.Errorf("%w: %q field %q", ErrSecretControlField, manifest.Use, f.K)
		}
	}
	return nil
}

// newEngine returns an engine that executes Steps with reg's Handlers and
// validates every definition against manifests, the Host's own, which must
// declare every non-core verb a definition uses. The core verbs resolve
// through hatua.CoreManifests; a Host manifest under a core verb wins over
// the SDK's, as it does in the SDK's validator.
//
// It returns ErrNilRegistry when reg is nil, ErrNilLogger when WithLogger is
// given a nil logger, ErrNilObserver when WithObserver is given a nil
// Observer, ErrNilSealer when WithSealer is given a nil Sealer, an error wrapping
// ErrRepeatCeiling when WithRepeatCeiling is given a ceiling below 1 or above
// 1048576, one
// wrapping ErrMaxConcurrentBranches when WithMaxConcurrentBranches is given a
// bound below 1, one wrapping ErrMaxRunBranches when WithMaxRunBranches is
// given a budget below 1, one wrapping ErrSessionTTL when WithSessionTTL is
// given a ttl of zero or less, and an error when a Host function given through WithFunctions shares a name
// with a core function. It returns an error wrapping ErrDuplicateManifest
// when two of manifests declare the same use: the later would silently replace
// the earlier, and with it the earlier's `secret` annotations. It returns an
// error wrapping ErrSecretControlField when a Host manifest under a core verb
// declares any field `kind: secret`.
func newEngine(reg *Registry, manifests []hatua.Manifest, opts ...Option) (*engine, error) {
	if reg == nil {
		return nil, ErrNilRegistry
	}
	e := &engine{
		registry:              reg,
		manifests:             cloneManifests(manifests),
		byUse:                 make(map[string]hatua.Manifest, len(manifests)),
		repeatCeiling:         DefaultRepeatCeiling,
		maxConcurrentBranches: DefaultMaxConcurrentBranches,
		maxRunBranches:        DefaultMaxRunBranches,
		sessionTTL:            DefaultSessionTTL,
		sessionClock:          systemClock{},
		wakeClock:             time.Now,
		logger:                logging.Discard(),
	}
	// The last manifest declaring a verb wins, Host manifests after the core
	// ones, as in the SDK's validator, so a Step's fields are typed by the
	// manifest they were checked against.
	for _, manifest := range hatua.CoreManifests() {
		e.byUse[manifest.Use] = manifest
	}
	host := make(map[string]bool, len(e.manifests))
	for _, manifest := range e.manifests {
		if host[manifest.Use] {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateManifest, manifest.Use)
		}
		host[manifest.Use] = true
		if err := checkControlFields(manifest); err != nil {
			return nil, err
		}
		e.byUse[manifest.Use] = manifest
	}
	for _, opt := range opts {
		opt(e)
	}
	if e.clock == nil {
		e.clock = time.Now
	}
	if e.logger == nil {
		return nil, ErrNilLogger
	}
	if e.nilObserver {
		return nil, ErrNilObserver
	}
	if e.nilSealer {
		return nil, ErrNilSealer
	}
	if e.repeatCeiling < 1 || e.repeatCeiling > maxRestoredPasses {
		return nil, fmt.Errorf("%w: %d", ErrRepeatCeiling, e.repeatCeiling)
	}
	if e.maxConcurrentBranches < 1 {
		return nil, fmt.Errorf("%w: %d", ErrMaxConcurrentBranches, e.maxConcurrentBranches)
	}
	if e.maxRunBranches < 1 {
		return nil, fmt.Errorf("%w: %d", ErrMaxRunBranches, e.maxRunBranches)
	}
	if e.sessionTTL <= 0 {
		return nil, fmt.Errorf("%w: %s", ErrSessionTTL, e.sessionTTL)
	}
	functions, err := mergeFunctions(e.host)
	if err != nil {
		return nil, err
	}
	e.functions = functions
	for _, name := range slices.Sorted(maps.Keys(e.host)) {
		spec := e.host[name].Spec
		// The validator addresses a Host function as Namespace.Name while the
		// registry and the evaluator address it by Qualified. When they differ, a
		// call passes the check under one name and fails at run time under the
		// other, after earlier Steps have already run.
		if want := spec.Namespace + "." + spec.Name; name != spec.Qualified || spec.Qualified != want {
			return nil, fmt.Errorf("runner: host function %q is registered as %q but declares namespace and name %q",
				name, spec.Qualified, want)
		}
		e.hostSpecs = append(e.hostSpecs, spec)
	}
	return e, nil
}

// cloneManifests returns a deep copy of manifests, so the Runner's field
// declarations, which decide what the record masks, cannot be changed through
// slices the Host still holds.
func cloneManifests(manifests []hatua.Manifest) []hatua.Manifest {
	out := make([]hatua.Manifest, len(manifests))
	for i, m := range manifests {
		m.Fields = slices.Clone(m.Fields)
		for j := range m.Fields {
			f := &m.Fields[j]
			f.Options = slices.Clone(f.Options)
			f.EntryTypes = slices.Clone(f.EntryTypes)
			f.When = slices.Clone(f.When)
		}
		m.Outputs = cloneOutputs(m.Outputs)
		m.Metadata = slices.Clone(m.Metadata)
		out[i] = m
	}
	return out
}

func cloneOutputs(outputs []hatua.Output) []hatua.Output {
	out := slices.Clone(outputs)
	for i := range out {
		out[i].Of = cloneOutputs(out[i].Of)
	}
	return out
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
	//
	// A Runner persists the Payload in the Run State as given, in plaintext, in
	// the Host's Store. It seals only the fields a Component Manifest declares
	// `kind: secret`; a credential a Handler needs belongs in such a field, or
	// the Host encrypts it in its Store.
	Payload map[string]any
	// Run is the Host's Run Context, addressed as `run.<k>`.
	//
	// A Runner persists the Run Context in the Run State as given, in
	// plaintext, in the Host's Store, and never seals it. A credential belongs
	// in a `kind: secret` field, or the Host encrypts it in its Store.
	Run map[string]any
	// Now is the instant dt.now() reads throughout the run. The zero value
	// means the system clock, read once when the run starts.
	Now time.Time
}

// run executes def's root Board once.
//
// Before any Step runs, run refuses the definition, returning a zero Result
// and an error, when:
//
//   - in.RunID is empty: ErrNoRunID;
//   - the SDK's validator raises any diagnostic: *InvalidDefinitionError;
//   - a Trigger id, or the id of a Step on the root Board or on a Block it
//     reaches, holds ".", "/" or "#": *UnsafeIDError;
//   - a Step on the root Board, or on a Block it reaches, is not executable:
//     *UnsupportedStepError;
//   - a verb on the root Board, or on a Block it reaches, has no Handler:
//     *MissingHandlersError;
//   - in.Trigger is not a Trigger the definition declares: ErrUnknownTrigger;
//   - the Trigger is a `core.manual` and in.Payload lacks one of its declared
//     inputs, or gives one a value of another type, or the Trigger is a
//     `core.schedule` and in.Payload has no `at` datetime: *PayloadError;
//   - a root variable's Template value does not resolve: *VariableError;
//   - with a Store, a `kind: secret` field holding a non-blank value cannot
//     be sealed — the Runner has no Sealer, or its Sealer refuses the value:
//     *SecretFieldError matching ErrSecretUnsealable;
//   - with a Store, the definition does not load again from its YAML source
//     (it has no name, say), so Resume could never reload it;
//   - with a Store, the Store refuses to start an Execution Session on
//     in.RunID — another Session holds it, ErrSessionHeld — or refuses to
//     create its Run State — one already exists, ErrVersionConflict, which is
//     a run to resume rather than to start again.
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
// `steps.<id>`; its `policy:` calls the Handler again, with the same
// idempotency key and a rising attempt number, up to its `attempts`, and
// bounds each call by its `timeout_ms`. A `core.fork` runs every Branch whose
// `when` holds and every Branch with none, each from the variables as the fork
// started: possibly at the same time, though overlap is never guaranteed, so
// a Branch must not wait on a sibling's progress; at most WithMaxConcurrentBranches at once and,
// beyond the run's WithMaxRunBranches goroutines, on the goroutine walking the
// fork, merging
// what each wrote in declaration order once all have finished, and failing
// with the first Branch to fail, which stops the others; or, with
// `concurrent: false`, one after another in declaration order, merging what
// each writes once it finishes; a `core.repeat` runs its
// body, then again until its `until` holds, at most the engine's repeat
// ceiling times per entry; a `core.for_each` runs its body once per element of
// its list, binding `steps.<id>.item`; a `core.try` runs its body up to its
// `attempts`, waiting `backoff_ms` between them, and when the last attempt
// fails runs its handler with the failure bound as `steps.<id>.error`, so a
// try retries a region while a Step's Policy retries one Handler call, and
// spends its attempts before a try around the Step sees the failure; a
// `core.set_var` writes a Board variable; a `core.map` records its entries as
// its output; a `core.end`, at any depth and on any Board, resolves its
// `outcome` entries, each typed by the type it declares, and stops the run as
// succeeded with them as Result.Outcome. A `core.fail` or `core.stop`, at any
// depth and on any Board, resolves its `message` and its `outcome` entries and
// fails the run with them: a `core.try` around a `core.fail` catches it, its
// handler reading the entries as `error.payload`, and nothing catches a
// `core.stop`.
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
// A `core.wait` or `core.signal`, at any depth and on any Board, parks the run
// when its wake time is still ahead or the Signal it waits for is not in the
// run's inbox (see boardRun.waitUntil and boardRun.awaitSignal). The park ends
// the walk without an error and without a failure: no `core.try` around it
// catches or retries it, no loop runs another pass, a fork merges nothing and
// a Block call records no output. The run's final commit schedules it parked
// on the Step's condition, and it is StatusWaiting, its record `waiting` on
// the run, on the parked Step and on every container above it, with every Step
// it has not reached still pending and no `finished_at`. A resume re-walks to
// the parked Step through the progress the Run State holds — a loop's pass, a
// try's handling, a fork's cursor, a Block call's frame — and carries on.
//
// A Step reads exactly its ancestors and the Steps that completed before it
// beside one of them: a container's children run in a Scope nested in the
// container's, so what they record is not readable after it. Each pass of a
// loop's body starts from a fresh nested Scope, so a pass reads nothing an
// earlier pass recorded. Variables belong to the Board, so a write anywhere on
// it is read everywhere after, by later passes of a loop included.
//
// Once Steps have started, Run always returns a Result, and returns its Err
// as the error: nil for StatusSucceeded and StatusWaiting; a *StepError, a
// *RepeatCeilingError, the error of a `core.stop`, or an error matching
// ErrSessionLost, for
// StatusFailed — a lost Execution Session fails the run even when it stopped
// the run by cancelling its context; and for StatusCancelled an error that
// wraps context.Cause(ctx), which is ctx.Err() unless the caller cancelled with
// a cause, checked before each Step, after a Handler fails and throughout a
// `core.try`'s or a Step Policy's wait between attempts.
//
// Once Steps have started, the run also builds its Workflow Execution, the
// record of the run, and returns it as Result.Execution. Its `run_id` is
// in.RunID, its `workflow` def's id and version, and its `trigger` in.Trigger
// with in.Payload. Its `started_at`, `finished_at` and every `duration_ms`
// read the clock WithClock gives, time.Now otherwise — never in.Now. Its
// status is `running` until the run ends, then `succeeded`, or `failed` for a
// run that failed or was cancelled, or `waiting` once it parks. A run a
// `core.end` stopped carries that Step's entries as its `outcome`. A run that did not succeed carries an
// `error`, the error recorded on the Step that stopped it: for a `core.fail` or
// `core.stop` its `message`, the code `fail` or `stop`, and its entries as the
// `payload`; for any other Step failure, but for the codes named below, the
// error's text and its type as errorType reads it — another run's `core.fail`
// or `core.stop`, which a Handler returned, included. A cancelled run names the code
// ErrorCodeCancelled on the Step it stopped at and on each container around
// it, with a message naming that Step and whether the run was cancelled or its
// deadline passed, never the context's cause, which the returned error still
// wraps. A breached repeat ceiling has the code ErrorCodeRepeatCeiling, and a
// `core.try` whose `attempts` is above the most a try runs the code
// ErrorCodeAttemptsLimit. A Step's `resolved_input` is its `with:` map as the Scope resolved it,
// and its `output` what it recorded under `steps.<id>`; each pass of a loop
// records its body's own values in its iteration. With WithRecorder, the
// Host's recorder receives a copy of the record at every change while the
// run proceeds.
//
// With a Store, the run executes def as it reloads from YAML (see roundTrip),
// so its Handlers are handed the values a Resume of it hands them, and holds
// an Execution Session for its whole length,
// renewed about every third of its ttl, and closed when the run ends — a
// Handler's panic included, which Run lets through once it has committed the
// run failed, stopped the renewal and closed the Session. It
// creates the run's Run State at Version 0, holding def as YAML source with
// its secret fields sealed, when the run started, the Trigger, the Run
// Context, the run's instant and the seeded variables, and commits it again, one Version higher each time, at
// every commit point: a Step's success, with its account in the record, a
// loop's pass boundary, and the start of each attempt of a Host Step. Each
// commit appends the journal entries of the Steps that ended since the last,
// failures included, and deletes the Checkpoint of each Step it records
// succeeding. The run's final commit marks a run that succeeded as finished,
// with the outcome of the `core.end` that stopped it, if one did.
// A final commit that fails fails the run, whether it had succeeded, failed or
// been cancelled, with an error matching ErrSessionLost that also wraps the
// run's own error, if any: its end was never durably recorded.
//
// A Session that is lost — a renewal, a commit or a Handler's Checkpoint call
// fails with it — cancels the run's context with an error wrapping a
// *SessionLostError as its cause, so a Handler running sees its context done,
// and the run fails with that error, which no `core.try` catches. A commit
// refused for a version conflict, or failing any other way, is a lost Session
// too: the run can no longer vouch for what is stored. The record names the
// loss with the code ErrorCodeSessionLost and a fixed message, never the
// Store's error, which the returned error still wraps.
//
// Only the run's own Session loss ends it so. A Handler that returns an error
// wrapping some other run's *SessionLostError — one it started itself — fails
// its Step like any other error: a `core.try` catches it, the journal records
// the failure, and the record names its own type.
//
// Every Handler's context carries the idempotency key and attempt number of
// the Step it runs, as IdempotencyKey and Attempt read them, the Step's
// Checkpoint when the run has a Store, and the Resources WithResources gave.
//
// With WithObserver, the Runner's Observers are told of the run once Steps
// have started, never of a run refused before them, and of each Step it runs,
// each attempt of a Host Step and each Checkpoint a Handler saves (see
// Observer). Each Started event has its Finished event however the work ends:
// succeeded, failed, cancelled, on a lost Session or unwound by a panic.
func (e *engine) run(ctx context.Context, def hatua.Definition, in RunInput) (Result, error) {
	if in.RunID == "" {
		return Result{}, ErrNoRunID
	}
	ctx, end := enterRun(ctx, in.RunID)
	defer end()
	setWorkflow(ctx, def)
	prep, err := e.prepare(def, in)
	if err != nil {
		return Result{}, err
	}
	def = prep.def
	triggerKey.Set(ctx, in.Trigger)
	scope, now := prep.scope, prep.now

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	persist, err := newPersister(ctx, e, def, in, now, scope, cancel)
	if err != nil {
		return Result{}, err
	}
	if e.store != nil {
		if err := e.openSession(ctx, persist); err != nil {
			return Result{}, err
		}
	}
	return e.walk(ctx, def, in, prep.handlers, scope, persist, false, nil)
}

// prepared is a definition the Runner has accepted for a run, and the run's
// starting Scope.
type prepared struct {
	// def is the definition the run executes: the reload from YAML on a Runner
	// with a Store.
	def      hatua.Definition
	handlers map[string]Handler
	scope    *Scope
	// now is the instant dt.now() reads throughout the run.
	now time.Time
}

// prepare makes every refusal Run makes before a Step runs and before any
// Execution Session starts: the definition's, the Trigger's and the payload's,
// and a root variable's that does not resolve. It returns the definition, the
// Handlers it checked and the Scope seeded with the Trigger, the Run Context,
// the run's instant and the root variables. Submit holds a definition to the
// same checks, so a run it queues is one Run would have started.
func (e *engine) prepare(def hatua.Definition, in RunInput) (prepared, error) {
	handlers, err := e.check(def, false)
	if err != nil {
		return prepared{}, err
	}
	if e.store != nil {
		if def, err = roundTrip(def, in.RunID); err != nil {
			return prepared{}, err
		}
		if handlers, err = e.check(def, false); err != nil {
			return prepared{}, err
		}
	}
	at := slices.IndexFunc(def.Triggers, func(t hatua.Trigger) bool { return t.ID == in.Trigger })
	if at < 0 {
		return prepared{}, fmt.Errorf("%w: %q", ErrUnknownTrigger, in.Trigger)
	}
	if err := checkPayload(def.Triggers[at], in.Payload); err != nil {
		return prepared{}, err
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
			return prepared{}, err
		}
		scope.SetVar(v.Key, value)
	}
	return prepared{def: def, handlers: handlers, scope: scope, now: now}, nil
}

// observed reports whether the Runner has an Observer. Without one no event
// is built, so a run reads its clock exactly as its record does.
func (e *engine) observed() bool {
	return len(e.observers) > 0
}

// walk runs def's root Board against scope, persisting through persist, and
// ends the run: its final commit, then the Session let go when persist holds
// one, and the Result built. in names the run in its record, and resumed
// is RunInfo.Resumed. A walk of a run's first start and a walk that carries on
// a stored Run State both end here, so they finish alike.
//
// The run is told to the Runner's Observers from here, the one place a Result
// exists: RunStarted first, and the run then executes under the context it
// returned, which every commit and the Session's close derive from. The
// Session's keepalive is running before RunStarted, so the Session is renewed
// while Observers run and an Observer slow to return from RunStarted cannot let
// it lapse under a run that still holds it. keepalive stops one already
// renewing persist's Session, which walk takes over; when it is nil walk starts
// one on the context it is given.
// RunFinished follows once the Session is released and the record has ended. A
// Handler's panic, which walk lets through, is told as a failed run, and a run
// with a Session that has not reached its final commit is committed failed
// before the Session is released, so it stops being due as a failed Step's run
// does and a Resume carries it on. Without that commit the run stays running,
// and every worker that takes it again panics again.
func (e *engine) walk(ctx context.Context, def hatua.Definition, in RunInput, handlers map[string]Handler, scope *Scope, persist *persister, resumed bool, keepalive func()) (Result, error) {
	info := RunInfo{RunID: in.RunID, Workflow: def.ID, WorkflowVersion: def.Version, Trigger: in.Trigger, Resumed: resumed}
	// The cleanup is deferred before anything that calls Host code (the clock,
	// the recorder newRecord reaches, RunStarted, the log handler), so a panic from
	// any of them, recovered by the Host, still stops the keepalive and
	// releases the Session. Without it the keepalive renews the Session for as
	// long as the process lives and every later Resume is refused as held.
	// release stops the keepalive, then closes the Session on closeCtx, which
	// carries RunStarted's values once it has returned.
	closeCtx := ctx
	release := func() {}
	if persist.session != nil {
		stop := keepalive
		if stop == nil {
			stop = keepAlive(ctx, e.sessionClock, persist.session, e.sessionTTL, func(err error) { _ = persist.lose(err) })
		}
		release = sync.OnceFunc(func() {
			stop()
			closeSession(closeCtx, persist.session, e.sessionTTL)
		})
	}
	// end is what RunFinished is told; ended reports the run's record is
	// settled, so a panic unwinding the walk before it is recorded as the run's
	// failure and one after it, out of the recorder handed the final record,
	// is not.
	end := RunEnd{RunInfo: info, Status: hatua.RunFailed}
	ended := false
	// final reports the walk has reached its final commit, which a panic out of
	// it, or out of anything after it, does not make again.
	final := false
	var began time.Time
	var own []context.Context
	var rec *record
	defer func() {
		if !ended && !final && persist.session != nil {
			// A Store that panics here leaves the run running, and the
			// Session is still released.
			func() {
				defer func() { _ = recover() }()
				_ = persist.finish(ctx, StatusFailed)
			}()
		}
		release()
		if !ended {
			if rec != nil {
				rec.end(StatusFailed, nil, errPanicked)
			}
			end.Failure = panicFailure()
		}
		// own holds one context per Observer only once RunStarted has returned.
		if e.observed() && len(own) == len(e.observers) {
			if !ended {
				end.FinishedAt = e.clock()
			}
			end.Duration = max(0, end.FinishedAt.Sub(info.StartedAt))
			e.runFinished(own, end)
		}
		e.logRunFinished(ctx, end.Status, time.Since(began), end.Failure)
	}()
	if e.observed() {
		info.StartedAt = e.clock()
		end.StartedAt = info.StartedAt
	}
	rec = newRecord(e, def, in, persist.startedAt(), persist.ownsLoss, persist.runOwner())
	ctx, own = e.runStarted(ctx, info)
	closeCtx = ctx
	e.logRunStarted(ctx, resumed)
	began = time.Now()

	run := &boardRun{engine: e, def: def, board: hatua.RootBoard, handlers: handlers, trace: []StepResult{}, record: rec, persist: persist, runBranches: make(chan struct{}, e.maxRunBranches)}
	next, err := run.steps(ctx, scope, def.Steps)
	// failure is what the record names the run's failure by: the error of the
	// Step that stopped it, before the cancellation is unwrapped from it or a
	// failed final commit joined to it, so the record redacts it as it redacted
	// that Step's.
	failure := err

	result := Result{Steps: run.trace, Vars: scope.currentVars(), Ended: next == flowEnd}
	var cancelled *cancelError
	var stepErr *StepError
	var ceiling *RepeatCeilingError
	switch {
	case err == nil && next == flowPark:
		result.Status = StatusWaiting
	case err == nil:
		result.Status = StatusSucceeded
	case persist.ownsLoss(err):
		result.Status = StatusFailed
		if errors.As(err, &cancelled) {
			err = cancelled.err
		}
	case errors.As(err, &cancelled):
		result.Status, err = StatusCancelled, cancelled.err
	default:
		result.Status = StatusFailed
	}
	if persist.session != nil {
		final = true
		// The run's own lost Session is not written through again. A run whose final
		// commit fails has not durably recorded its end, whatever that end
		// was, and another worker may already own it, so it fails as a lost
		// Session. The error still carries the run's own failure or
		// cancellation, joined after the loss.
		if !persist.ownsLoss(err) {
			if commitErr := persist.finish(ctx, result.Status); commitErr != nil {
				result.Status, err = StatusFailed, errors.Join(commitErr, err)
				if failure == nil {
					failure = commitErr
				}
			}
		}
	}
	stopped := ownedStop(err, persist.runOwner())
	switch {
	case err == nil:
	case errors.As(err, &stepErr):
		result.FailedStep = stepErr.StepID
	case errors.As(err, &ceiling):
		result.FailedStep = ceiling.StepID
	case stopped != nil:
		result.FailedStep = stopped.stepID
	}
	result.Err = err
	if result.Status == StatusSucceeded && result.Ended {
		result.Outcome = persist.endedWith()
	}
	// The Result is kept before the Session's Close, the recorder, the
	// Observers or the log handler runs, so a panic out of one still leaves the
	// worker the Result of the run its final commit stored, rather than a
	// failure the Store contradicts.
	persist.keep(result)
	// The Session is let go before the record ends, so a Host acting on the
	// finished record WithRecorder hands it finds the run free.
	release()
	// The record is settled and the Result kept again with it before the
	// recorder is handed the final record, so a recorder that panics on it
	// still leaves the worker a Result carrying its Execution, and the deferred
	// recovery does not rewrite as failed a run the Store holds as ended or
	// parked.
	rec.settle(result.Status, result.Outcome, failure)
	result.Execution = rec.execution()
	persist.keep(result)
	end.Status, end.FinishedAt = result.Execution.Status, rec.finished
	if result.Status != StatusSucceeded {
		end.Failure = observedFailure(failure, persist)
	}
	ended = true
	rec.announce()
	return result, err
}

// openSession starts the Execution Session of p's run on the Runner's Store
// and creates the run's Run State at Version 0. A Session started for a Run
// State it could not create is closed again. The keepalive renewing the
// Session is started by walk, before the run's Observers are told RunStarted.
func (e *engine) openSession(ctx context.Context, p *persister) error {
	session, err := e.store.StartSession(ctx, p.runID, e.sessionTTL)
	if err != nil {
		return fmt.Errorf("runner: run %q: start execution session: %w", p.runID, err)
	}
	p.session = session
	if err := p.write(ctx); err != nil {
		closeSession(ctx, session, e.sessionTTL)
		return fmt.Errorf("runner: run %q: create run state: %w", p.runID, err)
	}
	return nil
}

// closeSession closes session on a detached context bounded by ttl. Closing
// hands the run on at once; a Close that fails or runs out of time leaves the
// Session to lapse at the end of its ttl, which ends the hold all the same.
func closeSession(ctx context.Context, session Session, ttl time.Duration) {
	closeCtx, cancel := detached(ctx, ttl)
	defer cancel()
	_ = session.Close(closeCtx)
}

// detached is ctx with neither its cancellation nor its deadline, bounded
// instead by ttl, the Session's. The Store calls that record and end a run —
// Commit and Close — run on it: a cancelled run still makes them, so what
// succeeded is persisted and the Session let go, and a Store stalled on its
// backend still cannot hold the run's goroutine past ttl. The bound reaches
// only a Store that honours its context.
func detached(ctx context.Context, ttl time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), ttl)
}

// keepAlive renews session on a ticker of ttl/3 from clock until stop is
// called. A Renew that fails before stop calls lost with its error and ends
// the keepalive; one cut short by stop does not. Each Renew is bounded by ttl:
// one that has not returned by then fails and loses the Session, which has
// lapsed by then unless that Renew reached the Store. The returned stop
// returns once the keepalive's goroutine has exited, so no Renew is in flight
// or still to come.
//
// Each Renew carries ctx's values but not its cancellation or deadline: a
// cancelled run still holds its Session until its walk has finished and its
// final commit is made. Without that, a Handler that ignores its context
// outlives the Session, and another worker can take the run and run the same
// Step again beside it.
func keepAlive(ctx context.Context, clock resourceClock, session Session, ttl time.Duration, lost func(error)) (stop func()) {
	interval := ttl / 3
	if interval <= 0 {
		interval = ttl
	}
	ticker := clock.NewTicker(interval)
	renewCtx, end := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C():
				if err := renew(renewCtx, session, ttl); err != nil {
					if renewCtx.Err() == nil {
						lost(err)
					}
					return
				}
			}
		}
	}()
	return func() {
		end()
		<-done
		ticker.Stop()
	}
}

// renew renews session on a context ctx bounds by ttl.
func renew(ctx context.Context, session Session, ttl time.Duration) error {
	renewCtx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()
	return session.Renew(renewCtx)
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
// resuming drops the validator's diagnostics about a schedule Trigger's cron
// and time zone. They govern when a run starts, which a resumed run is past, so
// refusing on them strands it, even over a schedule that did not start it.
//
// It returns the Handler for every Host verb on those Boards, looked up once,
// so the run executes exactly the Handlers it checked.
func (e *engine) check(def hatua.Definition, resuming bool) (map[string]Handler, error) {
	validity := hatua.ValidateDefinition(def, e.manifests, hatua.Inputs{Context: e.context, Functions: e.hostSpecs})
	diagnostics := validity.All
	if resuming {
		diagnostics = slices.DeleteFunc(diagnostics, func(d hatua.Diagnostic) bool { return aboutSchedule(def, d) })
	}
	if len(diagnostics) > 0 {
		return nil, &InvalidDefinitionError{Diagnostics: diagnostics}
	}

	boards := reachableBoards(def)
	if err := checkIDs(def, boards); err != nil {
		return nil, err
	}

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
	missing := map[string]bool{}
	for _, board := range boards {
		hatua.WalkSteps(board.Steps, func(step hatua.Step) {
			if _, call := hatua.BlockIDOf(step.Use); call {
				return
			}
			if strings.HasPrefix(step.Use, corePrefix) || handlers[step.Use] != nil || missing[step.Use] {
				return
			}
			h, err := e.registry.Lookup(step.Use)
			if err != nil {
				missing[step.Use] = true
				return
			}
			handlers[step.Use] = h
		})
	}
	if len(missing) > 0 {
		return nil, &MissingHandlersError{Verbs: slices.Sorted(maps.Keys(missing))}
	}
	return handlers, nil
}

// aboutSchedule reports whether d is about the cron or time zone of one of
// def's schedule Triggers.
func aboutSchedule(def hatua.Definition, d hatua.Diagnostic) bool {
	return (d.FieldKey == "cron" || d.FieldKey == "timezone") &&
		slices.ContainsFunc(def.Triggers, func(t hatua.Trigger) bool {
			return t.ID == d.TriggerID && t.Use == hatua.ScheduleVerb
		})
}

// checkIDs refuses, with an *UnsafeIDError, the first id holding a Path
// separator among def's Triggers and every Step on boards. The SDK's loader
// holds every id to an identifier, but a Definition built in Go reaches the
// engine without passing through it, and a Path is only unique while no id it
// joins holds a separator. A Block's id needs no check here: a Block is
// reached only by a `block.<id>` call, and the validator refuses one whose id
// is not an identifier as COMPONENT_MALFORMED.
func checkIDs(def hatua.Definition, boards []hatua.Board) error {
	for _, trigger := range def.Triggers {
		if strings.ContainsAny(trigger.ID, pathSeparators) {
			return &UnsafeIDError{Kind: "trigger", ID: trigger.ID}
		}
	}
	for _, board := range boards {
		var unsafe *UnsafeIDError
		hatua.WalkSteps(board.Steps, func(step hatua.Step) {
			if unsafe == nil && strings.ContainsAny(step.ID, pathSeparators) {
				unsafe = &UnsafeIDError{Kind: "step", ID: step.ID, Board: board.ID}
			}
		})
		if unsafe != nil {
			return unsafe
		}
	}
	return nil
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

// executable reports whether the engine can run step on board: a `core.fork`
// holding only Branches, whether it runs them concurrently or not, a
// `core.repeat` or `core.for_each` holding only a body, a `core.try` holding
// only a body and a handler, or a leaf that is a `core.end`, `core.fail`,
// `core.stop`, `core.set_var`, `core.map`, `core.wait`, `core.signal`, a Block
// call, a `core.return` on a Block's Board, or a Host verb.
//
// A `core.return` on the root Board has no Block call to end.
func executable(board hatua.BoardID, step hatua.Step) bool {
	if step.Use == hatua.ForkVerb {
		return len(step.Steps) == 0 && len(step.Handler) == 0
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
	case EndVerb, hatua.FailVerb, hatua.StopVerb, hatua.SetVarVerb, hatua.MappingVerb, hatua.WaitVerb, hatua.SignalVerb:
		return true
	case hatua.ReturnVerb:
		return board != hatua.RootBoard
	}
	if _, call := hatua.BlockIDOf(step.Use); call {
		return true
	}
	return !strings.HasPrefix(step.Use, corePrefix)
}

// checkPayload refuses a payload that does not carry what trigger declares.
// A `core.manual` needs every declared input present, not null, and of its
// declared type, at every level of `of`. A `core.schedule` needs `at`, the
// scheduled instant, as a datetime the SDK accepts. Any other Trigger is
// Host-defined, and its payload is taken as given.
func checkPayload(trigger hatua.Trigger, payload map[string]any) error {
	var misfits []PayloadInput
	switch trigger.Use {
	case hatua.ManualVerb:
		checkInputs(hatua.ManualInputs(trigger), normalizeMap(payload), "", &misfits)
	case hatua.ScheduleVerb:
		checkScheduledAt(normalizeMap(payload)["at"], &misfits)
	}
	if len(misfits) > 0 {
		return &PayloadError{Trigger: trigger.ID, Inputs: misfits}
	}
	return nil
}

// checkScheduledAt appends a misfit unless at is a datetime: a time.Time, or
// text that `dt.parse` accepts.
func checkScheduledAt(at any, misfits *[]PayloadInput) {
	want := PayloadInput{Path: "at", Want: string(expressions.TypeDatetime)}
	switch v := at.(type) {
	case nil:
	case time.Time:
		return
	case string:
		if expressions.ValidInstantText(v) {
			return
		}
		want.Got = expressions.TypeOf(v)
	default:
		want.Got = expressions.TypeOf(v)
	}
	*misfits = append(*misfits, want)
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

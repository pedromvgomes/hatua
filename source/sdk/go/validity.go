package hatua

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"hatua.dev/go/expressions"
)

// Whether a Workflow Definition is filled in enough to run — the rules that read
// a step against its Component Manifest, the verbs Hatua interprets
// structurally, the contract a block declares, and the connections a conn field
// may hold.
//
// The mirror of packages/model/src/validity.ts, rule for rule. Every code and
// what it blocks is declared in schemas/definition-diagnostics.yaml and
// generated into both languages, because `blocks` is part of the contract: a
// code that stopped Publish there and merely informed here would let a workflow
// publish from one builder and not another. conformance/definition/rules/ pins
// the pair.
//
// Nothing below walks doc.Steps. WalkDocument yields every step on every Board,
// so a rule written here covers a block's steps by construction — the
// alternative is a validator that reports nothing about three blocks, silently,
// because it only ever looked at the root.

// Diagnostic is one thing wrong with a definition.
type Diagnostic struct {
	Code    DefinitionCode
	Message string
	// Blocks says what this stops: publish never blocks editing, edit is
	// reserved for what ordinary building cannot produce.
	Blocks Blocks
	StepID string
	// TriggerID is set instead of StepID when the subject is a trigger.
	TriggerID string
	// BlockID says which Board the subject sits on, set ALONGSIDE StepID
	// because ids are Board-local. Set on its own when the subject is the block
	// itself.
	BlockID      string
	ConnectionID string
	FieldKey     string
}

// Validity is every rule's output, indexed the way a caller needs it.
type Validity struct {
	// ByStep holds diagnostics keyed by StepKey — Board and id together,
	// because a block's `ret` and another block's `ret` are two steps.
	ByStep map[string][]Diagnostic
	// ByTrigger holds the same for triggers, which are not steps.
	ByTrigger map[string][]Diagnostic
	// ByBlock holds what belongs to a block rather than to any step in it.
	ByBlock map[string][]Diagnostic
	// ByConnection holds what belongs to a connection rather than to any step
	// using it — a name the workflow declares and nothing ever wired. Filed once
	// here rather than raised at every field pointing at it, so a publish gate
	// does not count one connection five times because five steps use it.
	ByConnection map[string][]Diagnostic
	// All is everything, in the order the rules ran. Returned rather than left
	// to a caller to flatten out of ByStep: a diagnostic about a trigger has no
	// StepID, so flattening the step map silently drops it.
	All []Diagnostic
}

// StepKey is one string naming one step, for a caller that needs a flat key.
//
// Minted here rather than concatenated at each call site, and matching the
// TypeScript `stepKey`: `/` is safe because the schema holds every id to an
// identifier, which cannot contain one.
func StepKey(board BoardID, id string) string {
	if board == RootBoard {
		return id
	}
	return board + "/" + id
}

// raise builds one diagnostic, taking Blocks from the declaration rather than
// restating it.
func raise(code DefinitionCode, subject Diagnostic, fields map[string]string) Diagnostic {
	subject.Code = code
	subject.Message = FormatDefinitionMessage(code, fields)
	subject.Blocks = DefinitionDiagnostics[code].Blocks
	return subject
}

// Inputs are the facts a rule needs that the Workflow Definition does not hold.
//
// One struct rather than a parameter each, because there is now more than one
// and Go has no default arguments — and because what unites them is exactly
// that: each comes from the caller's environment rather than from the document,
// and each may legitimately be absent.
type Inputs struct {
	// Context is the Run Context keys. Scope rather than a verb: `run.*` is on
	// every Board, and a checker that was not given them would report every one
	// as naming nothing.
	Context []ContextKey
	// Connections is what the Host says each established connection is. Its
	// Known field decides whether the two connection codes that need a type are
	// reported at all; every other rule runs either way.
	Connections ConnectionTypes
	// Functions are the Host's own function declarations, checked beside
	// Hatua's: a call to one gets arity and argument-type checking and its
	// declared return type. Declarations only — validation never runs a
	// function, so no implementation is asked for (ADR-0010).
	Functions []expressions.FunctionSpec
}

// ValidateDefinition runs every rule over every Board.
//
// Manifests are indexed by Use, with the SDK's manifest for every core verb the
// caller does not declare itself (CoreManifests); a caller's own core.* manifest
// wins. A runner holding no manifests still gets the structural and block rules
// and every rule over core steps and triggers; for a Host verb it holds no
// manifest for, the rules that read a manifest report nothing rather than
// guessing.
//
// Inputs is variadic so a runner holding neither Run Context keys nor connection
// types calls this unchanged. Absence narrows the pass and never stops it: a
// caller that cannot describe a connection still gets every rule that reads the
// document, which is the whole difference between "we cannot check this" and "we
// will not check anything". See ADR-0022.
func ValidateDefinition(doc Definition, manifests []Manifest, inputs ...Inputs) Validity {
	manifests = withCoreManifests(manifests)
	byUse := indexByUse(manifests)

	var in Inputs
	if len(inputs) > 0 {
		in = inputs[0]
	}

	all := []Diagnostic{}
	all = append(all, UnknownComponents(doc, byUse)...)
	all = append(all, MissingRequiredFields(doc, byUse)...)
	all = append(all, MalformedContainers(doc, manifests)...)
	all = append(all, ReturnsInConcurrentBranches(doc)...)
	all = append(all, MisplacedPolicies(doc)...)
	all = append(all, BlockRules(doc)...)
	all = append(all, MalformedTriggerInputs(doc)...)
	all = append(all, MalformedSchedules(doc)...)
	all = append(all, ExpressionRules(doc, manifests, in.Context, in.Functions)...)
	all = append(all, UnresolvedConnections(doc)...)
	all = append(all, MismatchedConnections(doc, byUse, in.Connections)...)

	found := Validity{
		ByStep:       map[string][]Diagnostic{},
		ByTrigger:    map[string][]Diagnostic{},
		ByBlock:      map[string][]Diagnostic{},
		ByConnection: map[string][]Diagnostic{},
		All:          all,
	}
	for _, d := range all {
		switch {
		case d.StepID != "":
			key := StepKey(d.BlockID, d.StepID)
			found.ByStep[key] = append(found.ByStep[key], d)
		case d.TriggerID != "":
			found.ByTrigger[d.TriggerID] = append(found.ByTrigger[d.TriggerID], d)
		case d.BlockID != "":
			found.ByBlock[d.BlockID] = append(found.ByBlock[d.BlockID], d)
		// Last, because a connection is the subject of a fault only when no step
		// or trigger is. A conn field's diagnostic names both, and the row
		// holding the field is where somebody can act on it.
		case d.ConnectionID != "":
			found.ByConnection[d.ConnectionID] = append(found.ByConnection[d.ConnectionID], d)
		}
	}
	return found
}

// FieldVisible says whether a field is shown, and therefore whether it can be
// missing.
//
// `when: [otherKey, value]` shows a field only while another field equals a
// value. Counting a hidden field as unfilled would mark a step invalid for a
// field the user cannot see, let alone fill.
func FieldVisible(field Field, values map[string]any) bool {
	if len(field.When) < 2 {
		return true
	}
	return scalarText(values[field.When[0]]) == field.When[1]
}

// scalarText renders a value the way the TypeScript side's String(…) does, so
// the two agree about what a `when` matches.
func scalarText(value any) string {
	switch held := value.(type) {
	case nil:
		return ""
	case string:
		return held
	case bool:
		if held {
			return "true"
		}
		return "false"
	case float64:
		return strings.TrimSuffix(fmt.Sprintf("%v", held), ".0")
	default:
		return fmt.Sprintf("%v", held)
	}
}

// Blank: a string of nothing but whitespace, by the ECMAScript String.prototype.trim
// set so the builder and this validator agree on every string. strings.TrimSpace
// differs at U+0085 (trimmed there, not by ECMAScript) and U+FEFF (the reverse).
func Blank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool {
		switch {
		case r >= 0x09 && r <= 0x0D, r == ' ', r == 0xA0, r == 0x1680,
			r >= 0x2000 && r <= 0x200A, r == 0x2028, r == 0x2029,
			r == 0x202F, r == 0x205F, r == 0x3000, r == 0xFEFF:
			return true
		}
		return false
	}) == ""
}

// unfilled: empty means empty — absent, nil, or a string of nothing but
// whitespace. `false` and `0` are values.
func unfilled(value any) bool {
	switch held := value.(type) {
	case nil:
		return true
	case string:
		return Blank(held)
	case []any:
		return len(held) == 0
	default:
		return false
	}
}

// resumeAbsent: scalar absence for the waiting verbs' resume fields and a
// schedule's cron — nil or a string of nothing but whitespace. Any other value,
// an empty list included, is supplied and has to be valid.
func resumeAbsent(value any) bool {
	switch held := value.(type) {
	case nil:
		return true
	case string:
		return Blank(held)
	default:
		return false
	}
}

// MissingRequiredFields reports required fields with nothing in them.
//
// A call and a core.return are checked against a declaration rather than a
// manifest — `block.<id>`'s fields are the block's params, and a return's are
// the block's outputs. Every declaration is required: it IS the contract.
func MissingRequiredFields(doc Definition, byUse map[string]Manifest) []Diagnostic {
	out := []Diagnostic{}

	declared := func(subject Diagnostic, declarations []Declaration, values map[string]any) {
		for _, declaration := range declarations {
			if !unfilled(values[declaration.K]) {
				continue
			}
			subject.FieldKey = declaration.K
			out = append(out, raise(CodeFieldRequired, subject, map[string]string{
				"label": declaration.Label,
			}))
		}
	}

	fromManifest := func(subject Diagnostic, use string, values map[string]any) {
		manifest, held := byUse[use]
		// Unknown components are reported once, by their own rule. Guessing that
		// every field is missing would bury that one diagnostic under ten.
		if !held {
			return
		}
		for _, field := range manifest.Fields {
			if !field.Req || !FieldVisible(field, values) {
				continue
			}
			if !unfilled(values[field.K]) {
				continue
			}
			subject.FieldKey = field.K
			out = append(out, raise(CodeFieldRequired, subject, map[string]string{
				"label": field.Label,
			}))
		}
	}

	WalkDocument(doc, func(ref StepRef, step Step) {
		subject := Diagnostic{StepID: step.ID, BlockID: ref.Board}
		values := step.With

		if called, ok := BlockIDOf(step.Use); ok {
			// A call to a block nothing declares has its own rule; there is no
			// contract to hold its fields to.
			if block := BlockOf(doc, called); block != nil {
				declared(subject, block.Params, values)
			}
			return
		}

		if step.Use == ReturnVerb {
			if ref.Board != RootBoard {
				if block := BlockOf(doc, ref.Board); block != nil {
					declared(subject, block.Outputs, values)
				}
			}
			return
		}

		if step.Use == SetVarVerb {
			// Structural, for the reason a return's fields are: what a
			// core.set_var takes is a var key and a value typed by the var that
			// key names, and no manifest knows which Board a step is on. Its
			// manifest declares no fields at all, so without this a set_var with
			// nothing in it reports nothing.
			for _, field := range setVarFields {
				if !unfilled(values[field.key]) {
					continue
				}
				subject.FieldKey = field.key
				out = append(out, raise(CodeFieldRequired, subject, map[string]string{
					"label": field.label,
				}))
			}
			return
		}

		fromManifest(subject, step.Use, values)
	})

	for _, trigger := range doc.Triggers {
		before := len(out)
		fromManifest(Diagnostic{TriggerID: trigger.ID}, trigger.Use, trigger.With)

		// Structural, as a set_var's fields are: a schedule needs a cron (ADR-0031)
		// under a Host's manifest that omits, hides or leaves it optional.
		if trigger.Use == ScheduleVerb && unfilled(trigger.With["cron"]) &&
			!slices.ContainsFunc(out[before:], func(d Diagnostic) bool { return d.FieldKey == "cron" }) {
			out = append(out, raise(CodeFieldRequired,
				Diagnostic{TriggerID: trigger.ID, FieldKey: "cron"},
				map[string]string{"label": "Schedule"},
			))
		}
	}

	return out
}

// setVarFields is what a core.set_var takes. Labels rather than keys in the
// message, matching every other required-field diagnostic — the sentence is read
// by someone looking at a form, not at YAML.
var setVarFields = []struct{ key, label string }{
	{"key", "Variable"},
	{"value", "Value"},
}

// listReferenceOf is the path a loop's List names, when it names exactly one
// value and nothing else.
func listReferenceOf(step Step) string {
	template, ok := step.With[ForEachListField].(string)
	if !ok {
		return ""
	}
	return expressions.SourceReference(template)
}

// loopListType is the declared type of what a loop's List names.
//
// Deliberately the same read LoopElementType performs, one step short of taking
// the element: the diagnostic and the binding must agree about which lists are
// lists, and two readings of one field are two answers waiting to disagree — a
// loop reported as iterating a number while `item` resolved anyway, or the
// reverse.
func loopListType(
	doc Definition,
	board BoardID,
	step Step,
	manifests []Manifest,
) (expressions.TypeNode, bool) {
	path := listReferenceOf(step)
	if path == "" {
		return expressions.TypeNode{}, false
	}
	return TypeAtPath(ScopeFor(doc, StepRef{Board: board, ID: step.ID}, manifests, nil), path)
}

// UnknownComponents reports a step or a trigger whose verb is malformed or
// nothing declares. A verb outside the grammar is COMPONENT_MALFORMED and is
// looked up no further.
//
// The two roots fail differently, so they are two codes. A `component.*` or
// `core.*` verb nothing declares blocks editing, because building cannot produce
// it. A `block.*` verb naming nothing blocks Publish only: renaming or deleting
// a block is ordinary building.
func UnknownComponents(doc Definition, byUse map[string]Manifest) []Diagnostic {
	out := []Diagnostic{}
	// The highest declared version's name, so the problem names the Component by
	// what the user reads; the verb itself when no version is declared.
	nameOf := func(use string, kind ManifestKind) string {
		if versions := VersionsOf(byUse, use, kind); len(versions) > 0 && versions[0].Name != "" {
			return versions[0].Name
		}
		return DisplayVerb(use)
	}

	WalkDocument(doc, func(ref StepRef, step Step) {
		use, ok := ParseUse(step.Use)
		if !ok {
			out = append(out, raise(
				CodeComponentMalformed,
				Diagnostic{StepID: step.ID, BlockID: ref.Board},
				map[string]string{"use": step.Use},
			))
			return
		}
		if called, ok := BlockIDOf(step.Use); ok {
			if BlockOf(doc, called) != nil {
				return
			}
			out = append(out, raise(
				CodeBlockUnknown,
				Diagnostic{StepID: step.ID, BlockID: ref.Board},
				map[string]string{"name": called},
			))
			return
		}
		if held, ok := byUse[step.Use]; ok && held.Kind == KindComponent && (use.Root != "core" || coreStepVerbs[step.Use]) {
			return
		}
		out = append(out, raise(
			CodeComponentUnknown,
			Diagnostic{StepID: step.ID, BlockID: ref.Board},
			map[string]string{"name": nameOf(step.Use, KindComponent)},
		))
	})

	for _, trigger := range doc.Triggers {
		use, ok := ParseUse(trigger.Use)
		if !ok {
			out = append(out, raise(
				CodeComponentMalformed,
				Diagnostic{TriggerID: trigger.ID},
				map[string]string{"use": trigger.Use},
			))
			continue
		}
		implemented := use.Root != "core" || trigger.Use == ManualVerb || trigger.Use == ScheduleVerb
		if held, ok := byUse[trigger.Use]; ok && held.Kind == KindTrigger && implemented {
			continue
		}
		out = append(out, raise(
			CodeComponentUnknown,
			Diagnostic{TriggerID: trigger.ID},
			map[string]string{"name": nameOf(trigger.Use, KindTrigger)},
		))
	}

	return out
}

// resumeField is a waiting verb's field that says when the run resumes: a
// duration in milliseconds, or the instant to resume at.
type resumeField struct {
	key      string
	expected string
	valid    func(any) bool
}

// Any string under a `number` field is a Template, and its Slot check owns it.
func validDuration(value any) bool {
	switch held := expressions.Normalize(value).(type) {
	case string:
		return true
	case float64:
		return held > 0 && !math.IsInf(held, 1)
	default:
		return false
	}
}

// A `text` field's value is judged only when it holds no `{{ }}`, because an
// expression is typed by its Slot and checked when it runs.
func validInstant(value any) bool {
	text, ok := value.(string)
	return ok && (strings.Contains(text, "{{") || expressions.ValidInstantText(text))
}

const (
	durationExpected = "a number of milliseconds above zero"
	instantExpected  = "a date and time with an offset, such as 2030-01-31T09:00:00Z"
)

// resumeFields lists each waiting verb's resume fields in the order
// CodeWaitValueInvalid reports them.
var resumeFields = map[string][]resumeField{
	WaitVerb: {
		{key: "for", expected: durationExpected, valid: validDuration},
		{key: "until", expected: instantExpected, valid: validInstant},
	},
	SignalVerb: {{key: "timeout", expected: durationExpected, valid: validDuration}},
}

// MalformedContainers holds the verbs Hatua interprets structurally to what
// they mean. Read from the tree rather than from a manifest, because a manifest
// cannot express them: a fork's branches and a loop's body are positions in the
// document, not fields under `with:`.
func MalformedContainers(doc Definition, manifests []Manifest) []Diagnostic {
	out := []Diagnostic{}

	WalkDocument(doc, func(ref StepRef, step Step) {
		subject := Diagnostic{StepID: step.ID, BlockID: ref.Board}

		if step.Use == ForkVerb {
			// Two codes rather than one message with a branch in it: an empty
			// fork was never configured, a one-branch fork is half-built.
			switch {
			case len(step.Branches) == 0:
				out = append(out, raise(CodeForkHasNoBranches, subject, nil))
			case len(step.Branches) < 2:
				out = append(out, raise(CodeForkNeedsTwoBranches, subject, nil))
			}
		}

		// Only a fork has branches to run at the same time. Publish-blocking
		// rather than refused by the schema, so the document still loads and the
		// diagnostic sits on the Step carrying the key.
		if step.Concurrent != nil && step.Use != ForkVerb {
			out = append(out, raise(CodeConcurrentOnNonFork, subject, nil))
		}

		// Exactly one of `for` and `until` says when the run resumes, and no
		// manifest can state "one of". Both are manifest fields, so an empty
		// string and an absent key read the same.
		if step.Use == WaitVerb && resumeAbsent(step.With["for"]) == resumeAbsent(step.With["until"]) {
			out = append(out, raise(CodeWaitDurationAmbiguous, subject, nil))
		}

		for _, field := range resumeFields[step.Use] {
			value := step.With[field.key]
			if !resumeAbsent(value) && !field.valid(value) {
				subject.FieldKey = field.key
				out = append(out, raise(CodeWaitValueInvalid, subject, map[string]string{
					"expected": field.expected,
				}))
				subject.FieldKey = ""
			}
		}

		// One code for both loop verbs: the mistake is the same and so is the
		// fix, and the message names neither.
		if (step.Use == ForEachVerb || step.Use == RepeatVerb) && len(step.Steps) == 0 {
			out = append(out, raise(CodeLoopHasNoBody, subject, nil))
		}

		// Read from the tree rather than from With, because that is where it
		// lives: FieldKindTypes has no mappable boolean, so a condition under
		// With would type-check as text — see RepeatSlot.
		if step.Use == RepeatVerb && Blank(step.Until) {
			out = append(out, raise(CodeRepeatHasNoCondition, subject, nil))
		}

		// A core.try is two regions, so it is two codes.
		//
		// Not CodeLoopHasNoBody, which reads "this loop repeats nothing" — the
		// right sentence about a for_each and the wrong one about a verb that is
		// not a loop. The fork's pair settled this shape already: separate codes
		// where the missing half differs, because the sentence that helps differs
		// with it.
		if step.Use == TryVerb {
			if len(step.Steps) == 0 {
				out = append(out, raise(CodeTryHasNoBody, subject, nil))
			}
			if len(step.Handler) == 0 {
				out = append(out, raise(CodeTryHasNoHandler, subject, nil))
			}
		}

		// The rule that makes `t: item` observable.
		//
		// List is a `ref` field and FieldKindTypes maps `ref` to unknown, so the
		// ordinary Slot check accepts anything written there — which is how a loop
		// pointed at a number type-checks clean while `item` quietly resolves to
		// nothing and matches everything downstream. Only a statically-KNOWN
		// conflict is reported, matching the lattice everywhere else.
		if step.Use == ForEachVerb {
			if named, found := loopListType(doc, ref.Board, step, manifests); found &&
				named.Type != expressions.TypeList &&
				named.Type != expressions.TypeUnknown &&
				named.Type != expressions.TypeItem {
				name := listReferenceOf(step)
				if name == "" {
					name = ForEachListField
				}
				subject.FieldKey = ForEachListField
				out = append(out, raise(CodeLoopListNotAList, subject, map[string]string{
					"name":   name,
					"actual": string(named.Type),
				}))
				subject.FieldKey = ""
			}
		}

		if step.Use == SetVarVerb {
			key, named := step.With["key"].(string)
			// A missing key is CodeFieldRequired's to report. Resolving an
			// absent one against the Board would say no variable is called ""
			// which names a variable the user never wrote.
			if named && key != "" && VariableOf(doc, ref.Board, key) == nil {
				subject.FieldKey = "key"
				out = append(out, raise(CodeVarUnknown, subject, map[string]string{"name": key}))
			}
		}
	})

	return out
}

// ReturnsInConcurrentBranches reports, anywhere in a branch of a concurrent
// fork, nested forks included, a core.return or core.end
// (CodeReturnInConcurrentBranch) and a core.wait or core.signal
// (CodeWaitInConcurrentBranch). The first two carry a value out, and which
// branch's would win depends on timing; a parked branch would need a resume
// state of its own beside the others. core.fail and core.stop stay legal: the
// first failure cancels the siblings and fails the fork.
//
// A core.return in a block a branch calls returns from that block, not from
// the fork's Board, so it is not reported. A core.end or a wait in that block,
// or in any block it calls in turn, ends or parks the whole run, so it races
// exactly as one written in the branch does: it is reported once, on the call,
// because the same block may be called legally from outside a concurrent
// branch (ADR-0039, ADR-0042).
func ReturnsInConcurrentBranches(doc Definition) []Diagnostic {
	out := []Diagnostic{}
	// blockReaches says whether a step matching is reachable from a block,
	// through every region and every block it calls. seen holds the blocks this
	// search has entered, so a cycle terminates; an unknown id is
	// CodeBlockUnknown's to report.
	var blockReaches func(id string, matching func(string) bool, seen map[string]bool) bool
	blockReaches = func(id string, matching func(string) bool, seen map[string]bool) bool {
		block := BlockOf(doc, id)
		if block == nil || seen[id] {
			return false
		}
		seen[id] = true
		reached := false
		WalkSteps(block.Steps, func(step Step) {
			if reached {
				return
			}
			called, isCall := BlockIDOf(step.Use)
			reached = matching(step.Use) || (isCall && blockReaches(called, matching, seen))
		})
		return reached
	}
	ends := func(use string) bool { return use == EndVerb }
	waits := func(use string) bool { return use == WaitVerb || use == SignalVerb }
	var walk func(board BoardID, steps []Step, concurrent bool)
	walk = func(board BoardID, steps []Step, concurrent bool) {
		for _, step := range steps {
			called, isCall := BlockIDOf(step.Use)
			subject := Diagnostic{StepID: step.ID, BlockID: board}
			if concurrent && (step.Use == ReturnVerb || ends(step.Use) ||
				(isCall && blockReaches(called, ends, map[string]bool{}))) {
				out = append(out, raise(CodeReturnInConcurrentBranch, subject, nil))
			}
			if concurrent && (waits(step.Use) ||
				(isCall && blockReaches(called, waits, map[string]bool{}))) {
				out = append(out, raise(CodeWaitInConcurrentBranch, subject, nil))
			}
			// Once inside a concurrent branch, everything below is: a nested
			// `concurrent: false` fork still runs beside its enclosing siblings.
			inBranch := concurrent || (step.Use == ForkVerb && step.RunsConcurrently())
			for _, branch := range step.Branches {
				walk(board, branch.Steps, inBranch)
			}
			walk(board, step.Steps, concurrent)
			walk(board, step.Handler, concurrent)
		}
	}
	for _, board := range Boards(doc) {
		walk(board.ID, board.Steps, false)
	}
	return out
}

// MisplacedPolicies reports a Policy on a Step that makes no handler call.
//
// A Policy retries one Host handler call in place, and a core.* or block.*
// Step makes none: an outcome node or a container is control flow, and
// retrying a region is core.try's (ADR-0038). Read from the verb's root alone,
// so it needs no manifest and a caller holding none gets it too.
func MisplacedPolicies(doc Definition) []Diagnostic {
	out := []Diagnostic{}
	WalkDocument(doc, func(ref StepRef, step Step) {
		if step.Policy == nil {
			return
		}
		if strings.HasPrefix(step.Use, CorePrefix) || strings.HasPrefix(step.Use, BlockPrefix) {
			out = append(out, raise(CodePolicyNotAllowed, Diagnostic{StepID: step.ID, BlockID: ref.Board}, nil))
		}
	})
	return out
}

// pathTerminators are the verbs after which nothing in the same list runs:
// core.return ends a block, and the other three end the run.
var pathTerminators = map[string]bool{ReturnVerb: true, EndVerb: true, FailVerb: true, StopVerb: true}

// runTerminators are the path terminators that end the run rather than a block.
var runTerminators = map[string]bool{EndVerb: true, FailVerb: true, StopVerb: true}

// alwaysReturns says whether a step list, read from its own root level, always
// reaches a path terminator — a return, or a step that ends the run, which
// discharges a block's obligation to return as surely as a return does.
//
// A call to a block never terminates the caller's path, even when every path
// through the block ends the run: validation reads one Board at a time.
//
// A fork discharges the obligation only when a branch with no `when` does. A
// fork runs every branch whose condition holds, and a branch with one may not
// run, so only an unconditional branch is guaranteed to.
//
// The two loop verbs answer differently, and the difference is the whole rule. A
// core.for_each never discharges it: the list may be empty and the body may
// never run. A core.repeat does, because it tests its Until AFTER the body and
// therefore always runs it once. One question — is this region guaranteed to run
// at all — which is the sibling-branch argument applied to time rather than to
// paths.
func alwaysReturns(steps []Step) bool {
	return alwaysEnds(steps, pathTerminators)
}

// alwaysEnds says whether a step list always reaches one of terminators, by the
// rules alwaysReturns states.
func alwaysEnds(steps []Step, terminators map[string]bool) bool {
	for _, step := range steps {
		if terminators[step.Use] {
			return true
		}
		if step.Use == RepeatVerb {
			if alwaysEnds(step.Steps, terminators) {
				return true
			}
			continue
		}
		// A core.try discharges the obligation only when BOTH regions do, whichever
		// terminator each ends in. A body ending in core.fail hands the path to the
		// handler, so it is the handler that decides whether the path stays open.
		//
		// The body always runs, so on its own it would look like a repeat. But a
		// failure part-way through the body is exactly what a try exists to admit,
		// and that path leaves the body without finishing it and enters the handler
		// instead. So the guarantee is the conjunction: every path out of a try
		// goes through the body OR through the handler, and a region that may skip
		// its return leaves one of them open.
		if step.Use == TryVerb {
			if alwaysEnds(step.Steps, terminators) && alwaysEnds(step.Handler, terminators) {
				return true
			}
			continue
		}
		if step.Use != ForkVerb {
			continue
		}
		// ONE unconditional branch that always ends is enough, because it always
		// runs. Asking every branch instead refuses publish to a Block that does
		// return on every path, and leaves a Step after such a fork unreported
		// when it can never run.
		for _, branch := range step.Branches {
			if !branch.Conditional() && alwaysEnds(branch.Steps, terminators) {
				return true
			}
		}
	}
	return false
}

// stepLists yields every step list in a tree — the root, each branch's, each
// loop body's, and each core.try's handler.
//
// A region missing from here is a region the unreachable-step rule never looks
// at, so a step sitting after a terminator inside a handler would be reported
// by neither language and published by both.
func stepLists(steps []Step, visit func([]Step)) {
	visit(steps)
	for _, step := range steps {
		for _, branch := range step.Branches {
			stepLists(branch.Steps, visit)
		}
		stepLists(step.Steps, visit)
		stepLists(step.Handler, visit)
	}
}

// BlockRules reports what a block carries: repeated names, recursion, where a
// return may sit, and whether one is reached.
//
// Recursion is answered here rather than by a runner's depth limit because
// ADR-0013 refuses it at design time, so both builders refuse the same document
// rather than one of them discovering it in production.
func BlockRules(doc Definition) []Diagnostic {
	out := []Diagnostic{}

	declaredBlocks := map[string]bool{}
	for _, block := range doc.Blocks {
		// A call resolves to the first block under an id, so a second is
		// unreachable — and every other reader would have to agree about which
		// one `block.x` meant.
		if declaredBlocks[block.ID] {
			out = append(out, raise(
				CodeBlockIdDuplicate,
				Diagnostic{BlockID: block.ID},
				map[string]string{"name": block.ID},
			))
		}
		declaredBlocks[block.ID] = true

		for _, side := range []struct {
			name         string
			declarations []Declaration
		}{{"parameter", block.Params}, {"output", block.Outputs}} {
			named := map[string]bool{}
			for _, declaration := range side.declarations {
				if named[declaration.K] {
					out = append(out, raise(
						CodeDeclarationKeyDuplicate,
						Diagnostic{BlockID: block.ID},
						map[string]string{
							"side":  side.name,
							"block": block.ID,
							"name":  declaration.K,
						},
					))
				}
				named[declaration.K] = true
			}
		}
	}

	for _, id := range CyclicBlocks(doc) {
		out = append(out, raise(
			CodeBlockRecursion,
			Diagnostic{BlockID: id},
			map[string]string{"name": id},
		))
	}

	for _, board := range Boards(doc) {
		seen := map[string]bool{}
		WalkSteps(board.Steps, func(step Step) {
			// Ids are scoped to a Board, so two blocks may each hold a `ret`.
			// Two on ONE board make `{{steps.ret}}` name two things, which is
			// the one case a Board cannot disambiguate.
			if seen[step.ID] {
				out = append(out, raise(
					CodeStepIdDuplicate,
					Diagnostic{StepID: step.ID, BlockID: board.ID},
					map[string]string{"name": step.ID},
				))
			}
			seen[step.ID] = true

			if step.Use == ReturnVerb && board.ID == RootBoard {
				out = append(out, raise(CodeReturnOutsideBlock, Diagnostic{StepID: step.ID}, nil))
			}
		})

		stepLists(board.Steps, func(list []Step) {
			stops := -1
			for i := range list {
				if alwaysReturns(list[i : i+1]) {
					stops = i
					break
				}
			}
			if stops == -1 {
				return
			}
			// The step that stops the list names the failure: one that ends the
			// run on every path finishes the workflow, and any other — a return,
			// or a fork mixing a return with an end — hands back a block.
			code := CodeStepAfterReturn
			if alwaysEnds(list[stops:stops+1], runTerminators) {
				code = CodeStepAfterEnd
			}
			for _, step := range list[stops+1:] {
				out = append(out, raise(
					code,
					Diagnostic{StepID: step.ID, BlockID: board.ID},
					nil,
				))
			}
		})

		// A block that declares nothing publishes nothing and needs no return:
		// blocks used for their effects alone are the ordinary case.
		if board.Block != nil && len(board.Block.Outputs) > 0 && !alwaysReturns(board.Steps) {
			out = append(out, raise(
				CodeBlockPathWithoutReturn,
				Diagnostic{BlockID: board.ID},
				map[string]string{"name": board.Block.ID},
			))
		}
	}

	return out
}

// MalformedTriggerInputs reports a core.manual trigger's inputs that cannot be
// read as declarations.
//
// Structural, for the reason core.map's outputs are: the inputs ARE the
// trigger's outputs, and `with:` is a loose map the document schema cannot hold
// to a declaration's shape. Every level of `of` is held to the same three rules,
// and each diagnostic names its input by the dotted path from the top level.
//
// An entry with no name is reported and nothing else about it is: there is no
// path to name it by, and ManualInputs drops it. A named entry is checked for a
// repeated key and for its type independently, so one entry can carry both.
func MalformedTriggerInputs(doc Definition) []Diagnostic {
	out := []Diagnostic{}
	for _, trigger := range doc.Triggers {
		if trigger.Use != ManualVerb {
			continue
		}
		subject := Diagnostic{TriggerID: trigger.ID, FieldKey: ManualInputsField}
		out = malformedInputs(out, subject, trigger.With[ManualInputsField], "")
	}
	return out
}

func malformedInputs(out []Diagnostic, subject Diagnostic, value any, prefix string) []Diagnostic {
	items, ok := value.([]any)
	if !ok {
		return out
	}
	named := map[string]bool{}
	for _, item := range items {
		fields, _ := item.(map[string]any)
		key, _ := fields["k"].(string)
		if Blank(key) {
			out = append(out, raise(CodeTriggerInputKeyMissing, subject, nil))
			continue
		}
		path := prefix + key
		if named[key] {
			out = append(out, raise(CodeTriggerInputKeyDuplicate, subject, map[string]string{"name": path}))
		}
		named[key] = true
		if declared, _ := fields["t"].(string); !declarableType(declared) {
			out = append(out, raise(CodeTriggerInputTypeInvalid, subject, map[string]string{"name": path}))
		}
		out = malformedInputs(out, subject, fields["of"], path+".")
	}
	return out
}

// MalformedSchedules reports a core.schedule trigger whose cron cannot be read or
// whose time zone is not one Hatua knows (ADR-0044).
//
// An absent cron is FIELD_REQUIRED's to report, and an absent or empty time zone
// means UTC. A zone of nothing but whitespace is not empty: a runner looks the
// name up as written.
func MalformedSchedules(doc Definition) []Diagnostic {
	out := []Diagnostic{}
	for _, trigger := range doc.Triggers {
		if trigger.Use != ScheduleVerb {
			continue
		}
		if value := trigger.With["cron"]; !resumeAbsent(value) {
			if cron, ok := value.(string); !ok || !validCron(cron) {
				out = append(out, raise(
					CodeTriggerScheduleCronInvalid,
					Diagnostic{TriggerID: trigger.ID, FieldKey: "cron"},
					nil,
				))
			}
		}
		if value := trigger.With["timezone"]; value != nil && value != "" {
			if zone, ok := value.(string); !ok || !slices.Contains(timeZones, zone) {
				out = append(out, raise(
					CodeTriggerScheduleTimezoneUnknown,
					Diagnostic{TriggerID: trigger.ID, FieldKey: "timezone"},
					nil,
				))
			}
		}
	}
	return out
}

// coreDeclarations is Hatua's own functions, as declarations without
// implementations.
//
// Built from CoreFunctionSpecs rather than CoreFunctions(), which pairs each
// declaration with the code that runs it: checking reads a spec for arity and
// argument types and never calls one, so a builder validating a document has no
// use for the implementations. It is the base functionDeclarations lays a Host's
// declarations over.
func coreDeclarations() expressions.Registry {
	registry := expressions.Registry{}
	for _, spec := range expressions.CoreFunctionSpecs {
		registry[spec.Qualified] = expressions.RegisteredFunction{Spec: spec}
	}
	return registry
}

// functionDeclarations is every function a Template may call: Hatua's, and the
// Host's laid over them.
//
// A Host spec is keyed by its Namespace and Name, and its Qualified is derived
// from the two rather than read — a Qualified that disagreed with them would
// check a call under one name and run it under another.
//
// A key declared twice, against a core function or between two Host specs, is a
// collision, reported rather than settled: either answer is a workflow that
// checks differently depending on which declaration came first, and neither is
// discoverable from the workflow itself. The first declaration stays the one
// calls are checked against, so a collision is one diagnostic and not one more
// at every call. It has no step to sit on, so it carries no subject.
func functionDeclarations(host []expressions.FunctionSpec) (expressions.Registry, []Diagnostic) {
	registry := coreDeclarations()
	collisions := []Diagnostic{}
	for _, spec := range host {
		spec.Qualified = spec.Namespace + "." + spec.Name
		if _, clash := registry[spec.Qualified]; clash {
			found := expressions.NewDiagnostic(expressions.CodeExprFunctionCollision, 0,
				map[string]string{"name": spec.Qualified})
			collisions = append(collisions, Diagnostic{
				Code:    DefinitionCode(found.Code),
				Message: found.Message,
				Blocks:  BlocksPublish,
			})
			continue
		}
		registry[spec.Qualified] = expressions.RegisteredFunction{Spec: spec}
	}
	return registry, collisions
}

// ExpressionRules checks every Template on every Board against the type its
// field declares and the scope its step can see.
//
// The rule family that reaches into the expressions package: that package owns
// the grammar and the checking, and this owns the walk — "which Templates are
// there, and what may each of them address" is a question about a Workflow
// Definition.
//
// Errors only. An expression diagnostic carries a severity, and a warning
// informs without blocking anything; a Diagnostic here carries Blocks instead,
// whose two values both block something, so a warning has nothing to become.
//
// Steps only. A trigger's fields and a variable's initial value are Templates
// too, and neither has a scope anyone has defined — ScopeFor takes a StepRef
// because a scope is a position in a tree, and a trigger is upstream of every
// position.
//
// The manifests are read with the SDK's core set behind them, as
// ValidateDefinition reads them, so a core.for_each's `item` and a core.try's
// `error` are in scope whether or not the caller declares those verbs.
//
// The functions are the Host's declarations, laid over Hatua's own; with none,
// a Template may call only Hatua's.
func ExpressionRules(
	doc Definition,
	manifests []Manifest,
	context []ContextKey,
	hostFunctions []expressions.FunctionSpec,
) []Diagnostic {
	manifests = withCoreManifests(manifests)
	byUse := indexByUse(manifests)
	functions, out := functionDeclarations(hostFunctions)

	WalkDocument(doc, func(ref StepRef, step Step) {
		var scope []expressions.ScopeEntry
		built := false

		check := func(slot expressions.Slot) {
			// A blank Template is not a wrong one. Whether a field may be left
			// empty is req:'s business, and whether a repeat may have no
			// condition is RepeatHasNoCondition's — both already say so.
			// Checking it too reports "blank is not a boolean" beside "this has
			// no condition", which is one gap described twice.
			if Blank(slot.Template) {
				return
			}
			if !built {
				scope = ScopeFor(doc, ref, manifests, context)
				built = true
			}
			for _, found := range expressions.Validate(slot.Template, slot.ExpectedType,
				expressions.CheckContext{Scope: scope, Functions: functions}) {
				if found.Severity != expressions.SeverityError {
					continue
				}
				out = append(out, Diagnostic{
					Code:     DefinitionCode(found.Code),
					Message:  found.Message,
					Blocks:   BlocksPublish,
					StepID:   step.ID,
					BlockID:  ref.Board,
					FieldKey: slot.Name,
				})
			}
		}

		for _, slot := range SlotsForStep(doc, ref.Board, step, byUse[step.Use]) {
			check(slot)
		}

		// A `core.try` retry field's text is a Template, checked above; any
		// other literal has no Slot and has to be a number as written.
		if step.Use == TryVerb {
			for _, key := range []string{"attempts", "backoff_ms"} {
				value := step.With[key]
				if _, template := value.(string); template || value == nil {
					continue
				}
				if actual := expressions.TypeOf(value); actual != expressions.TypeNumber {
					found := expressions.NewDiagnostic(expressions.CodeExprTypeMismatch, 0, map[string]string{
						"name": key, "expected": string(expressions.TypeNumber), "actual": string(actual),
					})
					out = append(out, Diagnostic{
						Code:     DefinitionCode(found.Code),
						Message:  found.Message,
						Blocks:   BlocksPublish,
						StepID:   step.ID,
						BlockID:  ref.Board,
						FieldKey: key,
					})
				}
			}
		}

		// A branch's condition and a loop's termination test sit beside Steps
		// rather than under With, which is what lets them be boolean at all —
		// FieldKindTypes has no mappable boolean. So no manifest names them and
		// SlotsForStep cannot yield them.
		for _, branch := range step.Branches {
			if branch.Conditional() {
				check(WhenSlot(branch.When))
			}
		}
		if step.Until != "" {
			check(RepeatSlot(step.Until))
		}
	})
	return out
}

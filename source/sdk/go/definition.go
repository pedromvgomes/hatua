package hatua

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Types mirroring schemas/workflow-definition.schema.yaml.
//
// Hand-written rather than generated: the conformance corpus, not codegen, is
// what proves these agree with the TypeScript side.

// Status of one version. A workflow has at most one Published and at most one
// Draft at a time; publishing archives the outgoing version.
type Status string

const (
	StatusPublished Status = "published"
	StatusDraft     Status = "draft"
	StatusArchived  Status = "archived"
)

// Definition is a Workflow Definition — read and written by the builder.
//
// LoadDefinition is the entry point for a definition that comes from outside the
// process: it holds the document to its alias budget. Decoding a Definition
// directly with yaml.Unmarshal or a yaml.Decoder skips that budget, because each
// Variable, and each Trigger's and Step's `with`, decodes through a decoder of
// its own.
type Definition struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`
	Version int    `yaml:"version"`
	Status  Status `yaml:"status"`

	Connections []Connection `yaml:"connections,omitempty"`
	Triggers    []Trigger    `yaml:"triggers,omitempty"`
	Vars        []Variable   `yaml:"vars,omitempty"`
	Blocks      []Block      `yaml:"blocks,omitempty"`
	Steps       []Step       `yaml:"steps"`
}

// Block is a named, reusable sequence invoked as `use: block.<id>`.
//
// It reads only what it declares plus the Run Context — not the workflow's
// triggers, not its vars. That contract is what lets a block be reached from
// many call sites while scope stays an exact walk rather than an intersection
// over paths, which is the whole distinction between a call and a jump
// (ADR-0013).
//
// Step ids are scoped to the block, so two blocks may each hold a step called
// `ret`, and its own Vars are rebuilt on every invocation.
type Block struct {
	ID      string        `yaml:"id"`
	Name    string        `yaml:"name,omitempty"`
	Params  []Declaration `yaml:"params,omitempty"`
	Outputs []Declaration `yaml:"outputs,omitempty"`
	Vars    []Variable    `yaml:"vars,omitempty"`
	Steps   []Step        `yaml:"steps"`
}

// Declaration is one parameter or one output. Spelled {k, label, t, of} exactly
// as a Component Manifest's output and a Run Context key are, so outputsToType
// types a parameter with no new code.
//
// T deliberately excludes `item`: that is the for-each escape hatch, resolved by
// following a loop's list back to its source output, and a parameter is not the
// output of anything.
type Declaration struct {
	K     string        `yaml:"k"`
	Label string        `yaml:"label"`
	T     string        `yaml:"t"`
	Of    []Declaration `yaml:"of,omitempty"`
}

// Connection holds only an opaque handle. Everything shown to a user comes from
// the Host describing that ref, so nothing cached here can go stale. A nil Ref
// means the connection was never established, which blocks publish but not
// editing.
type Connection struct {
	ID  string  `yaml:"id"`
	Ref *string `yaml:"ref"`
}

// Trigger starts a workflow. Triggers are not Steps: a workflow may declare
// several, addressed by name, and their declared outputs are the workflow's
// parameter contract.
type Trigger struct {
	ID   string `yaml:"id"`
	Use  string `yaml:"use"`
	Name string `yaml:"name,omitempty"`
	With With   `yaml:"with,omitempty"`
}

// Variable is Board-scoped mutable state: the workflow's at the root, a block's
// inside one.
//
// T is declared rather than read off Value, which is the decision core.set_var
// forced. Value is only the FIRST value — a core.set_var writes the same
// variable from a step — so a type inferred from the literal in the document
// would be a claim about one moment in an execution rather than about the
// variable, and every downstream check was answered against it (ADR-0013).
//
// NOT a Declaration: a declaration is a contract with nothing in it, and a
// variable's key is its own label. T and Of are spelled identically so one
// function reads both.
type Variable struct {
	Key   string        `yaml:"key"`
	T     string        `yaml:"t"`
	Of    []Declaration `yaml:"of,omitempty"`
	Value any           `yaml:"value"`
}

// UnmarshalYAML reads a variable's `value` as the builder does: a plain `<<` is
// a key named `<<`, and under `t: text` an unquoted timestamp is its text (see
// With.UnmarshalYAML). A datetime variable keeps a time.Time, which a runner
// accepts where it refuses text.
//
// The limit: a timestamp nested in an `object` or `list` value is a time.Time
// here and a string to the builder.
//
// The keys, `of`'s included, are checked here because a Node's Decode does not
// inherit KnownFields, so an unknown key would be dropped silently.
func (v *Variable) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: variable must be a mapping", node.Line)
	}
	if err := knownKeys(node, "variable", "key", "t", "of", "value"); err != nil {
		return err
	}
	t := deref(valueOf(node, "t"))
	retagged := map[*yaml.Node]string{}
	retagAsText(valueOf(node, "value"), t != nil && t.Value == "text", map[*yaml.Node]bool{}, retagged)
	defer restoreTags(retagged)
	type plain Variable
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	// After the decode, which refuses an alias cycle that would not end this walk.
	if err := knownDeclarationKeys(valueOf(node, "of")); err != nil {
		return err
	}
	*v = Variable(decoded)
	return nil
}

// knownDeclarationKeys holds each declaration in a sequence, and each one
// nested under it, to Declaration's keys.
func knownDeclarationKeys(declarations *yaml.Node) error {
	for _, item := range itemsOf(declarations) {
		item = deref(item)
		if item.Kind != yaml.MappingNode {
			continue
		}
		if err := knownKeys(item, "declaration", "k", "label", "t", "of"); err != nil {
			return err
		}
		if err := knownDeclarationKeys(valueOf(item, "of")); err != nil {
			return err
		}
	}
	return nil
}

// knownKeys refuses a mapping key that is not a plain string naming one of
// known. A `<<` merge key is tagged !!merge, and an alias key carries its
// anchor's name in Value.
func knownKeys(node *yaml.Node, what string, known ...string) error {
	for i := 0; i < len(node.Content); i += 2 { // key, value pairs
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" {
			return fmt.Errorf("line %d: %s keys must be plain scalars", key.Line, what)
		}
		if !slices.Contains(known, key.Value) {
			return fmt.Errorf("line %d: field %s not found in %s", key.Line, key.Value, what)
		}
	}
	return nil
}

// Step is one node of the tree. Steps nest through Branches (forks) and Steps
// (loops); they are never an arbitrary graph. There is no position data, by
// design — layout is derived on every render.
type Step struct {
	ID       string   `yaml:"id"`
	Use      string   `yaml:"use"`
	Name     string   `yaml:"name,omitempty"`
	With     With     `yaml:"with,omitempty"`
	Branches []Branch `yaml:"branches,omitempty"`
	Steps    []Step   `yaml:"steps,omitempty"`
	// Handler is a core.try's fallback region, and only meaningful there. The
	// body under Steps runs; if it fails, this runs instead of the rest of it.
	//
	// A key beside Steps rather than a pair of Branches under reserved labels: a
	// branch's identity is its Label, which is free text a user renames, and
	// putting "which region is this" into a display name makes the meaning of the
	// document depend on one. Nothing inside a step is user-named, so a key
	// collides with nothing.
	//
	// The failure is exposed to THESE children and to nothing else, as
	// `{{steps.<try id>.error}}` — the container's own output, the way
	// core.for_each already exposes `item`.
	Handler []Step `yaml:"handler,omitempty"`
	// Until is a core.repeat's termination condition, tested AFTER the body —
	// so a repeat always runs its children at least once. A structural key
	// beside Steps rather than a field under With, for the reason a branch's
	// When is one: FieldKindTypes has no mappable boolean, so under With the
	// condition would type-check as text.
	Until string `yaml:"until,omitempty"`
	// Policy is a Host Component Step's retry and timeout, and nil when the
	// handler is called once with no deadline. A structural key beside With
	// rather than a field under it, because With belongs to the Component
	// Manifest and a Policy belongs to every Component alike. A core.* or
	// block.* Step carrying one is CodePolicyNotAllowed (ADR-0038).
	Policy *Policy `yaml:"policy,omitempty"`
	// Concurrent is whether a core.fork runs its selected branches at the same
	// time, and only meaningful there. Nil means true; false runs them one after
	// another in declaration order. A pointer because an absent key and an
	// explicit false are different documents to write back. A structural key
	// beside Branches for the reason Until is one: FieldKindTypes has no
	// mappable boolean. Any other Step carrying it is CodeConcurrentOnNonFork
	// (ADR-0039).
	Concurrent *bool `yaml:"concurrent,omitempty"`
}

// With is a Trigger's or a Step's field values, keyed by field.
type With map[string]any

// UnmarshalYAML reads `with:` as the builder does, which parses with the YAML 1.2
// core schema. That schema has no timestamp type and no merge key, so without
// this:
//
//   - an unquoted `until: 2030-01-31T09:00:00Z` is a time.Time here and a string
//     there, and a field judged by its text is judged two ways. A date-only
//     `2030-01-31` keeps its text too, so it is refused as the builder refuses
//     it.
//   - a plain `<<` key merges its mapping here and is a field named `<<` there,
//     so the builder publishes a `with` that reads as a different one here.
//
// The decode runs through a decoder of its own, so the alias budget
// LoadDefinition applies to the whole document does not reach it; a definition
// from outside the process is read with LoadDefinition.
//
// The retagged nodes are restored once the With has decoded. An alias reaches
// its anchor's node in the document tree the outer decoder is still walking, so
// a tag left in place makes a later alias to the same anchor, in a datetime
// Variable's Value say, decode as text or as a time.Time by which key comes
// first.
func (w *With) UnmarshalYAML(node *yaml.Node) error {
	retagged := map[*yaml.Node]string{}
	retagAsText(node, true, map[*yaml.Node]bool{}, retagged)
	defer restoreTags(retagged)
	var values map[string]any
	if err := node.Decode(&values); err != nil {
		return err
	}
	*w = values
	return nil
}

// restoreTags puts back the tags retagAsText replaced.
func restoreTags(retagged map[*yaml.Node]string) {
	for n, tag := range retagged {
		n.Tag = tag
	}
}

// retagAsText retags as !!str each untagged plain mapping key resolved to
// !!merge and, when timestamps is true, each untagged plain scalar resolved to
// !!timestamp, recording each node's original Tag in retagged. An alias is followed because it decodes to
// its anchor's value, and seen stops a walk that would otherwise revisit a
// shared anchor once per alias. Keys are judged from their mapping, because an
// anchored `<<` may already have been seen as a value.
func retagAsText(node *yaml.Node, timestamps bool, seen map[*yaml.Node]bool, retagged map[*yaml.Node]string) {
	node = deref(node)
	if node == nil || seen[node] {
		return
	}
	seen[node] = true
	retag := func(n *yaml.Node, from string) {
		if n.Kind == yaml.ScalarNode && n.Style&yaml.TaggedStyle == 0 && n.ShortTag() == from {
			retagged[n] = n.Tag
			n.Tag = "!!str"
		}
	}
	if timestamps {
		retag(node, "!!timestamp")
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			retag(node.Content[i], "!!merge")
		}
	}
	for _, child := range node.Content {
		retagAsText(child, timestamps, seen, retagged)
	}
}

// RunsConcurrently reports whether a core.fork runs its selected branches at
// the same time, which is every fork that does not say `concurrent: false`.
func (s Step) RunsConcurrently() bool {
	return s.Concurrent == nil || *s.Concurrent
}

// Policy is how many times a Host Component Step's handler is called, the
// delay between calls, and a deadline on each. A zero field is an absent one:
// decoding holds Attempts and TimeoutMs to at least 1 when present, and a
// BackoffMs of 0 is no wait either way.
type Policy struct {
	Attempts  int `yaml:"attempts,omitempty"`
	BackoffMs int `yaml:"backoff_ms,omitempty"`
	// TimeoutMs bounds each attempt rather than the whole Step, so nothing
	// about elapsed time has to survive a resume.
	TimeoutMs int `yaml:"timeout_ms,omitempty"`
}

// UnmarshalYAML holds a Policy to the schema's `policy`: three integer keys,
// each with its minimum. Checked at decode because a zero field reads as an
// absent one afterwards, so `attempts: 0` would otherwise load as one attempt.
//
// The keys are checked here rather than left to KnownFields: a Node's Decode
// runs a fresh decoder that does not inherit it, so an unknown key would be
// dropped silently.
func (p *Policy) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: policy must be a mapping", node.Line)
	}
	var decoded Policy
	fields := []struct {
		key     string
		minimum int
		into    *int
	}{
		{"attempts", 1, &decoded.Attempts},
		{"backoff_ms", 0, &decoded.BackoffMs},
		{"timeout_ms", 1, &decoded.TimeoutMs},
	}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 { // a mapping node's Content is key, value pairs
		key, value := node.Content[i], node.Content[i+1]
		// An alias key carries its anchor's name in Value, so matching on Value
		// would check the name rather than the key it resolves to.
		if key.Kind != yaml.ScalarNode {
			return fmt.Errorf("line %d: policy keys must be plain scalars", key.Line)
		}
		// Walking Content by hand skips the decoder's duplicate-key check, so
		// without this the last of a repeated key silently wins.
		if seen[key.Value] {
			return fmt.Errorf("line %d: policy %s is defined more than once", key.Line, key.Value)
		}
		seen[key.Value] = true
		known := false
		for _, field := range fields {
			if field.key != key.Value {
				continue
			}
			known = true
			n, err := policyInteger(value)
			if err != nil {
				return fmt.Errorf("line %d: policy %s %w", value.Line, field.key, err)
			}
			*field.into = n
			if *field.into < field.minimum {
				return fmt.Errorf("line %d: policy %s must be at least %d, got %d",
					value.Line, field.key, field.minimum, *field.into)
			}
		}
		if !known {
			return fmt.Errorf("line %d: field %s not found in policy", key.Line, key.Value)
		}
	}
	*p = decoded
	return nil
}

// yaml12Int is the YAML 1.2 core schema's integer grammar, the one the
// TypeScript builder reads with: decimal, 0o octal and 0x hex.
var yaml12Int = regexp.MustCompile(`^(?:[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+)$`)

// yaml12Float is the YAML 1.2 core schema's finite float grammar. yaml.v3 also
// tags 1_0.0 and 0x1p3 floats, which the TypeScript builder reads as strings.
var yaml12Float = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)

// maxSafeInteger is the largest integer zod's int() accepts, Number.MAX_SAFE_INTEGER.
const maxSafeInteger = 1<<53 - 1

// policyInteger reads a Policy value as the TypeScript builder does, so a
// document both SDKs load agrees on every number. yaml.v3 follows YAML 1.1,
// which reads 010 as octal 8 where YAML 1.2 reads 10, and tags 2.0 a float
// where the builder sees the integer 2. Decode alone truncates a float into an
// int, so 1.5 would load as 1.
func policyInteger(value *yaml.Node) (int, error) {
	// An alias node carries its anchor's name in Value, so reading it in place
	// checks the name rather than the number the builder resolves it to.
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	switch value.ShortTag() {
	case "!!int":
		s := value.Value
		if !yaml12Int.MatchString(s) {
			return 0, fmt.Errorf("must be an integer, got %s", s)
		}
		base := 10
		if strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0x") {
			base = map[byte]int{'o': 8, 'x': 16}[s[1]]
			s = s[2:]
		}
		n, err := strconv.ParseInt(s, base, 64)
		if err != nil || n > maxSafeInteger || n < -maxSafeInteger || !fitsInt(n) {
			return 0, fmt.Errorf("is out of range, got %s", value.Value)
		}
		return int(n), nil
	case "!!float":
		if !yaml12Float.MatchString(value.Value) {
			return 0, fmt.Errorf("must be an integer, got %s", value.Value)
		}
		var f float64
		if err := value.Decode(&f); err != nil {
			return 0, err
		}
		if math.Trunc(f) != f {
			return 0, fmt.Errorf("must be an integer, got %s", value.Value)
		}
		if f > maxSafeInteger || f < -maxSafeInteger || !fitsInt(int64(f)) {
			return 0, fmt.Errorf("is out of range, got %s", value.Value)
		}
		return int(f), nil
	}
	return 0, fmt.Errorf("must be an integer")
}

// fitsInt reports whether n survives conversion to the platform int. It holds
// for every safe integer where int is 64 bits; where int is 32 bits, int(n)
// would wrap a value the safe-integer bound lets through.
func fitsInt(n int64) bool {
	return int64(int(n)) == n
}

// Branch is one labelled path of a fork. A fork runs every branch whose When
// holds, and a branch with no When always runs. Order is the sequence a fork
// with `concurrent: false` runs them in, and decides which branch's write to a
// variable wins at the join (ADR-0039).
type Branch struct {
	Label string `yaml:"label"`
	When  string `yaml:"when,omitempty"`
	Steps []Step `yaml:"steps"`
}

// Conditional reports whether the branch carries a condition. A blank When is
// read as an absent one: a blank Template is never checked, so treating it as a
// condition would make the branch's running depend on text nothing validated.
func (b Branch) Conditional() bool {
	return !Blank(b.When)
}

// BoardID says which Board a step sits on: a block's id, or "" for the root.
//
// A string rather than a pointer because "" cannot be a block id — the schema
// holds every id to an identifier, which is non-empty by construction.
type BoardID = string

// RootBoard is the Board whose root is the workflow's triggers.
const RootBoard BoardID = ""

// Board is one drawable step tree and the root that gives it its parameters.
type Board struct {
	ID    BoardID
	Block *Block
	Steps []Step
}

// Boards returns every Board in the document, root first.
//
// This is the traversal that cannot forget a block. Anything walking d.Steps
// alone sees a document with three blocks in it and reports nothing about any of
// them, silently.
func Boards(d Definition) []Board {
	boards := []Board{{ID: RootBoard, Steps: d.Steps}}
	for i := range d.Blocks {
		block := &d.Blocks[i]
		boards = append(boards, Board{ID: block.ID, Block: block, Steps: block.Steps})
	}
	return boards
}

// BoardOf returns one Board by id, or nil when nothing declares it.
//
// Built directly rather than by scanning Boards: a runner calls ScopeFor once
// per step, and each call reaches here — materialising the whole slice to read
// one entry allocates a Board per block, per step, per execution.
func BoardOf(d Definition, id BoardID) *Board {
	if id == RootBoard {
		return &Board{ID: RootBoard, Steps: d.Steps}
	}
	block := BlockOf(d, id)
	if block == nil {
		return nil
	}
	return &Board{ID: block.ID, Block: block, Steps: block.Steps}
}

// StepRef names one step. Neither half identifies one alone: ids are
// Board-local, so two blocks may each hold a `ret`.
type StepRef struct {
	Board BoardID
	ID    string
}

// WalkDocument visits every step on every Board, tagged with the Board it is on.
func WalkDocument(d Definition, visit func(StepRef, Step)) {
	for _, board := range Boards(d) {
		WalkSteps(board.Steps, func(s Step) { visit(StepRef{Board: board.ID, ID: s.ID}, s) })
	}
}

// BlockPrefix is the verb root that says a step calls a block in this document.
const BlockPrefix = "block."

// CorePrefix is the verb root of Hatua's own verbs.
const CorePrefix = "core."

// The verbs Hatua reads structurally, because their shape is a position in the
// document rather than a field under `with:` — so no manifest can describe them.
//
// ReturnVerb publishes a block's declared outputs and ends it. ForkVerb
// branches. ForEachVerb and RepeatVerb both nest, and differ in exactly one
// way that matters here: a repeat's body always runs and a for-each's may not.
// SetVarVerb writes one of its Board's variables, and is typed by that
// variable's declaration.
const (
	ReturnVerb  = "core.return@1"
	ForkVerb    = "core.fork@1"
	ForEachVerb = "core.for_each@1"
	RepeatVerb  = "core.repeat@1"
	SetVarVerb  = "core.set_var@1"
	// TryVerb protects a region and falls back to a handler. The one container
	// with two child regions. Its retry policy sits in With as ordinary manifest
	// fields rather than in a structural key: `until` had to leave With because
	// FieldKindTypes has no mappable boolean, and an attempt count is a number,
	// which IS a mappable kind — so that argument does not reach here. It
	// retries the whole region; retrying one handler call is a Step's Policy.
	TryVerb = "core.try@1"
)

// ForEachListField is the field a core.for_each iterates, and the one `item` is
// resolved through. A constant rather than a literal at three call sites,
// because it is a name two languages and one manifest have to agree on: a reader
// looking under a different key resolves `item` to nothing.
const ForEachListField = "list"

// ItemBinding is the output key a loop binds for the children it owns, read as
// `{{steps.<loop id>.item}}`.
//
// An ordinary manifest output of the container step, which is the whole binding
// mechanism and the reason it costs no namespace root: ADR-0014 closed the path
// roots so a structural idea could not take a bare word away from users, and a
// step id already sits one segment below `steps.`. Two nested loops cannot
// shadow each other, because two steps cannot share an id on one Board.
const ItemBinding = "item"

// ErrorBinding is the output key a core.try binds for its handler's children.
const ErrorBinding = "error"

// VarsOn reports the variables one Board declares: the workflow's at the root, a
// block's inside one.
//
// This is the whole of "a core.set_var can never reach out of the Board it is
// on" — there is no second list to fall back to, so a block naming a workflow
// variable is an unknown name rather than a scope the runner resolves
// differently.
func VarsOn(doc Definition, board BoardID) []Variable {
	if board == RootBoard {
		return doc.Vars
	}
	if block := BlockOf(doc, board); block != nil {
		return block.Vars
	}
	return nil
}

// VariableOf returns one Board's variable by key, or nil.
func VariableOf(doc Definition, board BoardID, key string) *Variable {
	vars := VarsOn(doc, board)
	for i := range vars {
		if vars[i].Key == key {
			return &vars[i]
		}
	}
	return nil
}

// CallsOf reports which blocks a step list reaches directly, in document order.
//
// Reads the whole board rather than its top level: a call nested inside a fork
// branch or a loop body still reaches, which is the entire point of asking.
func CallsOf(steps []Step) []string {
	found := []string{}
	var walk func([]Step)
	walk = func(list []Step) {
		for _, step := range list {
			if id, ok := BlockIDOf(step.Use); ok {
				found = append(found, id)
			}
			for _, branch := range step.Branches {
				walk(branch.Steps)
			}
			walk(step.Steps)
			walk(step.Handler)
		}
	}
	walk(steps)
	return found
}

// CyclicBlocks reports the blocks that take part in a cycle, in declaration
// order.
//
// ADR-0013 refuses recursion, so this is a design-time answer rather than a
// depth limit a runner discovers. Direct and indirect are one question: a block
// that reaches itself through any chain is in a cycle, and a colour-marked
// depth-first walk answers both without a second traversal.
func CyclicBlocks(doc Definition) []string {
	// First-wins, matching BlockOf — letting the LAST block under a repeated id
	// decide what the call graph is would analyse recursion against one block's
	// steps while every other reader acts on the first.
	edges := map[string][]string{}
	order := []string{}
	for _, block := range doc.Blocks {
		if _, held := edges[block.ID]; held {
			continue
		}
		edges[block.ID] = CallsOf(block.Steps)
		order = append(order, block.ID)
	}

	// Tarjan's strongly connected components, and not the path-slice walk this
	// question invites. A depth-first walk that marks "everything from where this
	// id reappears" is right about the cycle it is standing on and blind to every
	// cycle that closes through a node it has already finished: with b1 -> b2,
	// b2 -> b3, b4, b3 -> b1 and b4 -> b3, it proves b1 -> b2 -> b3 -> b1,
	// finishes b3, then meets b3 again from b4 as a FINISHED node — so b4 is
	// never marked, though b4 -> b3 -> b1 -> b2 -> b4 is as much a cycle.
	//
	// An SCC is the shape of the question: two Blocks are in one component when
	// each reaches the other, which is what taking part in a cycle means. A Block
	// that merely reaches one is a component of its own and stays unmarked.
	cyclic := map[string]bool{}
	index := map[string]int{}
	low := map[string]int{}
	onStack := map[string]bool{}
	stack := []string{}
	counter := 0

	var visit func(string)
	visit = func(id string) {
		index[id] = counter
		low[id] = counter
		counter++
		stack = append(stack, id)
		onStack[id] = true

		for _, next := range edges[id] {
			// A call to a block nothing declares is not an edge: BLOCK_UNKNOWN
			// reports it, and following it would invent a node with no calls.
			if _, declared := edges[next]; !declared {
				continue
			}
			if _, seen := index[next]; !seen {
				visit(next)
				if low[next] < low[id] {
					low[id] = low[next]
				}
			} else if onStack[next] {
				if index[next] < low[id] {
					low[id] = index[next]
				}
			}
		}

		if low[id] != index[id] {
			return
		}

		component := []string{}
		for {
			member := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			delete(onStack, member)
			component = append(component, member)
			if member == id {
				break
			}
		}

		// A component of one is a cycle only when the Block calls itself: every
		// other single Block reaches a cycle at most, and is not on one.
		callsItself := false
		if len(component) == 1 {
			for _, next := range edges[id] {
				if next == id {
					callsItself = true
					break
				}
			}
		}
		if len(component) > 1 || callsItself {
			for _, one := range component {
				cyclic[one] = true
			}
		}
	}

	for _, id := range order {
		if _, seen := index[id]; !seen {
			visit(id)
		}
	}

	// Declaration order, so both languages report the same document the same way.
	found := []string{}
	for _, id := range order {
		if cyclic[id] {
			found = append(found, id)
		}
	}
	return found
}

// BlockIDOf returns the block a verb names, and whether it names one at all.
func BlockIDOf(use string) (string, bool) {
	if !strings.HasPrefix(use, BlockPrefix) {
		return "", false
	}
	return strings.TrimPrefix(use, BlockPrefix), true
}

// Use is a verb read against the grammar: `core.<verb>@N`,
// `component.<dotted path>@N` or `block.<id>`. Version is zero for a block,
// which is the document's own and so has none to pin.
type Use struct {
	Root    string
	Name    string
	Version int
}

var versionedUse = regexp.MustCompile(`^(core|component)\.([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*)@([1-9][0-9]{0,8})$`)

// ParseUse reads a verb against the grammar and reports whether it matches.
// Anything else — a bare verb, a versioned block, a leading-zero or zero
// version, a version of more than nine digits, trailing text after the
// version — is not a use.
func ParseUse(use string) (Use, bool) {
	if id, ok := BlockIDOf(use); ok {
		if !identifierPattern.MatchString(id) {
			return Use{}, false
		}
		return Use{Root: "block", Name: id}, true
	}
	m := versionedUse.FindStringSubmatch(use)
	if m == nil {
		return Use{}, false
	}
	version, _ := strconv.Atoi(m[3]) // at most nine digits: fits every int
	return Use{Root: m[1], Name: m[2], Version: version}, true
}

// DisplayVerb is a verb without its `@N` suffix: the name a user reads.
func DisplayVerb(use string) string {
	if i := strings.LastIndex(use, "@"); i >= 0 {
		return use[:i]
	}
	return use
}

// VersionsOf returns the manifests of kind that declare the same root and verb
// as use, whatever their version, highest version first. A use outside the
// grammar, or a block, has none.
func VersionsOf(byUse map[string]Manifest, use string, kind ManifestKind) []Manifest {
	wanted, ok := ParseUse(use)
	if !ok || wanted.Root == "block" {
		return nil
	}
	type versioned struct {
		manifest Manifest
		version  int
	}
	var found []versioned
	for declared, manifest := range byUse {
		parsed, ok := ParseUse(declared)
		if ok && manifest.Kind == kind && parsed.Root == wanted.Root && parsed.Name == wanted.Name {
			found = append(found, versioned{manifest, parsed.Version})
		}
	}
	slices.SortFunc(found, func(a, b versioned) int { return cmp.Compare(b.version, a.version) })
	out := make([]Manifest, len(found))
	for i, f := range found {
		out[i] = f.manifest
	}
	return out
}

// BlockOf returns one block by id, or nil.
func BlockOf(d Definition, id string) *Block {
	for i := range d.Blocks {
		if d.Blocks[i].ID == id {
			return &d.Blocks[i]
		}
	}
	return nil
}

// WalkSteps visits every step depth-first, parents before children.
//
// Every region a container owns is walked here and nowhere else: a fork's
// branches, a loop body, and a core.try's handler. A region this forgets is a
// region no rule ever sees — the validator reports nothing about it, silently.
func WalkSteps(steps []Step, visit func(Step)) {
	for _, step := range steps {
		visit(step)
		for _, branch := range step.Branches {
			WalkSteps(branch.Steps, visit)
		}
		WalkSteps(step.Steps, visit)
		WalkSteps(step.Handler, visit)
	}
}

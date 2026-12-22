package hatua

import (
	"errors"
	"fmt"
	"io"
	"regexp"

	"gopkg.in/yaml.v3"
)

// Parse-and-validate helpers. A runner should never hand itself an unvalidated
// document: the builder guarantees what it wrote, but a file can be hand-edited
// between publish and run.
//
// KnownFields is enabled so an unknown key is an error rather than being
// silently dropped — the Go equivalent of the schema's additionalProperties:
// false, and the reason a stale `inputs:` section fails loudly here too.

func decode(data []byte, into any, what string) error {
	dec := yaml.NewDecoder(newReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("not a valid %s: %w", what, err)
	}
	// A second document would be silently dropped, while the builder refuses a
	// source that holds more than one.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("not a valid %s: the source holds more than one YAML document", what)
	}
	return nil
}

// LoadDefinition parses and validates a Workflow Definition.
func LoadDefinition(data []byte) (*Definition, error) {
	var raw yaml.Node
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("not a valid Workflow Definition: %w", err)
	}
	if !withinNodeBudget(&raw) {
		return nil, fmt.Errorf("not a valid Workflow Definition: the document expands "+
			"to more than %d nodes through its aliases", maxDefinitionNodes)
	}
	var doc Definition
	if err := decode(data, &doc, "Workflow Definition"); err != nil {
		return nil, err
	}
	if err := rejectIntegerSpellings(&raw); err != nil {
		return nil, fmt.Errorf("not a valid Workflow Definition: %w", err)
	}
	if err := rejectStepKeys(&raw); err != nil {
		return nil, fmt.Errorf("not a valid Workflow Definition: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	return &doc, nil
}

// maxDefinitionNodes is the most nodes a Workflow Definition may reach through
// aliases, sized well above any definition the builder writes. yaml.v3's alias
// check is a ratio per decoder, and each Variable and each Trigger's and Step's
// `with` gets a decoder of its own, so this bound is what holds the total. A
// document with no aliases is never charged against it.
const maxDefinitionNodes = 250_000

// withinNodeBudget reports whether the nodes reached through aliases number at
// most maxDefinitionNodes, counting an anchor once per alias that reaches it.
// yaml.v3 limits alias expansion per decoder, and each Variable and each
// Trigger's and Step's `with` is decoded by a decoder of its own
// (Variable.UnmarshalYAML, With.UnmarshalYAML), so without this an anchor
// aliased from thousands of them expands far past what one decoder allows and
// exhausts memory. A node is charged only when an alias led to it,
// so an alias-free document of any size passes. The walk uses an explicit stack
// and stops once the budget is spent, so an alias cycle or a deep nesting ends
// it rather than the stack.
func withinNodeBudget(node *yaml.Node) bool {
	type entry struct {
		node     *yaml.Node
		viaAlias bool
	}
	budget := maxDefinitionNodes
	stack := []entry{{node, false}}
	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if e.viaAlias {
			if budget--; budget < 0 {
				return false
			}
		}
		if e.node.Kind == yaml.AliasNode {
			if e.node.Alias != nil {
				stack = append(stack, entry{e.node.Alias, true})
			}
			continue
		}
		for _, c := range e.node.Content {
			stack = append(stack, entry{c, e.viaAlias})
		}
	}
	return true
}

// rejectStepKeys refuses a Step whose `policy` is an explicit null, or whose
// `concurrent` is anything but a YAML 1.2 boolean. The raw node tree is the only
// place either is still visible after the typed decode:
//
//   - yaml.v3 never calls an Unmarshaler for a null node, so `policy:` and
//     `concurrent:` decode as absent while the schema and zod refuse them.
//   - yaml.v3 decodes a plain `yes`, `no`, `on` or `off` into a bool by YAML 1.1
//     rules, where the builder reads a string and refuses it.
//
// It walks the Step tree alone, because a `policy` or `concurrent` key inside a
// Step's `with` is input data.
//
// The walk finds `steps`, `blocks`, `branches`, `handler`, `policy` and
// `concurrent` by a key's Value, so a mapping on its path whose keys are not
// plain string scalars is refused: an alias key carries its anchor's name, a `<<`
// merge key brings in keys the typed decode sees and this walk does not, and a
// tagged key such as `!!binary cG9saWN5` decodes to a spelling (`policy`) its
// Value does not show.
func rejectStepKeys(doc *yaml.Node) error {
	root := doc.Content[0]
	if err := plainKeys(root); err != nil {
		return err
	}
	if err := stepKeysIn(valueOf(root, "steps")); err != nil {
		return err
	}
	for _, block := range itemsOf(valueOf(root, "blocks")) {
		if err := plainKeys(block); err != nil {
			return err
		}
		if err := stepKeysIn(valueOf(block, "steps")); err != nil {
			return err
		}
	}
	return nil
}

func stepKeysIn(steps *yaml.Node) error {
	for _, step := range itemsOf(steps) {
		step = deref(step)
		if step.Kind != yaml.MappingNode {
			continue
		}
		if err := plainKeys(step); err != nil {
			return err
		}
		for i := 0; i < len(step.Content); i += 2 { // key, value pairs
			key, value := step.Content[i], deref(step.Content[i+1])
			if key.Value == "policy" && value.Tag == "!!null" {
				return fmt.Errorf("line %d: policy must be a mapping", key.Line)
			}
			if key.Value == "concurrent" && !(value.ShortTag() == "!!bool" && yaml12Bool.MatchString(value.Value)) {
				return fmt.Errorf("line %d: concurrent must be true or false", key.Line)
			}
		}
		for _, nested := range []*yaml.Node{valueOf(step, "steps"), valueOf(step, "handler")} {
			if err := stepKeysIn(nested); err != nil {
				return err
			}
		}
		for _, branch := range itemsOf(valueOf(step, "branches")) {
			if err := plainKeys(branch); err != nil {
				return err
			}
			if err := stepKeysIn(valueOf(branch, "steps")); err != nil {
				return err
			}
		}
	}
	return nil
}

// yaml12Bool is the YAML 1.2 core schema's boolean grammar, the one the
// TypeScript builder reads with.
var yaml12Bool = regexp.MustCompile(`^(?:true|True|TRUE|false|False|FALSE)$`)

// plainKeys refuses a mapping whose keys are not all string scalars. A key
// tagged otherwise decodes to a spelling its Value does not show, and a `<<`
// merge key is tagged !!merge.
func plainKeys(node *yaml.Node) error {
	node = deref(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if key := node.Content[i]; key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" {
			return fmt.Errorf("line %d: step keys must be plain scalars", key.Line)
		}
	}
	return nil
}

// yaml11Integer is an integer spelling yaml.v3 reads by YAML 1.1 rules: a
// decimal with a leading zero, which it reads as octal.
var yaml11Integer = regexp.MustCompile(`^[-+]?0[0-9]`)

// rejectIntegerSpellings refuses a scalar yaml.v3 resolves to an integer by a
// spelling the YAML 1.2 core schema reads differently. The builder reads by the
// core schema, so without this `version: 010` loads as 8 here and 10 there, and
// `1_000`, `0b1` or `0X1A` load as numbers here and strings there. A quoted
// scalar resolves to a string in both and is not checked; nor is a mapping key,
// which decodes to its text. An alias in a value position is followed, because it
// decodes to its anchor's value: without that, `version: *v` escapes when the
// anchor `&v 010` sits on a key. withinNodeBudget has already refused an alias
// expansion too large to walk.
//
// The error names the position and not the value, which may be a secret in `with`.
func rejectIntegerSpellings(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!int" &&
		(!yaml12Int.MatchString(node.Value) || yaml11Integer.MatchString(node.Value)) {
		return fmt.Errorf("line %d column %d: integer reads differently in YAML 1.2; "+
			"write it without a leading zero or underscore, in decimal, 0o octal or 0x hex",
			node.Line, node.Column)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			continue
		}
		if err := rejectIntegerSpellings(deref(child)); err != nil {
			return err
		}
	}
	return nil
}

// valueOf is the value under key in a mapping node, or nil.
func valueOf(node *yaml.Node, key string) *yaml.Node {
	node = deref(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// itemsOf is a sequence node's items, or none.
func itemsOf(node *yaml.Node) []*yaml.Node {
	node = deref(node)
	if node == nil || node.Kind != yaml.SequenceNode {
		return nil
	}
	return node.Content
}

// deref is the node an alias resolves to, or the node itself. An alias node
// carries its anchor's name in Value and no Content, so without this a null or
// a Step list reached through an alias hides from the walk.
func deref(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		return n.Alias
	}
	return n
}

// LoadExecution parses a Workflow Execution.
func LoadExecution(data []byte) (*Execution, error) {
	var run Execution
	if err := decode(data, &run, "Workflow Execution"); err != nil {
		return nil, err
	}
	return &run, nil
}

// LoadManifests accepts either a single manifest or a components: catalogue,
// returning a flat list.
//
// Catalogue-ness is decided by whether the document HAS a components key, not
// by whether that key is non-empty. A Host with no custom components yet
// legitimately serves `components: []`, and treating that as a single manifest
// fails with a baffling error while the builder is perfectly happy.
func LoadManifests(data []byte) ([]Manifest, error) {
	var probe struct {
		Components *[]Manifest `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &probe); err == nil && probe.Components != nil {
		var catalogue Catalogue
		if err := decode(data, &catalogue, "Component Manifest"); err != nil {
			return nil, err
		}
		if catalogue.Components == nil {
			return []Manifest{}, nil
		}
		if err := checkManifestUses(catalogue.Components); err != nil {
			return nil, err
		}
		return catalogue.Components, nil
	}

	var single Manifest
	if err := decode(data, &single, "Component Manifest"); err != nil {
		return nil, err
	}
	if err := checkManifestUses([]Manifest{single}); err != nil {
		return nil, err
	}
	return []Manifest{single}, nil
}

// checkManifestUses refuses a manifest whose `use` is not a versioned core or
// component verb: a block is the document's own and a manifest never declares one.
// It refuses a catalogue that declares one use twice, since the later entry
// would silently replace the earlier, secret annotations included.
func checkManifestUses(manifests []Manifest) error {
	seen := make(map[string]bool, len(manifests))
	for _, manifest := range manifests {
		if seen[manifest.Use] {
			return fmt.Errorf("Component Manifest: use %q is declared more than once", manifest.Use)
		}
		seen[manifest.Use] = true
		if parsed, ok := ParseUse(manifest.Use); !ok || parsed.Root == "block" {
			return fmt.Errorf("Component Manifest: use %q is not a versioned core or component verb", manifest.Use)
		}
	}
	return nil
}

// LoadRunContext parses a Run Context Manifest: the ambient values the Host
// supplies to every execution.
//
// No catalogue variant to probe for, unlike LoadManifests. There is exactly one
// Run Context per execution, so the file declares keys directly and a second
// declaration is a mistake rather than a longer list.
func LoadRunContext(data []byte) (*RunContextManifest, error) {
	var manifest RunContextManifest
	if err := decode(data, &manifest, "Run Context Manifest"); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// Validate covers every key the schema marks required. It must reject exactly
// what the TypeScript side rejects: a document Go accepts and zod refuses is a
// workflow that fails in the builder and runs anyway, which is the divergence
// this SDK exists to prevent. conformance/definition/invalid/ pins each case.
//
// Cross-field rules belong to the builder's model layer (@hatua/model) and are
// not duplicated here: connection type matching, empty loops, unmapped required
// fields, and — for a block — a call naming nothing, a call graph with a cycle,
// a path that finishes without returning, two blocks under one id, two steps
// under one id on a board, and two declarations under one key. A runner linking
// this package gets shape, not those rules, so a document reaching it
// unvalidated by a builder can still hold a block that calls itself, and can
// hold a repeated id that Boards and WalkDocument both yield while BlockOf and
// ScopeFor resolve first-wins.
func (d *Definition) Validate() error {
	const prefix = "not a valid Workflow Definition"

	if d.ID == "" {
		return fmt.Errorf("%s: id is required", prefix)
	}
	if d.Name == "" {
		return fmt.Errorf("%s: name is required", prefix)
	}
	if d.Version < 1 {
		return fmt.Errorf("%s: version must be at least 1, got %d", prefix, d.Version)
	}
	switch d.Status {
	case StatusPublished, StatusDraft, StatusArchived:
	default:
		return fmt.Errorf("%s: unknown status %q", prefix, d.Status)
	}
	if d.Steps == nil {
		return fmt.Errorf("%s: steps is required", prefix)
	}

	for _, c := range d.Connections {
		if c.ID == "" {
			return fmt.Errorf("%s: every connection needs an id", prefix)
		}
	}
	for _, t := range d.Triggers {
		if err := identifier(t.ID, "trigger id", prefix); err != nil {
			return err
		}
		if t.Use == "" {
			return fmt.Errorf("%s: trigger %q needs a use", prefix, t.ID)
		}
	}
	if err := validateVariables(d.Vars, "", prefix); err != nil {
		return err
	}
	for _, b := range d.Blocks {
		if err := identifier(b.ID, "block id", prefix); err != nil {
			return err
		}
		if b.Steps == nil {
			return fmt.Errorf("%s: block %q needs a steps list", prefix, b.ID)
		}
		if err := validateVariables(b.Vars, fmt.Sprintf(" of block %q", b.ID), prefix); err != nil {
			return err
		}
		for _, side := range [][]Declaration{b.Params, b.Outputs} {
			if err := validateDeclarations(side, fmt.Sprintf("block %q", b.ID), prefix); err != nil {
				return err
			}
		}
	}

	var err error
	WalkDocument(*d, func(_ StepRef, s Step) {
		if err != nil {
			return
		}
		if s.ID == "" {
			err = fmt.Errorf("%s: every step needs an id — references point at it", prefix)
			return
		}
		if idErr := identifier(s.ID, "step id", prefix); idErr != nil {
			err = idErr
			return
		}
		if s.Use == "" {
			err = fmt.Errorf("%s: step %q needs a use", prefix, s.ID)
		}
	})
	if err != nil {
		return err
	}

	for _, board := range Boards(*d) {
		if err := validateBranches(board.Steps, prefix); err != nil {
			return err
		}
	}
	return nil
}

// identifierPattern is schemas/workflow-definition.schema.yaml's `identifier`.
//
// Every user-chosen name sits one segment below a reserved root — `steps.<id>`,
// `var.<key>`, `block.<id>` — so a name the expression grammar cannot parse is a
// name nothing can ever address. Refused here rather than accepted into a file
// and reported as a broken Reference on every use of it.
var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func identifier(value, what, prefix string) error {
	if value == "" {
		return fmt.Errorf("%s: every %s is required", prefix, what)
	}
	if !identifierPattern.MatchString(value) {
		return fmt.Errorf("%s: %s %q is not an identifier", prefix, what, value)
	}
	return nil
}

// validateType holds a `t` to the set a document may name.
//
// One function rather than a switch per caller, because a block's contract and a
// Board's variables are checked against the same set and a second copy is a
// second answer: a type this accepts and the JSON Schema refuses is a document
// the runner loads and the builder will not open.
//
// `item` is refused along with everything else outside the set. It resolves by
// following a loop's list back to its source output, and neither a parameter nor
// a variable is the output of anything. `unknown` is refused for a sharper
// reason: the checker treats it as matching everything, so accepting it would
// switch the type gate off for that name while the builder still drew a marking
// beside it.
func validateType(t, what, prefix string) error {
	switch t {
	case "text", "number", "boolean", "datetime", "object", "list":
		return nil
	}
	return fmt.Errorf("%s: %s declares an unusable type %q", prefix, what, t)
}

// validateVariables holds a Board's variables to the same contract a block's
// declarations are held to.
//
// A variable's `t` is what every `{{var.<key>}}` read and every `core.set_var`
// write is checked against, so it is the contract rather than a hint, and `of`
// carries the same nested shape a declaration's does.
func validateVariables(vars []Variable, where, prefix string) error {
	for _, v := range vars {
		if err := identifier(v.Key, "var key", prefix); err != nil {
			return err
		}
		owner := fmt.Sprintf("variable %q%s", v.Key, where)
		if err := validateType(v.T, owner, prefix); err != nil {
			return err
		}
		if err := validateDeclarations(v.Of, owner, prefix); err != nil {
			return err
		}
	}
	return nil
}

// validateDeclarations holds a block's contract to the shape a manifest output
// has, and a variable's `of` to the same one.
//
// Deliberately unbounded in depth, because the schema is: a cap here and none in
// the JSON Schema would refuse a document the builder published, which is the
// divergence this function exists to prevent. A bound belongs in the shared
// contract or nowhere.
func validateDeclarations(declarations []Declaration, owner, prefix string) error {
	for _, declaration := range declarations {
		if err := identifier(declaration.K, "declaration key", prefix); err != nil {
			return err
		}
		if declaration.Label == "" {
			return fmt.Errorf("%s: %q in %s needs a label", prefix, declaration.K, owner)
		}
		if err := validateType(
			declaration.T,
			fmt.Sprintf("%q in %s", declaration.K, owner),
			prefix,
		); err != nil {
			return err
		}
		if err := validateDeclarations(declaration.Of, owner, prefix); err != nil {
			return err
		}
	}
	return nil
}

func validateBranches(steps []Step, prefix string) error {
	for _, s := range steps {
		for _, b := range s.Branches {
			if b.Steps == nil {
				return fmt.Errorf("%s: branch %q of step %q needs a steps list", prefix, b.Label, s.ID)
			}
			if err := validateBranches(b.Steps, prefix); err != nil {
				return err
			}
		}
		if err := validateBranches(s.Steps, prefix); err != nil {
			return err
		}
		// A core.try's handler is a step list like any other, and a region this
		// forgets is one nothing below it is ever held to.
		if err := validateBranches(s.Handler, prefix); err != nil {
			return err
		}
	}
	return nil
}

package hatua

import (
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func policyDocument(policy string) []byte {
	return []byte(fmt.Sprintf(`
id: wf_policy
name: Policy
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: lookup
    use: component.crm.lookup@1
    policy: %s
  - id: done
    use: core.end@1
`, policy))
}

func TestAMalformedPolicyIsRejectedAtDecode(t *testing.T) {
	cases := map[string]struct{ policy, want string }{
		"not a mapping":                   {"3", "policy must be a mapping"},
		"a float":                         {"{ attempts: 1.5 }", "policy attempts must be an integer"},
		"a string":                        {"{ timeout_ms: soon }", "policy timeout_ms must be an integer"},
		"too large for int":               {"{ attempts: 9223372036854775808 }", "policy attempts is out of range"},
		"a float too large":               {"{ attempts: 1e300 }", "policy attempts is out of range"},
		"a non-integral exponent":         {"{ attempts: 2.5e0 }", "policy attempts must be an integer"},
		"not a YAML 1.2 integer":          {"{ attempts: 1_000 }", "policy attempts must be an integer"},
		"unknown key":                     {"{ retries: 3 }", "field retries not found in policy"},
		"duplicate key":                   {"{ attempts: 1, attempts: 50 }", "policy attempts is defined more than once"},
		"aliased key":                     {"{ &timeout_ms attempts: 1, *timeout_ms : 50 }", "policy keys must be plain scalars"},
		"null":                            {"null", "policy must be a mapping"},
		"no value":                        {"", "policy must be a mapping"},
		"a float with underscores":        {"{ attempts: 1_0.0 }", "policy attempts must be an integer, got 1_0.0"},
		"a hex float":                     {"{ attempts: !!float 0x1p3 }", "policy attempts must be an integer, got 0x1p3"},
		"above the safe integers":         {"{ attempts: 9007199254740992 }", "policy attempts is out of range, got 9007199254740992"},
		"a float above the safe integers": {"{ attempts: 9007199254740992.0 }", "policy attempts is out of range, got 9007199254740992.0"},
		"zero attempts":                   {"{ attempts: 0 }", "policy attempts must be at least 1, got 0"},
		"negative backoff":                {"{ backoff_ms: -1 }", "policy backoff_ms must be at least 0, got -1"},
		"zero timeout":                    {"{ timeout_ms: 0 }", "policy timeout_ms must be at least 1, got 0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition(policyDocument(c.policy))
			if err == nil {
				t.Fatalf("policy %s loaded", c.policy)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// Each document puts one Step carrying `policy: POLICY` at a position the walk
// reaches; the policy key sits on the line recorded beside it.
var policyPositions = map[string]struct {
	document string
	line     int
}{
	"root steps": {`
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: lookup
    use: component.crm.lookup@1
    policy: POLICY
`, 9},
	"a block's steps": {`
id: wf_policy
name: Policy
version: 1
status: published
steps: []
blocks:
  - id: guarded
    steps:
      - id: lookup
        use: component.crm.lookup@1
        policy: POLICY
`, 12},
	"a Step's nested steps": {`
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: each
    use: core.for_each@1
    with: { items: [] }
    steps:
      - id: lookup
        use: component.crm.lookup@1
        policy: POLICY
`, 13},
	"a Step's handler": {`
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: attempt
    use: core.try@1
    handler:
      - id: lookup
        use: component.crm.lookup@1
        policy: POLICY
`, 12},
	"a branch's steps": {`
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: choose
    use: core.fork@1
    branches:
      - steps:
          - id: lookup
            use: component.crm.lookup@1
            policy: POLICY
      - steps: []
`, 13},
}

func TestANullPolicyIsRejectedAnywhereInTheStepTree(t *testing.T) {
	for name, c := range policyPositions {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte(strings.Replace(c.document, "POLICY", "null", 1)))
			want := fmt.Sprintf("line %d: policy must be a mapping", c.line)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("a null policy was not rejected with %q: %v", want, err)
			}
		})
	}
}

func TestAPolicyIsAcceptedAnywhereInTheStepTree(t *testing.T) {
	for name, c := range policyPositions {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte(strings.Replace(c.document, "POLICY", "{ attempts: 2 }", 1)))
			if err != nil {
				t.Fatalf("a policy mapping was rejected: %v", err)
			}
		})
	}
}

func TestASourceWithMoreThanOneDocumentIsRejected(t *testing.T) {
	_, err := LoadDefinition(append(policyDocument("{ attempts: 2 }"), []byte("---\nid: second\n")...))
	if err == nil || !strings.Contains(err.Error(), "more than one YAML document") {
		t.Fatalf("a second document was not rejected: %v", err)
	}
}

// The TypeScript builder reads a document by the YAML 1.2 core schema and
// holds a Policy value to a JSON number that is an integer, so a value both
// SDKs load decodes to the same number in each.
func TestAPolicyValueReadsAsTheBuilderReadsIt(t *testing.T) {
	cases := map[string]struct {
		attempts string
		want     int
	}{
		"an integral float": {"2.0", 2},
		"0o octal":          {"0o10", 8},
		"0x hex":            {"0x10", 16},
		"a plus sign":       {"+3", 3},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			def, err := LoadDefinition(policyDocument("{ attempts: " + c.attempts + " }"))
			if err != nil {
				t.Fatalf("attempts %s did not load: %v", c.attempts, err)
			}
			if got := def.Steps[0].Policy.Attempts; got != c.want {
				t.Fatalf("attempts %s decoded as %d, want %d", c.attempts, got, c.want)
			}
		})
	}
}

// yaml.v3 resolves these by YAML 1.1 rules and the builder by the YAML 1.2 core
// schema, so each would load as a different value, or a number in one and a
// string in the other.
func TestAnIntegerSpelledDifferentlyInYAML12IsRefused(t *testing.T) {
	cases := map[string]struct {
		document string
		line     int
	}{
		"a version with a leading zero": {"id: wf\nname: W\nversion: 010\nstatus: draft\nsteps: []\n", 3},
		"an underscored input":          {"id: wf\nname: W\nversion: 1\nstatus: draft\nsteps:\n  - id: a\n    use: component.x.y@1\n    with: { n: 1_000 }\n", 8},
		"a binary input":                {"id: wf\nname: W\nversion: 1\nstatus: draft\nsteps:\n  - id: a\n    use: component.x.y@1\n    with: { n: 0b1 }\n", 8},
		"a policy value":                {string(policyDocument("{ attempts: 010 }")), 12},
		"under a %YAML 1.1 directive":   {"%YAML 1.1\n---\nid: wf\nname: W\nversion: 010\nstatus: draft\nsteps: []\n", 5},
		"an explicitly tagged int":      {"id: wf\nname: W\nversion: !!int 010\nstatus: draft\nsteps: []\n", 3},
		"a version aliasing a key":      {"id: wf\nname: W\nstatus: draft\nsteps:\n  - id: a\n    use: component.x.y@1\n    with: { &v 010: k }\nversion: *v\n", 7},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte(c.document))
			want := fmt.Sprintf("line %d column", c.line)
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "integer reads differently in YAML 1.2") {
				t.Fatalf("the integer was not refused with %q: %v", want, err)
			}
		})
	}
}

func TestAnIntegerSpellingErrorDoesNotEchoTheValue(t *testing.T) {
	_, err := LoadDefinition([]byte("id: wf\nname: W\nversion: 1\nstatus: draft\nsteps:\n  - id: a\n    use: component.x.y@1\n    with: { pin: 0123 }\n"))
	if err == nil || !strings.Contains(err.Error(), "reads differently in YAML 1.2") {
		t.Fatalf("the integer was not refused: %v", err)
	}
	if strings.Contains(err.Error(), "0123") {
		t.Fatalf("the error echoes the value: %v", err)
	}
}

func TestAnIntegerSpelledAlikeInYAML12Loads(t *testing.T) {
	def, err := LoadDefinition([]byte(`
id: wf
name: W
version: 1
status: draft
steps:
  - id: a
    use: component.x.y@1
    with: { quoted: "010", zero: 0, negative: -3, octal: 0o10, hex: 0x10, 010: key }
`))
	if err != nil {
		t.Fatalf("a document with YAML 1.2 integers was refused: %v", err)
	}
	if got := def.Steps[0].With["quoted"]; got != "010" {
		t.Fatalf("quoted 010 decoded as %#v, want the string", got)
	}
}

func TestAStepKeyThatIsNotAPlainScalarIsRefused(t *testing.T) {
	cases := map[string]struct {
		steps string
		line  int
	}{
		"an aliased policy key": {`
steps:
  - id: seed
    use: component.crm.lookup@1
    with: { &p policy: 1 }
  - id: lookup
    use: component.crm.lookup@1
    *p : null
`, 12},
		"a merged null policy": {`
steps:
  - id: seed
    use: component.crm.lookup@1
    with: &base { policy: null }
  - id: lookup
    use: component.crm.lookup@1
    <<: *base
`, 12},
		"a binary-tagged policy key": {`
steps:
  - id: lookup
    use: component.crm.lookup@1
    !!binary cG9saWN5: ~
`, 9},
		"a merge key in a block": {`
blocks:
  - <<: { id: lookups }
    steps:
      - id: lookup
        use: component.crm.lookup@1
steps:
  - id: done
    use: core.end@1
`, 7},
		"a merge key in a branch": {`
steps:
  - id: fork
    use: core.branch@1
    branches:
      - <<: { label: left }
        steps:
          - id: lookup
            use: component.crm.lookup@1
`, 10},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte("id: wf_policy\nname: Policy\nversion: 1\nstatus: published\n" + c.steps))
			want := fmt.Sprintf("line %d: step keys must be plain scalars", c.line)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("the key was not refused with %q: %v", want, err)
			}
		})
	}
}

func TestAPolicyAtEachMinimumLoads(t *testing.T) {
	def, err := LoadDefinition(policyDocument("{ attempts: 1, backoff_ms: 0, timeout_ms: 1 }"))
	if err != nil {
		t.Fatalf("a policy at its minimums was rejected: %v", err)
	}
	if got := *def.Steps[0].Policy; got != (Policy{Attempts: 1, BackoffMs: 0, TimeoutMs: 1}) {
		t.Fatalf("policy decoded as %+v", got)
	}
}

func TestAnAliasedPolicyValueReadsAsItsAnchor(t *testing.T) {
	def, err := LoadDefinition([]byte(`
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: first
    use: component.crm.lookup@1
    policy: { attempts: &budget 3 }
  - id: second
    use: component.crm.lookup@1
    policy: { attempts: *budget }
`))
	if err != nil {
		t.Fatalf("an aliased policy value was rejected: %v", err)
	}
	for _, s := range def.Steps {
		if s.Policy == nil || s.Policy.Attempts != 3 {
			t.Fatalf("step %s policy is %+v, want 3 attempts", s.ID, s.Policy)
		}
	}
}

func TestANullPolicyReachedThroughAnAliasIsRejected(t *testing.T) {
	cases := map[string]string{
		"an aliased null": `
steps:
  - id: seed
    use: component.crm.lookup@1
    with: { exemplar: &none null }
  - id: lookup
    use: component.crm.lookup@1
    policy: *none
`,
		"an aliased steps list": `
steps:
  - id: seed
    use: component.crm.lookup@1
    with:
      template: &shared
        - id: lookup
          use: component.crm.lookup@1
          policy: null
  - id: each
    use: core.for_each@1
    with: { items: [] }
    steps: *shared
`,
		"an aliased step": `
steps:
  - id: seed
    use: component.crm.lookup@1
    with:
      template: &shared { id: lookup, use: component.crm.lookup@1, policy: null }
  - id: each
    use: core.for_each@1
    with: { items: [] }
    steps: [*shared]
`,
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte("id: wf_policy\nname: Policy\nversion: 1\nstatus: published\n" + steps))
			if err == nil || !strings.Contains(err.Error(), "policy must be a mapping") {
				t.Fatalf("a null policy behind an alias was not rejected: %v", err)
			}
		})
	}
}

// scalarNode is the first node of a YAML source; a sequence yields its last
// item, so `[&n 3, *n]` yields the alias.
func scalarNode(t *testing.T, source string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(source), &doc); err != nil {
		t.Fatalf("%s did not parse: %v", source, err)
	}
	node := doc.Content[0]
	if node.Kind == yaml.SequenceNode {
		node = node.Content[len(node.Content)-1]
	}
	return node
}

// Every path through policyInteger, with the largest accepted and smallest
// refused value on each side of each bound.
func TestPolicyIntegerReadsEachSpellingAndBound(t *testing.T) {
	cases := map[string]struct {
		source string
		want   int64
		err    string
	}{
		"zero":                            {"0", 0, ""},
		"one":                             {"1", 1, ""},
		"a negative integer":              {"-1", -1, ""},
		"the largest safe integer":        {"9007199254740991", maxSafeInteger, ""},
		"above the safe integers":         {"9007199254740992", 0, "is out of range, got 9007199254740992"},
		"the smallest safe integer":       {"-9007199254740991", -maxSafeInteger, ""},
		"below the safe integers":         {"-9007199254740992", 0, "is out of range, got -9007199254740992"},
		"beyond int64":                    {"9223372036854775808", 0, "is out of range, got 9223372036854775808"},
		"0x the largest safe integer":     {"0x1FFFFFFFFFFFFF", maxSafeInteger, ""},
		"0x above the safe integers":      {"0x20000000000000", 0, "is out of range, got 0x20000000000000"},
		"0o octal":                        {"0o10", 8, ""},
		"a leading zero":                  {"010", 10, ""},
		"an underscored integer":          {"1_000", 0, "must be an integer, got 1_000"},
		"an integral float":               {"2.0", 2, ""},
		"a float zero":                    {"0.0", 0, ""},
		"a float one":                     {"1.0", 1, ""},
		"a fractional float":              {"1.5", 0, "must be an integer, got 1.5"},
		"a fractional exponent":           {"2.5e0", 0, "must be an integer, got 2.5e0"},
		"an integral exponent":            {"25e-1", 0, "must be an integer, got 25e-1"},
		"the largest safe float":          {"9007199254740991.0", maxSafeInteger, ""},
		"a float above the safe integers": {"9007199254740992.0", 0, "is out of range, got 9007199254740992.0"},
		"the smallest safe float":         {"-9007199254740991.0", -maxSafeInteger, ""},
		"a float below the safe integers": {"-9007199254740992.0", 0, "is out of range, got -9007199254740992.0"},
		"a float with underscores":        {"1_0.0", 0, "must be an integer, got 1_0.0"},
		"a hex float":                     {"!!float 0x1p3", 0, "must be an integer, got 0x1p3"},
		"an untagged hex float":           {"0x1p3", 0, "must be an integer"},
		"infinity":                        {".inf", 0, "must be an integer, got .inf"},
		"a string":                        {"soon", 0, "must be an integer"},
		"an alias":                        {"[&n 3, *n]", 3, ""},
		"an alias of a refused value":     {"[&n 1.5, *n]", 0, "must be an integer, got 1.5"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := policyInteger(scalarNode(t, c.source))
			if int64(got) != c.want {
				t.Fatalf("%s read as %d, want %d", c.source, got, c.want)
			}
			if c.err == "" && err != nil {
				t.Fatalf("%s was refused: %v", c.source, err)
			}
			if c.err != "" && (err == nil || err.Error() != c.err) {
				t.Fatalf("%s gave error %v, want %q", c.source, err, c.err)
			}
		})
	}
}

func TestPolicyIntegerRefusesAFloatTagItCannotDecode(t *testing.T) {
	got, err := policyInteger(scalarNode(t, "!!float 1e400"))
	if got != 0 || err == nil {
		t.Fatalf("!!float 1e400 read as %d, %v", got, err)
	}
}

func TestALoadedDefinitionWithAMergeKeyAtTheRootIsRefused(t *testing.T) {
	_, err := LoadDefinition([]byte("<<: { name: Policy }\nid: wf_policy\nversion: 1\nstatus: published\nsteps:\n  - id: done\n    use: core.end@1\n"))
	if err == nil || !strings.Contains(err.Error(), "line 1: step keys must be plain scalars") {
		t.Fatalf("a root merge key was not refused: %v", err)
	}
}

func TestAnItemThatIsNotAMappingIsPassedOverByThePolicyWalk(t *testing.T) {
	cases := map[string]string{
		"a null step":  "steps:\n  - ~\n  - { id: lookup, use: component.crm.lookup@1, policy: null }\n",
		"a null block": "blocks:\n  - ~\n  - id: b\n    steps:\n      - { id: lookup, use: component.crm.lookup@1, policy: null }\nsteps:\n  - { id: done, use: core.end@1 }\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadDefinition([]byte("id: wf_policy\nname: Policy\nversion: 1\nstatus: published\n" + body))
			if err == nil || !strings.Contains(err.Error(), "policy must be a mapping") {
				t.Fatalf("the null policy after a null item was not rejected: %v", err)
			}
		})
	}
}

// forkDocument nests a fork carrying `concurrent: VALUE` inside a block's
// for_each, so the walk has to reach it through a block and a loop body; the
// key sits on line 14.
func forkDocument(value string) []byte {
	return []byte(`id: wf
name: W
version: 1
status: draft
steps: []
blocks:
  - id: guarded
    steps:
      - id: each
        use: core.for_each@1
        steps:
          - id: split
            use: core.fork@1
            concurrent: ` + value + `
            branches: []
`)
}

// The builder reads `concurrent` by the YAML 1.2 core schema and holds it to a
// JSON boolean, so a spelling yaml.v3 would read as a bool by YAML 1.1 rules, or
// a null it would read as absent, is refused rather than loaded as a value the
// builder never sees.
func TestConcurrentIsRefusedUnlessItIsABoolean(t *testing.T) {
	for _, value := range []string{`"no"`, "yes", "no", "on", "null", ""} {
		t.Run(value, func(t *testing.T) {
			_, err := LoadDefinition(forkDocument(value))
			if err == nil || !strings.Contains(err.Error(), "line 14: concurrent must be true or false") {
				t.Fatalf("concurrent %q was not refused: %v", value, err)
			}
		})
	}
}

func TestConcurrentReadsAsTheBuilderReadsIt(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "false": false, "False": false, "TRUE": true} {
		t.Run(value, func(t *testing.T) {
			def, err := LoadDefinition(forkDocument(value))
			if err != nil {
				t.Fatalf("concurrent %s was refused: %v", value, err)
			}
			got := def.Blocks[0].Steps[0].Steps[0].Concurrent
			if got == nil || *got != want {
				t.Fatalf("concurrent %s decoded as %v, want %v", value, got, want)
			}
		})
	}
}

// Absent and false are different documents: absent is a concurrent fork.
func TestAnAbsentConcurrentLoadsAsNil(t *testing.T) {
	def, err := LoadDefinition([]byte("id: wf\nname: W\nversion: 1\nstatus: draft\nsteps:\n  - { id: split, use: core.fork@1, branches: [] }\n"))
	if err != nil {
		t.Fatalf("a fork with no concurrent key was refused: %v", err)
	}
	if split := def.Steps[0]; split.Concurrent != nil || !split.RunsConcurrently() {
		t.Fatalf("an absent concurrent decoded as %v", split.Concurrent)
	}
}

// aliasedWithDocument gives `steps` Steps whose `with` each alias the top of a
// tower of `levels` anchors, every level a list of ten aliases to the one below
// and the bottom a list of ten literals: each Step's `with` expands to about
// 10^levels nodes while the source stays a few hundred bytes.
func aliasedWithDocument(levels, steps int) []byte {
	var b strings.Builder
	b.WriteString("id: wf_alias\nname: Alias\nversion: 1\nstatus: published\nsteps:\n")
	b.WriteString("  - id: anchors\n    use: component.crm.lookup@1\n    with:\n")
	b.WriteString("      l0: &l0 [1, 1, 1, 1, 1, 1, 1, 1, 1, 1]\n")
	for i := 1; i <= levels; i++ {
		fmt.Fprintf(&b, "      l%d: &l%d [%s]\n", i, i,
			strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*l%d, ", i-1), 10), ", "))
	}
	for i := 0; i < steps; i++ {
		fmt.Fprintf(&b, "  - id: s%d\n    use: component.crm.lookup@1\n    with: { v: *l%d }\n", i, levels)
	}
	return []byte(b.String())
}

func TestADefinitionExpandingPastTheNodeBudgetThroughAliasesIsRefused(t *testing.T) {
	_, err := LoadDefinition(aliasedWithDocument(4, 30))
	if err == nil {
		t.Fatal("a definition expanding past the node budget loaded")
	}
	if !strings.Contains(err.Error(), "through its aliases") {
		t.Fatalf("error %q does not name the alias expansion", err)
	}
}

func TestADefinitionAliasingWithinTheNodeBudgetLoads(t *testing.T) {
	if _, err := LoadDefinition(aliasedWithDocument(1, 3)); err != nil {
		t.Fatal(err)
	}
}

// aliasedListDocument anchors a list of 99 scalars once and aliases it from
// `aliases` Steps, so each alias charges the node budget 100 nodes: the list and
// its items.
func aliasedListDocument(aliases int) []byte {
	items := strings.TrimSuffix(strings.Repeat("1, ", 99), ", ")
	var b strings.Builder
	b.WriteString("id: wf_budget\nname: Budget\nversion: 1\nstatus: published\nsteps:\n")
	fmt.Fprintf(&b, "  - id: anchor\n    use: component.crm.lookup@1\n    with: { v: &l [%s] }\n", items)
	for i := 0; i < aliases; i++ {
		fmt.Fprintf(&b, "  - id: s%d\n    use: component.crm.lookup@1\n    with: { v: *l }\n", i)
	}
	return []byte(b.String())
}

func TestAnAliasedDefinitionIsChargedOnlyForTheNodesAliasesReach(t *testing.T) {
	if _, err := LoadDefinition(aliasedListDocument(maxDefinitionNodes / 100)); err != nil {
		t.Fatalf("a definition at the budget was refused: %v", err)
	}
	_, err := LoadDefinition(aliasedListDocument(maxDefinitionNodes/100 + 1))
	if err == nil || !strings.Contains(err.Error(), "through its aliases") {
		t.Fatalf("a definition one alias over the budget was not refused for its aliases: %v", err)
	}
}

func TestALargePlainDefinitionWithNoAliasesLoads(t *testing.T) {
	items := strings.TrimSuffix(strings.Repeat("1, ", 2*maxDefinitionNodes), ", ")
	doc := "id: wf_large\nname: Large\nversion: 1\nstatus: published\nsteps:\n" +
		"  - id: s\n    use: component.crm.lookup@1\n    with: { v: [" + items + "] }\n"
	if _, err := LoadDefinition([]byte(doc)); err != nil {
		t.Fatal(err)
	}
}

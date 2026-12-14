package hatua

import (
	"fmt"
	"strings"
	"testing"
)

func policyDocument(policy string) []byte {
	return []byte(fmt.Sprintf(`
id: wf_policy
name: Policy
version: 1
status: published
triggers:
  - id: start
    use: core.manual
steps:
  - id: lookup
    use: crm.lookup
    policy: %s
  - id: done
    use: core.end
`, policy))
}

func TestAMalformedPolicyIsRejectedAtDecode(t *testing.T) {
	cases := map[string]struct{ policy, want string }{
		"not a mapping":           {"3", "policy must be a mapping"},
		"a float":                 {"{ attempts: 1.5 }", "policy attempts must be an integer"},
		"a string":                {"{ timeout_ms: soon }", "policy timeout_ms must be an integer"},
		"too large for int":       {"{ attempts: 9223372036854775808 }", "policy attempts is out of range"},
		"a float too large":       {"{ attempts: 1e300 }", "policy attempts is out of range"},
		"a non-integral exponent": {"{ attempts: 2.5e0 }", "policy attempts must be an integer"},
		"not a YAML 1.2 integer":  {"{ attempts: 1_000 }", "policy attempts must be an integer"},
		"unknown key":             {"{ retries: 3 }", "field retries not found in policy"},
		"duplicate key":           {"{ attempts: 1, attempts: 50 }", "policy attempts is defined more than once"},
		"aliased key":             {"{ &timeout_ms attempts: 1, *timeout_ms : 50 }", "policy keys must be plain scalars"},
		"null":                    {"null", "policy must be a mapping"},
		"no value":                {"", "policy must be a mapping"},
		"zero attempts":           {"{ attempts: 0 }", "policy attempts must be at least 1, got 0"},
		"negative backoff":        {"{ backoff_ms: -1 }", "policy backoff_ms must be at least 0, got -1"},
		"zero timeout":            {"{ timeout_ms: 0 }", "policy timeout_ms must be at least 1, got 0"},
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

func TestANullPolicyIsRejectedAnywhereInTheStepTree(t *testing.T) {
	_, err := LoadDefinition([]byte(`
id: wf_policy
name: Policy
version: 1
status: published
steps: []
blocks:
  - id: guarded
    steps:
      - id: attempt
        use: core.try
        handler:
          - id: lookup
            use: crm.lookup
            with: { policy: null }
            policy: null
`))
	if err == nil || !strings.Contains(err.Error(), "line 16: policy must be a mapping") {
		t.Fatalf("a null policy in a block's handler was not rejected: %v", err)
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
		"a leading zero":    {"010", 10},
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

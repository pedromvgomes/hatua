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
		"not a mapping":     {"3", "policy must be a mapping"},
		"a float":           {"{ attempts: 1.5 }", "policy attempts must be an integer"},
		"a string":          {"{ timeout_ms: soon }", "policy timeout_ms must be an integer"},
		"too large for int": {"{ attempts: 9223372036854775808 }", "cannot unmarshal"},
		"unknown key":       {"{ retries: 3 }", "field retries not found in policy"},
		"duplicate key":     {"{ attempts: 1, attempts: 50 }", "policy attempts is defined more than once"},
		"aliased key":       {"{ &timeout_ms attempts: 1, *timeout_ms : 50 }", "policy keys must be plain scalars"},
		"null":              {"null", "policy must be a mapping"},
		"no value":          {"", "policy must be a mapping"},
		"zero attempts":     {"{ attempts: 0 }", "policy attempts must be at least 1, got 0"},
		"negative backoff":  {"{ backoff_ms: -1 }", "policy backoff_ms must be at least 0, got -1"},
		"zero timeout":      {"{ timeout_ms: 0 }", "policy timeout_ms must be at least 1, got 0"},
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

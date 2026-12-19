package hatua

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Marshalling a loaded Definition and loading the result gives an equal
// Definition. A Host that stores a Definition it edited writes it with
// yaml.Marshal, so a field the writer drops or reshapes changes the workflow
// without a diagnostic.
func roundTrips(t *testing.T, doc Definition) {
	t.Helper()
	written, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("marshalling: %v", err)
	}
	again, err := LoadDefinition(written)
	if err != nil {
		t.Fatalf("reloading: %v\n%s", err, written)
	}
	if !reflect.DeepEqual(doc, *again) {
		t.Fatalf("round trip changed the definition\nbefore: %+v\nafter:  %+v\n%s", doc, *again, written)
	}
}

func TestEveryCorpusDefinitionRoundTripsThroughYAML(t *testing.T) {
	for _, path := range corpus(t, "definition/valid") {
		t.Run(filepath.Base(path), func(t *testing.T) {
			doc, err := LoadDefinition(read(t, path))
			if err != nil {
				t.Fatalf("loading: %v", err)
			}
			roundTrips(t, *doc)
		})
	}
	for _, path := range corpus(t, "definition/rules") {
		var file ruleCorpus
		if err := yaml.Unmarshal(read(t, path), &file); err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		for _, scenario := range file.Scenarios {
			t.Run(filepath.Base(path)+"/"+scenario.Name, func(t *testing.T) {
				written, err := yaml.Marshal(scenario.Definition)
				if err != nil {
					t.Fatalf("marshalling: %v", err)
				}
				doc, err := LoadDefinition(written)
				if err != nil {
					t.Skipf("scenario is not a loadable definition: %v", err)
				}
				roundTrips(t, *doc)
			})
		}
	}
}

func TestAPolicyRoundTripsThroughYAML(t *testing.T) {
	source := `
id: wf
name: W
version: 1
status: draft
steps:
  - id: call
    use: component.note
    policy: { attempts: 3, backoff_ms: 0, timeout_ms: 500 }
  - id: bare
    use: component.note
    policy: { attempts: 2 }
`
	doc, err := LoadDefinition([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Steps[0].Policy == nil || doc.Steps[0].Policy.TimeoutMs != 500 {
		t.Fatalf("expected the policy to load, got %+v", doc.Steps[0].Policy)
	}
	roundTrips(t, *doc)
	written, _ := yaml.Marshal(doc)
	if strings.Contains(string(written), "backoff_ms: 0") {
		t.Fatalf("expected an absent backoff to stay absent, got\n%s", written)
	}
}

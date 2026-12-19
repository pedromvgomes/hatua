package hatua

import (
	"strings"
	"testing"
)

// LoadManifests decodes with KnownFields(true), so any key the schema accepts
// and this package's structs do not rejects the *whole catalogue file* — not
// just the manifest carrying it. A Host narrowing a map field's entry types is
// writing exactly what component-manifest.schema.yaml documents, and it used to
// fail with "field entry_types not found in type hatua.Field".
func TestLoadManifestsAcceptsEveryDocumentedFieldKey(t *testing.T) {
	manifests, err := LoadManifests([]byte(`
components:
  - kind: component
    use: core.map@1
    name: Map values
    fields:
      - k: entries
        label: Entries
        kind: map
        req: true
        hint: What the next step receives.
        ph: key
        entry_types: [text, number]
        when: [mode, advanced]
    outputs: []
`))
	if err != nil {
		t.Fatalf("loading: %v", err)
	}
	if len(manifests) != 1 {
		t.Fatalf("expected one manifest, got %d", len(manifests))
	}

	field := manifests[0].Fields[0]
	if len(field.EntryTypes) != 2 || field.EntryTypes[0] != "text" {
		t.Fatalf("entry_types did not round-trip: %#v", field.EntryTypes)
	}
}

func TestLoadManifestsRefusesAUseThatIsNotAVersionedVerb(t *testing.T) {
	for _, use := range []string{"component.email.send", "crm.lookup@1", "block.x", "core.try@0", "component.x@1000000000"} {
		single := "kind: component\nuse: " + use + "\nname: N\nfields: []\noutputs: []\n"
		if _, err := LoadManifests([]byte(single)); err == nil {
			t.Errorf("single manifest with use %q was accepted", use)
		}
		catalogue := "components:\n  - kind: component\n    use: " + use + "\n    name: N\n    fields: []\n    outputs: []\n"
		if _, err := LoadManifests([]byte(catalogue)); err == nil {
			t.Errorf("catalogue with use %q was accepted", use)
		}
	}
}

func TestLoadManifestsRefusesACatalogueDeclaringAUseTwice(t *testing.T) {
	entry := "  - kind: component\n    use: component.vault.call@1\n    name: N\n    fields: []\n    outputs: []\n"
	_, err := LoadManifests([]byte("components:\n" + entry + entry))
	if err == nil || !strings.Contains(err.Error(), "component.vault.call@1") {
		t.Fatalf("err = %v, want one naming the repeated use", err)
	}
}

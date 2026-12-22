package hatua

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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
	if !equalIgnoringEmpty(reflect.ValueOf(doc), reflect.ValueOf(*again)) {
		t.Fatalf("round trip changed the definition\nbefore: %+v\nafter:  %+v\n%s", doc, *again, written)
	}
}

// equalIgnoringEmpty is reflect.DeepEqual except that an empty slice or map
// equals a nil one. The writer omits an empty `with:` or `steps:`, so a
// definition that spelled one out reloads with it absent: the same workflow.
// A time.Time compares by instant, and any other struct with unexported fields
// is compared whole, because reflection cannot read those fields one by one.
func equalIgnoringEmpty(a, b reflect.Value) bool {
	if a.Kind() != b.Kind() || a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !equalIgnoringEmpty(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		for _, k := range a.MapKeys() {
			other := b.MapIndex(k)
			if !other.IsValid() || !equalIgnoringEmpty(a.MapIndex(k), other) {
				return false
			}
		}
		return true
	case reflect.Struct:
		if a.Type() == reflect.TypeOf(time.Time{}) {
			return a.Interface().(time.Time).Equal(b.Interface().(time.Time))
		}
		if !a.CanInterface() || hasUnexportedField(a.Type()) {
			return reflect.DeepEqual(a.Interface(), b.Interface())
		}
		for i := 0; i < a.NumField(); i++ {
			if !equalIgnoringEmpty(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return equalIgnoringEmpty(a.Elem(), b.Elem())
	case reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return equalIgnoringEmpty(a.Elem(), b.Elem())
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

func hasUnexportedField(t reflect.Type) bool {
	for i := 0; i < t.NumField(); i++ {
		if !t.Field(i).IsExported() {
			return true
		}
	}
	return false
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
		var file struct {
			Scenarios []struct {
				Name       string    `yaml:"name"`
				Definition yaml.Node `yaml:"definition"`
			} `yaml:"scenarios"`
		}
		if err := yaml.Unmarshal(read(t, path), &file); err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		for _, scenario := range file.Scenarios {
			t.Run(filepath.Base(path)+"/"+scenario.Name, func(t *testing.T) {
				source, err := yaml.Marshal(&scenario.Definition)
				if err != nil {
					t.Fatalf("extracting the fixture: %v", err)
				}
				original, err := LoadDefinition(source)
				if err != nil {
					t.Skipf("scenario is not a loadable definition: %v", err)
				}
				roundTrips(t, *original)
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
    use: component.note@1
    policy: { attempts: 3, backoff_ms: 0, timeout_ms: 500 }
  - id: bare
    use: component.note@1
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

// requireInstant fails unless held is the datetime 2030-01-31T09:00:00Z, so a
// loader that drops a datetime variable's value, or reads it as text, is caught.
func requireInstant(t *testing.T, label string, held any) {
	t.Helper()
	at, ok := held.(time.Time)
	if !ok || !at.Equal(time.Date(2030, time.January, 31, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("%s: expected the variable to hold the instant 2030-01-31T09:00:00Z, got %#v", label, held)
	}
}

// A timestamp a Step's `with` reads as text stays a timestamp for every other
// alias to the same anchor, whichever top-level key yaml.v3 decodes first.
func TestAnAnchoredTimestampDecodesTheSameWhicheverKeyComesFirst(t *testing.T) {
	const head = `
id: wf
name: W
version: 1
status: draft
blocks:
  - id: holder
    vars:
      - { key: at, t: datetime, value: &moment 2030-01-31T09:00:00Z }
    steps:
      - { id: noop, use: core.wait@1, with: { until: "2030-01-31T09:00:00Z" } }
`
	const vars = `
vars:
  - { key: at, t: datetime, value: *moment }
`
	const steps = `
steps:
  - { id: pause, use: core.wait@1, with: { until: *moment } }
`
	var values []any
	for name, source := range map[string]string{
		"steps before vars": head + steps + vars,
		"vars before steps": head + vars + steps,
	} {
		doc, err := LoadDefinition([]byte(source))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if until, ok := doc.Steps[0].With["until"].(string); !ok || until != "2030-01-31T09:00:00Z" {
			t.Fatalf("%s: expected the wait's until as its text, got %#v", name, doc.Steps[0].With["until"])
		}
		requireInstant(t, name, doc.Vars[0].Value)
		values = append(values, doc.Vars[0].Value)
	}
	if !reflect.DeepEqual(values[0], values[1]) {
		t.Fatalf("expected the variable's value to be the same in both orders, got %#v and %#v", values[0], values[1])
	}
}

func TestADatetimeVariableRoundTripsThroughYAML(t *testing.T) {
	source := `
id: wf
name: W
version: 1
status: draft
vars:
  - { key: at, t: datetime, value: 2030-01-31T09:00:00Z }
steps:
  - id: call
    use: component.note@1
`
	doc, err := LoadDefinition([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	requireInstant(t, "loaded", doc.Vars[0].Value)
	roundTrips(t, *doc)
}

// A plain `<<` under `with` is a field named `<<` to the builder, so reading it
// as a merge key runs a `with` the builder never showed.
func TestAMergeKeyUnderWithIsAFieldNamedByIt(t *testing.T) {
	doc, err := LoadDefinition([]byte(`
id: wf
name: W
version: 1
status: draft
triggers:
  - { id: nightly, use: core.schedule@1, with: { cron: "0 7 * * *", <<: { timezone: Local } } }
steps:
  - { id: call, use: acme.call@1, with: { cron: "0 7 * * *", <<: { timezone: Local } } }
`))
	if err != nil {
		t.Fatal(err)
	}
	want := With{"cron": "0 7 * * *", "<<": map[string]any{"timezone": "Local"}}
	for label, with := range map[string]With{"trigger": doc.Triggers[0].With, "step": doc.Steps[0].With} {
		if !reflect.DeepEqual(with, want) {
			t.Errorf("%s: expected %#v, got %#v", label, want, with)
		}
	}
	if found := MalformedSchedules(*doc); len(found) != 0 {
		t.Errorf("expected no schedule diagnostics, got %+v", found)
	}
	roundTrips(t, *doc)
}

// A plain `<<` in a variable's value is a key named `<<` to the builder.
func TestAMergeKeyInAVariableValueIsAKeyNamedByIt(t *testing.T) {
	doc, err := LoadDefinition([]byte(`
id: wf
name: W
version: 1
status: draft
vars: [{ key: cfg, t: object, value: { a: 1, <<: { b: 2 } } }]
blocks:
  - id: holder
    vars: [{ key: cfg, t: object, value: { a: 1, <<: { b: 2 } } }]
    steps: []
steps: []
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": 1, "<<": map[string]any{"b": 2}}
	for label, got := range map[string]any{"root": doc.Vars[0].Value, "block": doc.Blocks[0].Vars[0].Value} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: expected %#v, got %#v", label, want, got)
		}
	}
	roundTrips(t, *doc)
}

func TestAnUnquotedTimestampInATextVariableIsItsText(t *testing.T) {
	doc, err := LoadDefinition([]byte(`
id: wf
name: W
version: 1
status: draft
vars: [{ key: on, t: text, value: 2030-01-31 }]
steps: []
`))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Vars[0].Value != "2030-01-31" {
		t.Errorf("expected the text, got %#v", doc.Vars[0].Value)
	}
	roundTrips(t, *doc)
}

func TestAnUnknownVariableKeyIsRefused(t *testing.T) {
	for name, variable := range map[string]string{
		"in the variable":         `{ key: a, t: text, value: x, extra: 1 }`,
		"a merge key":             `{ key: a, t: text, <<: { value: x } }`,
		"in a declaration":        `{ key: a, t: object, of: [{ k: b, label: B, t: text, extra: 1 }] }`,
		"in a nested declaration": `{ key: a, t: object, of: [{ k: b, label: B, t: object, of: [{ k: c, label: C, t: text, extra: 1 }] }] }`,
	} {
		_, err := LoadDefinition([]byte("{ id: wf, name: W, version: 1, status: draft, steps: [], vars: [" + variable + "] }"))
		if err == nil {
			t.Errorf("%s: expected a refusal", name)
		}
	}
}

func TestAVariableTheDecoderCannotReadIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ variable, want string }{
		"not a mapping":           {`a`, "variable must be a mapping"},
		"a key of the wrong kind": {`{ key: [a], t: text, value: x }`, "cannot unmarshal !!seq into string"},
	} {
		_, err := LoadDefinition([]byte("{ id: wf, name: W, version: 1, status: draft, steps: [], vars: [" + c.variable + "] }"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: expected %q, got %v", name, c.want, err)
		}
	}
}

// An item of `of` that is not a mapping has no keys to check, and the ones
// after it are still checked.
func TestAnUnknownKeyAfterANullDeclarationIsRefused(t *testing.T) {
	_, err := LoadDefinition([]byte("{ id: wf, name: W, version: 1, status: draft, steps: [], vars: [{ key: a, t: object, of: [null, { k: b, label: B, t: text, extra: 1 }] }] }"))
	if err == nil || !strings.Contains(err.Error(), "field extra not found in declaration") {
		t.Fatalf("expected the unknown key to be refused, got %v", err)
	}
}

func TestAnAnchorSharedByAVariableAndAWithDecodesTheSameInEitherOrder(t *testing.T) {
	const head = `
id: wf
name: W
version: 1
status: draft
blocks:
  - id: holder
    vars:
      - { key: cfg, t: object, value: &shared { <<: { b: 2 } } }
    steps: []
`
	const vars = `
vars:
  - { key: cfg, t: object, value: *shared }
`
	const steps = `
steps:
  - { id: call, use: acme.call@1, with: { cfg: *shared } }
`
	want := map[string]any{"<<": map[string]any{"b": 2}}
	for name, source := range map[string]string{
		"steps before vars": head + steps + vars,
		"vars before steps": head + vars + steps,
	} {
		doc, err := LoadDefinition([]byte(source))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for label, got := range map[string]any{"variable": doc.Vars[0].Value, "with": doc.Steps[0].With["cfg"]} {
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: expected %#v, got %#v", name, label, want, got)
			}
		}
	}
}

package hatua

import (
	"reflect"
	"slices"
	"testing"
)

var coreVerbs = []string{
	ForkVerb, RepeatVerb, ForEachVerb, TryVerb, EndVerb, FailVerb, StopVerb,
	MappingVerb, SetVarVerb, ReturnVerb, ManualVerb, ScheduleVerb, WaitVerb, SignalVerb,
}

func TestCoreManifestsDeclareExactlyTheCoreVerbs(t *testing.T) {
	uses := []string{}
	for _, manifest := range CoreManifests() {
		uses = append(uses, manifest.Use)
	}
	if len(uses) != 14 {
		t.Fatalf("expected fourteen core manifests, got %d: %v", len(uses), uses)
	}
	want := slices.Clone(coreVerbs)
	slices.Sort(uses)
	slices.Sort(want)
	if len(slices.Compact(slices.Clone(uses))) != len(uses) {
		t.Fatalf("expected every core manifest's use to be unique, got %v", uses)
	}
	if !slices.Equal(uses, want) {
		t.Fatalf("expected the core manifests to be %v, got %v", want, uses)
	}
}

func TestCoreManifestsAreTriggersExactlyWhereTheVerbIsATrigger(t *testing.T) {
	for _, manifest := range CoreManifests() {
		trigger := manifest.Use == ManualVerb || manifest.Use == ScheduleVerb
		if (manifest.Kind == KindTrigger) != trigger {
			t.Fatalf("%s has kind %q", manifest.Use, manifest.Kind)
		}
	}
}

func TestEditingTheReturnedCoreManifestsLeavesTheSharedSetAlone(t *testing.T) {
	handed := CoreManifests()
	for i := range handed {
		handed[i].Use = "component.mutated@1"
		for j := range handed[i].Fields {
			handed[i].Fields[j].K = "mutated"
			for k := range handed[i].Fields[j].EntryTypes {
				handed[i].Fields[j].EntryTypes[k] = "mutated"
			}
		}
		for j := range handed[i].Outputs {
			handed[i].Outputs[j].K = "mutated"
			for k := range handed[i].Outputs[j].Of {
				handed[i].Outputs[j].Of[k].K = "mutated"
			}
		}
	}

	for _, manifest := range CoreManifests() {
		if manifest.Use == "component.mutated@1" {
			t.Fatalf("a caller's edit reached the shared set")
		}
		for _, field := range manifest.Fields {
			if field.K == "mutated" || slices.Contains(field.EntryTypes, "mutated") {
				t.Fatalf("a caller's edit reached %s's fields", manifest.Use)
			}
		}
		for _, output := range manifest.Outputs {
			if output.K == "mutated" {
				t.Fatalf("a caller's edit reached %s's outputs", manifest.Use)
			}
			for _, member := range output.Of {
				if member.K == "mutated" {
					t.Fatalf("a caller's edit reached %s's nested outputs", manifest.Use)
				}
			}
		}
	}
}

// A copy is the generated set as it stands, down to which slices are nil: a
// caller reading `Metadata == nil` or `len(Of) == 0` sees the same answer from
// CoreManifests as the validator does from the shared set.
func TestCoreManifestsCopyTheSharedSetExactly(t *testing.T) {
	if handed := CoreManifests(); !reflect.DeepEqual(handed, coreManifests) {
		t.Fatalf("expected the copy to equal the shared set, got %#v", handed)
	}
}

func TestCopyManifestDetachesOptionsAndMetadata(t *testing.T) {
	original := Manifest{
		Use: "component.pick@1",
		Fields: []Field{
			{Kind: "select", K: "colour", Options: []FieldOption{{Value: "red", Label: "Red"}}},
			{Kind: "text", K: "note"},
		},
		Metadata: []Descriptor{{K: "owner", Label: "Owner"}},
	}

	copied := copyManifest(original)
	if !reflect.DeepEqual(copied, original) {
		t.Fatalf("expected the copy to equal the original, got %#v", copied)
	}
	copied.Fields[0].Options[0].Value = "mutated"
	copied.Metadata[0].K = "mutated"
	if original.Fields[0].Options[0].Value != "red" {
		t.Fatal("an edit to the copy's options reached the original")
	}
	if original.Metadata[0].K != "owner" {
		t.Fatal("an edit to the copy's metadata reached the original")
	}
}

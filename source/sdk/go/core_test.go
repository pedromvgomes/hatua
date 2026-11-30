package hatua

import (
	"slices"
	"testing"
)

var coreVerbs = []string{
	ForkVerb, RepeatVerb, ForEachVerb, TryVerb, EndVerb,
	MappingVerb, SetVarVerb, ReturnVerb, ManualVerb, ScheduleVerb,
}

func TestCoreManifestsDeclareExactlyTheCoreVerbs(t *testing.T) {
	uses := []string{}
	for _, manifest := range CoreManifests() {
		uses = append(uses, manifest.Use)
	}
	if len(uses) != 10 {
		t.Fatalf("expected ten core manifests, got %d: %v", len(uses), uses)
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
		handed[i].Use = "component.mutated"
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
		if manifest.Use == "component.mutated" {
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

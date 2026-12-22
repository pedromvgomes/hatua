package hatua

// The verbs under core. that are not already named beside the structural rules
// that read them (ReturnVerb, ForkVerb, ForEachVerb, RepeatVerb, SetVarVerb,
// TryVerb in definition.go; MappingVerb in slots.go). Every core verb has a
// constant, so a caller never spells one as a literal.
//
// EndVerb, FailVerb and StopVerb finish the run and carry its outcome: EndVerb
// as succeeded, FailVerb as failed with an error a core.try catches, and
// StopVerb as failed with an error nothing catches. ManualVerb and ScheduleVerb
// are Trigger verbs: a run started by hand, and a run started on a cron
// schedule. WaitVerb parks the run until a time passes and SignalVerb until a
// named signal arrives.
const (
	EndVerb      = "core.end@1"
	FailVerb     = "core.fail@1"
	StopVerb     = "core.stop@1"
	WaitVerb     = "core.wait@1"
	SignalVerb   = "core.signal@1"
	ManualVerb   = "core.manual@1"
	ScheduleVerb = "core.schedule@1"
)

// CoreManifests returns the manifest for every verb under core., in a fresh
// copy on every call. The Fields, Outputs and Metadata slices are copied with
// it: a caller editing what it was handed would otherwise edit the set every
// other caller and the validator read.
func CoreManifests() []Manifest {
	out := make([]Manifest, len(coreManifests))
	for i, manifest := range coreManifests {
		out[i] = copyManifest(manifest)
	}
	return out
}

func copyManifest(m Manifest) Manifest {
	if m.Fields != nil {
		fields := make([]Field, len(m.Fields))
		for i, field := range m.Fields {
			if field.Options != nil {
				field.Options = append([]FieldOption{}, field.Options...)
			}
			if field.EntryTypes != nil {
				field.EntryTypes = append([]string{}, field.EntryTypes...)
			}
			fields[i] = field
		}
		m.Fields = fields
	}
	m.Outputs = copyOutputs(m.Outputs)
	if m.Metadata != nil {
		m.Metadata = append([]Descriptor{}, m.Metadata...)
	}
	return m
}

func copyOutputs(outputs []Output) []Output {
	if outputs == nil {
		return nil
	}
	out := make([]Output, len(outputs))
	for i, output := range outputs {
		output.Of = copyOutputs(output.Of)
		out[i] = output
	}
	return out
}

// withCoreManifests is the catalogue the validator reads: the Host's manifests,
// then the SDK's manifest for each core verb the Host does not declare. A Host
// manifest under a core verb wins over the SDK's. The rules Hatua holds
// structurally, such as a schedule's cron, apply whatever that manifest
// declares.
//
// The SDK's entries are appended uncopied. Nothing in the validator writes to a
// manifest, and the result never leaves the package.
func withCoreManifests(manifests []Manifest) []Manifest {
	declared := make(map[string]bool, len(manifests))
	for _, manifest := range manifests {
		declared[manifest.Use] = true
	}
	out := make([]Manifest, 0, len(manifests)+len(coreManifests))
	out = append(out, manifests...)
	for _, manifest := range coreManifests {
		if !declared[manifest.Use] {
			out = append(out, manifest)
		}
	}
	return out
}

// indexByUse keys manifests by Use. A later manifest under the same Use
// replaces an earlier one.
func indexByUse(manifests []Manifest) map[string]Manifest {
	byUse := make(map[string]Manifest, len(manifests))
	for _, manifest := range manifests {
		byUse[manifest.Use] = manifest
	}
	return byUse
}

// coreStepVerbs are the core Step verbs a definition may use; any other core
// Step is an unknown Component, even when a manifest declares it.
var coreStepVerbs = map[string]bool{
	ForkVerb: true, RepeatVerb: true, ForEachVerb: true, TryVerb: true,
	EndVerb: true, FailVerb: true, StopVerb: true, SetVarVerb: true,
	MappingVerb: true, ReturnVerb: true, WaitVerb: true, SignalVerb: true,
}

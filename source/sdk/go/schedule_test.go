package hatua

import "testing"

// The grammar and zone cases live in conformance/definition/rules/core-verbs.yaml.
// These hold what a scenario cannot say.

func scheduled(with map[string]any) Definition {
	return Definition{
		ID: "wf", Name: "Scheduled", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "nightly", Use: ScheduleVerb, With: with}},
	}
}

func TestEveryListedTimeZoneIsAccepted(t *testing.T) {
	for _, zone := range TimeZones() {
		doc := scheduled(map[string]any{"cron": "0 7 * * *", "timezone": zone})
		if found := MalformedSchedules(doc); len(found) != 0 {
			t.Errorf("%s: expected no diagnostics, got %+v", zone, found)
		}
	}
}

func TestAHostsScheduleManifestDoesNotLiftTheScheduleRules(t *testing.T) {
	host := Manifest{Kind: KindTrigger, Use: ScheduleVerb, Name: "Schedule"}
	doc := scheduled(map[string]any{"cron": "@daily", "timezone": "Mars/Base"})
	found := ValidateDefinition(doc, []Manifest{host}).ByTrigger["nightly"]
	if len(found) != 2 || found[0].Code != CodeTriggerScheduleCronInvalid ||
		found[1].Code != CodeTriggerScheduleTimezoneUnknown {
		t.Fatalf("expected the cron and the time zone refused, got %+v", found)
	}
}

func TestAScheduleRequiresACronOnceWhateverManifestDeclaresIt(t *testing.T) {
	fieldless := []Manifest{{Kind: KindTrigger, Use: ScheduleVerb, Name: "Schedule"}}
	// No manifests reads the SDK's own, which requires the cron.
	for _, manifests := range [][]Manifest{fieldless, nil} {
		for _, with := range []map[string]any{nil, {"cron": "  "}} {
			found := ValidateDefinition(scheduled(with), manifests).ByTrigger["nightly"]
			if len(found) != 1 || found[0].Code != CodeFieldRequired || found[0].FieldKey != "cron" {
				t.Errorf("%d manifests, %v: expected the cron required, got %+v",
					len(manifests), with, found)
			}
		}
	}
}

// yaml.v3 drops a leading newline when it writes a string, so the corpus, whose
// every definition is written back, cannot hold this one.
func TestALeadingNewlineIsNotASpaceBeforeACron(t *testing.T) {
	found := MalformedSchedules(scheduled(map[string]any{"cron": "\n0 7 * * 1-5"}))
	if len(found) != 1 || found[0].Code != CodeTriggerScheduleCronInvalid {
		t.Fatalf("expected the cron refused, got %+v", found)
	}
}

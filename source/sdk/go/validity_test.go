package hatua

import "testing"

// everyCoreVerb uses every core verb, and reads the outputs the core manifests
// declare (`item`, `error`), so it validates only if the validator knows those
// verbs without a Host declaring them.
func everyCoreVerb() Definition {
	return Definition{
		ID: "wf", Name: "Every core verb", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{
			{ID: "by_hand", Use: ManualVerb},
			{ID: "nightly", Use: ScheduleVerb, With: map[string]any{"cron": "0 7 * * 1-5"}},
		},
		Vars: []Variable{
			{Key: "count", T: "number", Value: 0},
			{Key: "inbox", T: "list", Of: []Declaration{{K: "subject", Label: "Subject", T: "text"}}, Value: []any{}},
		},
		Blocks: []Block{{
			ID:      "archive",
			Outputs: []Declaration{{K: "url", Label: "URL", T: "text"}},
			Steps: []Step{
				{ID: "ret", Use: ReturnVerb, With: map[string]any{"url": "archive/latest"}},
			},
		}},
		Steps: []Step{
			{ID: "loop", Use: ForEachVerb, With: map[string]any{ForEachListField: "{{ var.inbox }}"}, Steps: []Step{
				{ID: "bump", Use: SetVarVerb, With: map[string]any{"key": "count", "value": "{{ var.count + 1 }}"}},
				{ID: "shape", Use: MappingVerb, With: map[string]any{"entries": []any{
					map[string]any{"key": "subject", "value": "{{ steps.loop.item.subject }}", "type": "text"},
				}}},
			}},
			{ID: "again", Use: RepeatVerb, Until: "{{ var.count > 3 }}", Steps: []Step{
				{ID: "attempt", Use: TryVerb, With: map[string]any{"attempts": 2},
					Steps: []Step{{ID: "call", Use: "block.archive"}},
					Handler: []Step{{ID: "why", Use: MappingVerb, With: map[string]any{"entries": []any{
						map[string]any{"key": "reason", "value": "{{ steps.attempt.error.message }}", "type": "text"},
					}}}},
				},
			}},
			{ID: "decide", Use: ForkVerb, Branches: []Branch{
				{Label: "Busy", When: "{{ var.count > 1 }}", Steps: []Step{{ID: "stop", Use: EndVerb}}},
				{Label: "Otherwise", Steps: []Step{}},
			}},
		},
	}
}

func TestEveryCoreVerbValidatesWithNoHostManifests(t *testing.T) {
	found := ValidateDefinition(everyCoreVerb(), nil)
	if len(found.All) != 0 {
		t.Fatalf("expected no diagnostics, got %+v", found.All)
	}
}

func TestExpressionRulesReadTheCoreOutputsWithNoHostManifests(t *testing.T) {
	if found := ExpressionRules(everyCoreVerb(), nil, nil); len(found) != 0 {
		t.Fatalf("expected no diagnostics, got %+v", found)
	}
}

// The SDK's core.schedule requires `cron`, so the core set is read for its
// rules and not only for the names it makes known.
func TestCoreManifestRulesApplyWithNoHostManifests(t *testing.T) {
	doc := everyCoreVerb()
	doc.Triggers[1].With = nil
	found := ValidateDefinition(doc, nil)
	if len(found.All) != 1 || found.All[0].Code != CodeFieldRequired ||
		found.All[0].TriggerID != "nightly" || found.All[0].FieldKey != "cron" {
		t.Fatalf("expected one missing cron on the schedule, got %+v", found.All)
	}
}

func TestAHostsCoreManifestWinsOverTheSDKs(t *testing.T) {
	// A Host core.for_each that names its field `over` and its output `entry`,
	// where the SDK's names them `list` and `item`.
	host := Manifest{
		Kind: KindComponent, Use: ForEachVerb, Name: "For each",
		Fields:  []Field{{Kind: "ref", K: "over", Label: "Over"}},
		Outputs: []Output{{K: "entry", Label: "Entry", T: "text"}},
	}
	doc := Definition{
		ID: "wf", Name: "Override", Version: 1, Status: StatusDraft,
		Steps: []Step{
			{ID: "loop", Use: ForEachVerb, Steps: []Step{
				{ID: "shape", Use: MappingVerb, With: map[string]any{"entries": []any{
					map[string]any{"key": "subject", "value": "{{ steps.loop.entry }}", "type": "text"},
				}}},
			}},
		},
	}

	// The SDK's manifest would report the empty `list` and the unknown `entry`.
	if found := ValidateDefinition(doc, nil); len(found.All) == 0 {
		t.Fatalf("expected the SDK's core.for_each to refuse this document")
	}
	if found := ValidateDefinition(doc, []Manifest{host}); len(found.All) != 0 {
		t.Fatalf("expected the Host's core.for_each to be the one read, got %+v", found.All)
	}
	if found := ExpressionRules(doc, []Manifest{host}, nil); len(found) != 0 {
		t.Fatalf("expected the Host's core.for_each to scope `entry`, got %+v", found)
	}
}

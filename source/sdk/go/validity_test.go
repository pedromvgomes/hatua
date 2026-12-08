package hatua

import (
	"testing"

	"hatua.dev/go/expressions"
)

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
				{Label: "Broken", When: "{{ var.count < 0 }}", Steps: []Step{{ID: "broken", Use: FailVerb, With: map[string]any{
					"message": "The count went negative",
					"outcome": []any{
						map[string]any{"key": "count", "value": "{{ var.count }}", "type": "number"},
					},
				}}}},
				{Label: "Runaway", When: "{{ var.count > 100 }}", Steps: []Step{
					{ID: "runaway", Use: StopVerb, With: map[string]any{"message": "The count ran away"}},
				}},
				{Label: "Otherwise", Steps: []Step{}},
			}},
		},
	}
}

// Each verb that ends the run ends the path it sits on, so a Step after one in
// the same list is unreachable and refuses publish.
func TestAStepAfterAVerbThatEndsTheRunIsUnreachable(t *testing.T) {
	for _, verb := range []string{EndVerb, FailVerb, StopVerb} {
		doc := Definition{
			ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
			Steps: []Step{
				{ID: "last", Use: verb, With: map[string]any{"message": "Done"}},
				{ID: "later", Use: SetVarVerb},
			},
		}
		var after []Diagnostic
		for _, found := range BlockRules(doc) {
			if found.Code == CodeStepAfterEnd {
				after = append(after, found)
			}
		}
		if len(after) != 1 || after[0].StepID != "later" || after[0].Blocks != BlocksPublish {
			t.Fatalf("%s: expected one publish-blocking STEP_AFTER_END on later, got %+v", verb, after)
		}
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

// readsManualInputs reads a core.manual trigger's inputs from a core.map and a
// core.repeat, so every Template is typed by an input's declaration.
func readsManualInputs(entry, entryType, until string) Definition {
	return Definition{
		ID: "wf", Name: "Manual inputs", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "by_hand", Use: ManualVerb, With: manualInputs(
			map[string]any{"k": "name", "label": "Name", "t": "text"},
			map[string]any{"k": "count", "label": "Count", "t": "number"},
			map[string]any{"k": "customer", "label": "Customer", "t": "object", "of": []any{
				map[string]any{"k": "email", "label": "Email", "t": "text"},
			}},
		)}},
		Steps: []Step{
			{ID: "shape", Use: MappingVerb, With: map[string]any{"entries": []any{
				map[string]any{"key": "out", "value": entry, "type": entryType},
			}}},
			{ID: "again", Use: RepeatVerb, Until: until, Steps: []Step{{ID: "stop", Use: EndVerb}}},
		},
	}
}

func TestAManualInputTypeChecksDownstream(t *testing.T) {
	doc := readsManualInputs("{{ triggers.by_hand.customer.email }}", "text", "{{ triggers.by_hand.count > 1 }}")
	if found := ValidateDefinition(doc, nil); len(found.All) != 0 {
		t.Fatalf("expected no diagnostics, got %+v", found.All)
	}
}

func TestAManualInputIsHeldToItsDeclaredType(t *testing.T) {
	doc := readsManualInputs("{{ triggers.by_hand.name }}", "number", "{{ triggers.by_hand.count }}")
	found := ValidateDefinition(doc, nil).All
	if len(found) != 2 {
		t.Fatalf("expected two type mismatches, got %+v", found)
	}
	for i, want := range []struct{ step, field string }{{"shape", "entries.out"}, {"again", "until"}} {
		if found[i].Code != DefinitionCode(expressions.CodeExprTypeMismatch) ||
			found[i].StepID != want.step || found[i].FieldKey != want.field {
			t.Fatalf("expected a type mismatch on %s.%s, got %+v", want.step, want.field, found[i])
		}
	}
}

// An undeclared input reads exactly as an undeclared member of any step's
// outputs does: the checker types it unknown, which warns rather than blocks.
// An undeclared trigger is a reference to nothing, and blocks.
func TestAnUndeclaredManualInputReadsAsAnyUndeclaredMemberDoes(t *testing.T) {
	doc := readsManualInputs("{{ triggers.by_hand.count }}", "number", "{{ triggers.by_hand.count > 1 }}")
	scope := ScopeFor(doc, StepRef{ID: "again"}, CoreManifests(), nil)
	check := func(template string) []expressions.Diagnostic {
		return expressions.Validate(template, expressions.TypeText, expressions.CheckContext{Scope: scope})
	}

	input, output := check("{{ triggers.by_hand.missing }}"), check("{{ steps.shape.missing }}")
	if len(input) != 1 || input[0].Code != expressions.CodeExprTypeUnknown ||
		len(output) != 1 || output[0].Code != input[0].Code || output[0].Severity != input[0].Severity {
		t.Fatalf("expected an undeclared input to read as an undeclared output does, got %+v and %+v", input, output)
	}

	doc.Steps[0].With["entries"].([]any)[0].(map[string]any)["value"] = "{{ triggers.by_post.count }}"
	found := ValidateDefinition(doc, nil).All
	if len(found) != 1 || found[0].Code != DefinitionCode(expressions.CodeExprUnknownReference) ||
		found[0].StepID != "shape" {
		t.Fatalf("expected one unknown reference on shape, got %+v", found)
	}
}

// Every level of `of` is held to the same rules, each diagnostic names its input
// by its dotted path, and an entry with no name is reported once and not
// checked further.
func TestMalformedManualInputsAreReported(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "Malformed inputs", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "by_hand", Use: ManualVerb, With: manualInputs(
			map[string]any{"k": "a", "label": "A", "t": "text"},
			map[string]any{"k": "a", "label": "A again", "t": "number"},
			map[string]any{"label": "No name", "t": "bogus"},
			map[string]any{"k": "b", "label": "B"},
			map[string]any{"k": "c", "label": "C", "t": "item"},
			map[string]any{"k": "d", "label": "D", "t": "object", "of": []any{
				map[string]any{"k": "e", "label": "E", "t": "text"},
				map[string]any{"k": "e", "label": "E again", "t": ""},
			}},
			"nonsense",
		)}},
	}

	found := ValidateDefinition(doc, nil)
	want := []struct {
		code DefinitionCode
		name string
	}{
		{CodeTriggerInputKeyDuplicate, "a"},
		{CodeTriggerInputKeyMissing, ""},
		{CodeTriggerInputTypeInvalid, "b"},
		{CodeTriggerInputTypeInvalid, "c"},
		{CodeTriggerInputKeyDuplicate, "d.e"},
		{CodeTriggerInputTypeInvalid, "d.e"},
		{CodeTriggerInputKeyMissing, ""},
	}
	if len(found.All) != len(want) || len(found.ByTrigger["by_hand"]) != len(want) {
		t.Fatalf("expected %d diagnostics on the trigger, got %+v", len(want), found.All)
	}
	for i, w := range want {
		got := found.All[i]
		message := FormatDefinitionMessage(w.code, map[string]string{"name": w.name})
		if got.Code != w.code || got.Message != message || got.Blocks != BlocksPublish ||
			got.TriggerID != "by_hand" || got.FieldKey != ManualInputsField {
			t.Fatalf("diagnostic %d: expected %s %q, got %+v", i, w.code, message, got)
		}
	}
}

// An input with a bad type is reported once, by its own rule: it stays in scope
// typed unknown, so a step reading it is not also told it names nothing.
func TestAManualInputWithABadTypeIsReportedOnce(t *testing.T) {
	doc := readsManualInputs("{{ triggers.by_hand.raw }}", "number", "{{ triggers.by_hand.count > 1 }}")
	doc.Triggers[0].With = manualInputs(
		map[string]any{"k": "raw", "label": "Raw"},
		map[string]any{"k": "count", "label": "Count", "t": "number"},
	)
	found := ValidateDefinition(doc, nil).All
	if len(found) != 1 || found[0].Code != CodeTriggerInputTypeInvalid || found[0].TriggerID != "by_hand" {
		t.Fatalf("expected only the input's own diagnostic, got %+v", found)
	}
}

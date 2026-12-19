package hatua

import (
	"math"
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
			// Sequential, because a core.end in a concurrent fork's branch is
			// CodeReturnInConcurrentBranch.
			{ID: "decide", Use: ForkVerb, Concurrent: new(bool), Branches: []Branch{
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
	if found := ExpressionRules(everyCoreVerb(), nil, nil, nil); len(found) != 0 {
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
	if found := ExpressionRules(doc, []Manifest{host}, nil, nil); len(found) != 0 {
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

// crmScore is a Host function: a text and a number in, a number out.
var crmScore = expressions.FunctionSpec{
	Namespace: "crm", Name: "score", Summary: "Scores a customer.",
	Params: []expressions.ParamSpec{
		{Name: "email", Type: expressions.TypeText},
		{Name: "weight", Type: expressions.TypeNumber},
	},
	Returns: expressions.TypeNumber,
}

// mapsOneEntry is a core.map whose one entry is the Template given, held to the
// type given.
func mapsOneEntry(value, valueType string) Definition {
	return Definition{
		ID: "wf", Name: "Host functions", Version: 1, Status: StatusDraft,
		Steps: []Step{
			{ID: "shape", Use: MappingVerb, With: map[string]any{"entries": []any{
				map[string]any{"key": "out", "value": value, "type": valueType},
			}}},
		},
	}
}

func onlyCode(t *testing.T, found []Diagnostic, code expressions.Code) Diagnostic {
	t.Helper()
	if len(found) != 1 || found[0].Code != DefinitionCode(code) {
		t.Fatalf("expected one %s, got %+v", code, found)
	}
	return found[0]
}

func TestAHostFunctionCallChecksCleanAgainstItsDeclaration(t *testing.T) {
	doc := mapsOneEntry(`{{ crm.score("a@b.c", 2) }}`, "number")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{crmScore}})
	if len(found.All) != 0 {
		t.Fatalf("expected no diagnostics, got %+v", found.All)
	}
}

func TestAHostFunctionCallIsHeldToItsArity(t *testing.T) {
	doc := mapsOneEntry(`{{ crm.score("a@b.c") }}`, "number")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{crmScore}}).All
	got := onlyCode(t, found, expressions.CodeExprArityMismatch)
	if got.StepID != "shape" || got.Blocks != BlocksPublish {
		t.Fatalf("expected the arity mismatch on shape, blocking publish, got %+v", got)
	}
}

func TestAHostFunctionCallIsHeldToItsArgumentTypes(t *testing.T) {
	doc := mapsOneEntry(`{{ crm.score("a@b.c", true) }}`, "number")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{crmScore}}).All
	onlyCode(t, found, expressions.CodeExprArgumentType)
}

func TestAHostFunctionsReturnTypeIsHeldToTheSlotItFeeds(t *testing.T) {
	doc := mapsOneEntry(`{{ crm.score("a@b.c", 2) }}`, "boolean")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{crmScore}}).All
	onlyCode(t, found, expressions.CodeExprTypeMismatch)
}

func TestAHostFunctionsQualifiedNameIsDerivedFromNamespaceAndName(t *testing.T) {
	spec := crmScore
	spec.Qualified = "crm.elsewhere"
	doc := mapsOneEntry(`{{ crm.score("a@b.c", 2) }}`, "number")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{spec}})
	if len(found.All) != 0 {
		t.Fatalf("expected crm.score to resolve by namespace and name, got %+v", found.All)
	}
}

func TestACallToAnUndeclaredFunctionIsReportedBesideHostFunctions(t *testing.T) {
	doc := mapsOneEntry(`{{ crm.rank("a@b.c") }}`, "number")
	found := ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{crmScore}}).All
	got := onlyCode(t, found, expressions.CodeExprUnknownFunction)
	if got.StepID != "shape" || got.Blocks != BlocksPublish {
		t.Fatalf("expected the undeclared call reported on shape, got %+v", got)
	}
}

func TestWithNoHostFunctionsOnlyCoreFunctionsAreCallable(t *testing.T) {
	core := mapsOneEntry(`{{ text.upper("a") }}`, "text")
	if found := ValidateDefinition(core, nil, Inputs{}); len(found.All) != 0 {
		t.Fatalf("expected a core call to check clean, got %+v", found.All)
	}
	host := mapsOneEntry(`{{ crm.score("a@b.c", 2) }}`, "number")
	// With no Host function in `crm`, the namespace itself names nothing.
	withNone := ValidateDefinition(host, nil).All
	if got := onlyCode(t, withNone, expressions.CodeExprUnknownReference); got.StepID != "shape" {
		t.Fatalf("expected an undeclared Host call reported on shape, got %+v", got)
	}
	withEmpty := ExpressionRules(host, nil, nil, []expressions.FunctionSpec{})
	if len(withEmpty) != 1 || withEmpty[0].Code != withNone[0].Code {
		t.Fatalf("expected an empty declaration list to read as none, got %+v", withEmpty)
	}
}

// A collision is reported once, under All only: it belongs to no step, trigger,
// block or connection.
func assertOneCollision(t *testing.T, found Validity, name string) {
	t.Helper()
	got := onlyCode(t, found.All, expressions.CodeExprFunctionCollision)
	message := expressions.NewDiagnostic(expressions.CodeExprFunctionCollision, 0,
		map[string]string{"name": name}).Message
	if got.Message != message || got.Blocks != BlocksPublish ||
		got.StepID != "" || got.TriggerID != "" || got.BlockID != "" || got.ConnectionID != "" {
		t.Fatalf("expected a subjectless collision on %s, got %+v", name, got)
	}
	if len(found.ByStep)+len(found.ByTrigger)+len(found.ByBlock)+len(found.ByConnection) != 0 {
		t.Fatalf("expected the collision filed under All only, got %+v", found)
	}
}

func TestAHostFunctionNamedLikeACoreFunctionIsACollision(t *testing.T) {
	upper := expressions.FunctionSpec{
		Namespace: "text", Name: "upper",
		Params:  []expressions.ParamSpec{{Name: "n", Type: expressions.TypeNumber}},
		Returns: expressions.TypeNumber,
	}
	doc := mapsOneEntry(`{{ text.upper("a") }}`, "text")
	assertOneCollision(t, ValidateDefinition(doc, nil, Inputs{Functions: []expressions.FunctionSpec{upper}}), "text.upper")
}

func TestTwoHostFunctionsWithOneNameAreACollision(t *testing.T) {
	again := crmScore
	again.Returns = expressions.TypeText
	doc := mapsOneEntry(`{{ crm.score("a@b.c", 2) }}`, "number")
	assertOneCollision(t, ValidateDefinition(doc, nil,
		Inputs{Functions: []expressions.FunctionSpec{crmScore, again}}), "crm.score")
}

// A try's handler inside a concurrent branch runs in that branch, so a
// core.return or core.end in it races its siblings like one in the branch.
func TestATerminatorInATryHandlerInAConcurrentBranchIsReported(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{
			{ID: "split", Use: ForkVerb, Branches: []Branch{
				{Label: "A", Steps: []Step{{ID: "guard", Use: TryVerb,
					Steps:   []Step{{ID: "work", Use: "component.note@1"}},
					Handler: []Step{{ID: "done", Use: EndVerb}},
				}}},
				{Label: "B", Steps: []Step{{ID: "other", Use: "component.note@1"}}},
			}},
		},
	}
	found := ReturnsInConcurrentBranches(doc)
	if len(found) != 1 || found[0].Code != CodeReturnInConcurrentBranch || found[0].StepID != "done" {
		t.Fatalf("expected RETURN_IN_CONCURRENT_BRANCH on done, got %+v", found)
	}
}

// A core.end in a block a concurrent branch calls, directly or through further
// calls, ends the whole run, so it is reported once on the call in the branch.
// A sequential fork, an unknown block and a cycle of calls report nothing.
func TestAnEndReachedThroughBlockCallsIsReportedOnTheCall(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Blocks: []Block{
			{ID: "ends", Steps: []Step{{ID: "guard", Use: TryVerb, Handler: []Step{
				{ID: "end", Use: EndVerb},
				{ID: "again", Use: EndVerb},
			}}}},
			{ID: "outer", Steps: []Step{{ID: "inner", Use: "block.ends"}}},
			{ID: "returns", Steps: []Step{{ID: "ret", Use: ReturnVerb}}},
			{ID: "a", Steps: []Step{{ID: "toB", Use: "block.b"}}},
			{ID: "b", Steps: []Step{{ID: "toA", Use: "block.a"}}},
		},
		Steps: []Step{
			{ID: "together", Use: ForkVerb, Branches: []Branch{
				{Label: "A", Steps: []Step{{ID: "direct", Use: "block.ends"}}},
				{Label: "B", Steps: []Step{{ID: "chained", Use: "block.outer"}}},
				{Label: "C", Steps: []Step{
					{ID: "returning", Use: "block.returns"},
					{ID: "missing", Use: "block.nope"},
					{ID: "loop", Use: "block.a"},
				}},
			}},
			{ID: "in_turn", Use: ForkVerb, Concurrent: new(bool), Branches: []Branch{
				{Label: "D", Steps: []Step{{ID: "sequential", Use: "block.ends"}}},
			}},
		},
	}
	found := ReturnsInConcurrentBranches(doc)
	var ids []string
	for _, d := range found {
		if d.Code != CodeReturnInConcurrentBranch || d.BlockID != "" {
			t.Fatalf("unexpected diagnostic %+v", d)
		}
		ids = append(ids, d.StepID)
	}
	if len(ids) != 2 || ids[0] != "direct" || ids[1] != "chained" {
		t.Fatalf("expected the calls direct and chained, got %v", ids)
	}
}

func TestParseUseReadsOnlyTheGrammar(t *testing.T) {
	valid := map[string]Use{
		"core.try@1":             {Root: "core", Name: "try", Version: 1},
		"core.for_each@12":       {Root: "core", Name: "for_each", Version: 12},
		"component.email.send@3": {Root: "component", Name: "email.send", Version: 3},
		"component.a.b_c.d9@1":   {Root: "component", Name: "a.b_c.d9", Version: 1},
		"component.x@999999999":  {Root: "component", Name: "x", Version: 999999999},
		"block.archive":          {Root: "block", Name: "archive"},
	}
	for use, want := range valid {
		got, ok := ParseUse(use)
		if !ok || got != want {
			t.Errorf("ParseUse(%q) = %+v, %v; want %+v", use, got, ok, want)
		}
	}
	for _, use := range []string{
		"core.try", "component.email.send", "try@1", "email.send@1", "crm.lookup@1",
		"block.x@1", "core.try@0", "core.try@01", "component.x@1000000000", "core.try@1x", "component.@1",
		"component.x@1@2", "@1", "", "core.@1", "core.Try@1", "core.1a@1", "block.", "core.try@-1",
	} {
		if got, ok := ParseUse(use); ok {
			t.Errorf("ParseUse(%q) = %+v; want no match", use, got)
		}
	}
}

func TestDisplayVerbStripsTheVersion(t *testing.T) {
	for use, want := range map[string]string{
		"core.try@1": "core.try", "component.email.send@2": "component.email.send", "block.x": "block.x", "@3": "",
	} {
		if got := DisplayVerb(use); got != want {
			t.Errorf("DisplayVerb(%q) = %q; want %q", use, got, want)
		}
	}
}

func TestAMalformedUseIsReportedAndNotLookedUp(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "t", Use: "core.manual"}},
		Steps: []Step{
			{ID: "a", Use: "component.email.send"},
			{ID: "b", Use: "block.x@1"},
			{ID: "c", Use: "component.gone@4"},
		},
	}
	got := map[DefinitionCode][]string{}
	for _, d := range ValidateDefinition(doc, nil).All {
		got[d.Code] = append(got[d.Code], d.StepID+d.TriggerID)
	}
	if len(got[CodeComponentMalformed]) != 3 || len(got[CodeBlockUnknown]) != 0 {
		t.Fatalf("expected three malformed uses and no block lookup, got %+v", got)
	}
	unknown := Diagnostic{}
	for _, d := range ValidateDefinition(doc, nil).All {
		if d.Code == CodeComponentUnknown {
			unknown = d
		}
	}
	if unknown.StepID != "c" || unknown.Message != "This version of component.gone is not available." {
		t.Fatalf("unexpected unknown diagnostic %+v", unknown)
	}
}

func TestUnknownComponentsRejectsADeclaredCoreTriggerNothingImplements(t *testing.T) {
	manifests := []Manifest{
		{Kind: KindTrigger, Use: "core.manual@2", Name: "Manual"},
		{Kind: KindTrigger, Use: ManualVerb, Name: "Manual"},
	}
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "old", Use: ManualVerb}, {ID: "new", Use: "core.manual@2"}},
	}
	found := UnknownComponents(doc, indexByUse(manifests))
	if len(found) != 1 || found[0].Code != CodeComponentUnknown || found[0].TriggerID != "new" {
		t.Fatalf("expected one COMPONENT_UNKNOWN on trigger new, got %+v", found)
	}
}

func TestUnknownComponentsRejectsATriggerWhoseManifestIsAComponent(t *testing.T) {
	manifests := []Manifest{{Kind: KindComponent, Use: "component.mail.send@1", Name: "Send mail"}}
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Triggers: []Trigger{{ID: "start", Use: "component.mail.send@1"}},
	}
	found := UnknownComponents(doc, indexByUse(manifests))
	if len(found) != 1 || found[0].Code != CodeComponentUnknown || found[0].TriggerID != "start" {
		t.Fatalf("expected one COMPONENT_UNKNOWN on trigger start, got %+v", found)
	}
}

func TestUnknownComponentsRejectsAStepWhoseManifestIsATrigger(t *testing.T) {
	manifests := []Manifest{{Kind: KindTrigger, Use: "component.mail.received@1", Name: "Mail received"}}
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{{ID: "s1", Use: "component.mail.received@1"}},
	}
	found := UnknownComponents(doc, indexByUse(manifests))
	if len(found) != 1 || found[0].Code != CodeComponentUnknown || found[0].StepID != "s1" {
		t.Fatalf("expected one COMPONENT_UNKNOWN on step s1, got %+v", found)
	}
}

func TestUnknownComponentsRejectsADeclaredCoreStepNothingImplements(t *testing.T) {
	manifests := []Manifest{{Kind: KindComponent, Use: "core.repeat@2", Name: "Repeat"}}
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{{ID: "s1", Use: "core.repeat@2"}},
	}
	found := UnknownComponents(doc, indexByUse(manifests))
	if len(found) != 1 || found[0].Code != CodeComponentUnknown || found[0].StepID != "s1" {
		t.Fatalf("expected one COMPONENT_UNKNOWN on step s1, got %+v", found)
	}
}

func TestUnknownComponentNamesTheHighestDeclaredVersionsDisplayName(t *testing.T) {
	manifests := []Manifest{
		{Kind: KindComponent, Use: "component.email.send@2", Name: "Send email"},
		{Kind: KindComponent, Use: "component.email.send@3", Name: "Send email v3"},
	}
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{{ID: "s", Use: "component.email.send@1"}, {ID: "t", Use: "component.email.send@9"}},
	}
	want := "This version of Send email v3 is not available."
	found := UnknownComponents(doc, indexByUse(manifests))
	if len(found) != 2 || found[0].Message != want || found[1].Message != want {
		t.Fatalf("expected two diagnostics reading %q, got %+v", want, found)
	}
}

func TestUnknownComponentFallsBackToTheVerbWhenNoVersionIsDeclared(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{{ID: "s", Use: "component.email.send@1"}},
	}
	manifests := []Manifest{{Kind: KindComponent, Use: "component.email.fetch@1", Name: "Fetch"}}
	found := UnknownComponents(doc, indexByUse(manifests))
	want := "This version of component.email.send is not available."
	if len(found) != 1 || found[0].Message != want {
		t.Fatalf("expected one diagnostic reading %q, got %+v", want, found)
	}
}

func TestUnknownComponentFallsBackToTheVerbWhenTheHighestVersionHasNoName(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Steps: []Step{{ID: "s", Use: "component.email.send@1"}},
	}
	manifests := []Manifest{
		{Kind: KindComponent, Use: "component.email.send@2", Name: "Send email"},
		{Kind: KindComponent, Use: "component.email.send@3"},
	}
	found := UnknownComponents(doc, indexByUse(manifests))
	want := "This version of component.email.send is not available."
	if len(found) != 1 || found[0].Message != want {
		t.Fatalf("expected one diagnostic reading %q, got %+v", want, found)
	}
}

func TestVersionsOfListsTheSameVerbOfOneKindHighestFirst(t *testing.T) {
	manifests := indexByUse([]Manifest{
		{Kind: KindComponent, Use: "component.x@2", Name: "two"},
		{Kind: KindComponent, Use: "component.x@10", Name: "ten"},
		{Kind: KindTrigger, Use: "component.x@3", Name: "trigger"},
		{Kind: KindComponent, Use: "component.y@4", Name: "other"},
	})
	got := VersionsOf(manifests, "component.x@1", KindComponent)
	if len(got) != 2 || got[0].Name != "ten" || got[1].Name != "two" {
		t.Fatalf("got %+v", got)
	}
	if len(VersionsOf(manifests, "block.x", KindComponent)) != 0 {
		t.Fatal("a block has no versions")
	}
}

// A core.wait or core.signal in a concurrent branch is reported on the step,
// and one in a block the branch calls on the call, through further calls. A
// sequential fork, a loop body and a try handler accept them.
func TestAWaitInAConcurrentBranchIsReportedOnTheStepOrTheCall(t *testing.T) {
	doc := Definition{
		ID: "wf", Name: "W", Version: 1, Status: StatusDraft,
		Blocks: []Block{
			{ID: "pauses", Steps: []Step{{ID: "sleep", Use: WaitVerb}}},
			{ID: "outer", Steps: []Step{{ID: "inner", Use: "block.pauses"}}},
		},
		Steps: []Step{
			{ID: "together", Use: ForkVerb, Branches: []Branch{
				{Label: "A", Steps: []Step{{ID: "signal", Use: SignalVerb}}},
				{Label: "B", Steps: []Step{{ID: "chained", Use: "block.outer"}}},
			}},
			{ID: "in_turn", Use: ForkVerb, Concurrent: new(bool), Branches: []Branch{
				{Label: "C", Steps: []Step{{ID: "sequential", Use: WaitVerb}}},
			}},
			{ID: "again", Use: RepeatVerb, Steps: []Step{{ID: "looped", Use: SignalVerb}}},
			{ID: "guard", Use: TryVerb, Handler: []Step{{ID: "handled", Use: WaitVerb}}},
		},
	}
	var ids []string
	for _, d := range ReturnsInConcurrentBranches(doc) {
		if d.Code != CodeWaitInConcurrentBranch {
			t.Fatalf("unexpected diagnostic %+v", d)
		}
		ids = append(ids, d.StepID)
	}
	if len(ids) != 2 || ids[0] != "signal" || ids[1] != "chained" {
		t.Fatalf("expected signal and chained, got %v", ids)
	}
}

// A duration is any Go number above zero, whatever its width, and the same
// judgement serves core.wait's `for` and core.signal's `timeout`.
func TestADurationOfAnyNumericWidthIsJudgedByItsValue(t *testing.T) {
	cases := []struct {
		value any
		valid bool
	}{
		{float32(1000), true},
		{uint(1000), true},
		{uint8(5), true},
		{int32(5), true},
		{"{{ vars.delay }}", true},
		{int8(-1), false},
		{float32(0), false},
		{uint(0), false},
		{math.Inf(1), false},
		{math.NaN(), false},
		{true, false},
	}
	for _, key := range []struct{ verb, field string }{{WaitVerb, "for"}, {SignalVerb, "timeout"}} {
		for _, field := range resumeFields[key.verb] {
			if field.key != key.field {
				continue
			}
			for _, c := range cases {
				if got := field.valid(c.value); got != c.valid {
					t.Errorf("%s %s %T(%v): valid = %v, want %v", key.verb, key.field, c.value, c.value, got, c.valid)
				}
			}
		}
	}
}

// blank agrees with ECMAScript String.prototype.trim on every BMP rune.
func TestBlankMatchesECMAScriptWhitespace(t *testing.T) {
	want := map[rune]bool{
		0x09: true, 0x0A: true, 0x0B: true, 0x0C: true, 0x0D: true, 0x20: true,
		0xA0: true, 0x1680: true, 0x2028: true, 0x2029: true, 0x202F: true,
		0x205F: true, 0x3000: true, 0xFEFF: true,
	}
	for r := rune(0x2000); r <= 0x200A; r++ {
		want[r] = true
	}
	for r := rune(0); r <= 0xFFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if got := Blank(string(r)); got != want[r] {
			t.Errorf("Blank(U+%04X) = %v, want %v", r, got, want[r])
		}
	}
}

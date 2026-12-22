package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	hatua "hatua.dev/go"
)

// prunePaths are Paths a run might hold entries at, among them ones that share
// a prefix with "loop#1" without lying beneath it.
var prunePaths = []Path{
	"loop",
	"loop#1",
	"loop#1.a",
	"loop#1.inner",
	"loop#1.inner#0.x",
	"loop#1.call.block/y",
	"loop#12.a",
	"loop#2.a",
	"loopy",
	"loopy#1.a",
	"other",
}

// indexedPersister is a persister holding an entry in every Run State map at
// each of paths, indexed as the walk indexes them.
func indexedPersister(paths []Path) *persister {
	p := &persister{frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	p.state = stateAt(paths)
	for _, path := range paths {
		p.track(path)
	}
	return p
}

// stateAt is a Run State holding an entry in every map keyed by Path at each
// of paths.
func stateAt(paths []Path) RunState {
	state := RunState{
		Outputs:  map[Path]map[string]any{},
		Records:  map[Path][]StepRecord{},
		Forks:    map[Path]ForkState{},
		Loops:    map[Path]LoopState{},
		Tries:    map[Path]TryState{},
		Frames:   map[Path]Frame{},
		Waits:    map[Path]WaitState{},
		Attempts: map[Path]int{},
	}
	for _, path := range paths {
		state.Outputs[path] = nil
		state.Records[path] = nil
		state.Forks[path] = ForkState{}
		state.Loops[path] = LoopState{}
		state.Tries[path] = TryState{}
		state.Frames[path] = Frame{}
		state.Waits[path] = WaitState{}
		state.Attempts[path] = 1
	}
	return state
}

// beneath is every one of paths strictly beneath root.
func beneath(paths []Path, root Path) []Path {
	var out []Path
	for _, path := range paths {
		if path.within(root) {
			out = append(out, path)
		}
	}
	return out
}

// checkHeld fails the test unless each Run State map holds exactly want, and
// Attempts exactly wantAttempts.
func checkHeld(t *testing.T, state RunState, want, wantAttempts []Path) {
	t.Helper()
	slices.Sort(want)
	slices.Sort(wantAttempts)
	held := map[string][]Path{
		"outputs": slices.Sorted(maps.Keys(state.Outputs)),
		"records": slices.Sorted(maps.Keys(state.Records)),
		"forks":   slices.Sorted(maps.Keys(state.Forks)),
		"loops":   slices.Sorted(maps.Keys(state.Loops)),
		"tries":   slices.Sorted(maps.Keys(state.Tries)),
		"frames":  slices.Sorted(maps.Keys(state.Frames)),
		"waits":   slices.Sorted(maps.Keys(state.Waits)),
	}
	for name, got := range held {
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got := slices.Sorted(maps.Keys(state.Attempts)); !slices.Equal(got, wantAttempts) {
		t.Errorf("attempts = %v, want %v", got, wantAttempts)
	}
}

func TestPruneDropsExactlyWhatLiesBeneathItsPath(t *testing.T) {
	for _, root := range []Path{"loop", "loop#1", "loop#1.inner", "loopy", "other"} {
		t.Run(string(root), func(t *testing.T) {
			p := indexedPersister(prunePaths)
			p.prune(nil, root, true)
			kept := slices.DeleteFunc(slices.Clone(prunePaths), func(path Path) bool { return path.within(root) })
			checkHeld(t, p.state, kept, kept)
			if reach := reachable(p, root); len(reach) != 0 {
				t.Errorf("index beneath %q = %v, want nothing", root, reach)
			}
		})
	}
}

func TestPruneKeepsAttemptNumbersInsideARunningTryBody(t *testing.T) {
	for name, prune := range map[string]func(p *persister){
		"a retry":                      func(p *persister) { p.prune(nil, "loop#1", false) },
		"a pass inside a running body": func(p *persister) { p.enterBody(nil, "loop"); p.prune(nil, "loop#1", true) },
	} {
		t.Run(name, func(t *testing.T) {
			p := indexedPersister(prunePaths)
			prune(p)
			kept := slices.DeleteFunc(slices.Clone(prunePaths), func(path Path) bool { return path.within("loop#1") })
			checkHeld(t, p.state, kept, prunePaths)

			// The attempt numbers kept stay indexed, so a later prune of an
			// ancestor drops them.
			p.bodies = nil
			p.prune(nil, "loop", true)
			kept = slices.DeleteFunc(slices.Clone(prunePaths), func(path Path) bool { return path.within("loop") })
			checkHeld(t, p.state, kept, kept)
		})
	}
}

func TestAResumedPersisterIndexesTheRunStateItLoaded(t *testing.T) {
	p := resumedPersister(&engine{}, stateAt(prunePaths), nil, newScope(nil), func(error) {})
	p.prune(nil, "loop#1", true)
	kept := slices.DeleteFunc(slices.Clone(prunePaths), func(path Path) bool { return path.within("loop#1") })
	checkHeld(t, p.state, kept, kept)
}

func TestPruneVisitsNothingOutsideItsPath(t *testing.T) {
	var paths []Path
	for i := range 1000 {
		paths = append(paths, Path(fmt.Sprintf("step%d", i)))
	}
	paths = append(paths, "loop", "loop#3", "loop#3.a", "loop#3.b")
	p := indexedPersister(paths)
	if got, want := len(reachable(p, "loop#3")), len(beneath(paths, "loop#3")); got != want {
		t.Fatalf("prune of loop#3 would visit %d Paths, want the %d beneath it", got, want)
	}
	p.prune(nil, "loop#3", true)
	if got := len(p.state.Outputs); got != 1002 {
		t.Errorf("outputs held = %d, want the 1002 outside loop#3", got)
	}
}

// reachable is every Path the index holds beneath root: what prune of root
// visits.
func reachable(p *persister, root Path) []Path {
	var out []Path
	for child := range p.children[root] {
		out = append(out, child)
		out = append(out, reachable(p, child)...)
	}
	return out
}

// BenchmarkPrune prunes one loop pass's entries from a run holding many
// others; its time per prune stays flat as unrelated grows.
func BenchmarkPrune(b *testing.B) {
	for _, unrelated := range []int{10, 10_000} {
		b.Run(fmt.Sprintf("unrelated=%d", unrelated), func(b *testing.B) {
			var paths []Path
			for i := range unrelated {
				paths = append(paths, Path(fmt.Sprintf("step%d", i)))
			}
			p := indexedPersister(paths)
			pass := Path("loop").pass(0)
			body := []Path{pass.child(hatua.RootBoard, "a"), pass.child(hatua.RootBoard, "b")}
			b.ResetTimer()
			for range b.N {
				for _, path := range body {
					p.state.Outputs[path] = nil
					p.track(path)
				}
				p.prune(nil, pass, true)
			}
		})
	}
}

func TestPruneDropsTheLiveVariablesOfEveryBlockCallBeneathItsPath(t *testing.T) {
	p := indexedPersister(prunePaths)
	for _, path := range prunePaths {
		p.frameVars[path] = &variables{}
	}
	p.prune(nil, "loop#1", true)
	kept := slices.DeleteFunc(slices.Clone(prunePaths), func(path Path) bool { return path.within("loop#1") })
	slices.Sort(kept)
	if got := slices.Sorted(maps.Keys(p.frameVars)); !slices.Equal(got, kept) {
		t.Errorf("live Block call variables = %v, want %v", got, kept)
	}
}

func TestInBodyHoldsForATryBodyAndEverythingBeneathIt(t *testing.T) {
	p := &persister{bodies: map[*walk][]Path{nil: {"guard"}}}
	for path, want := range map[Path]bool{
		"guard":         true,
		"guard.lookup":  true,
		"guard.loop#0":  true,
		"guardian":      false,
		"other":         false,
		"other.guard":   false,
		"":              false,
		"loop#0.guard":  false,
		"guard#1.inner": true,
	} {
		if got := p.inBody(nil, path); got != want {
			t.Errorf("inBody(%q) = %t, want %t", path, got, want)
		}
	}
}

func TestHoldsStepsIsTrueOnlyForAStepRunningStepsOfItsOwn(t *testing.T) {
	leaf := hatua.Step{ID: "s", Use: "component.mail.send@1"}
	for name, c := range map[string]struct {
		step hatua.Step
		want bool
	}{
		"a Host Step":     {leaf, false},
		"a core.set_var":  {hatua.Step{ID: "s", Use: hatua.SetVarVerb}, false},
		"a core.end":      {hatua.Step{ID: "s", Use: EndVerb}, false},
		"a Block call":    {hatua.Step{ID: "s", Use: "block.greet"}, true},
		"a loop":          {hatua.Step{ID: "s", Use: hatua.RepeatVerb, Steps: []hatua.Step{leaf}}, true},
		"a fork":          {hatua.Step{ID: "s", Use: hatua.ForkVerb, Branches: []hatua.Branch{{Steps: []hatua.Step{leaf}}}}, true},
		"a handler alone": {hatua.Step{ID: "s", Use: hatua.TryVerb, Handler: []hatua.Step{leaf}}, true},
	} {
		if got := holdsSteps(c.step); got != c.want {
			t.Errorf("%s: holdsSteps = %t, want %t", name, got, c.want)
		}
	}
}

func TestRunStateCloneSharesNoLoopList(t *testing.T) {
	state := RunState{Loops: map[Path]LoopState{
		"each": {Next: 1, Items: []any{"a", map[string]any{"k": "v"}}},
		"spin": {Next: 2},
	}}
	cloned := state.clone()
	cloned.Loops["each"].Items[0] = "changed"
	cloned.Loops["each"].Items[1].(map[string]any)["k"] = "changed"
	if want := []any{"a", map[string]any{"k": "v"}}; !reflect.DeepEqual(state.Loops["each"].Items, want) {
		t.Errorf("original items = %v after editing the clone, want %v", state.Loops["each"].Items, want)
	}
	if items := cloned.Loops["spin"].Items; items != nil {
		t.Errorf("clone of a loop with no list holds %#v, want nil", items)
	}
}

func TestRunStateCloneSharesNoOutcome(t *testing.T) {
	state := RunState{Outcome: map[string]any{"customer": "cust-Ada", "lines": []any{map[string]any{"sku": "a"}}}}
	cloned := state.clone()
	if !reflect.DeepEqual(cloned.Outcome, state.Outcome) {
		t.Fatalf("cloned outcome = %#v, want %#v", cloned.Outcome, state.Outcome)
	}
	cloned.Outcome["customer"] = "changed"
	cloned.Outcome["lines"].([]any)[0].(map[string]any)["sku"] = "changed"
	if want := map[string]any{"customer": "cust-Ada", "lines": []any{map[string]any{"sku": "a"}}}; !reflect.DeepEqual(state.Outcome, want) {
		t.Errorf("original outcome = %#v after editing the clone, want %#v", state.Outcome, want)
	}
}

func TestRunStateCloneSharesNoPassAndInventsNone(t *testing.T) {
	state := RunState{Records: map[Path][]StepRecord{"each": {
		{ID: "each", Passes: []PassRecord{{Index: 0, Steps: []StepRecord{{ID: "ping"}}}}},
		{ID: "after"},
	}}}
	cloned := state.clone()
	if !reflect.DeepEqual(cloned.Records, state.Records) {
		t.Fatalf("cloned records = %#v, want %#v", cloned.Records, state.Records)
	}
	cloned.Records["each"][0].Passes[0].Index = 7
	cloned.Records["each"][0].Passes[0].Steps[0].ID = "changed"
	if pass := state.Records["each"][0].Passes[0]; pass.Index != 0 || pass.Steps[0].ID != "ping" {
		t.Errorf("original pass = %+v after editing the clone, want index 0 listing ping", pass)
	}
}

func TestAPersisterEntersAnOutcomeOnlyWhenItHasEntries(t *testing.T) {
	p := indexedPersister(nil)
	p.outcome(map[string]any{"total": 3})
	if got, want := p.state.Outcome, map[string]any{"total": 3.0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outcome = %#v, want %#v with every number a float64", got, want)
	}
	got := p.endedWith()
	got["total"] = 4.0
	if p.state.Outcome["total"] != 3.0 {
		t.Fatalf("editing endedWith's copy changed the Run State: %#v", p.state.Outcome)
	}
	p.outcome(map[string]any{})
	if p.state.Outcome != nil {
		t.Fatalf("outcome = %#v after an end with no entries, want none", p.state.Outcome)
	}
	var none *persister
	none.outcome(map[string]any{"total": 3})
	if got := none.endedWith(); got != nil {
		t.Fatalf("a nil persister's outcome = %#v, want none", got)
	}
}

func TestARunStateOutcomeRoundTripsThroughJSON(t *testing.T) {
	state := RunState{RunID: "run_1", Status: StatusSucceeded, Outcome: map[string]any{"total": 3.0, "ok": true}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var read RunState
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(read.Outcome, state.Outcome) {
		t.Fatalf("outcome read back = %#v, want %#v", read.Outcome, state.Outcome)
	}
	empty, err := json.Marshal(RunState{RunID: "run_1"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(empty), `"outcome"`) {
		t.Fatalf("a run state with no outcome writes one: %s", empty)
	}
}

func TestAPersisterForgetsWhenAStepStartedOnceItEnds(t *testing.T) {
	store, _ := newTestStore()
	p := &persister{
		session: startSession(t, store, "run_1"),
		clock:   time.Now,
		started: map[Path]time.Time{},
		owner:   &runOwner{runID: "run_1"},
	}
	step := hatua.Step{ID: "lookup", Use: "component.crm.lookup@1"}
	p.start("lookup")
	p.ended(step, "lookup", nil)
	p.start("other")
	p.ended(step, "other", errors.New("crm is down"))
	if len(p.started) != 0 {
		t.Errorf("start times held after the Steps ended = %v, want none", p.started)
	}
}

func TestANilPersisterKeepsNothingAndNumbersEveryAttemptOne(t *testing.T) {
	var p *persister
	ctx := context.Background()
	step := hatua.Step{ID: "s", Use: "component.mail.send@1"}

	if _, ok := p.committedOutput("s"); ok {
		t.Error("committedOutput found an output")
	}
	if account := p.recordAt("s"); account != nil {
		t.Errorf("recordAt found an account: %v", account)
	}
	if _, ok := p.forkAt("s"); ok {
		t.Error("forkAt found progress")
	}
	if _, ok := p.loopAt("s", 1); ok {
		t.Error("loopAt found progress")
	}
	if _, ok := p.tryAt("s"); ok {
		t.Error("tryAt found a handling state")
	}
	if _, ok := p.frameAt("s"); ok {
		t.Error("frameAt found a Block call")
	}
	if _, ok := p.waitAt("s"); ok {
		t.Error("waitAt found a parked Step")
	}
	if inbox, err := p.inbox(ctx); len(inbox) != 0 || err != nil {
		t.Errorf("inbox = %v, %v; want none", inbox, err)
	}
	for i := range 2 {
		if n, err := p.beginAttempt(ctx, "s"); n != 1 || err != nil {
			t.Errorf("beginAttempt #%d = %d, %v; want 1, nil", i+1, n, err)
		}
	}
	if got := p.handlerContext(ctx, "s", 1, nil); got != ctx {
		t.Error("handlerContext changed the context")
	}
	p.start("s")
	p.succeeded(nil, nil, step, "s", nil)
	p.ended(step, "s", nil)
	p.forked("s", []int{0}, nil, false)
	p.enterBranch(&walk{fork: "s"}, &variables{})
	p.enterLoop("s", []any{"a"})
	p.enterBody(nil, "s")
	p.leaveBody(nil, "s")
	p.retry(nil, "s", 2)
	p.handling(nil, nil, hatua.Step{}, "s", map[string]any{"message": "x"})
	p.enterFrame("s", "greet", nil, &variables{})
	p.parkAt("s", WaitState{Signal: "go"})
	p.dropWait("s")
	p.consume("signal-1")
	for name, err := range map[string]error{
		"passed":   p.passed(ctx, nil, nil, hatua.Step{}, "s", 1),
		"branched": p.branched(ctx, nil, nil, hatua.Step{}, "s", 1),
		"commit":   p.commit(ctx),
		"finish":   p.finish(ctx, StatusSucceeded),
	} {
		if err != nil {
			t.Errorf("%s = %v, want nil", name, err)
		}
	}
	if p.ownsLoss(errors.New("x")) {
		t.Error("ownsLoss claimed an error")
	}
}

// mapIdentity is the address of m's storage: two snapshots share one only
// when they are the same copy.
func mapIdentity(m map[string]any) unsafe.Pointer {
	return reflect.ValueOf(m).UnsafePointer()
}

func TestACommitCopiesOnlyTheVariablesWrittenSinceTheirLastSnapshot(t *testing.T) {
	root, outer, inner := &variables{}, &variables{}, &variables{}
	root.set("r", 1)
	outer.set("o", 1)
	inner.set("i", 1)
	p := &persister{rootVars: root, frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	p.enterFrame("outer", "greet", nil, outer)
	p.enterFrame("outer.greet/inner", "greet", nil, inner)
	p.refreshVars()
	rootSnap, outerSnap := mapIdentity(p.state.Vars), mapIdentity(p.state.Frames["outer"].Vars)
	innerSnap := mapIdentity(p.state.Frames["outer.greet/inner"].Vars)

	inner.set("i", 2)
	p.refreshVars()
	if mapIdentity(p.state.Vars) != rootSnap {
		t.Error("the root Board's unwritten variables were copied again")
	}
	if mapIdentity(p.state.Frames["outer"].Vars) != outerSnap {
		t.Error("the enclosing Block call's unwritten variables were copied again")
	}
	got := p.state.Frames["outer.greet/inner"].Vars
	if mapIdentity(got) == innerSnap || !reflect.DeepEqual(got, map[string]any{"i": float64(2)}) {
		t.Errorf("the written Block call's variables = %v, want a fresh copy holding i = 2", got)
	}

	// Entering a Block call anew empties its Frame, so its variables are
	// copied at the next commit even though they took no write since.
	p.enterFrame("outer", "greet", nil, outer)
	p.refreshVars()
	if got := p.state.Frames["outer"].Vars; !reflect.DeepEqual(got, map[string]any{"o": float64(1)}) {
		t.Errorf("a re-entered Block call's variables = %v, want o = 1", got)
	}

	p.succeeded(nil, nil, hatua.Step{ID: "outer", Use: "block.greet"}, "outer", nil)
	if len(p.frameVars) != 0 || len(p.snapped) != 1 {
		t.Errorf("after the call succeeded: live variables %v, snapshot marks %v; want only the root Board's mark", p.frameVars, p.snapped)
	}
	p.enterFrame("again", "greet", nil, outer)
	p.refreshVars()
	p.prune(nil, "", true)
	if len(p.frameVars) != 0 || len(p.snapped) != 1 {
		t.Errorf("after the call was pruned: live variables %v, snapshot marks %v; want only the root Board's mark", p.frameVars, p.snapped)
	}
}

// branchPersister is a persister holding the root Board's variables, with the
// fork at "split" entered and a Branch running on branch, snapshotted once.
func branchPersister(branch *variables) *persister {
	root := &variables{}
	root.set("r", 1)
	p := &persister{rootVars: root, frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	p.forked("split", []int{0, 1}, nil, false)
	p.enterBranch(&walk{fork: "split"}, branch)
	p.refreshVars()
	return p
}

func TestAFinishedBranchLeavesNoLiveVariablesBehind(t *testing.T) {
	branch := branchVariables(nil, nil)
	branch.set("b", 1)
	p := branchPersister(branch)
	if got := p.state.Forks["split"].Vars; !reflect.DeepEqual(got, map[string]any{"b": float64(1)}) {
		t.Fatalf("the running Branch's variables = %v, want b = 1", got)
	}

	if err := p.branched(context.Background(), nil, nil, hatua.Step{}, "split", 1); err != nil {
		t.Fatalf("branched: %v", err)
	}
	if len(p.forkVars) != 0 || len(p.snapped) != 1 {
		t.Errorf("after the Branch finished: live variables %v, snapshot marks %v; want only the root Board's mark", p.forkVars, p.snapped)
	}
	branch.set("b", 2)
	p.refreshVars()
	if got := p.state.Forks["split"].Vars; got != nil {
		t.Errorf("a commit after the Branch finished stores its variables %v, want none", got)
	}
}

func TestAFinishedForkLeavesNoLiveVariablesBehind(t *testing.T) {
	branch := branchVariables(nil, nil)
	branch.set("b", 1)
	p := branchPersister(branch)

	p.succeeded(nil, nil, hatua.Step{ID: "split", Use: hatua.ForkVerb, Branches: []hatua.Branch{{Label: "A"}}}, "split", nil)
	if len(p.forkVars) != 0 || len(p.snapped) != 1 {
		t.Errorf("after the fork succeeded: live variables %v, snapshot marks %v; want only the root Board's mark", p.forkVars, p.snapped)
	}
}

func TestDropForkVarsForgetsTheBranchsSnapshotMark(t *testing.T) {
	branch := branchVariables(nil, nil)
	p := branchPersister(branch)

	p.dropForkVars("split")
	if _, marked := p.snapped[branch]; marked || len(p.forkVars) != 0 {
		t.Errorf("after dropForkVars: live variables %v, snapshot marks %v; want the Branch's gone", p.forkVars, p.snapped)
	}
}

func TestEnteringABranchCopiesItsVariablesAtTheNextCommitWhateverWasSnapshotted(t *testing.T) {
	branch := branchVariables(nil, nil)
	branch.set("b", 1)
	p := branchPersister(branch)

	// The fork's progress holds no Vars, while the snapshot mark of branch
	// still matches its write count.
	p.state.Forks["split"] = ForkState{Branches: []int{0, 1}}
	p.enterBranch(&walk{fork: "split"}, branch)
	p.refreshVars()
	if got := p.state.Forks["split"].Vars; !reflect.DeepEqual(got, map[string]any{"b": float64(1)}) {
		t.Errorf("the entered Branch's variables = %v, want b = 1", got)
	}
}

func TestParentIsThePathAStepOrPassWasMadeBeneath(t *testing.T) {
	for path, want := range map[Path]Path{
		"fetch":                   "",
		"loop#2":                  "loop",
		"loop#2.lookup":           "loop#2",
		"enrich.enrich_block/get": "enrich",
		"":                        "",
	} {
		if got := path.parent(); got != want {
			t.Errorf("%q.parent() = %q, want %q", path, got, want)
		}
	}
}

// index is a copy of p's index of Paths by parent.
func index(p *persister) map[Path][]Path {
	out := map[Path][]Path{}
	for parent, children := range p.children {
		out[parent] = slices.Sorted(maps.Keys(children))
	}
	return out
}

func TestAPruneOfAnAncestorDropsEachEntryAPersisterMakes(t *testing.T) {
	ctx := context.Background()
	for name, enter := range map[string]func(p *persister, path Path){
		"a fork's Branches": func(p *persister, path Path) { p.forked(path, []int{0}, nil, false) },
		"a fork's running Branch": func(p *persister, path Path) {
			p.forked(path, []int{0}, nil, false)
			p.enterBranch(&walk{fork: path}, &variables{})
		},
		"a fork's finished Branch": func(p *persister, path Path) {
			p.forked(path, []int{0, 1}, nil, false)
			_ = p.branched(ctx, nil, nil, hatua.Step{}, path, 1)
		},
		"a for_each's list":      func(p *persister, path Path) { p.enterLoop(path, []any{"a"}) },
		"a loop's pass boundary": func(p *persister, path Path) { _ = p.passed(ctx, nil, nil, hatua.Step{}, path, 1) },
		"a repeat's held until":  func(p *persister, path Path) { _ = p.untilHeld(ctx, nil, nil, hatua.Step{}, path, 1) },
		"a try's budget":         func(p *persister, path Path) { p.enterTry(path, 2, 0, nil) },
		"a try's later attempt":  func(p *persister, path Path) { p.retry(nil, path, 2) },
		"a parked Step":          func(p *persister, path Path) { p.parkAt(path, WaitState{Signal: "go"}) },
		"a try's handling": func(p *persister, path Path) {
			p.handling(nil, nil, hatua.Step{}, path, map[string]any{"message": "x"})
		},
		"a Block call": func(p *persister, path Path) { p.enterFrame(path, "greet", nil, &variables{}) },
	} {
		t.Run(name, func(t *testing.T) {
			p := &persister{frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
			enter(p, "outer#0.inner")
			p.prune(nil, "outer", true)
			checkHeld(t, p.state, nil, nil)
			if len(p.frameVars) != 0 {
				t.Errorf("live Block call variables = %v, want none", p.frameVars)
			}
			if len(p.forkVars) != 0 {
				t.Errorf("live Branch variables = %v, want none", p.forkVars)
			}
			// outer itself stays indexed under the root: prune drops what lies
			// beneath a Path, never the Path.
			if got, want := index(p), map[Path][]Path{"": {"outer"}}; !reflect.DeepEqual(got, want) {
				t.Errorf("index = %v, want %v", got, want)
			}
		})
	}
}

func TestUntilHeldDropsExactlyWhatTheLastPassEnteredAndMarksTheRepeatDone(t *testing.T) {
	paths := []Path{"rep", "rep#1.a", "rep#1.inner#0.x", "rep#1.call.block/y", "next"}
	p := indexedPersister(paths)
	if err := p.untilHeld(context.Background(), nil, nil, hatua.Step{}, "rep", 2); err != nil {
		t.Fatalf("untilHeld: %v", err)
	}
	kept := []Path{"next", "rep"}
	checkHeld(t, p.state, kept, kept)
	if got, want := p.state.Loops["rep"], (LoopState{Next: 2, Done: true}); !reflect.DeepEqual(got, want) {
		t.Errorf("repeat's loop state = %#v, want %#v", got, want)
	}
}

func TestPruneLeavesIndexedExactlyThePathsHoldingTheAttemptNumbersItKeeps(t *testing.T) {
	p := &persister{frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	p.state.Attempts = map[Path]int{"t.a": 1, "t.a.x": 1}
	p.state.Outputs = map[Path]map[string]any{"t.a.y": nil, "t.a.y.z": nil, "t.b": nil}
	for _, path := range []Path{"t.a", "t.a.x", "t.a.y", "t.a.y.z", "t.b"} {
		p.track(path)
	}
	p.prune(nil, "t", false)
	if got := slices.Sorted(maps.Keys(p.state.Outputs)); len(got) != 0 {
		t.Errorf("outputs = %v, want none", got)
	}
	if got, want := slices.Sorted(maps.Keys(p.state.Attempts)), []Path{"t.a", "t.a.x"}; !slices.Equal(got, want) {
		t.Errorf("attempts = %v, want %v", got, want)
	}
	want := map[Path][]Path{"": {"t"}, "t": {"t.a"}, "t.a": {"t.a.x"}}
	if got := index(p); !reflect.DeepEqual(got, want) {
		t.Errorf("index = %v, want %v", got, want)
	}
}

func TestAPersisterWithoutASessionStoresNoListNoParamsAndNoWaitInput(t *testing.T) {
	items := []any{"a", map[string]any{"k": "v"}}
	params := map[string]any{"who": "Ada"}

	bare := &persister{frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	bare.enterLoop("each", items)
	bare.enterFrame("hello", "greet", params, &variables{})
	if got := bare.state.Loops["each"]; !reflect.DeepEqual(got, LoopState{}) {
		t.Errorf("loop without a session = %#v, want no items stored", got)
	}
	if got := bare.state.Frames["hello"]; !reflect.DeepEqual(got, Frame{Block: "greet"}) {
		t.Errorf("frame without a session = %#v, want no params stored", got)
	}
	bare.parkAt("approve", WaitState{Signal: "go", Input: params})
	if got := bare.state.Waits["approve"]; !reflect.DeepEqual(got, WaitState{Signal: "go"}) {
		t.Errorf("wait without a session = %#v, want no input stored", got)
	}

	session, err := NewMemoryStore().StartSession(context.Background(), "run_1", time.Minute)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer session.Close(context.Background())
	held := &persister{session: session, frameVars: map[Path]*variables{}, children: map[Path]map[Path]struct{}{}}
	held.enterLoop("each", items)
	held.enterFrame("hello", "greet", params, &variables{})
	items[1].(map[string]any)["k"] = "changed"
	params["who"] = "changed"
	if got, want := held.state.Loops["each"].Items, []any{"a", map[string]any{"k": "v"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("loop with a session = %#v, want a copy of %#v", got, want)
	}
	if got, want := held.state.Frames["hello"].Params, map[string]any{"who": "Ada"}; !reflect.DeepEqual(got, want) {
		t.Errorf("frame with a session = %#v, want a copy of %#v", got, want)
	}
}

func TestEachWalkLeavesOnlyTheTryBodiesItEntered(t *testing.T) {
	p := indexedPersister(nil)
	p.enterBody(nil, "guard")
	a, b := (*walk)(nil).branch("guard.split"), (*walk)(nil).branch("guard.split")
	p.enterBody(a, "guard.split.a")
	p.enterBody(b, "guard.split.b")

	// a's body is not the last one entered across the run, only the last a
	// entered, and a leaves it all the same.
	p.leaveBody(a, "guard.split.a")
	for _, c := range []struct {
		w    *walk
		path Path
		want bool
	}{
		{a, "guard.split.a.x", true},
		{b, "guard.split.b.x", true},
		{a, "guard.split.b.x", true},
		{nil, "guard.split.b.x", true},
	} {
		if got := p.inBody(c.w, c.path); got != c.want {
			t.Errorf("inBody(%p, %q) = %t, want %t", c.w, c.path, got, c.want)
		}
	}
	p.leaveBody(nil, "guard")
	for _, c := range []struct {
		w    *walk
		path Path
		want bool
	}{
		{a, "guard.split.a.x", false},
		{b, "guard.split.b.x", true},
		{a, "guard.split.b.x", false},
		{nil, "guard.split.b.x", false},
	} {
		if got := p.inBody(c.w, c.path); got != c.want {
			t.Errorf("after the root left its body: inBody(%p, %q) = %t, want %t", c.w, c.path, got, c.want)
		}
	}
	p.leaveBody(b, "guard.split.b")
	if len(p.bodies) != 0 {
		t.Errorf("bodies held once every walk left its own = %v, want none", p.bodies)
	}
}

func TestAPruneKeepsTheAttemptNumbersOfOnlyItsOwnWalksTryBody(t *testing.T) {
	paths := []Path{"split.a", "split.a.loop", "split.a.loop#0.s", "split.b", "split.b.loop", "split.b.loop#0.s"}
	p := indexedPersister(paths)
	a, b := (*walk)(nil).branch("split"), (*walk)(nil).branch("split")
	p.enterBody(a, "split.a")
	p.enterBody(b, "split.b")
	p.leaveBody(b, "split.b")
	p.prune(a, "split.a.loop#0", true)
	p.prune(b, "split.b.loop#0", true)
	if _, kept := p.state.Attempts["split.a.loop#0.s"]; !kept {
		t.Error("the attempt number inside a's running try body was dropped")
	}
	if _, kept := p.state.Attempts["split.b.loop#0.s"]; kept {
		t.Error("the attempt number b's finished try body held was kept")
	}
}

// concurrentWalks is how many Branch walks the concurrency tests run at once,
// and walkPasses how many loop passes each walk runs.
const (
	concurrentWalks = 8
	walkPasses      = 5
)

// driveWalk walks one Branch of the fork at "split" on p, as the fork's i-th
// Branch: a try whose body is a loop running one Host Step a pass, each pass
// committed. It reports the first error a commit returned.
func driveWalk(ctx context.Context, p *persister, i int) error {
	w := (*walk)(nil).branch("split")
	vars := branchVariables(nil, nil)
	p.enterBranch(w, vars)
	try := Path("split").child(hatua.RootBoard, fmt.Sprintf("t%d", i))
	loop := try.child(hatua.RootBoard, "loop")
	step := hatua.Step{ID: "s", Use: "component.crm.lookup@1"}
	p.enterBody(w, try)
	defer p.leaveBody(w, try)
	for pass := range walkPasses {
		path := loop.pass(pass).child(hatua.RootBoard, step.ID)
		if _, err := p.beginAttempt(ctx, path); err != nil {
			return err
		}
		p.start(path)
		vars.set("v", pass)
		p.succeeded(nil, w, step, path, map[string]any{"pass": pass})
		p.ended(step, path, nil)
		if err := p.commit(ctx); err != nil {
			return err
		}
		if err := p.passed(ctx, nil, w, hatua.Step{}, loop, pass+1); err != nil {
			return err
		}
	}
	return nil
}

func TestConcurrentWalksCommitThroughOneSessionInVersionOrder(t *testing.T) {
	ctx := context.Background()
	store, _ := newSpyStore()
	session, err := store.StartSession(ctx, "run_1", testTTL)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer session.Close(ctx)
	p := &persister{
		runID:    "run_1",
		clock:    time.Now,
		session:  session,
		ttl:      testTTL,
		cancel:   func(error) {},
		owner:    &runOwner{runID: "run_1"},
		schedule: ScheduleRunning,
		state:    RunState{Version: NoRunStateVersion, RunID: "run_1"},
		started:  map[Path]time.Time{},
		rootVars: &variables{},
		children: map[Path]map[Path]struct{}{},
	}
	if err := p.write(ctx); err != nil {
		t.Fatalf("creating the Run State: %v", err)
	}
	branches := make([]int, concurrentWalks)
	for i := range branches {
		branches[i] = i
	}
	p.forked("split", branches, nil, false)

	var wg sync.WaitGroup
	errs := make([]error, concurrentWalks)
	for i := range concurrentWalks {
		wg.Go(func() { errs[i] = driveWalk(ctx, p, i) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("a walk's commit failed: %v", err)
	}

	commits := store.accepted()
	// Each walk commits an attempt, a success and a pass boundary per pass,
	// after the commit that created the Run State.
	if got, want := len(commits), 1+concurrentWalks*walkPasses*3; got != want {
		t.Fatalf("commits accepted = %d, want %d", got, want)
	}
	var journal []JournalEntry
	for n, c := range commits {
		if c.expected != int64(n)-1 || c.state.Version != int64(n) {
			t.Fatalf("commit %d expected Version %d and stored %d, want %d and %d", n, c.expected, c.state.Version, n-1, n)
		}
		journal = append(journal, c.entries...)
	}
	checkSeq(t, journal)
	if got, want := len(journal), concurrentWalks*walkPasses; got != want {
		t.Errorf("journal entries = %d, want %d", got, want)
	}
	// Every pass ran inside its walk's try body, so each attempt number
	// outlives the pass boundary that pruned the pass.
	final := commits[len(commits)-1].state
	if got, want := len(final.Attempts), concurrentWalks*walkPasses; got != want {
		t.Errorf("attempt numbers kept = %d, want %d: %v", got, want, final.Attempts)
	}
	if len(final.Outputs) != 0 {
		t.Errorf("outputs left beneath the pruned passes = %v, want none", final.Outputs)
	}
	if len(p.bodies) != 0 {
		t.Errorf("try bodies held once every walk finished = %v, want none", p.bodies)
	}
}

func TestNilPersisterHasNoRunID(t *testing.T) {
	var p *persister
	if got := p.run(); got != "" {
		t.Fatalf("run() = %q, want empty", got)
	}
}

// countedRepeatDefinition repeats a Step with a large output as many times as
// its trigger's `passes` says.
const countedRepeatDefinition = `
id: wf_counted
name: Counted
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
vars:
  - { key: count, t: number, value: 0 }
steps:
  - id: spin
    use: core.repeat@1
    until: "{{var.count >= triggers.start.passes}}"
    steps:
      - id: again
        use: core.set_var@1
        with: { key: count, value: "{{var.count + 1}}" }
      - id: ping
        use: component.mail.send@1
        with: { to: spin }
`

func TestALoopsStoredProgressDoesNotGrowWithThePassesItCompleted(t *testing.T) {
	big := strings.Repeat("x", 1<<10)
	handlers := map[string]Handler{
		"component.mail.send@1": func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{"sent": big}, nil
		},
	}
	// lastBoundary is the loop's stored progress at the last pass boundary of a
	// run of passes passes, encoded as a Store writes it, Next aside.
	lastBoundary := func(passes int) []byte {
		store, _ := newSpyStore()
		engine, _ := storeEngine(t, handlers, store)
		in := startInput()
		in.Payload = map[string]any{"passes": passes}
		if _, err := engine.Run(context.Background(), loadDefinition(t, countedRepeatDefinition), in); err != nil {
			t.Fatalf("Run of %d passes: %v", passes, err)
		}
		var last LoopState
		for _, c := range store.accepted() {
			loop, ok := c.state.Loops["spin"]
			if !ok {
				continue
			}
			for _, account := range loop.Record {
				if len(account.Passes) != 0 {
					t.Fatalf("stored progress of %d passes holds passes %+v, want none", passes, account.Passes)
				}
			}
			last = loop
		}
		if last.Next != passes || !last.Done {
			t.Fatalf("last stored progress of %d passes = %+v, want Next %d and Done", passes, last, passes)
		}
		last.Next = 0
		encoded, err := json.Marshal(last)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		return encoded
	}
	if few, many := lastBoundary(5), lastBoundary(50); !bytes.Equal(few, many) {
		t.Errorf("stored progress after 50 passes =\n%s\nwant what it is after 5\n%s", many, few)
	}
}

func TestARepeatWhoseUntilHoldsAfterItsFirstPassStoresItsOwnAccount(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	in := startInput()
	in.Payload = map[string]any{"passes": 1}
	if _, err := engine.Run(context.Background(), loadDefinition(t, countedRepeatDefinition), in); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range store.accepted() {
		loop, ok := c.state.Loops["spin"]
		if !ok {
			continue
		}
		if !loop.Done || loop.Next != 1 {
			t.Fatalf("first stored progress of spin = %+v, want its until held after 1 pass", loop)
		}
		if len(loop.Record) != 1 || loop.Record[0].ID != "spin" || loop.Record[0].Status != hatua.StepRunning {
			t.Errorf("stored account of spin = %+v, want its own, running", loop.Record)
		}
		return
	}
	t.Fatal("no commit stored progress of spin")
}

func TestNewPersisterRefusesADefinitionItCannotWriteAsYAML(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	def := loadDefinition(t, flowDefinition)
	def.Steps[0].With["name"] = unwritableYAML("Ada")
	scope := newScope(engine.functions)

	persist, err := newPersister(context.Background(), engine.engine, def, startInput(), time.Now(), scope, func(error) {})
	if !errors.Is(err, errUnwritable) || persist != nil {
		t.Fatalf("newPersister = %v, %v; want no persister and the error writing the definition", persist, err)
	}
	if !strings.Contains(err.Error(), "write the definition") {
		t.Errorf("error = %q, want it to say the definition could not be written", err)
	}
}

func TestNewPersisterRefusesADefinitionWhoseSourceDoesNotReload(t *testing.T) {
	store, _ := newSpyStore()
	engine, _ := storeEngine(t, standardHandlers(&recorder{}), store)
	def := loadDefinition(t, flowDefinition)
	def.ID = ""
	scope := newScope(engine.functions)

	persist, err := newPersister(context.Background(), engine.engine, def, startInput(), time.Now(), scope, func(error) {})
	if err == nil || persist != nil {
		t.Fatalf("newPersister = %v, %v; want no persister and an error", persist, err)
	}
	if !strings.Contains(err.Error(), "the definition does not reload") {
		t.Errorf("error = %q, want it to say the definition does not reload", err)
	}
}

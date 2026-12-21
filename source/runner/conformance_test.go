package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// corpusDir is the behaviour corpus: one YAML file per case, each a Workflow
// Definition, the results the Host's Handlers are scripted to return, and what
// a run of it must do.
const corpusDir = "../conformance/runner"

// conformanceCase is one file of the corpus.
//
// Workflow and Manifests are the same documents the SDK loads elsewhere, kept
// as yaml.Nodes so a case reads as one file and the SDK's own loaders do the
// decoding. Host scripts the Handlers by verb: a Handler cannot tell which
// Step called it, so a verb's list is consumed one entry per call, across
// every Step that uses the verb, and a call past the end of the list fails the
// case.
type conformanceCase struct {
	Description string `yaml:"description"`
	// Manifests declares every non-core verb the workflow uses, in the shape
	// hatua.LoadManifests reads.
	Manifests yaml.Node `yaml:"manifests"`
	// Context lists the Run Context keys the Host declares.
	Context []hatua.ContextKey `yaml:"context"`
	// RepeatCeiling, when set, is the engine's repeat ceiling for the case;
	// otherwise the engine's default applies.
	RepeatCeiling *int                    `yaml:"repeat_ceiling"`
	Workflow      yaml.Node               `yaml:"workflow"`
	Trigger       string                  `yaml:"trigger"`
	Payload       map[string]any          `yaml:"payload"`
	Run           map[string]any          `yaml:"run"`
	Host          map[string][]hostResult `yaml:"host"`
	// Script is what happens to the run once Submit has run it to its end or to
	// a park, one entry at a time, each played once the run has settled again.
	Script []scriptStep      `yaml:"script"`
	Expect conformanceExpect `yaml:"expect"`
}

// scriptStep is one entry of a case's script: some actions, then an optional
// check. The actions are a restart, the clock advanced, a Signal delivered
// through Runner.Signal and Runner.Resume called, played in that order; an
// entry with no action only checks.
//
// After its actions the run is carried on if the Store lists it as due, and the
// entry waits for it to settle: to park, to fail or to succeed. Actions that
// leave the run undue, a Signal its `core.signal` is not waiting for or an
// advance short of its wake time, leave it as it was.
type scriptStep struct {
	Signal *scriptSignal
	// Advance is milliseconds the clock moves forward.
	Advance int64
	// Resume calls Runner.Resume.
	Resume bool
	// Restart replaces the Runner with a fresh one over the same Store, which
	// carries on nothing until a later entry makes the run due.
	Restart bool
	// Status, when set, is the status the run has once the entry has played.
	Status string
	// Refused, when set, is a substring of the error the Signal or the resume
	// must fail with; the run is not carried on.
	Refused string
}

// scriptSignal is the Signal a script delivers: written as its name alone, or
// as a mapping with a payload.
type scriptSignal struct {
	Name    string         `yaml:"name"`
	Payload map[string]any `yaml:"payload"`
}

func (s *scriptSignal) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		s.Name = node.Value
		return nil
	}
	type plain scriptSignal
	return node.Decode((*plain)(s))
}

// UnmarshalYAML reads an entry written as a bare `resume` or `restart`, or as
// a mapping of its fields.
func (s *scriptStep) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		switch node.Value {
		case "resume":
			s.Resume = true
		case "restart":
			s.Restart = true
		default:
			return fmt.Errorf("line %d: %q is not a script action; a bare entry is resume or restart", node.Line, node.Value)
		}
		return nil
	}
	var fields struct {
		Signal  *scriptSignal `yaml:"signal"`
		Advance int64         `yaml:"advance"`
		Resume  bool          `yaml:"resume"`
		Restart bool          `yaml:"restart"`
		Status  string        `yaml:"status"`
		Refused string        `yaml:"refused"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	*s = scriptStep(fields)
	if !s.Restart && !s.Resume && s.Signal == nil && s.Advance == 0 && s.Status == "" {
		return fmt.Errorf("line %d: a script entry has an action or a status", node.Line)
	}
	return nil
}

// hostResult is what one call to a scripted Handler returns: Output, or Error
// when it is set.
type hostResult struct {
	Output map[string]any `yaml:"output"`
	Error  *hostError     `yaml:"error"`
}

// hostError is a scripted failure. Type is the error type the Handler's error
// names through ErrorType, so a case can assert on it after wrapping.
// NonRetryable makes the Handler return it through NonRetryable, so its Step's
// Policy fails the Step at once.
type hostError struct {
	Message      string `yaml:"message"`
	Type         string `yaml:"type"`
	NonRetryable bool   `yaml:"non_retryable"`
}

// scriptedError is the error a scripted Handler returns.
type scriptedError struct {
	Type    string
	Message string
}

func (e *scriptedError) Error() string { return e.Message }

// ErrorType is the scripted type, or "error" when the script names none, as
// for any error that names no type.
func (e *scriptedError) ErrorType() string {
	if e.Type == "" {
		return ErrorTypeError
	}
	return e.Type
}

// conformanceExpect is what a run must produce.
type conformanceExpect struct {
	// Status is "succeeded", "failed" or "waiting" as the run, with its script
	// played, ends, or "refused" for a run Runner.Submit refuses before any
	// Step runs: one that returns an error and no run.
	Status string `yaml:"status"`
	// Trace lists the ids of the Steps that completed, in order. A Step that
	// failed is not in it; Error.Step names it.
	Trace []string `yaml:"trace"`
	// Vars, when set, is every root variable as the run ends: Result.Vars
	// must hold exactly these keys and values, numbers compared as float64.
	Vars  map[string]any `yaml:"vars"`
	Error *expectedError `yaml:"error"`
	// Execution is the record the run ends with: its status and the state of
	// every Step in it.
	Execution *expectedExecution `yaml:"execution"`
}

// expectedExecution is the Workflow Execution a run must end with. Steps lists
// every entry of the record's `steps`, in order; a case that leaves out a Step
// the record holds, or lists one it does not, fails.
//
// Outcome is the record's whole run-level `outcome`, numbers compared as
// float64; a case that leaves it out asserts the record has none. Error is the
// run-level `error`; a case that leaves it out leaves the record's error
// unchecked.
type expectedExecution struct {
	Status  string            `yaml:"status"`
	Outcome map[string]any    `yaml:"outcome"`
	Error   *expectedRunError `yaml:"error"`
	Steps   expectSteps       `yaml:"steps"`
}

// expectedRunError is the `error` a record holds at the run level. Code must
// match and Message is a substring of the recorded message. Payload, when set,
// is the error's whole `payload`, numbers compared as float64; a case that
// leaves it out asserts the error has none.
type expectedRunError struct {
	Code    string         `yaml:"code"`
	Message string         `yaml:"message"`
	Payload map[string]any `yaml:"payload"`
}

// expectSteps is a list of Step entries written as a mapping from Step id to
// what the entry must hold, so a case reads as `id: status` per line. The
// mapping's order is the record's order.
type expectSteps []expectedStep

// expectedStep is one entry of a record's `steps`. It is written as its status
// alone, or as a mapping when it also names the error it records, what its
// `with:` map resolved to, or the passes of a loop.
type expectedStep struct {
	ID     string
	Status string          `yaml:"status"`
	Error  *expectedRecord `yaml:"error"`
	// ResolvedInput, when set, is the entry's whole `resolved_input`, numbers
	// compared as float64.
	ResolvedInput any            `yaml:"resolved_input"`
	Iterations    []expectedPass `yaml:"iterations"`
}

// expectedPass is one pass of a loop: its status, the error it records and
// the entries of its own `steps`.
type expectedPass struct {
	Status string          `yaml:"status"`
	Error  *expectedRecord `yaml:"error"`
	Steps  expectSteps     `yaml:"steps"`
}

// expectedRecord is an error a record holds. Code must match; Message is a
// substring of the recorded message.
type expectedRecord struct {
	Code    string `yaml:"code"`
	Message string `yaml:"message"`
}

func (s *expectSteps) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: steps is a mapping from Step id to its state", node.Line)
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		step := expectedStep{ID: node.Content[i].Value}
		value := node.Content[i+1]
		if value.Kind == yaml.ScalarNode {
			step.Status = value.Value
		} else if err := value.Decode(&step); err != nil {
			return err
		}
		*s = append(*s, step)
	}
	return nil
}

// expectedError is the failure a run must end with. Every field that is set
// must match; Message is a substring of the error's text, Type the error type
// the runner reads from it — a scripted Handler's type, or one of the
// runner's own such as "expression" — and Step the Step the run failed at.
type expectedError struct {
	Message string `yaml:"message"`
	Type    string `yaml:"type"`
	Step    string `yaml:"step"`
}

func TestBehaviourCorpus(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(corpusDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no cases found in %s", corpusDir)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".yaml")
		t.Run(name, func(t *testing.T) {
			runConformanceCase(t, path)
		})
	}
}

func runConformanceCase(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c conformanceCase
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		t.Fatalf("decode case: %v", err)
	}
	manifests := nodeManifests(t, c.Manifests)
	def := nodeDefinition(t, c.Workflow)

	script := &hostScript{results: c.Host, next: map[string]int{}}
	reg := NewRegistry()
	for verb := range c.Host {
		if err := reg.Register(verb, script.handler(verb)); err != nil {
			t.Fatalf("Register(%q): %v", verb, err)
		}
	}
	opts := []Option{WithRunContext(c.Context), WithSealer(newSecretsSealer(t))}
	if c.RepeatCeiling != nil {
		opts = append(opts, WithRepeatCeiling(*c.RepeatCeiling))
	}
	var emitted []hatua.Execution
	opts = append(opts, WithRecorder(func(x hatua.Execution) { emitted = append(emitted, x) }))
	host := &corpusHost{t: t, reg: reg, manifests: manifests, store: NewMemoryStore(), clock: newParkClock(), opts: opts}
	host.boot()

	const runID = "run_conformance"
	result, runErr := host.srv.Run(context.Background(), def, RunInput{
		RunID:   runID,
		Trigger: c.Trigger,
		Payload: c.Payload,
		Run:     c.Run,
		Now:     host.clock.Now(),
	})
	for i, step := range c.Script {
		result, runErr = host.play(i, step, runID, result, runErr)
	}
	for _, problem := range script.problems() {
		t.Error(problem)
	}

	switch {
	case c.Expect.Status == "refused":
		if !reflect.DeepEqual(result, Result{}) || runErr == nil {
			t.Errorf("result = %+v, err = %v; want the run refused with the zero Result", result, runErr)
		}
	case string(result.Status) != c.Expect.Status:
		t.Errorf("status = %q, want %q (err: %v)", result.Status, c.Expect.Status, runErr)
	}
	trace := make([]string, 0, len(result.Steps))
	for _, step := range result.Steps {
		trace = append(trace, step.ID)
	}
	want := c.Expect.Trace
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(trace, want) {
		t.Errorf("trace = %v, want %v", trace, want)
	}
	if c.Expect.Vars != nil {
		want := expressions.Normalize(c.Expect.Vars).(map[string]any)
		got := result.Vars
		if got == nil {
			got = map[string]any{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("vars = %v, want %v", got, want)
		}
	}
	checkExpectedError(t, c.Expect.Error, result, runErr)
	if c.Expect.Status != "refused" {
		checkExecution(t, c.Expect.Execution, result.Execution, emitted)
	}
}

// corpusHost is the Runner a case runs on: a served Runner over a Store, on a
// clock that moves only when a script advances it and whose timers never fire,
// so a run is walked only when a step of the case makes it due.
type corpusHost struct {
	t         *testing.T
	reg       *Registry
	manifests []hatua.Manifest
	store     *MemoryStore
	clock     *parkClock
	opts      []Option
	srv       *served
}

// boot replaces the Runner with a fresh one over the same Store. The Handlers,
// and the script they consume, are the same.
func (h *corpusHost) boot() {
	h.t.Helper()
	refusals := make(chan error, 16)
	opts := []RunnerOption{
		WithPollInterval(servedPollInterval),
		WithSchedulerClock(h.clock.clock()),
		WithErrorHook(func(_ string, err error) {
			select {
			case refusals <- err:
			default:
			}
		}),
	}
	for _, opt := range h.opts {
		opts = append(opts, opt)
	}
	runner, err := NewRunner(h.reg, h.manifests, h.store, opts...)
	if err != nil {
		h.t.Fatalf("NewRunner: %v", err)
	}
	h.srv = &served{engine: runner.engine, runner: runner, t: h.t, refusals: refusals}
	h.t.Cleanup(h.srv.stop)
}

// play performs entry i of the script on the run runID, which is settled with
// result and runErr, and returns what it is once the entry has played.
func (h *corpusHost) play(i int, step scriptStep, runID string, result Result, runErr error) (Result, error) {
	h.t.Helper()
	ctx := context.Background()
	h.srv.stop()
	for len(h.srv.refusals) > 0 {
		<-h.srv.refusals
	}
	var err error
	var wasSchedule Schedule
	var wasInbox []SignalEntry
	if step.Refused != "" {
		var err error
		if wasSchedule, _, err = h.store.Lookup(ctx, runID); err != nil {
			h.t.Fatalf("script[%d]: Lookup: %v", i, err)
		}
		wasInbox = storedInbox(h.store, runID)
	}
	if step.Restart {
		h.boot()
	}
	if step.Advance != 0 {
		h.clock.advance(time.Duration(step.Advance) * time.Millisecond)
	}
	if step.Signal != nil {
		err = h.srv.runner.Signal(ctx, runID, step.Signal.Name, step.Signal.Payload)
	}
	if step.Resume && err == nil {
		err = h.srv.runner.Resume(ctx, runID)
	}
	switch {
	case step.Refused != "":
		if err == nil || !strings.Contains(err.Error(), step.Refused) {
			h.t.Fatalf("script[%d] failed with %v, want an error containing %q", i, err, step.Refused)
		}
		if schedule, _, lookupErr := h.store.Lookup(ctx, runID); lookupErr != nil || schedule != wasSchedule {
			h.t.Errorf("script[%d]: the refusal left Schedule %q (%v), want %q", i, schedule, lookupErr, wasSchedule)
		}
		if inbox := storedInbox(h.store, runID); !reflect.DeepEqual(inbox, wasInbox) {
			h.t.Errorf("script[%d]: the refusal left inbox %v, want %v", i, inbox, wasInbox)
		}
		if step.Status != "" && string(result.Status) != step.Status {
			h.t.Errorf("script[%d]: status = %q, want %q", i, result.Status, step.Status)
		}
		return result, runErr
	case err != nil:
		h.t.Fatalf("script[%d]: %v", i, err)
	}
	due, err := h.store.Due(ctx, h.clock.Now(), 1000)
	if err != nil {
		h.t.Fatalf("script[%d]: Due: %v", i, err)
	}
	if slices.Contains(due, runID) {
		h.srv.runner.forget(runID)
		h.srv.serve()
		if result, err = h.srv.Await(ctx, runID); err != nil {
			h.t.Fatalf("script[%d]: %v", i, err)
		}
		runErr = result.Err
	}
	if step.Status != "" && string(result.Status) != step.Status {
		h.t.Errorf("script[%d]: status = %q, want %q", i, result.Status, step.Status)
	}
	return result, runErr
}

// checkExecution holds the record a run ends with to the case's expectation,
// to the SDK's loader, and to the stream of copies the run handed the Host:
// the first shows a run just begun, the last is the record the run ends with,
// and every one loads.
func checkExecution(t *testing.T, want *expectedExecution, got hatua.Execution, emitted []hatua.Execution) {
	t.Helper()
	if want == nil {
		t.Error("case has no expect.execution")
	} else {
		if string(got.Status) != want.Status {
			t.Errorf("execution status = %q, want %q", got.Status, want.Status)
		}
		compareRunEnding(t, want, got)
		compareSteps(t, "execution", want.Steps, got.Steps)
	}
	assertLoads(t, "Result.Execution", got)
	if len(emitted) == 0 {
		t.Fatal("the recorder was never called")
	}
	for i, x := range emitted {
		assertLoads(t, fmt.Sprintf("emission %d", i), x)
	}
	if first := emitted[0]; first.Status != hatua.RunRunning || first.FinishedAt != "" {
		t.Errorf("first emission = %s %q, want a running record with no finish", first.Status, first.FinishedAt)
	}
	for _, step := range emitted[0].Steps {
		if step.Status != hatua.StepPending {
			t.Errorf("first emission holds %s as %s, want pending", step.ID, step.Status)
		}
	}
	if last := emitted[len(emitted)-1]; !reflect.DeepEqual(last, got) {
		t.Errorf("last emission = %+v, want Result.Execution %+v", last, got)
	}
	if got.Status == hatua.RunWaiting {
		if got.FinishedAt != "" {
			t.Errorf("final record is waiting with finish %q, want none", got.FinishedAt)
		}
		return
	}
	if got.Status == hatua.RunRunning || got.FinishedAt == "" {
		t.Errorf("final record is %s with finish %q, want a finished run", got.Status, got.FinishedAt)
	}
	if left := unsettled(got.Steps); left != "" {
		t.Errorf("final record leaves %s pending or running", left)
	}
}

// compareRunEnding holds the run-level `outcome` and `error` of a record to the
// case's expectation.
func compareRunEnding(t *testing.T, want *expectedExecution, got hatua.Execution) {
	t.Helper()
	if want.Outcome == nil {
		if got.Outcome != nil {
			t.Errorf("execution outcome = %#v, want none", got.Outcome)
		}
	} else if wantOutcome := expressions.Normalize(want.Outcome); !reflect.DeepEqual(got.Outcome, wantOutcome) {
		t.Errorf("execution outcome = %#v, want %#v", got.Outcome, wantOutcome)
	}
	switch {
	case want.Error == nil:
	case got.Error == nil:
		t.Errorf("execution has no error, want code %q", want.Error.Code)
	default:
		if got.Error.Code != want.Error.Code {
			t.Errorf("execution error code = %q, want %q", got.Error.Code, want.Error.Code)
		}
		if !strings.Contains(got.Error.Message, want.Error.Message) {
			t.Errorf("execution error message %q does not contain %q", got.Error.Message, want.Error.Message)
		}
		if want.Error.Payload == nil {
			if got.Error.Payload != nil {
				t.Errorf("execution error payload = %#v, want none", got.Error.Payload)
			}
		} else if wantPayload := expressions.Normalize(want.Error.Payload); !reflect.DeepEqual(got.Error.Payload, wantPayload) {
			t.Errorf("execution error payload = %#v, want %#v", got.Error.Payload, wantPayload)
		}
	}
}

// unsettled is the id of the first Step in steps, in any loop pass too, that is
// still pending or running, or "".
func unsettled(steps []hatua.StepRun) string {
	for _, step := range steps {
		if step.Status == hatua.StepPending || step.Status == hatua.StepRunning {
			return step.ID
		}
		for _, pass := range step.Iterations {
			if id := unsettled(pass.Steps); id != "" {
				return id
			}
		}
	}
	return ""
}

// assertLoads marshals x as the SDK reads a Workflow Execution and loads it
// back.
func assertLoads(t *testing.T, what string, x hatua.Execution) {
	t.Helper()
	data, err := yaml.Marshal(x)
	if err != nil {
		t.Errorf("%s: marshal: %v", what, err)
		return
	}
	if _, err := hatua.LoadExecution(data); err != nil {
		t.Errorf("%s: LoadExecution: %v\n%s", what, err, data)
	}
}

// compareSteps holds got to want entry by entry, naming where in the record a
// difference is.
func compareSteps(t *testing.T, where string, want expectSteps, got []hatua.StepRun) {
	t.Helper()
	ids := make([]string, 0, len(got))
	for _, run := range got {
		ids = append(ids, run.ID)
	}
	wantIDs := make([]string, 0, len(want))
	for _, step := range want {
		wantIDs = append(wantIDs, step.ID)
	}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Errorf("%s steps = %v, want %v", where, ids, wantIDs)
		return
	}
	for i, step := range want {
		run := got[i]
		at := where + "/" + step.ID
		if string(run.Status) != step.Status {
			t.Errorf("%s status = %q, want %q", at, run.Status, step.Status)
		}
		compareError(t, at, step.Error, run.Error)
		if step.ResolvedInput != nil {
			if want := expressions.Normalize(step.ResolvedInput); !reflect.DeepEqual(run.ResolvedInput, want) {
				t.Errorf("%s resolved_input = %#v, want %#v", at, run.ResolvedInput, want)
			}
		}
		if len(run.Iterations) != len(step.Iterations) {
			t.Errorf("%s has %d passes, want %d", at, len(run.Iterations), len(step.Iterations))
			continue
		}
		for j, pass := range step.Iterations {
			iteration := run.Iterations[j]
			passAt := fmt.Sprintf("%s[%d]", at, j)
			if iteration.Index != j {
				t.Errorf("%s index = %d, want %d", passAt, iteration.Index, j)
			}
			if string(iteration.Status) != pass.Status {
				t.Errorf("%s status = %q, want %q", passAt, iteration.Status, pass.Status)
			}
			compareError(t, passAt, pass.Error, iteration.Error)
			compareSteps(t, passAt, pass.Steps, iteration.Steps)
		}
	}
}

// compareError holds a record's error to the one a case expects, or to none.
func compareError(t *testing.T, at string, want *expectedRecord, got *hatua.RunError) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s records error %+v, want none", at, *got)
	case want != nil && got == nil:
		t.Errorf("%s records no error, want code %q", at, want.Code)
	case want != nil:
		if got.Code != want.Code {
			t.Errorf("%s error code = %q, want %q", at, got.Code, want.Code)
		}
		if !strings.Contains(got.Message, want.Message) {
			t.Errorf("%s error message %q does not contain %q", at, got.Message, want.Message)
		}
	}
}

func checkExpectedError(t *testing.T, want *expectedError, result Result, err error) {
	t.Helper()
	if want == nil {
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		return
	}
	if err == nil {
		t.Errorf("run succeeded, want an error")
		return
	}
	if want.Message != "" && !strings.Contains(err.Error(), want.Message) {
		t.Errorf("error %q does not contain %q", err.Error(), want.Message)
	}
	if want.Type != "" {
		if got := errorType(err, raiserOf(err)); got != want.Type {
			t.Errorf("error type = %q, want %q (err: %v)", got, want.Type, err)
		}
	}
	if want.Step != "" && result.FailedStep != want.Step {
		t.Errorf("failed step = %q, want %q", result.FailedStep, want.Step)
	}
}

// nodeManifests loads the Component Manifests a case embeds, if any.
func nodeManifests(t *testing.T, node yaml.Node) []hatua.Manifest {
	t.Helper()
	if node.IsZero() {
		return nil
	}
	data, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatalf("re-encode manifests: %v", err)
	}
	manifests, err := hatua.LoadManifests(data)
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	return manifests
}

// nodeDefinition loads the Workflow Definition a case embeds.
func nodeDefinition(t *testing.T, node yaml.Node) hatua.Definition {
	t.Helper()
	if node.IsZero() {
		t.Fatal("case has no workflow")
	}
	data, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatalf("re-encode workflow: %v", err)
	}
	def, err := hatua.LoadDefinition(data)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	return *def
}

// hostScript hands each scripted Handler its results in order and records the
// calls a script could not answer.
type hostScript struct {
	mu        sync.Mutex
	results   map[string][]hostResult
	next      map[string]int
	exhausted []string
}

func (s *hostScript) handler(verb string) Handler {
	return func(_ context.Context, _ map[string]any) (map[string]any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		i := s.next[verb]
		s.next[verb] = i + 1
		if i >= len(s.results[verb]) {
			s.exhausted = append(s.exhausted, verb)
			return nil, fmt.Errorf("host script for %q has no result for call %d", verb, i+1)
		}
		r := s.results[verb][i]
		if r.Error != nil {
			err := &scriptedError{Type: r.Error.Type, Message: r.Error.Message}
			if r.Error.NonRetryable {
				return nil, NonRetryable(err)
			}
			return nil, err
		}
		return r.Output, nil
	}
}

// problems reports every verb called more often than its script allows.
func (s *hostScript) problems() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.exhausted))
	for _, verb := range s.exhausted {
		out = append(out, fmt.Sprintf("host script for %q ran out of results", verb))
	}
	return out
}

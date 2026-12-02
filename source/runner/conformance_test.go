package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	Expect        conformanceExpect       `yaml:"expect"`
}

// hostResult is what one call to a scripted Handler returns: Output, or Error
// when it is set.
type hostResult struct {
	Output map[string]any `yaml:"output"`
	Error  *hostError     `yaml:"error"`
}

// hostError is a scripted failure. Type is the error type the Handler's error
// names through ErrorType, so a case can assert on it after wrapping.
type hostError struct {
	Message string `yaml:"message"`
	Type    string `yaml:"type"`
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
	// Status is "succeeded", "failed" or "cancelled", or "refused" for a run
	// Engine.Run refuses before any Step runs: one that returns the zero
	// Result and an error.
	Status string `yaml:"status"`
	// Trace lists the ids of the Steps that completed, in order. A Step that
	// failed is not in it; Error.Step names it.
	Trace []string `yaml:"trace"`
	// Vars, when set, is every root variable as the run ends: Result.Vars
	// must hold exactly these keys and values, numbers compared as float64.
	Vars  map[string]any `yaml:"vars"`
	Error *expectedError `yaml:"error"`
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
		t.Run(name, func(t *testing.T) { runConformanceCase(t, path) })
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
	opts := []Option{WithRunContext(c.Context)}
	if c.RepeatCeiling != nil {
		opts = append(opts, WithRepeatCeiling(*c.RepeatCeiling))
	}
	engine, err := NewEngine(reg, manifests, opts...)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	result, runErr := engine.Run(context.Background(), def, RunInput{
		RunID:   "run_conformance",
		Trigger: c.Trigger,
		Payload: c.Payload,
		Run:     c.Run,
		Now:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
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
		if got := errorType(err); got != want.Type {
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
			return nil, &scriptedError{Type: r.Error.Type, Message: r.Error.Message}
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

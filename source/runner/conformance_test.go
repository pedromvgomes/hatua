package runner

import (
	"context"
	"errors"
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
	Context  []hatua.ContextKey      `yaml:"context"`
	Workflow yaml.Node               `yaml:"workflow"`
	Trigger  string                  `yaml:"trigger"`
	Payload  map[string]any          `yaml:"payload"`
	Run      map[string]any          `yaml:"run"`
	Host     map[string][]hostResult `yaml:"host"`
	Expect   conformanceExpect       `yaml:"expect"`
}

// hostResult is what one call to a scripted Handler returns: Output, or Error
// when it is set.
type hostResult struct {
	Output map[string]any `yaml:"output"`
	Error  *hostError     `yaml:"error"`
}

// hostError is a scripted failure. Type is a label the case can assert on,
// carried by the error the Handler returns so it survives wrapping.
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

// conformanceExpect is what a run must produce.
type conformanceExpect struct {
	// Status is "succeeded" or "failed".
	Status string `yaml:"status"`
	// Trace lists the ids of the Steps that completed, in order. A Step that
	// failed is not in it; Error.Step names it.
	Trace []string `yaml:"trace"`
	// Vars is the root variables as the run ends. A Result does not report
	// them, so a case that sets it fails.
	Vars  map[string]any `yaml:"vars"`
	Error *expectedError `yaml:"error"`
}

// expectedError is the failure a run must end with. Every field that is set
// must match; Message is a substring of the error's text, Type the scripted
// type found anywhere in its chain, and Step the Step the run failed at.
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
	if c.Expect.Vars != nil {
		t.Fatalf("expect.vars cannot be checked: a Result does not report the root variables")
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
	engine, err := NewEngine(reg, manifests, WithRunContext(c.Context))
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	result, runErr := engine.Run(context.Background(), def, RunInput{
		Trigger: c.Trigger,
		Payload: c.Payload,
		Run:     c.Run,
		Now:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	for _, problem := range script.problems() {
		t.Error(problem)
	}

	if string(result.Status) != c.Expect.Status {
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
		var scripted *scriptedError
		switch {
		case !errors.As(err, &scripted):
			t.Errorf("error %q carries no scripted type, want %q", err.Error(), want.Type)
		case scripted.Type != want.Type:
			t.Errorf("error type = %q, want %q", scripted.Type, want.Type)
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

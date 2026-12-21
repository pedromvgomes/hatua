package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	hatua "hatua.dev/go"
)

const (
	secretsRunID   = "run_secrets"
	secretsURL     = "https://vault.example"
	secretsTrUse   = "trigger.hook@1"
	secretsUse     = "component.vault.call@1"
	secretsNoneUse = "component.plain.call@1"
)

// secretsManifests declares a component and a trigger, each with a secret
// field beside a plain one.
var secretsManifests = map[string]hatua.Manifest{
	secretsUse: {
		Kind: hatua.KindComponent,
		Use:  secretsUse,
		Fields: []hatua.Field{
			{K: "url", Label: "URL", Kind: "text"},
			{K: "token", Label: "Token", Kind: secretKind},
		},
	},
	secretsTrUse: {
		Kind: hatua.KindTrigger,
		Use:  secretsTrUse,
		Fields: []hatua.Field{
			{K: "path", Label: "Path", Kind: "text"},
			{K: "signing_key", Label: "Signing key", Kind: secretKind},
		},
	},
}

// vaultStep calls the vault with a secret token, as step id.
func vaultStep(id string) hatua.Step {
	return hatua.Step{ID: id, Use: secretsUse, With: hatua.With{
		"url":   secretsURL,
		"token": sealerPlaintext,
	}}
}

// secretsSite is one place a secret field sits in secretsDefinition: its
// position, the key of the field, and the `with:` holding it.
type secretsSite struct {
	position string
	field    string
	with     func(d hatua.Definition) map[string]any
}

// secretsSites lists every secret field of secretsDefinition, one per region
// a Step or Trigger can sit in.
var secretsSites = []secretsSite{
	{"triggers[0]", "signing_key", func(d hatua.Definition) map[string]any { return d.Triggers[0].With }},
	{"steps[0]", "token", func(d hatua.Definition) map[string]any { return d.Steps[0].With }},
	{"steps[1].branches[1].steps[0]", "token", func(d hatua.Definition) map[string]any {
		return d.Steps[1].Branches[1].Steps[0].With
	}},
	{"steps[2].steps[0]", "token", func(d hatua.Definition) map[string]any { return d.Steps[2].Steps[0].With }},
	{"steps[3].steps[0]", "token", func(d hatua.Definition) map[string]any { return d.Steps[3].Steps[0].With }},
	{"steps[3].handler[0]", "token", func(d hatua.Definition) map[string]any { return d.Steps[3].Handler[0].With }},
	{"steps[4].steps[0]", "token", func(d hatua.Definition) map[string]any { return d.Steps[4].Steps[0].With }},
	{"steps[3].steps[1].branches[0].steps[0].steps[0]", "token", func(d hatua.Definition) map[string]any {
		return d.Steps[3].Steps[1].Branches[0].Steps[0].Steps[0].With
	}},
	{"blocks[0].steps[0]", "token", func(d hatua.Definition) map[string]any { return d.Blocks[0].Steps[0].With }},
	{"blocks[0].steps[1].handler[0]", "token", func(d hatua.Definition) map[string]any {
		return d.Blocks[0].Steps[1].Handler[0].With
	}},
}

// secretsDefinition holds a secret in a trigger and in a Step at the root, in
// a fork branch, a loop body, a try body and handler, a repeat body, a loop
// nested in a fork in a try, and a block, and carries every kind of value a
// Definition holds by reference. Each call builds a new one, so a test
// compares against a value nothing under test has touched.
func secretsDefinition() hatua.Definition {
	ref := "conn_ref"
	concurrent := false
	return hatua.Definition{
		ID: "wf_secrets", Name: "Secrets", Version: 1, Status: hatua.StatusPublished,
		Connections: []hatua.Connection{{ID: "vault", Ref: &ref}, {ID: "unset"}},
		Triggers: []hatua.Trigger{
			{ID: "hook", Use: secretsTrUse, With: map[string]any{"path": "/in", "signing_key": sealerPlaintext}},
			{ID: "start", Use: "core.manual@1"},
		},
		Vars: []hatua.Variable{{
			Key: "seen", T: "list", Of: []hatua.Declaration{{K: "n", Label: "N", T: "number"}},
			Value: []any{map[string]any{"n": 1}},
		}},
		Blocks: []hatua.Block{{
			ID:      "audit",
			Params:  []hatua.Declaration{{K: "who", Label: "Who", T: "object", Of: []hatua.Declaration{{K: "id", Label: "Id", T: "text"}}}},
			Outputs: []hatua.Declaration{{K: "ok", Label: "OK", T: "bool"}},
			Vars:    []hatua.Variable{{Key: "count", T: "number", Value: 0}},
			Steps: []hatua.Step{
				vaultStep("block_call"),
				{ID: "block_try", Use: hatua.TryVerb, Steps: []hatua.Step{{ID: "noop", Use: secretsNoneUse}}, Handler: []hatua.Step{vaultStep("block_handled")}},
			},
		}},
		Steps: []hatua.Step{
			func() hatua.Step {
				s := vaultStep("root")
				s.Policy = &hatua.Policy{Attempts: 3, BackoffMs: 10}
				s.With["headers"] = map[string]any{"accept": []any{"json"}}
				return s
			}(),
			{ID: "split", Use: hatua.ForkVerb, Concurrent: &concurrent, Branches: []hatua.Branch{
				{Label: "plain", Steps: []hatua.Step{{ID: "plain", Use: secretsNoneUse, With: hatua.With{"token": sealerPlaintext}}}},
				{Label: "secret", When: "{{true}}", Steps: []hatua.Step{vaultStep("branched")}},
			}},
			{ID: "each", Use: hatua.ForEachVerb, With: hatua.With{"list": "{{vars.seen}}"}, Steps: []hatua.Step{vaultStep("looped")}},
			{ID: "guard", Use: hatua.TryVerb,
				Steps: []hatua.Step{
					vaultStep("tried"),
					{ID: "inner_split", Use: hatua.ForkVerb, Branches: []hatua.Branch{
						{Label: "only", Steps: []hatua.Step{
							{ID: "inner_each", Use: hatua.ForEachVerb, Steps: []hatua.Step{vaultStep("deep")}},
						}},
					}},
				},
				Handler: []hatua.Step{vaultStep("handled")},
			},
			{ID: "again", Use: hatua.RepeatVerb, Until: "{{true}}", Steps: []hatua.Step{vaultStep("repeated")}},
			{ID: "call_block", Use: "block.audit"},
		},
	}
}

func newSecretsSealer(t *testing.T) *AESGCMSealer {
	t.Helper()
	return newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
}

func mustSeal(t *testing.T, def hatua.Definition, sealer Sealer) hatua.Definition {
	t.Helper()
	sealed, err := sealSecrets(context.Background(), def, secretsManifests, secretsRunID, sealer)
	if err != nil {
		t.Fatalf("sealSecrets: %v", err)
	}
	return sealed
}

// assertSecretFieldError fails t unless err is a *SecretFieldError matching
// sentinel, naming position and field, whose text carries none of leaks.
func assertSecretFieldError(t *testing.T, err error, sentinel error, position, field string, leaks ...string) {
	t.Helper()
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want %v", err, sentinel)
	}
	var secret *SecretFieldError
	if !errors.As(err, &secret) {
		t.Fatalf("err = %v, want a *SecretFieldError", err)
	}
	if secret.Position != position || secret.Field != field {
		t.Errorf("err names %s %q, want %s %q", secret.Position, secret.Field, position, field)
	}
	for _, leak := range leaks {
		if leak != "" && strings.Contains(err.Error(), leak) {
			t.Errorf("error %q carries %q", err.Error(), leak)
		}
	}
}

func TestSealSecretsSealsTheSecretFieldInEveryRegionAndNothingElse(t *testing.T) {
	sealed := mustSeal(t, secretsDefinition(), newSecretsSealer(t))
	for _, site := range secretsSites {
		with := site.with(sealed)
		value, ok := with[site.field].(string)
		if !ok || hatua.Blank(value) || value == sealerPlaintext || strings.Contains(value, sealerPlaintext) {
			t.Errorf("%s: %s = %v, want a sealed value", site.position, site.field, with[site.field])
			continue
		}
		if _, err := secretEncoding.DecodeString(value); err != nil {
			t.Errorf("%s: %s is not base64url: %v", site.position, site.field, err)
		}
		// Every other field and everything around the sites is as authored.
		site.with(sealed)[site.field] = sealerPlaintext
	}
	if sealed.Steps[0].With["url"] != secretsURL || sealed.Triggers[0].With["path"] != "/in" {
		t.Errorf("a plain field beside a secret changed")
	}
	if !reflect.DeepEqual(sealed, secretsDefinition()) {
		t.Errorf("sealSecrets changed more than the secret fields:\n%#v", sealed)
	}
}

func TestSealSecretsLeavesAFieldWithNoManifestOrNotSecretAlone(t *testing.T) {
	sealed := mustSeal(t, secretsDefinition(), newSecretsSealer(t))
	if got := sealed.Steps[1].Branches[0].Steps[0].With["token"]; got != sealerPlaintext {
		t.Errorf("a `token` of a use with no manifest = %v, want it as authored", got)
	}
}

func TestOpenSecretsReturnsTheDefinitionSealSecretsWasGiven(t *testing.T) {
	sealer := newSecretsSealer(t)
	sealed := mustSeal(t, secretsDefinition(), sealer)
	opened, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
	if err != nil {
		t.Fatalf("openSecrets: %v", err)
	}
	if !reflect.DeepEqual(opened, secretsDefinition()) {
		t.Errorf("open(seal(d)) = %#v, want d", opened)
	}
}

func TestSealAndOpenSecretsNeverModifyTheirArgument(t *testing.T) {
	// fakeSealer seals deterministically, so a second sealing is a pristine
	// copy of the first.
	sealer := &fakeSealer{}
	def := secretsDefinition()
	sealed := mustSeal(t, def, sealer)
	if !reflect.DeepEqual(def, secretsDefinition()) {
		t.Fatalf("sealSecrets modified its argument")
	}
	opened, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sealed, mustSeal(t, secretsDefinition(), sealer)) {
		t.Fatalf("openSecrets modified its argument")
	}

	// Neither copy shares anything with the definition it came from.
	mutate(opened)
	if !reflect.DeepEqual(sealed, mustSeal(t, secretsDefinition(), sealer)) {
		t.Errorf("changing the opened copy changed the definition it was opened from")
	}
	mutate(sealed)
	if !reflect.DeepEqual(def, secretsDefinition()) {
		t.Errorf("changing the sealed copy changed the definition it was sealed from")
	}
}

// mutate changes every map, slice and pointer of a secretsDefinition in
// place, at every depth.
func mutate(d hatua.Definition) {
	for _, site := range secretsSites {
		site.with(d)[site.field] = "changed"
		site.with(d)["added"] = true
	}
	d.Steps[0].With["headers"].(map[string]any)["accept"].([]any)[0] = "xml"
	d.Steps[0].Policy.Attempts = 9
	*d.Steps[1].Concurrent = true
	d.Steps[1].Branches[1].Steps[0].ID = "renamed"
	d.Steps[3].Handler[0].ID = "renamed"
	*d.Connections[0].Ref = "other"
	d.Vars[0].Value.([]any)[0].(map[string]any)["n"] = 2
	d.Vars[0].Of[0].K = "m"
	d.Blocks[0].Params[0].Of[0].K = "other"
	d.Blocks[0].Vars[0].Value = 1
	d.Triggers[0].With["path"] = "/out"
}

func TestSealSecretsLeavesAnAbsentNullOrBlankValueAlone(t *testing.T) {
	sealer := &fakeSealer{}
	def := hatua.Definition{Steps: []hatua.Step{
		{ID: "absent", Use: secretsUse, With: hatua.With{"url": secretsURL}},
		{ID: "null", Use: secretsUse, With: hatua.With{"token": nil}},
		{ID: "empty", Use: secretsUse, With: hatua.With{"token": ""}},
		{ID: "blank", Use: secretsUse, With: hatua.With{"token": " \t\n"}},
		{ID: "no_with", Use: secretsUse},
	}}
	for name, turn := range map[string]func(context.Context, hatua.Definition, map[string]hatua.Manifest, string, Sealer) (hatua.Definition, error){
		"seal": sealSecrets,
		"open": openSecrets,
	} {
		out, err := turn(context.Background(), def, secretsManifests, secretsRunID, sealer)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(out, def) {
			t.Errorf("%s: %#v, want the definition as it was", name, out)
		}
	}
	if sealer.calls != 0 {
		t.Errorf("the sealer was called %d times, want none", sealer.calls)
	}
}

func TestOpenSecretsRefusesAValueThatWasNeverSealedWhereverItSits(t *testing.T) {
	sealer := newSecretsSealer(t)
	for _, site := range secretsSites {
		for name, unsealed := range map[string]string{
			"not base64url":       "sk live plaintext!",
			"base64url, unsealed": "c2stbGl2ZS1wbGFpbnRleHQ",
		} {
			sealed := mustSeal(t, secretsDefinition(), sealer)
			site.with(sealed)[site.field] = unsealed
			_, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
			if err == nil {
				t.Errorf("%s, %s: opened", site.position, name)
				continue
			}
			assertSecretFieldError(t, err, ErrSecretUnopenable, site.position, site.field, unsealed, sealerPlaintext)
		}
	}
}

func TestOpenSecretsRefusesAValueSealedForAnotherRun(t *testing.T) {
	sealer := newSecretsSealer(t)
	sealed := mustSeal(t, secretsDefinition(), sealer)
	_, err := openSecrets(context.Background(), sealed, secretsManifests, "run_other", sealer)
	assertSecretFieldError(t, err, ErrSecretUnopenable, "triggers[0]", "signing_key",
		sealerPlaintext, sealed.Triggers[0].With["signing_key"].(string))
	if !errors.Is(err, ErrUnsealable) {
		t.Errorf("err = %v, want the sealer's ErrUnsealable in its chain", err)
	}
}

// structuredSecret is a secret field value that is not a string, holding
// each shape the SDK loads a definition's values as.
func structuredSecret() map[string]any {
	return map[string]any{
		"key":    "s3cr3t-key",
		"scopes": []any{"s3cr3t-read", map[string]any{"deep": "s3cr3t-deep"}},
		"pin":    482913,
		"ratio":  1.5,
		"live":   true,
		"none":   nil,
	}
}

func TestSecretsSealAndOpenAValueThatIsNotAString(t *testing.T) {
	sealer := newSecretsSealer(t)
	for name, value := range map[string]any{
		"a map":     structuredSecret(),
		"a list":    []any{"s3cr3t-item", 7},
		"a number":  482913,
		"a float":   2.5,
		"a boolean": false,
		"empty":     map[string]any{},
	} {
		def := hatua.Definition{Steps: []hatua.Step{{ID: "pin", Use: secretsUse, With: hatua.With{"token": value}}}}
		sealed := mustSeal(t, def, sealer)
		text, ok := sealed.Steps[0].With["token"].(string)
		if !ok || !strings.HasPrefix(text, secretYAMLPrefix) {
			t.Errorf("%s: sealed token = %#v, want text prefixed %q", name, sealed.Steps[0].With["token"], secretYAMLPrefix)
			continue
		}
		if strings.Contains(text, "s3cr3t") || strings.Contains(text, "482913") {
			t.Errorf("%s: sealed token %q carries the plaintext", name, text)
		}
		opened, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
		if err != nil {
			t.Fatalf("%s: openSecrets: %v", name, err)
		}
		if got := opened.Steps[0].With["token"]; !reflect.DeepEqual(got, value) {
			t.Errorf("%s: open(seal(v)) = %#v, want %#v", name, got, value)
		}
	}
}

func TestSealSecretsHandsTheSealerTheYAMLOfAValueThatIsNotAString(t *testing.T) {
	sealer := &fakeSealer{}
	def := hatua.Definition{Steps: []hatua.Step{{ID: "pin", Use: secretsUse, With: hatua.With{"token": structuredSecret()}}}}
	sealed := mustSeal(t, def, sealer)
	scope := SecretScope{RunID: secretsRunID, Position: "steps[0]", Field: "token", Use: secretsUse}
	encoded, err := yaml.Marshal(structuredSecret())
	if err != nil {
		t.Fatal(err)
	}
	want := secretYAMLPrefix + secretEncoding.EncodeToString([]byte(fakeScope(scope)+string(encoded)))
	if got := sealed.Steps[0].With["token"]; got != want {
		t.Errorf("sealed token = %v, want %s", got, want)
	}
}

// unencodable is a value the YAML encoder refuses, with an error that quotes
// it.
type unencodable string

func (u unencodable) MarshalYAML() (any, error) {
	return nil, fmt.Errorf("cannot encode %q", string(u))
}

func TestSealSecretsRefusesAValueWithNoYAMLEncoding(t *testing.T) {
	sealer := &fakeSealer{}
	def := hatua.Definition{Steps: []hatua.Step{
		vaultStep("first"),
		{ID: "bad", Use: secretsUse, With: hatua.With{"token": map[string]any{"k": unencodable("s3cr3t-value")}}},
	}}
	_, err := sealSecrets(context.Background(), def, secretsManifests, secretsRunID, sealer)
	assertSecretFieldError(t, err, ErrSecretUnsealable, "steps[1]", "token", "s3cr3t")
	if !errors.Is(err, errSecretNotYAML) {
		t.Errorf("err = %v, want errSecretNotYAML", err)
	}
}

func TestOpenSecretsRefusesAStructuredValueSealedForAnotherScope(t *testing.T) {
	sealer := newSecretsSealer(t)
	def := hatua.Definition{Steps: []hatua.Step{
		vaultStep("first"),
		{ID: "pin", Use: secretsUse, With: hatua.With{"token": structuredSecret()}},
	}}
	sealed := mustSeal(t, def, sealer)
	moved := sealed.Steps[1].With["token"].(string)

	_, err := openSecrets(context.Background(), sealed, secretsManifests, "run_other", sealer)
	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", sealerPlaintext)
	sealed.Steps = sealed.Steps[1:]
	_, err = openSecrets(context.Background(), sealed, secretsManifests, "run_other", sealer)
	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", moved, "s3cr3t")

	sealed = mustSeal(t, def, sealer)
	sealed.Steps[0].With["token"] = moved
	_, err = openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", moved, "s3cr3t")
}

func TestOpenSecretsRefusesAValueMarkedAsYAMLThatOpensToBytesThatAreNotYAML(t *testing.T) {
	sealer := newSecretsSealer(t)
	const notYAML = "s3cr3t: [unclosed"
	def := hatua.Definition{Steps: []hatua.Step{{ID: "first", Use: secretsUse, With: hatua.With{"token": notYAML}}}}
	sealed := mustSeal(t, def, sealer)
	marked := secretYAMLPrefix + sealed.Steps[0].With["token"].(string)
	sealed.Steps[0].With["token"] = marked
	_, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", marked, "s3cr3t")
	if !errors.Is(err, errSecretNotYAML) {
		t.Errorf("err = %v, want errSecretNotYAML", err)
	}
}

func TestOpenSecretsRefusesAValueThatIsNotAString(t *testing.T) {
	def := hatua.Definition{Steps: []hatua.Step{{ID: "pin", Use: secretsUse, With: hatua.With{"token": 482913}}}}
	_, err := openSecrets(context.Background(), def, secretsManifests, secretsRunID, newSecretsSealer(t))
	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", "482913")
	if !errors.Is(err, errSecretNotSealed) {
		t.Errorf("err = %v, want errSecretNotSealed", err)
	}
}

func TestSealSecretsReportsWhereTheSealerFailed(t *testing.T) {
	refused := errors.New("key service unavailable")
	sealer := &fakeSealer{err: refused}
	_, err := sealSecrets(context.Background(), secretsDefinition(), secretsManifests, secretsRunID, sealer)
	assertSecretFieldError(t, err, ErrSecretUnsealable, "triggers[0]", "signing_key", sealerPlaintext)
	if !errors.Is(err, refused) {
		t.Errorf("err = %v, want the sealer's error in its chain", err)
	}
}

// emptySealer seals every value to an empty slice without an error.
type emptySealer struct{}

func (emptySealer) Seal(context.Context, SecretScope, []byte) ([]byte, error) {
	return []byte{}, nil
}

func (emptySealer) Open(context.Context, SecretScope, []byte) ([]byte, error) {
	return nil, errors.New("nothing to open")
}

func TestSealSecretsRefusesAnEmptySealedValue(t *testing.T) {
	_, err := sealSecrets(context.Background(), secretsDefinition(), secretsManifests, secretsRunID, emptySealer{})
	assertSecretFieldError(t, err, ErrSecretUnsealable, "triggers[0]", "signing_key", sealerPlaintext)
	if !errors.Is(err, errSealedEmpty) {
		t.Errorf("err = %v, want errSealedEmpty in its chain", err)
	}
}

func TestSealSecretsHandsTheSealerEachFieldsScopeAndTheValuesBytes(t *testing.T) {
	sealer := &fakeSealer{}
	sealed := mustSeal(t, secretsDefinition(), sealer)
	if sealer.calls != len(secretsSites) {
		t.Errorf("the sealer was called %d times, want %d", sealer.calls, len(secretsSites))
	}
	for _, c := range []struct {
		site secretsSite
		use  string
	}{
		{secretsSites[0], secretsTrUse},
		{secretsSites[1], secretsUse},
		{secretsSites[7], secretsUse},
		{secretsSites[9], secretsUse},
	} {
		scope := SecretScope{RunID: secretsRunID, Position: c.site.position, Field: c.site.field, Use: c.use}
		want := secretEncoding.EncodeToString([]byte(fakeScope(scope) + sealerPlaintext))
		if got := c.site.with(sealed)[c.site.field]; got != want {
			t.Errorf("%s: sealed %s = %v, want %s", c.site.position, c.site.field, got, want)
		}
	}
}

// fakeSealer seals a value as fakeScope(scope) followed by the plaintext,
// opens only a value of that shape for the same scope, and counts its calls.
// A non-nil err fails every call.
type fakeSealer struct {
	calls int
	err   error
}

// fakeScope is the prefix a fakeSealer seals a value for scope under.
func fakeScope(scope SecretScope) string {
	return fmt.Sprintf("%q:", []string{scope.RunID, scope.Position, scope.Field, scope.Use})
}

func (s *fakeSealer) Seal(_ context.Context, scope SecretScope, plaintext []byte) ([]byte, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return []byte(fakeScope(scope) + string(plaintext)), nil
}

func (s *fakeSealer) Open(_ context.Context, scope SecretScope, sealed []byte) ([]byte, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	plaintext, ok := strings.CutPrefix(string(sealed), fakeScope(scope))
	if !ok {
		return nil, errors.New("not sealed for this scope")
	}
	return []byte(plaintext), nil
}

func TestOpenSecretsRefusesAValueMovedToAnotherSecretField(t *testing.T) {
	sealer := newSecretsSealer(t)
	for _, c := range []struct {
		name     string
		from, to secretsSite
	}{
		{"between steps of one use", secretsSites[1], secretsSites[2]},
		{"from a trigger to a step", secretsSites[0], secretsSites[1]},
		{"from a step to a trigger", secretsSites[1], secretsSites[0]},
	} {
		sealed := mustSeal(t, secretsDefinition(), sealer)
		moved := c.from.with(sealed)[c.from.field].(string)
		c.to.with(sealed)[c.to.field] = moved
		opened, err := openSecrets(context.Background(), sealed, secretsManifests, secretsRunID, sealer)
		if err == nil {
			t.Errorf("%s: opened, and %s %q = %v", c.name, c.to.position, c.to.field, c.to.with(opened)[c.to.field])
			continue
		}
		assertSecretFieldError(t, err, ErrSecretUnopenable, c.to.position, c.to.field, moved, sealerPlaintext)
	}
}

func TestSecretsTurnARepeatedFieldKeyOnce(t *testing.T) {
	const use = "component.twice.call@1"
	twice := map[string]hatua.Manifest{use: {Kind: hatua.KindComponent, Use: use, Fields: []hatua.Field{
		{K: "token", Label: "Token", Kind: secretKind},
		{K: "token", Label: "Again", Kind: secretKind},
	}}}
	once := map[string]hatua.Manifest{use: {Kind: hatua.KindComponent, Use: use, Fields: twice[use].Fields[:1]}}
	def := hatua.Definition{Steps: []hatua.Step{{ID: "s", Use: use, With: hatua.With{"token": sealerPlaintext}}}}
	sealer := &fakeSealer{}
	ctx := context.Background()

	sealed, err := sealSecrets(ctx, def, twice, secretsRunID, sealer)
	if err != nil {
		t.Fatalf("sealSecrets: %v", err)
	}
	if sealer.calls != 1 {
		t.Errorf("sealSecrets under the repeated declaration sealed %d times, want 1", sealer.calls)
	}
	for name, manifests := range map[string]map[string]hatua.Manifest{"single": once, "repeated": twice} {
		before := sealer.calls
		opened, err := openSecrets(ctx, sealed, manifests, secretsRunID, sealer)
		if err != nil {
			t.Fatalf("openSecrets under the %s declaration: %v", name, err)
		}
		if got := sealer.calls - before; got != 1 {
			t.Errorf("openSecrets under the %s declaration opened %d times, want 1", name, got)
		}
		if got := opened.Steps[0].With["token"]; got != sealerPlaintext {
			t.Errorf("open under the %s declaration = %v, want the plaintext", name, got)
		}
	}
}

// sealedRunDefinition calls the vault once with a secret token.
const sealedRunDefinition = `
id: wf_sealed
name: Sealed
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: call
    use: component.vault.call@1
    with:
      url: https://vault.example
      token: s3cr3t-token
`

// sealedRunEngine is a Runner persisting through store, with the vault's
// manifest, running a vault Handler that appends each token it receives to
// tokens and fails its first call, and given opts.
func sealedRunEngine(t *testing.T, store Store, tokens *[]any, opts ...Option) *served {
	t.Helper()
	vault, err := hatua.LoadManifests([]byte(vaultManifest))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	reg := NewRegistry()
	if err := reg.Register("component.vault.call@1", func(_ context.Context, f map[string]any) (map[string]any, error) {
		*tokens = append(*tokens, f["token"])
		if len(*tokens) == 1 {
			return nil, errors.New("vault unavailable")
		}
		return map[string]any{"ok": true}, nil
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	base := []Option{WithRunContext(engineContextKeys)}
	engine := newServed(t, reg, append(loadEngineManifests(t), vault...), store, append(base, opts...)...)
	return engine
}

func TestARunPersistsItsSecretFieldsSealedAndResumeHandsThemOverOpened(t *testing.T) {
	store, _ := newSpyStore()
	sealer := newSecretsSealer(t)
	var tokens []any
	def := loadDefinition(t, sealedRunDefinition)
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Run(context.Background(), def, startInput()); err == nil {
		t.Fatal("Run succeeded, want the vault's first call to fail it")
	}
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Resume(context.Background(), startInput().RunID); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if want := []any{"s3cr3t-token", "s3cr3t-token"}; !reflect.DeepEqual(tokens, want) {
		t.Errorf("Handler received tokens %#v, want %#v: the plaintext on the run and on its resume", tokens, want)
	}
	commits := store.accepted()
	if len(commits) == 0 {
		t.Fatal("no commits")
	}
	for i, c := range commits {
		text, err := json.Marshal(c.state)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(text), "s3cr3t") {
			t.Fatalf("commit %d stores the secret:\n%s", i, text)
		}
	}
	stored, err := hatua.LoadDefinition([]byte(commits[0].state.Definition))
	if err != nil {
		t.Fatalf("LoadDefinition of the stored definition: %v", err)
	}
	opened, err := openSecrets(context.Background(), *stored, secretsManifests, startInput().RunID, sealer)
	if err != nil {
		t.Fatalf("openSecrets of the stored definition: %v", err)
	}
	if got := opened.Steps[0].With["token"]; got != "s3cr3t-token" {
		t.Errorf("stored token opens to %#v, want the plaintext", got)
	}
}

// structuredRunDefinition calls the vault once with a secret token that is
// not a string.
const structuredRunDefinition = `
id: wf_sealed
name: Sealed
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: call
    use: component.vault.call@1
    with:
      url: https://vault.example
      token:
        key: s3cr3t-key
        scopes: [s3cr3t-read, { deep: s3cr3t-deep }]
        pin: 482913
        ratio: 1.5
        live: true
        none: null
`

func TestARunHandsAStructuredSecretOverAsAuthoredAndPersistsItSealed(t *testing.T) {
	store, _ := newSpyStore()
	sealer := newSecretsSealer(t)
	var tokens []any
	def := loadDefinition(t, structuredRunDefinition)
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Run(context.Background(), def, startInput()); err == nil {
		t.Fatal("Run succeeded, want the vault's first call to fail it")
	}
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Resume(context.Background(), startInput().RunID); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if want := []any{structuredSecret(), structuredSecret()}; !reflect.DeepEqual(tokens, want) {
		t.Errorf("Handler received tokens %#v, want %#v: the authored value on the run and on its resume", tokens, want)
	}
	commits := store.accepted()
	if len(commits) == 0 {
		t.Fatal("no commits")
	}
	for i, c := range commits {
		text, err := json.Marshal(c.state)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(text), "s3cr3t") || strings.Contains(string(text), "482913") {
			t.Fatalf("commit %d stores the secret:\n%s", i, text)
		}
	}
	stored, err := hatua.LoadDefinition([]byte(commits[0].state.Definition))
	if err != nil {
		t.Fatalf("LoadDefinition of the stored definition: %v", err)
	}
	if _, err := openSecrets(context.Background(), *stored, secretsManifests, "run_other", sealer); !errors.Is(err, ErrSecretUnopenable) {
		t.Errorf("the stored token opened for another run: err = %v", err)
	}
}

// wholeFloatRunDefinition calls the vault with a secret map holding floats
// with whole values, one in exponent form.
const wholeFloatRunDefinition = `
id: wf_sealed
name: Sealed
version: 1
status: published
triggers:
  - id: start
    use: core.manual@1
steps:
  - id: call
    use: component.vault.call@1
    with:
      url: https://vault.example
      token:
        big: 1e18
        million: 1000000.0
`

func TestAQueuedRunHandsASecretMapsWholeFloatsOverAsFloats(t *testing.T) {
	vault, err := hatua.LoadManifests([]byte(vaultManifest))
	if err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	tokens := make(chan any, 1)
	reg := NewRegistry()
	if err := reg.Register("component.vault.call@1", func(_ context.Context, f map[string]any) (map[string]any, error) {
		tokens <- f["token"]
		return map[string]any{"ok": true}, nil
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	runner, err := NewRunner(reg, append(loadEngineManifests(t), vault...), NewMemoryStore(),
		WithRunContext(engineContextKeys), WithSealer(newSecretsSealer(t)))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runID, err := runner.Submit(context.Background(), loadDefinition(t, wholeFloatRunDefinition), startInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	serve(t, runner)
	if result := awaitRun(t, runID, runner); result.Status != StatusSucceeded {
		t.Fatalf("run = %s, %v; want succeeded", result.Status, result.Err)
	}
	want := map[string]any{"big": 1e18, "million": 1000000.0}
	if got := <-tokens; !reflect.DeepEqual(got, want) {
		t.Errorf("Handler received token %#v, want %#v", got, want)
	}
}

func TestARunWithASecretFieldAndNoSealerIsRefusedBeforeAnythingIsPersisted(t *testing.T) {
	store, _ := newSpyStore()
	var tokens []any
	_, err := sealedRunEngine(t, store, &tokens).Run(context.Background(), loadDefinition(t, sealedRunDefinition), startInput())

	assertSecretFieldError(t, err, ErrSecretUnsealable, "steps[0]", "token", "s3cr3t-token")
	if !errors.Is(err, errNoSealer) {
		t.Errorf("err = %v, want errNoSealer", err)
	}
	if n := len(store.accepted()); n != 0 {
		t.Errorf("%d commits, want none", n)
	}
	if len(tokens) != 0 {
		t.Errorf("Handler ran with %#v, want no call", tokens)
	}
}

func TestResumeWithoutASealerRefusesARunHoldingASealedSecret(t *testing.T) {
	store, _ := newSpyStore()
	sealer := newSecretsSealer(t)
	var tokens []any
	if _, err := sealedRunEngine(t, store, &tokens, WithSealer(sealer)).Run(context.Background(), loadDefinition(t, sealedRunDefinition), startInput()); err == nil {
		t.Fatal("Run succeeded, want the vault's first call to fail it")
	}
	_, err := sealedRunEngine(t, store, &tokens).Resume(context.Background(), startInput().RunID)

	assertSecretFieldError(t, err, ErrSecretUnopenable, "steps[0]", "token", "s3cr3t-token")
	if !errors.Is(err, errNoSealer) {
		t.Errorf("err = %v, want errNoSealer", err)
	}
	if len(tokens) != 1 {
		t.Errorf("Handler calls = %d, want only the run's own", len(tokens))
	}
}

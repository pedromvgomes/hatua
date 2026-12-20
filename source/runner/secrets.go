package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	hatua "hatua.dev/go"
)

// secretEncoding is how a sealed value is written into its field: base64url
// without padding, so the sealed form is a plain string that survives the
// YAML round-trip unquoted and needs no escaping in a key or a path.
var secretEncoding = base64.RawURLEncoding

// errNoSealer is the Err of a *SecretFieldError for a non-blank secret field
// of a run on an Engine given no Sealer through WithSealer.
var errNoSealer = errors.New("the engine has no sealer to seal or open it with")

// noSealer is the Sealer of an Engine given none. It refuses every value, so
// a definition holding a non-blank secret field is refused rather than
// persisted with the value in plaintext, and one holding none is persisted as
// it is, since sealSecrets and openSecrets never call a Sealer for a blank or
// absent value.
type noSealer struct{}

func (noSealer) Seal(context.Context, SecretScope, []byte) ([]byte, error) { return nil, errNoSealer }

func (noSealer) Open(context.Context, SecretScope, []byte) ([]byte, error) { return nil, errNoSealer }

// secretSealer is the Sealer the Engine seals and opens secret fields with:
// the one WithSealer gave, or noSealer.
func (e *Engine) secretSealer() Sealer {
	if e.sealer == nil {
		return noSealer{}
	}
	return e.sealer
}

// sealSecrets is a copy of def with the value of every `kind: secret` field
// sealed through sealer and written as secretEncoding text, each for its own
// SecretScope: the run runID, the position of its Step or Trigger, the field's
// key and the `use` declaring it. The fields are found through manifests,
// keyed by `use`, in the `with:` of every Trigger and every Step: at the root,
// in each Block, and inside every fork branch, loop or try body and try
// handler at any depth. A Step or Trigger whose `use` has no manifest declares
// no secret field and is copied as it is.
//
// An absent, null or blank value holds no secret and is left as it is. Any
// other value that is not a string fails with a *SecretFieldError matching
// ErrSecretUnsealable rather than be persisted as written, and so does a value
// sealer refuses or seals to nothing.
//
// def is never modified: the copy shares no map, slice or pointer with it.
func sealSecrets(ctx context.Context, def hatua.Definition, manifests map[string]hatua.Manifest, runID string, sealer Sealer) (hatua.Definition, error) {
	return turnSecrets(def, manifests, runID, false, func(scope SecretScope, value string) (text string, err error) {
		sealed, err := sealer.Seal(ctx, scope, []byte(value))
		if err != nil {
			return
		}
		if len(sealed) == 0 {
			err = errSealedEmpty
			return
		}
		return secretEncoding.EncodeToString(sealed), nil
	})
}

// openSecrets is a copy of def with the value of every `kind: secret` field
// sealSecrets sealed for the run runID put back as its plaintext, found as
// sealSecrets finds them and opened for the same SecretScope.
//
// An absent, null or blank value is left as it is. A value that is not a
// string, is not secretEncoding text, or sealer cannot open — one sealed for
// another run or another field, tampered with, or never sealed at all — fails
// with a *SecretFieldError matching ErrSecretUnopenable, so a value that was
// never sealed for that field never reaches its Handler as though it had been.
//
// def is never modified: the copy shares no map, slice or pointer with it.
func openSecrets(ctx context.Context, def hatua.Definition, manifests map[string]hatua.Manifest, runID string, sealer Sealer) (hatua.Definition, error) {
	return turnSecrets(def, manifests, runID, true, func(scope SecretScope, value string) (text string, err error) {
		sealed, err := secretEncoding.DecodeString(value)
		if err != nil {
			return
		}
		plaintext, err := sealer.Open(ctx, scope, sealed)
		if err != nil {
			return
		}
		return string(plaintext), nil
	})
}

// turnSecrets is a deep copy of def with turn applied to the value of every
// non-blank string `kind: secret` field, with the field's SecretScope in the
// run runID, stopping at the first failure. The scope's Position is the one a
// *SecretFieldError names, so sealing and opening build the same scope for the
// same field. opening says which way the values are turned, for the error.
func turnSecrets(def hatua.Definition, manifests map[string]hatua.Manifest, runID string, opening bool, turn func(SecretScope, string) (string, error)) (hatua.Definition, error) {
	out := cloneDefinition(def)
	turnWith := func(position, use string, with map[string]any) error {
		// A manifest may repeat a key; each key is turned once, or the second
		// entry would turn the first's result again.
		turned := map[string]bool{}
		for _, field := range manifests[use].Fields {
			if field.Kind != secretKind || turned[field.K] {
				continue
			}
			turned[field.K] = true
			value, ok := with[field.K]
			if !ok || value == nil {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return &SecretFieldError{Position: position, Field: field.K, Opening: opening, Err: errSecretNotText}
			}
			if hatua.Blank(text) {
				continue
			}
			result, err := turn(SecretScope{RunID: runID, Position: position, Field: field.K, Use: use}, text)
			if err != nil {
				return &SecretFieldError{Position: position, Field: field.K, Opening: opening, Err: err}
			}
			with[field.K] = result
		}
		return nil
	}
	var turnSteps func(prefix string, steps []hatua.Step) error
	turnSteps = func(prefix string, steps []hatua.Step) error {
		for i := range steps {
			step := &steps[i]
			position := fmt.Sprintf("%s[%d]", prefix, i)
			if err := turnWith(position, step.Use, step.With); err != nil {
				return err
			}
			for j := range step.Branches {
				if err := turnSteps(fmt.Sprintf("%s.branches[%d].steps", position, j), step.Branches[j].Steps); err != nil {
					return err
				}
			}
			if err := turnSteps(position+".steps", step.Steps); err != nil {
				return err
			}
			if err := turnSteps(position+".handler", step.Handler); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range out.Triggers {
		if err := turnWith(fmt.Sprintf("triggers[%d]", i), out.Triggers[i].Use, out.Triggers[i].With); err != nil {
			return hatua.Definition{}, err
		}
	}
	for i := range out.Blocks {
		if err := turnSteps(fmt.Sprintf("blocks[%d].steps", i), out.Blocks[i].Steps); err != nil {
			return hatua.Definition{}, err
		}
	}
	if err := turnSteps("steps", out.Steps); err != nil {
		return hatua.Definition{}, err
	}
	return out, nil
}

// cloneDefinition is a deep copy of def: every slice, map and pointer in it is
// a new one, and a nil one stays nil.
func cloneDefinition(def hatua.Definition) hatua.Definition {
	out := def
	out.Connections = cloneEach(def.Connections, func(c hatua.Connection) hatua.Connection {
		if c.Ref != nil {
			ref := *c.Ref
			c.Ref = &ref
		}
		return c
	})
	out.Triggers = cloneEach(def.Triggers, func(t hatua.Trigger) hatua.Trigger {
		t.With = copyMap(t.With)
		return t
	})
	out.Vars = cloneEach(def.Vars, cloneVariable)
	out.Blocks = cloneEach(def.Blocks, func(b hatua.Block) hatua.Block {
		b.Params = cloneEach(b.Params, cloneDeclaration)
		b.Outputs = cloneEach(b.Outputs, cloneDeclaration)
		b.Vars = cloneEach(b.Vars, cloneVariable)
		b.Steps = cloneEach(b.Steps, cloneStep)
		return b
	})
	out.Steps = cloneEach(def.Steps, cloneStep)
	return out
}

func cloneStep(s hatua.Step) hatua.Step {
	s.With = hatua.With(copyMap(s.With))
	s.Branches = cloneEach(s.Branches, func(b hatua.Branch) hatua.Branch {
		b.Steps = cloneEach(b.Steps, cloneStep)
		return b
	})
	s.Steps = cloneEach(s.Steps, cloneStep)
	s.Handler = cloneEach(s.Handler, cloneStep)
	if s.Policy != nil {
		policy := *s.Policy
		s.Policy = &policy
	}
	if s.Concurrent != nil {
		concurrent := *s.Concurrent
		s.Concurrent = &concurrent
	}
	return s
}

func cloneVariable(v hatua.Variable) hatua.Variable {
	v.Of = cloneEach(v.Of, cloneDeclaration)
	v.Value = copyValue(v.Value)
	return v
}

func cloneDeclaration(d hatua.Declaration) hatua.Declaration {
	d.Of = cloneEach(d.Of, cloneDeclaration)
	return d
}

// cloneEach is a new slice of clone applied to each element of s, and nil
// when s is nil.
func cloneEach[T any](s []T, clone func(T) T) []T {
	if s == nil {
		return nil
	}
	out := make([]T, len(s))
	for i, item := range s {
		out[i] = clone(item)
	}
	return out
}

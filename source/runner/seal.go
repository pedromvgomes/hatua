package runner

import "context"

// Sealer is the port a Host supplies so that the value of a `kind: secret`
// field can be persisted without its plaintext. It is not the Store: a Store
// keeps what it is given and encrypts nothing, and a Sealer is where a secret
// value is encrypted and decrypted.
//
// Seal returns the non-empty sealed form of plaintext for scope, and Open returns the
// plaintext of a value Seal sealed for the same scope. A value sealed for one
// scope does not open for another: scope binds it, so a sealed value copied
// into another run, or into another secret field of the same run, fails to
// open rather than reach that field's Handler. The context is there for a
// Sealer that reaches a key service.
//
// Seal and Open may be called concurrently. An error either returns never
// carries the plaintext, a key or the sealed value, because its text reaches
// the Go error chain a run returns and whatever logs it.
//
// NewAESGCMSealer is the default implementation.
type Sealer interface {
	Seal(ctx context.Context, scope SecretScope, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, scope SecretScope, sealed []byte) ([]byte, error)
}

// SecretScope is the place a sealed value belongs to: one secret field of one
// Step or Trigger of one run. A Sealer binds a value to every component of it.
type SecretScope struct {
	// RunID is the id of the run whose definition holds the field.
	RunID string
	// Position names the Step or Trigger holding the field from the top of the
	// definition, as a *SecretFieldError names it: `triggers[0]`,
	// `steps[2].branches[0].steps[1]`, `blocks[1].steps[0].handler[0]`.
	Position string
	// Field is the field's key in the Step's or Trigger's `with:`.
	Field string
	// Use is the `use` of the Step or Trigger, the verb whose manifest
	// declares the field secret.
	Use string
}

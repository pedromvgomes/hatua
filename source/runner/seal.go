package runner

import "context"

// Sealer is the port a Host supplies so that the value of a `kind: secret`
// field can be persisted without its plaintext. It is not the Store: a Store
// keeps what it is given and encrypts nothing, and a Sealer is where a secret
// value is encrypted and decrypted.
//
// Seal returns the sealed form of plaintext for the run runID, and Open
// returns the plaintext of a value Seal sealed for the same run. A value
// sealed for one run does not open for another: runID binds it. The context
// is there for a Sealer that reaches a key service.
//
// Seal and Open may be called concurrently. An error either returns never
// carries the plaintext, a key or the sealed value, because its text reaches
// the Go error chain a run returns and whatever logs it.
//
// NewAESGCMSealer is the default implementation.
type Sealer interface {
	Seal(ctx context.Context, runID string, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, runID string, sealed []byte) ([]byte, error)
}

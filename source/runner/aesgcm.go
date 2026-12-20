package runner

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
)

// The layout of a value an AESGCMSealer seals:
//
//	version (1 byte) | key id length (1 byte) | key id | nonce (12 bytes) | ciphertext and tag
//
// The GCM associated data is the header — version, key id length and key id —
// followed by the SecretScope (see aesgcmAAD), so the whole value is
// authenticated and its scope is bound to it without being stored in it.
const (
	// aesgcmVersion is the version byte of every value an AESGCMSealer seals.
	aesgcmVersion = 1
	// aesgcmKeySize is the size of an AES-256 key.
	aesgcmKeySize = 32
	// aesgcmNonceSize and aesgcmTagSize are GCM's standard nonce and tag sizes.
	aesgcmNonceSize = 12
	aesgcmTagSize   = 16
	// aesgcmMaxKeyID is the longest key id the one-byte length field holds.
	aesgcmMaxKeyID = 255
)

// Errors an AESGCMSealer reports.
var (
	// ErrInvalidKeyring reports a keyring NewAESGCMSealer refuses. The error
	// wrapping it says why and never carries a key.
	ErrInvalidKeyring = errors.New("runner: invalid sealer keyring")
	// ErrUnsealable reports a value AESGCMSealer.Open cannot open: one it
	// never sealed, sealed for another scope, under a key its keyring does not
	// hold, truncated or tampered with. The error wrapping it says which
	// check failed and never carries the value, its plaintext or a key.
	ErrUnsealable = errors.New("runner: sealed value cannot be opened")
)

// AESGCMSealer is the default Sealer: AES-256-GCM with a random 96-bit nonce
// per value and its SecretScope as associated data, using the standard library
// only. It holds a keyring of 32-byte keys under ids and seals under the
// active one; each value names the key it was sealed under, so a value sealed
// before the active key changes still opens while the keyring holds its key.
//
// An AESGCMSealer is safe for concurrent use.
type AESGCMSealer struct {
	keys   map[string]cipher.AEAD
	active string
	// header is aesgcmHeader(active), the start of every value Seal seals.
	header []byte
}

// NewAESGCMSealer returns an AESGCMSealer that seals under the key keyring
// holds for active and opens under whichever key of keyring a value names.
// It keeps its own copy of keyring, so changing keyring or its keys
// afterwards changes nothing.
//
// It returns an error wrapping ErrInvalidKeyring when keyring is empty, a
// key id is empty or longer than 255 bytes, a key is not 32 bytes, or keyring
// holds no key for active.
func NewAESGCMSealer(keyring map[string][]byte, active string) (*AESGCMSealer, error) {
	if len(keyring) == 0 {
		return nil, fmt.Errorf("%w: it holds no key", ErrInvalidKeyring)
	}
	keys := make(map[string]cipher.AEAD, len(keyring))
	var header []byte
	for id, key := range keyring {
		idHeader, err := aesgcmHeader(id)
		if err != nil {
			return nil, err
		}
		aead, err := newKeyAEAD(key, aesBlock)
		if err != nil {
			return nil, fmt.Errorf("%w: key %q: %v", ErrInvalidKeyring, id, err)
		}
		keys[id] = aead
		if id == active {
			header = idHeader
		}
	}
	if header == nil {
		return nil, fmt.Errorf("%w: it holds no key for the active key id %q", ErrInvalidKeyring, active)
	}
	return &AESGCMSealer{keys: keys, active: active, header: header}, nil
}

// Seal encrypts plaintext under the active key for scope, with a fresh random
// nonce, so two seals of one value differ.
func (s *AESGCMSealer) Seal(_ context.Context, scope SecretScope, plaintext []byte) ([]byte, error) {
	// The AEAD appends the nonce it draws, then the ciphertext and tag.
	return s.keys[s.active].Seal(bytes.Clone(s.header), nil, plaintext, aesgcmAAD(s.header, scope)), nil // #nosec G407 -- NewGCMWithRandomNonce requires a nil nonce and draws a fresh random one itself
}

// aesgcmHeader is the header of every value sealed under the key id keyID:
// the version, the key id's length and the key id. It fails with an error
// wrapping ErrInvalidKeyring when keyID is empty or longer than the one-byte
// length field holds.
func aesgcmHeader(keyID string) ([]byte, error) {
	size := len(keyID)
	if size == 0 {
		return nil, fmt.Errorf("%w: a key id is empty", ErrInvalidKeyring)
	}
	if size > aesgcmMaxKeyID {
		return nil, fmt.Errorf("%w: a key id is %d bytes, more than %d", ErrInvalidKeyring, size, aesgcmMaxKeyID)
	}
	return append([]byte{aesgcmVersion, uint8(size)}, keyID...), nil
}

// Open decrypts a value Seal sealed for scope, under the key the value names.
// It fails with an error wrapping ErrUnsealable for anything else.
func (s *AESGCMSealer) Open(_ context.Context, scope SecretScope, sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, fmt.Errorf("%w: it is truncated", ErrUnsealable)
	}
	if sealed[0] != aesgcmVersion {
		return nil, fmt.Errorf("%w: its version is not one this sealer reads", ErrUnsealable)
	}
	// A version byte alone has no key id length to read.
	if len(sealed) == 1 {
		return nil, fmt.Errorf("%w: it is truncated", ErrUnsealable)
	}
	header := 2 + int(sealed[1])
	if len(sealed) < header+aesgcmNonceSize+aesgcmTagSize {
		return nil, fmt.Errorf("%w: it is truncated", ErrUnsealable)
	}
	// The key id comes from the value, which may be anything, so it is not
	// quoted in the error.
	aead, ok := s.keys[string(sealed[2:header])]
	if !ok {
		return nil, fmt.Errorf("%w: its key is not in the keyring", ErrUnsealable)
	}
	// The AEAD reads the nonce from the front of what follows the header.
	plaintext, err := aead.Open(nil, nil, sealed[header:], aesgcmAAD(sealed[:header], scope))
	if err != nil {
		return nil, fmt.Errorf("%w: it was sealed for another scope or altered", ErrUnsealable)
	}
	return plaintext, nil
}

// aesgcmAAD is the associated data of a value whose header is header, sealed
// for scope: header, then the scope's run id, position, field and use, each
// after its length as a uvarint. The length prefixes make the encoding
// injective, so two scopes that differ only in where one component ends and
// the next begins — {"a", "bc"} and {"ab", "c"} — never share associated data.
func aesgcmAAD(header []byte, scope SecretScope) []byte {
	parts := [...]string{scope.RunID, scope.Position, scope.Field, scope.Use}
	size := len(header)
	for _, part := range parts {
		size += binary.MaxVarintLen64 + len(part)
	}
	aad := append(make([]byte, 0, size), header...)
	for _, part := range parts {
		aad = binary.AppendUvarint(aad, uint64(len(part)))
		aad = append(aad, part...)
	}
	return aad
}

// aesBlock is the AES block cipher of key.
func aesBlock(key []byte) (cipher.Block, error) { return aes.NewCipher(key) }

// newKeyAEAD is the AES-256-GCM AEAD of key, over the block newBlock makes of
// it. It never carries key in its error. Each AEAD is safe for concurrent use,
// so an AESGCMSealer builds one per key and shares it.
//
// The AEAD draws each nonce itself and carries it before the ciphertext, which
// is the layout above. GODEBUG=fips140=only refuses an AEAD that takes a
// caller's nonce, so with cipher.NewGCM every Seal and Open fails in that mode.
func newKeyAEAD(key []byte, newBlock func([]byte) (cipher.Block, error)) (cipher.AEAD, error) {
	// AES takes 16- and 24-byte keys too, which this sealer does not.
	block, err := newBlock(key)
	if err != nil || len(key) != aesgcmKeySize {
		return nil, fmt.Errorf("it is %d bytes, not %d", len(key), aesgcmKeySize)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, errors.New("it cannot make a GCM cipher")
	}
	return aead, nil
}

var _ Sealer = (*AESGCMSealer)(nil)

package runner

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/fips140"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// versionOneEnvelope is the hex of the hand-built version-1 value below.
const versionOneEnvelope = "01026b31070707070707070707070707fe98c7c866d8d48c69f66559c8b402b2d384f5b60f0e61fad81b59e1d3c77e7ccadeb26d2c5acb"

const sealerPlaintext = "sk-live-plaintext-token"

// testKey is a 32-byte key filled with b, so two keys of a test differ.
func testKey(b byte) []byte {
	return bytes.Repeat([]byte{b}, aesgcmKeySize)
}

func newTestSealer(t *testing.T, keyring map[string][]byte, active string) *AESGCMSealer {
	t.Helper()
	s, err := NewAESGCMSealer(keyring, active)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// testScope is the scope the sealer tests seal for unless they say otherwise.
var testScope = SecretScope{RunID: "run_1", Position: "steps[0]", Field: "token", Use: "component.vault.call@1"}

func seal(t *testing.T, s Sealer, scope SecretScope, plaintext string) []byte {
	t.Helper()
	sealed, err := s.Seal(context.Background(), scope, []byte(plaintext))
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// assertUnsealable fails t unless err matches ErrUnsealable and its text
// carries none of the plaintext, the keys or the sealed value.
func assertUnsealable(t *testing.T, name string, err error, sealed []byte, keys ...[]byte) {
	t.Helper()
	if !errors.Is(err, ErrUnsealable) {
		t.Errorf("%s: err = %v, want ErrUnsealable", name, err)
		return
	}
	assertLeaksNothing(t, name, err.Error(), sealed, keys...)
}

func assertLeaksNothing(t *testing.T, name, text string, sealed []byte, keys ...[]byte) {
	t.Helper()
	if strings.Contains(text, sealerPlaintext) {
		t.Errorf("%s: error %q carries the plaintext", name, text)
	}
	for _, key := range keys {
		if strings.Contains(text, string(key)) {
			t.Errorf("%s: error %q carries a key", name, text)
		}
	}
	if len(sealed) > 0 && strings.Contains(text, string(sealed)) {
		t.Errorf("%s: error %q carries the sealed value", name, text)
	}
}

func TestAESGCMSealerOpensWhatItSealed(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	for _, plaintext := range []string{sealerPlaintext, ""} {
		got, err := s.Open(context.Background(), testScope, seal(t, s, testScope, plaintext))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != plaintext {
			t.Errorf("Open = %q, want %q", got, plaintext)
		}
	}
}

func TestAESGCMSealerSealsOneValueDifferentlyEachTime(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	a, b := seal(t, s, testScope, sealerPlaintext), seal(t, s, testScope, sealerPlaintext)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one value are equal")
	}
	if bytes.Contains(a, []byte(sealerPlaintext)) {
		t.Fatal("the sealed value carries the plaintext")
	}
}

func TestAESGCMSealerLaysOutVersionKeyIDAndNonce(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"key-2026": testKey(1)}, "key-2026")
	sealed := seal(t, s, testScope, sealerPlaintext)
	if sealed[0] != aesgcmVersion {
		t.Errorf("version byte = %d, want %d", sealed[0], aesgcmVersion)
	}
	if got := string(sealed[2 : 2+int(sealed[1])]); got != "key-2026" {
		t.Errorf("key id = %q, want %q", got, "key-2026")
	}
	if want := 2 + len("key-2026") + aesgcmNonceSize + len(sealerPlaintext) + aesgcmTagSize; len(sealed) != want {
		t.Errorf("len = %d, want %d", len(sealed), want)
	}
}

func TestAESGCMSealerCarriesItsNonceRightAfterTheHeader(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	header := 2 + len("k1")
	a, b := seal(t, s, testScope, sealerPlaintext), seal(t, s, testScope, sealerPlaintext)
	for _, sealed := range [][]byte{a, b} {
		if want := header + aesgcmNonceSize + len(sealerPlaintext) + aesgcmTagSize; len(sealed) != want {
			t.Fatalf("len = %d, want %d", len(sealed), want)
		}
	}
	if bytes.Equal(a[header:header+aesgcmNonceSize], b[header:header+aesgcmNonceSize]) {
		t.Error("two seals share the 12 bytes after the header, so they carry no fresh nonce there")
	}
}

// A value laid out by hand — header, a fixed nonce, then GCM's ciphertext and
// tag under that nonce — is the documented version-1 envelope, and Open reads
// it whichever AEAD constructor Seal uses. The associated data is spelled out
// byte by byte and the envelope is compared with a frozen hex literal, so a
// change to the associated-data encoding or the header layout fails here
// instead of silently making every stored version-1 value unopenable.
func TestAESGCMSealerOpensAHandBuiltVersionOneValue(t *testing.T) {
	key := testKey(1)
	header := []byte{aesgcmVersion, 2, 'k', '1'}
	nonce := bytes.Repeat([]byte{7}, aesgcmNonceSize)
	// The header, then run id, position, field and use, each after its uvarint length.
	aad := []byte{1, 2, 'k', '1'}
	aad = append(aad, append([]byte{0x05}, "run_1"...)...)
	aad = append(aad, append([]byte{0x08}, "steps[0]"...)...)
	aad = append(aad, append([]byte{0x05}, "token"...)...)
	aad = append(aad, append([]byte{0x16}, "component.vault.call@1"...)...)
	var sealed []byte
	// GODEBUG=fips140=only refuses a caller's nonce; building the fixture is
	// the one place that needs one.
	fips140.WithoutEnforcement(func() {
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			t.Fatal(err)
		}
		sealed = aead.Seal(append(bytes.Clone(header), nonce...), nonce, []byte(sealerPlaintext), aad)
	})
	if got := hex.EncodeToString(sealed); got != versionOneEnvelope {
		t.Fatalf("envelope = %s, want %s", got, versionOneEnvelope)
	}
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	got, err := s.Open(context.Background(), testScope, sealed)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != sealerPlaintext {
		t.Errorf("Open = %q, want %q", got, sealerPlaintext)
	}
}

func TestAESGCMSealerRefusesAValueSealedForAnotherScope(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, testScope, sealerPlaintext)
	for name, scope := range map[string]SecretScope{
		"another run":      {RunID: "run_2", Position: testScope.Position, Field: testScope.Field, Use: testScope.Use},
		"another position": {RunID: testScope.RunID, Position: "steps[1]", Field: testScope.Field, Use: testScope.Use},
		"another field":    {RunID: testScope.RunID, Position: testScope.Position, Field: "api_key", Use: testScope.Use},
		"another use":      {RunID: testScope.RunID, Position: testScope.Position, Field: testScope.Field, Use: "component.vault.call@2"},
		"no scope":         {},
	} {
		_, err := s.Open(context.Background(), scope, sealed)
		assertUnsealable(t, name, err, sealed, key)
	}
	got, err := s.Open(context.Background(), testScope, sealed)
	if err != nil || string(got) != sealerPlaintext {
		t.Errorf("Open under its own scope = %q, %v, want %q", got, err, sealerPlaintext)
	}
}

func TestAESGCMSealerAssociatedDataTellsScopesApartWhereverTheirBytesSplit(t *testing.T) {
	header := []byte{aesgcmVersion, 2, 'k', '1'}
	for name, pair := range map[string][2]SecretScope{
		"run id and position": {{RunID: "a", Position: "bc"}, {RunID: "ab", Position: "c"}},
		"position and field":  {{Position: "steps[1]", Field: "0"}, {Position: "steps[10]"}},
		"field and use":       {{Field: "to", Use: "ken"}, {Field: "token"}},
		"empty and missing":   {{RunID: "", Position: "x"}, {RunID: "x"}},
	} {
		if bytes.Equal(aesgcmAAD(header, pair[0]), aesgcmAAD(header, pair[1])) {
			t.Errorf("%s: %+v and %+v share associated data", name, pair[0], pair[1])
		}
	}
	if !bytes.HasPrefix(aesgcmAAD(header, testScope), header) {
		t.Errorf("the associated data does not carry the header")
	}
}

func TestAESGCMSealerRefusesATamperedValue(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, testScope, sealerPlaintext)
	header := 2 + len("k1")
	for name, i := range map[string]int{
		"version":       0,
		"key id length": 1,
		"key id":        2,
		"nonce":         header,
		"ciphertext":    header + aesgcmNonceSize,
		"tag":           len(sealed) - 1,
	} {
		tampered := bytes.Clone(sealed)
		tampered[i] ^= 0x01
		_, err := s.Open(context.Background(), testScope, tampered)
		assertUnsealable(t, name, err, tampered, key)
	}
}

func TestAESGCMSealerOpensUnderTheKeyTheValueNames(t *testing.T) {
	old, current := testKey(1), testKey(2)
	before := newTestSealer(t, map[string][]byte{"old": old}, "old")
	sealed := seal(t, before, testScope, sealerPlaintext)

	after := newTestSealer(t, map[string][]byte{"old": old, "new": current}, "new")
	got, err := after.Open(context.Background(), testScope, sealed)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != sealerPlaintext {
		t.Errorf("Open = %q, want %q", got, sealerPlaintext)
	}
	resealed := seal(t, after, testScope, sealerPlaintext)
	if got := string(resealed[2 : 2+int(resealed[1])]); got != "new" {
		t.Errorf("sealed under %q, want the active key %q", got, "new")
	}
	if _, err := before.Open(context.Background(), testScope, resealed); !errors.Is(err, ErrUnsealable) {
		t.Errorf("a keyring without the new key opened its value: err = %v", err)
	}
}

func TestAESGCMSealerRefusesAKeyItDoesNotHold(t *testing.T) {
	other := newTestSealer(t, map[string][]byte{"other": testKey(2)}, "other")
	sealed := seal(t, other, testScope, sealerPlaintext)
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	_, err := s.Open(context.Background(), testScope, sealed)
	assertUnsealable(t, "unknown key", err, sealed, key, testKey(2))
	if strings.Contains(err.Error(), "other") {
		t.Errorf("error %q quotes the key id the value names", err)
	}
}

func TestAESGCMSealerRefusesEveryTruncation(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, testScope, sealerPlaintext)
	for n := range len(sealed) {
		truncated := sealed[:n]
		_, err := s.Open(context.Background(), testScope, truncated)
		assertUnsealable(t, fmt.Sprintf("truncated to %d bytes", n), err, truncated, key)
		// Shorter than a header, nonce and tag, it is refused before decryption.
		if n < 2+len("k1")+aesgcmNonceSize+aesgcmTagSize && err != nil && !strings.Contains(err.Error(), "truncated") {
			t.Errorf("truncated to %d bytes: error %q does not say the value is truncated", n, err)
		}
	}
	// A length byte claiming more key id than the value holds.
	_, err := s.Open(context.Background(), testScope, []byte{aesgcmVersion, 200, 'k'})
	assertUnsealable(t, "overlong key id", err, nil, key)
}

func TestAESGCMSealerRefusesAnUnknownVersion(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, testScope, sealerPlaintext)
	sealed[0] = aesgcmVersion + 1
	_, err := s.Open(context.Background(), testScope, sealed)
	assertUnsealable(t, "version", err, sealed, key)
}

func TestNewAESGCMSealerValidatesItsKeyring(t *testing.T) {
	short := bytes.Repeat([]byte{'s'}, 16)
	for name, c := range map[string]struct {
		keyring map[string][]byte
		active  string
	}{
		"no keyring":        {nil, "k1"},
		"an empty keyring":  {map[string][]byte{}, "k1"},
		"an empty key id":   {map[string][]byte{"": testKey(1)}, ""},
		"a long key id":     {map[string][]byte{strings.Repeat("k", 256): testKey(1)}, strings.Repeat("k", 256)},
		"a short key":       {map[string][]byte{"k1": short}, "k1"},
		"a long key":        {map[string][]byte{"k1": append(testKey(1), 1)}, "k1"},
		"no active key":     {map[string][]byte{"k1": testKey(1)}, "k2"},
		"a blank active id": {map[string][]byte{"k1": testKey(1)}, ""},
	} {
		_, err := NewAESGCMSealer(c.keyring, c.active)
		if !errors.Is(err, ErrInvalidKeyring) {
			t.Errorf("%s: err = %v, want ErrInvalidKeyring", name, err)
			continue
		}
		assertLeaksNothing(t, name, err.Error(), nil, short, testKey(1))
	}
	if _, err := NewAESGCMSealer(map[string][]byte{strings.Repeat("k", 255): testKey(1)}, strings.Repeat("k", 255)); err != nil {
		t.Errorf("a 255-byte key id: %v", err)
	}
}

func TestNewAESGCMSealerKeepsItsOwnKeyring(t *testing.T) {
	keyring := map[string][]byte{"k1": testKey(1)}
	s := newTestSealer(t, keyring, "k1")
	sealed := seal(t, s, testScope, sealerPlaintext)

	keyring["k1"][0] ^= 0xff
	keyring["k2"] = testKey(2)
	delete(keyring, "k1")

	if _, err := s.Open(context.Background(), testScope, sealed); err != nil {
		t.Fatalf("Open after the caller changed its keyring: %v", err)
	}
	fresh := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	if _, err := fresh.Open(context.Background(), testScope, seal(t, s, testScope, sealerPlaintext)); err != nil {
		t.Fatalf("a value sealed after the caller changed its keyring: %v", err)
	}
}

// narrowBlock is a cipher.Block whose blocks are not 128 bits wide.
type narrowBlock struct{ cipher.Block }

func (narrowBlock) BlockSize() int { return 8 }

func TestNewKeyAEADRefusesWhatItCannotUse(t *testing.T) {
	for name, c := range map[string]struct {
		key      []byte
		newBlock func([]byte) (cipher.Block, error)
	}{
		"a key of no AES size":         {[]byte("short"), aesBlock},
		"an AES-128 key":               {bytes.Repeat([]byte{1}, 16), aesBlock},
		"a block that is not 128 bits": {testKey(1), func([]byte) (cipher.Block, error) { return narrowBlock{}, nil }},
	} {
		if aead, err := newKeyAEAD(c.key, c.newBlock); err == nil || aead != nil {
			t.Errorf("%s: newKeyAEAD = %v, %v; want an error", name, aead, err)
		}
	}
}

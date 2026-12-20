package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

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

func seal(t *testing.T, s Sealer, runID, plaintext string) []byte {
	t.Helper()
	sealed, err := s.Seal(context.Background(), runID, []byte(plaintext))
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
		got, err := s.Open(context.Background(), "run_1", seal(t, s, "run_1", plaintext))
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
	a, b := seal(t, s, "run_1", sealerPlaintext), seal(t, s, "run_1", sealerPlaintext)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one value are equal")
	}
	if bytes.Contains(a, []byte(sealerPlaintext)) {
		t.Fatal("the sealed value carries the plaintext")
	}
}

func TestAESGCMSealerLaysOutVersionKeyIDAndNonce(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"key-2026": testKey(1)}, "key-2026")
	sealed := seal(t, s, "run_1", sealerPlaintext)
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

func TestAESGCMSealerRefusesAValueSealedForAnotherRun(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, "run_1", sealerPlaintext)
	_, err := s.Open(context.Background(), "run_2", sealed)
	assertUnsealable(t, "another run", err, sealed, key)
}

func TestAESGCMSealerRefusesATamperedValue(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, "run_1", sealerPlaintext)
	header := 2 + len("k1")
	for name, i := range map[string]int{
		"version":    0,
		"nonce":      header,
		"ciphertext": header + aesgcmNonceSize,
		"tag":        len(sealed) - 1,
	} {
		tampered := bytes.Clone(sealed)
		tampered[i] ^= 0x01
		_, err := s.Open(context.Background(), "run_1", tampered)
		assertUnsealable(t, name, err, tampered, key)
	}
}

func TestAESGCMSealerOpensUnderTheKeyTheValueNames(t *testing.T) {
	old, current := testKey(1), testKey(2)
	before := newTestSealer(t, map[string][]byte{"old": old}, "old")
	sealed := seal(t, before, "run_1", sealerPlaintext)

	after := newTestSealer(t, map[string][]byte{"old": old, "new": current}, "new")
	got, err := after.Open(context.Background(), "run_1", sealed)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != sealerPlaintext {
		t.Errorf("Open = %q, want %q", got, sealerPlaintext)
	}
	resealed := seal(t, after, "run_1", sealerPlaintext)
	if got := string(resealed[2 : 2+int(resealed[1])]); got != "new" {
		t.Errorf("sealed under %q, want the active key %q", got, "new")
	}
	if _, err := before.Open(context.Background(), "run_1", resealed); !errors.Is(err, ErrUnsealable) {
		t.Errorf("a keyring without the new key opened its value: err = %v", err)
	}
}

func TestAESGCMSealerRefusesAKeyItDoesNotHold(t *testing.T) {
	other := newTestSealer(t, map[string][]byte{"other": testKey(2)}, "other")
	sealed := seal(t, other, "run_1", sealerPlaintext)
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	_, err := s.Open(context.Background(), "run_1", sealed)
	assertUnsealable(t, "unknown key", err, sealed, key, testKey(2))
	if strings.Contains(err.Error(), "other") {
		t.Errorf("error %q quotes the key id the value names", err)
	}
}

func TestAESGCMSealerRefusesEveryTruncation(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, "run_1", sealerPlaintext)
	for n := range len(sealed) {
		truncated := sealed[:n]
		_, err := s.Open(context.Background(), "run_1", truncated)
		assertUnsealable(t, fmt.Sprintf("truncated to %d bytes", n), err, truncated, key)
	}
	// A length byte claiming more key id than the value holds.
	_, err := s.Open(context.Background(), "run_1", []byte{aesgcmVersion, 200, 'k'})
	assertUnsealable(t, "overlong key id", err, nil, key)
}

func TestAESGCMSealerRefusesAnUnknownVersion(t *testing.T) {
	key := testKey(1)
	s := newTestSealer(t, map[string][]byte{"k1": key}, "k1")
	sealed := seal(t, s, "run_1", sealerPlaintext)
	sealed[0] = aesgcmVersion + 1
	_, err := s.Open(context.Background(), "run_1", sealed)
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
	sealed := seal(t, s, "run_1", sealerPlaintext)

	keyring["k1"][0] ^= 0xff
	keyring["k2"] = testKey(2)
	delete(keyring, "k1")

	if _, err := s.Open(context.Background(), "run_1", sealed); err != nil {
		t.Fatalf("Open after the caller changed its keyring: %v", err)
	}
	fresh := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	if _, err := fresh.Open(context.Background(), "run_1", seal(t, s, "run_1", sealerPlaintext)); err != nil {
		t.Fatalf("a value sealed after the caller changed its keyring: %v", err)
	}
}

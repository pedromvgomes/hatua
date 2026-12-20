package runner

import (
	"errors"
	"testing"
)

func TestWithSealerRefusesNil(t *testing.T) {
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithSealer(nil)); err != ErrNilSealer {
		t.Fatalf("err = %v, want ErrNilSealer", err)
	}
}

func TestWithSealerRefusesATypedNil(t *testing.T) {
	var s *AESGCMSealer
	if _, err := NewRunner(NewRegistry(), nil, NewMemoryStore(), WithSealer(s)); !errors.Is(err, ErrNilSealer) {
		t.Fatalf("err = %v, want ErrNilSealer", err)
	}
}

func TestWithSealerGivesTheEngineItsSealer(t *testing.T) {
	s := newTestSealer(t, map[string][]byte{"k1": testKey(1)}, "k1")
	if e := engineWith(t, WithSealer(s)); e.sealer != Sealer(s) {
		t.Fatalf("engine sealer = %v, want the one WithSealer gave", e.sealer)
	}
	if e := engineWith(t); e.sealer != nil {
		t.Fatalf("engine sealer = %v without WithSealer, want nil", e.sealer)
	}
}

func TestWithSealerAcceptsAStructValue(t *testing.T) {
	if e := engineWith(t, WithSealer(emptySealer{})); e.sealer != Sealer(emptySealer{}) {
		t.Fatalf("engine sealer = %v, want the struct value WithSealer gave", e.sealer)
	}
}

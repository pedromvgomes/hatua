package runner

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	hatua "hatua.dev/go"
)

// MemoryStore is a Store that keeps every run in memory, so a run lives as long
// as the process does. It suits tests and a Host that runs one process; a
// Store shared by several workers is a Host's own implementation.
//
// A single mutex guards every run, so each Commit is atomic and a Session's
// validity is judged at the instant of the call it guards.
type MemoryStore struct {
	now func() time.Time

	mu   sync.Mutex
	runs map[string]*memoryRun
}

var _ Store = (*MemoryStore)(nil)

// MemoryStoreOption configures a MemoryStore.
type MemoryStoreOption func(*MemoryStore)

// WithMemoryStoreClock makes the store read now from clock, which decides when
// a Session's ttl has passed. A nil clock leaves time.Now in place.
func WithMemoryStoreClock(clock func() time.Time) MemoryStoreOption {
	return func(s *MemoryStore) {
		if clock != nil {
			s.now = clock
		}
	}
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore(opts ...MemoryStoreOption) *MemoryStore {
	s := &MemoryStore{now: time.Now, runs: map[string]*memoryRun{}}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// memoryRun is everything stored for one run.
type memoryRun struct {
	state       *RunState
	journal     []JournalEntry
	checkpoints map[Path][]byte
	// holder is the Session that owns the run's execution, nil when none does.
	// A holder that has expired still sits here until a new Session replaces it.
	holder *memorySession
}

// StartSession implements Store.
func (s *MemoryStore) StartSession(ctx context.Context, runID string, ttl time.Duration) (Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("runner: session ttl must be greater than zero, got %s", ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[runID]
	if run == nil {
		run = &memoryRun{checkpoints: map[Path][]byte{}}
		s.runs[runID] = run
	}
	now := s.now()
	if run.holder != nil && run.holder.live(now) {
		return nil, fmt.Errorf("%w: run %q", ErrSessionHeld, runID)
	}
	session := &memorySession{store: s, runID: runID, run: run, ttl: ttl, expiresAt: now.Add(ttl)}
	run.holder = session
	return session, nil
}

// memorySession is a Session on a MemoryStore. Its fields are guarded by the
// store's mutex.
type memorySession struct {
	store     *MemoryStore
	runID     string
	run       *memoryRun
	ttl       time.Duration
	expiresAt time.Time
	closed    bool
}

// live reports whether the session still holds its run at now. A session that
// another has replaced as holder is never live, even if its ttl has not run
// out.
func (m *memorySession) live(now time.Time) bool {
	return !m.closed && m.run.holder == m && now.Before(m.expiresAt)
}

// guard is the check every method but Close opens with: the context's error,
// then a *SessionLostError. The caller holds the store's mutex.
func (m *memorySession) guard(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !m.live(m.store.now()) {
		return &SessionLostError{RunID: m.runID}
	}
	return nil
}

// Load implements Session.
func (m *memorySession) Load(ctx context.Context) (RunState, error) {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return RunState{}, err
	}
	if m.run.state == nil {
		return RunState{}, ErrNoRunState
	}
	return m.run.state.clone(), nil
}

// Commit implements Session. Every check runs before anything is written, so a
// refused Commit leaves the Run State, the journal and the Checkpoints as they
// were.
func (m *memorySession) Commit(ctx context.Context, expectedVersion int64, state RunState, entries []JournalEntry) error {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return err
	}
	if state.Version != expectedVersion+1 {
		return fmt.Errorf("runner: commit of run %q: state version %d is not expected version %d plus one",
			m.runID, state.Version, expectedVersion)
	}
	stored := NoRunStateVersion
	if m.run.state != nil {
		stored = m.run.state.Version
	}
	if stored != expectedVersion {
		return fmt.Errorf("%w: run %q is at version %d, commit expected %d",
			ErrVersionConflict, m.runID, stored, expectedVersion)
	}

	cloned := state.clone()
	m.run.state = &cloned
	for _, entry := range entries {
		m.run.journal = append(m.run.journal, entry.clone())
		if entry.Status == hatua.StepSucceeded {
			delete(m.run.checkpoints, entry.Path)
		}
	}
	return nil
}

// SaveCheckpoint implements Session.
func (m *memorySession) SaveCheckpoint(ctx context.Context, path Path, data []byte) error {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return err
	}
	m.run.checkpoints[path] = slices.Clone(data)
	return nil
}

// LoadCheckpoint implements Session.
func (m *memorySession) LoadCheckpoint(ctx context.Context, path Path) ([]byte, bool, error) {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return nil, false, err
	}
	data, found := m.run.checkpoints[path]
	if !found {
		return nil, false, nil
	}
	return slices.Clone(data), true, nil
}

// Renew implements Session.
func (m *memorySession) Renew(ctx context.Context) error {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return err
	}
	m.expiresAt = m.store.now().Add(m.ttl)
	return nil
}

// Close implements Session. Closing a session another has replaced leaves the
// replacement's hold alone.
func (m *memorySession) Close(context.Context) error {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	m.closed = true
	if m.run.holder == m {
		m.run.holder = nil
	}
	return nil
}

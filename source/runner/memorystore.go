package runner

import (
	"container/list"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	hatua "hatua.dev/go"
)

// MemoryStore is a Store that keeps every run in memory, so a run lives as long
// as the process does. A Store shared by several workers is a Host's own
// implementation.
//
// It keeps every run it stores — its Run State, its whole journal and its
// Checkpoints — until Forget removes it, so it is meant for tests and for a
// short-lived Host that runs one process; a Host that runs for long calls
// Forget on each run it is done with. A run's data is created by its first
// Commit or SaveCheckpoint, so a Session that writes nothing — a Resume of a
// run the store does not know, for one — leaves nothing behind once it ends.
//
// A single mutex guards every run, so each Commit is atomic and a Session's
// validity is judged at the instant of the call it guards. Due walks only the
// runs whose Schedule is queued or running, oldest change first, and stops at
// limit: a poll costs O(limit + h) for h due runs a live Session holds,
// however many finished or parked runs the store keeps.
type MemoryStore struct {
	now func() time.Time

	mu   sync.Mutex
	runs map[string]*memoryRun
	// holders is the Session that owns each run's execution, by run id. A
	// holder that has expired still sits here until a new Session replaces it
	// or Forget removes it; a closed one is removed as it closes.
	holders map[string]*memorySession
	// due holds the id of every stored run whose Schedule is ScheduleQueued or
	// ScheduleRunning, and of no other, in the order of their latest Schedule
	// change, oldest at the front. A Commit that changes a run's Schedule
	// removes its element and appends a new one when the Schedule it moves to
	// is due, so the list stays in order without a sort; Forget removes it.
	// Each such run's memoryRun.due is its element.
	due *list.List
	// dueVisits counts the elements of due that Due has examined.
	dueVisits int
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
	s := &MemoryStore{now: time.Now, runs: map[string]*memoryRun{}, holders: map[string]*memorySession{}, due: list.New()}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// memoryRun is everything stored for one run.
type memoryRun struct {
	state    *RunState
	schedule Schedule
	// due is the run's element in MemoryStore.due, nil while its Schedule is
	// not due.
	due         *list.Element
	journal     []JournalEntry
	checkpoints map[Path][]byte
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
	now := s.now()
	if holder := s.holders[runID]; holder != nil && holder.live(now) {
		return nil, fmt.Errorf("%w: run %q", ErrSessionHeld, runID)
	}
	session := &memorySession{store: s, runID: runID, ttl: ttl, expiresAt: now.Add(ttl)}
	s.holders[runID] = session
	return session, nil
}

// Lookup implements Store.
func (s *MemoryStore) Lookup(ctx context.Context, runID string) (Schedule, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[runID]
	if run == nil || run.state == nil {
		return "", false, nil
	}
	return run.schedule, true, nil
}

// Forget removes everything stored for runID: its Run State, its journal and
// its Checkpoints. It refuses with ErrSessionHeld while a live Session holds
// the run; a Session that has lapsed is lost for good, as a takeover would
// leave it. Forgetting a run the store does not know does nothing.
func (s *MemoryStore) Forget(runID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if holder := s.holders[runID]; holder != nil {
		if holder.live(s.now()) {
			return fmt.Errorf("%w: run %q", ErrSessionHeld, runID)
		}
		delete(s.holders, runID)
	}
	if run := s.runs[runID]; run != nil && run.due != nil {
		s.due.Remove(run.due)
	}
	delete(s.runs, runID)
	return nil
}

// Due implements Store.
func (s *MemoryStore) Due(ctx context.Context, _ time.Time, limit int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var due []string
	for e := s.due.Front(); e != nil && len(due) < limit; e = e.Next() {
		s.dueVisits++
		id := e.Value.(string)
		if holder := s.holders[id]; holder != nil && holder.live(now) {
			continue
		}
		due = append(due, id)
	}
	return due, nil
}

// run is the data stored for runID, created when create is set and there is
// none; nil when there is none and create is not set. The caller holds the
// store's mutex.
func (s *MemoryStore) run(runID string, create bool) *memoryRun {
	run := s.runs[runID]
	if run == nil && create {
		run = &memoryRun{checkpoints: map[Path][]byte{}}
		s.runs[runID] = run
	}
	return run
}

// memorySession is a Session on a MemoryStore. Its fields are guarded by the
// store's mutex.
type memorySession struct {
	store     *MemoryStore
	runID     string
	ttl       time.Duration
	expiresAt time.Time
	closed    bool
}

// live reports whether the session still holds its run at now. A session that
// another has replaced as holder, or whose run was forgotten, is never live,
// even if its ttl has not run out.
func (m *memorySession) live(now time.Time) bool {
	return !m.closed && m.store.holders[m.runID] == m && now.Before(m.expiresAt)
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
func (m *memorySession) Load(ctx context.Context) (RunState, Schedule, error) {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return RunState{}, "", err
	}
	run := m.store.run(m.runID, false)
	if run == nil || run.state == nil {
		return RunState{}, "", ErrNoRunState
	}
	return run.state.clone(), run.schedule, nil
}

// Commit implements Session. Every check runs before anything is written, so a
// refused Commit leaves the Run State, the journal and the Checkpoints as they
// were, and creates nothing for a run that had nothing stored.
func (m *memorySession) Commit(ctx context.Context, expectedVersion int64, state RunState, change Change, entries []JournalEntry) error {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return err
	}
	if state.RunID != m.runID {
		return fmt.Errorf("runner: commit of run %q: state names run %q", m.runID, state.RunID)
	}
	if state.Version != expectedVersion+1 {
		return fmt.Errorf("runner: commit of run %q: state version %d is not expected version %d plus one",
			m.runID, state.Version, expectedVersion)
	}
	if !change.Schedule.valid() {
		return fmt.Errorf("runner: commit of run %q: unknown schedule %q", m.runID, change.Schedule)
	}
	stored := NoRunStateVersion
	if run := m.store.run(m.runID, false); run != nil && run.state != nil {
		stored = run.state.Version
	}
	if stored != expectedVersion {
		return fmt.Errorf("%w: run %q is at version %d, commit expected %d",
			ErrVersionConflict, m.runID, stored, expectedVersion)
	}

	run := m.store.run(m.runID, true)
	cloned := state.clone()
	run.state = &cloned
	if run.schedule != change.Schedule {
		run.schedule = change.Schedule
		if run.due != nil {
			m.store.due.Remove(run.due)
			run.due = nil
		}
		if run.schedule == ScheduleQueued || run.schedule == ScheduleRunning {
			run.due = m.store.due.PushBack(m.runID)
		}
	}
	for _, entry := range entries {
		run.journal = append(run.journal, entry.clone())
		if entry.Status == hatua.StepSucceeded {
			delete(run.checkpoints, entry.Path)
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
	m.store.run(m.runID, true).checkpoints[path] = slices.Clone(data)
	return nil
}

// LoadCheckpoint implements Session.
func (m *memorySession) LoadCheckpoint(ctx context.Context, path Path) ([]byte, bool, error) {
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	if err := m.guard(ctx); err != nil {
		return nil, false, err
	}
	run := m.store.run(m.runID, false)
	if run == nil {
		return nil, false, nil
	}
	data, found := run.checkpoints[path]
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
	if m.store.holders[m.runID] == m {
		delete(m.store.holders, m.runID)
	}
	return nil
}

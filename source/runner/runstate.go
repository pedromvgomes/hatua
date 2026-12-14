package runner

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"time"

	hatua "hatua.dev/go"
)

// NoRunStateVersion is the expectedVersion a Commit passes when no Run State
// exists yet for the run: the commit that creates it, at Version 0.
const NoRunStateVersion int64 = -1

// Path names one position in a run, the key a step's committed output, its
// decisions, its Checkpoint and its journal entries are stored under.
//
// A Step id is unique only on its Board, and a loop's body and a Block run
// again and again, so a position is the path of Steps leading to it from the
// root Board: one segment per Step, joined by ".". A segment is the Step's
// hatua.StepKey — its id on the root Board, `<block>/<id>` on a Block's — and
// a Step inside a loop's body carries the pass it ran in on the loop's
// segment, as `#<n>` counted from 0:
//
//	fetch                        a Step on the root Board
//	orders#2.lookup              lookup in the third pass of orders
//	enrich.enrich_block/fetch    fetch in the Block the call enrich ran
//
// The Steps of a Block are children of the call that ran them, so each call
// site, and each pass around one, has paths of its own. Every id is an
// identifier, which holds none of "." "/" "#", so a Path never names two
// positions.
type Path string

// child is the path of the Step id on board, run beneath p. The root Board's
// Steps are children of the empty Path.
func (p Path) child(board hatua.BoardID, id string) Path {
	segment := Path(hatua.StepKey(board, id))
	if p == "" {
		return segment
	}
	return p + "." + segment
}

// pass is p, the path of a loop, in its pass n, counted from 0: the path its
// body's Steps are children of during that pass.
func (p Path) pass(n int) Path {
	return p + "#" + Path(strconv.Itoa(n))
}

// parent is the Path p was made beneath by child or pass: p without its last
// "." segment or "#" pass, and the empty Path for a Step on the root Board.
func (p Path) parent() Path {
	// LastIndexAny is -1 for a Path with no separator, whose parent is "".
	return p[:max(strings.LastIndexAny(string(p), ".#"), 0)]
}

// key is the hatua.StepKey of the Step at p: its last "." segment, which
// carries no pass.
func (p Path) key() string {
	return string(p[strings.LastIndex(string(p), ".")+1:])
}

// RunState is what the engine persists of one run through a Session, so a
// worker that did not start the run can carry it on: everything a re-walk of
// the definition from the root needs to skip what has succeeded and reach
// what has not, as of the last Commit.
//
// It holds decisions, not only results. A host function may be impure, so
// what a run decided — the instant it runs at, the Branch a fork took, the
// list a `core.for_each` resolved, how many passes a `core.repeat` has run
// and whether its `until` has held, what a `core.try` caught — is read back
// as stored, never computed again.
//
// A Store treats a Run State as opaque beyond its Version: it keeps and
// returns it whole. Every field round-trips through encoding/json, every
// number in a value being a float64, so a Store that serialises one encodes
// it with encoding/json. Keys of the maps keyed by Path are the Paths of the
// Steps they describe.
type RunState struct {
	// Version counts the Commits that wrote this Run State: 0 for the one
	// that created it, then one more for each. It is the compare-and-set
	// token of Session.Commit.
	Version int64 `json:"version"`

	// RunID names the run, as RunInput.RunID did.
	RunID string `json:"run_id"`
	// WorkflowID and WorkflowVersion name the Workflow Definition the run
	// executes. A resume against any other is refused with a
	// *VersionMismatchError.
	WorkflowID      string `json:"workflow_id"`
	WorkflowVersion int    `json:"workflow_version"`
	// Status is empty while the run is unfinished, and how it finished once
	// it has. A finished run is never resumed.
	Status Status `json:"status,omitempty"`
	// Outcome is the entries of the `core.end` that finished the run, keyed by
	// their keys. It is empty while the run is unfinished, and for a run that
	// ended by running out of Steps or at a `core.end` declaring no entries.
	Outcome map[string]any `json:"outcome,omitempty"`

	// Trigger and Payload are the Trigger that fired and what it delivered.
	Trigger string         `json:"trigger"`
	Payload map[string]any `json:"payload,omitempty"`
	// Run is the Host's Run Context.
	Run map[string]any `json:"run,omitempty"`
	// Now is the instant dt.now() reads throughout the run, fixed when it
	// started and kept across every resume.
	Now time.Time `json:"now"`

	// Vars is the root Board's variables, as the last succeeded Step left
	// them.
	Vars map[string]any `json:"vars,omitempty"`
	// Outputs is the output each committed Step recorded under
	// `steps.<id>`, by Path. A Step with an entry here has succeeded and is
	// skipped by a re-walk, its output replayed into the Scope; a Step that
	// succeeded recording no output has an entry holding nil.
	Outputs map[Path]map[string]any `json:"outputs,omitempty"`
	// Forks is the index of the Branch each committed condition `core.fork`
	// took, by Path, -1 when no Branch held.
	Forks map[Path]int `json:"forks,omitempty"`
	// Loops is the progress of each `core.repeat` and `core.for_each` the
	// run is inside, by Path.
	Loops map[Path]LoopState `json:"loops,omitempty"`
	// Tries is the handling state of each `core.try` the run is inside, by
	// Path.
	Tries map[Path]TryState `json:"tries,omitempty"`
	// Frames is each Block call in progress, by the call's Path.
	Frames map[Path]Frame `json:"frames,omitempty"`
	// Attempts is the number of attempts started at each Path, across
	// retries and resumes; the next attempt there is numbered one more.
	Attempts map[Path]int `json:"attempts,omitempty"`
	// JournalSeq is the Seq of the last journal entry a Commit appended, 0
	// before the first. The next entry is numbered one more.
	JournalSeq int64 `json:"journal_seq"`
}

// LoopState is how far one entry into a `core.repeat` or `core.for_each` has
// run.
type LoopState struct {
	// Next is the pass the loop runs next, counted from 0: the number of
	// passes this entry into the loop has completed. A `core.repeat` holds it
	// against its ceiling, so a resume never resets the ceiling.
	Next int `json:"next"`
	// Items is the list a `core.for_each` resolved on entry, iterated as
	// stored and never resolved again. A `core.repeat` has none.
	Items []any `json:"items,omitempty"`
	// Done reports that a `core.repeat`'s `until` held after its last pass,
	// Next counting that pass. A resumed repeat that is Done completes
	// without running its body or evaluating `until` again: an `until`
	// calling an impure function may not hold the second time, and the pass
	// it would add runs its body's Steps once more. A `core.for_each` is
	// never Done.
	Done bool `json:"done,omitempty"`
}

// TryState is how far one `core.try` has run.
type TryState struct {
	// Handling reports that the try's body failed its last attempt and its
	// handler has started. A resumed try that is handling runs its handler
	// and never its body again.
	Handling bool `json:"handling,omitempty"`
	// Error is the failure the handler reads as `steps.<id>.error`, set once
	// Handling is.
	Error map[string]any `json:"error,omitempty"`
}

// Frame is one Block call in progress: what its Scope holds beyond the Run
// Context, which the Block shares with the run.
type Frame struct {
	// Block is the id of the Block the call runs.
	Block string `json:"block"`
	// Params is the call's `with:` map, resolved and typed by the Block's
	// params as the call started.
	Params map[string]any `json:"params,omitempty"`
	// Vars is the Block's variables, as the last succeeded Step in the call
	// left them.
	Vars map[string]any `json:"vars,omitempty"`
}

// JournalEntry is one Step's ending, appended to a run's journal by the
// Commit that records it. The journal is append-only and holds failures as
// well as successes, so a Step that failed has an entry and a Step that was
// interrupted has none.
type JournalEntry struct {
	// Seq orders the run's journal: 1 for its first entry, then one more for
	// each, across every resume.
	Seq int64 `json:"seq"`
	// Path is the position the Step ran at, StepID its id on its Board and
	// Use its verb.
	Path   Path   `json:"path"`
	StepID string `json:"step_id"`
	Use    string `json:"use"`
	// Status is hatua.StepSucceeded or hatua.StepFailed.
	Status hatua.StepStatus `json:"status"`
	// Output is what the Step recorded under `steps.<id>`, nil for a Step
	// that failed or records none.
	Output map[string]any `json:"output,omitempty"`
	// StartedAt and FinishedAt read the engine's clock, never RunInput.Now.
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// clone is a deep copy of s, sharing no map or slice with it.
func (s RunState) clone() RunState {
	out := s
	out.Outcome = copyMap(s.Outcome)
	out.Payload = copyMap(s.Payload)
	out.Run = copyMap(s.Run)
	out.Vars = copyMap(s.Vars)
	if s.Outputs != nil {
		out.Outputs = make(map[Path]map[string]any, len(s.Outputs))
		for path, output := range s.Outputs {
			out.Outputs[path] = copyMap(output)
		}
	}
	out.Forks = maps.Clone(s.Forks)
	out.Attempts = maps.Clone(s.Attempts)
	if s.Loops != nil {
		out.Loops = make(map[Path]LoopState, len(s.Loops))
		for path, loop := range s.Loops {
			if loop.Items != nil {
				loop.Items = copyValue(loop.Items).([]any)
			}
			out.Loops[path] = loop
		}
	}
	if s.Tries != nil {
		out.Tries = make(map[Path]TryState, len(s.Tries))
		for path, try := range s.Tries {
			try.Error = copyMap(try.Error)
			out.Tries[path] = try
		}
	}
	if s.Frames != nil {
		out.Frames = make(map[Path]Frame, len(s.Frames))
		for path, frame := range s.Frames {
			frame.Params = copyMap(frame.Params)
			frame.Vars = copyMap(frame.Vars)
			out.Frames[path] = frame
		}
	}
	return out
}

// clone is a deep copy of e, sharing no map or slice with it.
func (e JournalEntry) clone() JournalEntry {
	e.Output = copyMap(e.Output)
	return e
}

// within reports whether p is strictly beneath root: the Path of a Step run
// inside the Step at root, at any depth, or in any pass of it.
func (p Path) within(root Path) bool {
	return strings.HasPrefix(string(p), string(root)+".") || strings.HasPrefix(string(p), string(root)+"#")
}

// persister keeps one run's Run State as the walk of its definition proceeds,
// and commits it through the run's Session at each commit point. Every
// position the walk reaches is addressed by its Path, and what a re-walk needs
// to skip or resume it — the output it committed, the decision it made — sits
// in the Run State under that Path.
//
// The commit points are: a Step's success, which a leaf commits at once and a
// container or Block call once its children have finished; a loop's pass
// boundary, committing how many passes have run; and the start of each
// attempt of a Host Step, committing its attempt number. The last of these
// means every decision the walk made on the way to a Handler — a fork's
// Branch, a `for_each` list, a Block call's params, a try's handling — is
// durable before the Handler can cause anything, and that a resumed Step is
// numbered one attempt higher than the one that was interrupted.
//
// A Step's failure is entered in the journal and committed with the next
// commit. A Step stopped by a cancelled run or the run's own lost Session is
// entered nowhere: it was interrupted, not failed.
//
// Variables are not tracked as they are written: every commit reads the live
// variables of the root Board and of each Block call in progress. A failed
// `core.try` attempt's writes therefore stay in the variables of an
// uninterrupted run, and a resume reads them as the last commit left them.
//
// A persister with no Session keeps the Run State in memory and commits
// nothing, so attempt numbers count the same with or without a Store. It keeps
// no journal and never reads the clock, so a run without a Store reads the
// clock exactly as its record does. Nor does it snapshot variables or copy
// anything: a run without a Store never revisits a Path whose output, list or
// params it would read back, so it keeps no outputs, no `core.for_each` lists
// and no Block call params at all. A nil *persister keeps nothing.
//
// Each Path an entry is made at is indexed under its parent's, so pruning
// what lies beneath a Path visits only that Path's descendants, never the
// entries of the rest of the run.
//
// The walk is sequential, so one goroutine uses a persister; only lose, and
// ownsLoss reading what never changes, are also called from the Session's
// keepalive and from a Handler's Checkpoint calls.
type persister struct {
	runID     string
	clock     func() time.Time
	session   Session
	resources *Resources
	// ttl is the Session's ttl, which bounds each Commit.
	ttl time.Duration
	// cancel ends the run's context, with a runLoss as its cause when the
	// Session is lost.
	cancel context.CancelCauseFunc
	// owner marks every runLoss, failError and stopError this run raises,
	// telling its own lost Session, `core.fail` and `core.stop` from another
	// run's.
	owner *runOwner

	state RunState
	// pending is the journal entries the next commit appends, in order.
	pending []JournalEntry
	// started is when the Step running at each Path started.
	started map[Path]time.Time
	// rootVars is the root Board's live variables, and frameVars each Block
	// call's in progress, by the call's Path; every commit reads them.
	rootVars  *variables
	frameVars map[Path]*variables
	// snapped is the number of writes each live variables had taken when its
	// snapshot now in the Run State was made. A commit copies only the
	// variables written since, so the frames of Block calls the walk is not
	// inside cost nothing per commit.
	snapped map[*variables]uint64
	// bodies is the Path of each `core.try` whose body is running, outermost
	// first. Only a try's retry runs a Path again, so the attempt numbers
	// beneath one stay until its body is done with.
	bodies []Path
	// children indexes every Path the Run State holds an entry at, or holds
	// one beneath, under its parent Path, the root Board's Steps under "".
	// prune walks it from the Path it prunes, so its work is the size of what
	// lies beneath that Path. A Path may stay indexed after its own entries
	// are gone; it leaves the index when an ancestor is pruned.
	children map[Path]map[Path]struct{}
}

// newPersister starts the Run State of the run of def fired as in, at the
// instant now, reading the root Board's variables from scope. It holds no
// Session until the run is given one, and its Run State is not yet created:
// its first commit creates it, at Version 0.
func newPersister(e *Engine, def hatua.Definition, in RunInput, now time.Time, scope *Scope, cancel context.CancelCauseFunc) *persister {
	return &persister{
		runID:     in.RunID,
		clock:     e.clock,
		ttl:       e.sessionTTL,
		resources: e.resources,
		cancel:    cancel,
		owner:     &runOwner{runID: in.RunID},
		state: RunState{
			Version:         NoRunStateVersion,
			RunID:           in.RunID,
			WorkflowID:      def.ID,
			WorkflowVersion: def.Version,
			Trigger:         in.Trigger,
			Payload:         copyMap(normalizeMap(in.Payload)),
			Run:             copyMap(normalizeMap(in.Run)),
			Now:             now,
		},
		started:   map[Path]time.Time{},
		rootVars:  scope.vars,
		frameVars: map[Path]*variables{},
		children:  map[Path]map[Path]struct{}{},
	}
}

// resumedPersister carries on the Run State state, loaded through session,
// reading the root Board's variables from scope. Its commits continue from
// state's Version and its journal from state's JournalSeq, and it indexes
// every Path state holds an entry at.
func resumedPersister(e *Engine, state RunState, session Session, scope *Scope, cancel context.CancelCauseFunc) *persister {
	p := &persister{
		runID:     state.RunID,
		clock:     e.clock,
		session:   session,
		ttl:       e.sessionTTL,
		resources: e.resources,
		cancel:    cancel,
		owner:     &runOwner{runID: state.RunID},
		state:     state,
		started:   map[Path]time.Time{},
		rootVars:  scope.vars,
		frameVars: map[Path]*variables{},
		children:  map[Path]map[Path]struct{}{},
	}
	for path := range state.Outputs {
		p.track(path)
	}
	for path := range state.Forks {
		p.track(path)
	}
	for path := range state.Loops {
		p.track(path)
	}
	for path := range state.Tries {
		p.track(path)
	}
	for path := range state.Frames {
		p.track(path)
	}
	for path := range state.Attempts {
		p.track(path)
	}
	return p
}

// committedOutput is the output the Step at path committed, and whether it
// has committed: a re-walk replays it into the Scope in place of running the
// Step. A Step that succeeded recording no output has committed nil.
func (p *persister) committedOutput(path Path) (map[string]any, bool) {
	if p == nil {
		return nil, false
	}
	output, ok := p.state.Outputs[path]
	return output, ok
}

// branchTaken is the Branch the condition fork at path took, and whether it
// has taken one: a fork that has decided runs that Branch again rather than
// evaluating its conditions.
func (p *persister) branchTaken(path Path) (int, bool) {
	if p == nil {
		return 0, false
	}
	branch, ok := p.state.Forks[path]
	return branch, ok
}

// loopAt is the progress of the loop at path, and whether it has any: a loop
// that has progressed continues at its Next pass, and a `core.for_each`
// iterates its Items rather than resolving its list.
func (p *persister) loopAt(path Path) (LoopState, bool) {
	if p == nil {
		return LoopState{}, false
	}
	loop, ok := p.state.Loops[path]
	return loop, ok
}

// tryAt is the handling state of the `core.try` at path, and whether it has
// one.
func (p *persister) tryAt(path Path) (TryState, bool) {
	if p == nil {
		return TryState{}, false
	}
	try, ok := p.state.Tries[path]
	return try, ok
}

// frameAt is the Block call in progress at path, and whether there is one: a
// call re-entered with it takes its params and variables rather than resolving
// and seeding them.
func (p *persister) frameAt(path Path) (Frame, bool) {
	if p == nil {
		return Frame{}, false
	}
	frame, ok := p.state.Frames[path]
	return frame, ok
}

// write commits the Run State as it stands, with the journal entries pending,
// through the Session, returning the Session's error as it reported it. With
// no Session it only drops the pending entries, and reads no variables.
//
// The Commit runs on a context the run's cancellation does not reach, bounded
// by the Session's ttl instead: what has succeeded is persisted even as a
// cancelled run stops, and a Commit that has not returned by the bound fails
// as any refused Commit does.
func (p *persister) write(ctx context.Context) error {
	if p.session == nil {
		p.pending = nil
		return nil
	}
	p.refreshVars()
	next := p.state
	next.Version++
	entries := p.pending
	for i := range entries {
		entries[i].Seq = next.JournalSeq + int64(i) + 1
	}
	next.JournalSeq += int64(len(entries))
	commitCtx, cancel := detached(ctx, p.ttl)
	defer cancel()
	if err := p.session.Commit(commitCtx, p.state.Version, next, entries); err != nil {
		return err
	}
	p.state = next
	p.pending = nil
	return nil
}

// commit is write at a commit point of a running run. Any failure of the
// Commit ends the run as a lost Session: a stale Session and a version
// conflict both mean another worker may own the run, and after any other
// failure the run cannot tell whether its Run State was stored, so carrying on
// would build on a version it does not know. It returns the runLoss the run's
// context is cancelled with.
func (p *persister) commit(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if err := p.write(ctx); err != nil {
		return p.lose(err)
	}
	return nil
}

// lose cancels the run's context with the run's own loss for err, which its
// Session reported — a runLoss of a *SessionLostError, err's own when it
// carries one — and returns it.
func (p *persister) lose(err error) error {
	var lost *SessionLostError
	if !errors.As(err, &lost) {
		lost = &SessionLostError{RunID: p.runID, Err: err}
	}
	loss := &runLoss{lost: lost, owner: p.owner}
	p.cancel(loss)
	return loss
}

// ownsLoss reports whether err carries this run's own lost Session: a runLoss
// lose raised. A *SessionLostError from any other run, marked by that run or
// not, is not this run's.
func (p *persister) ownsLoss(err error) bool {
	return p != nil && err != nil && errors.Is(err, &runLoss{owner: p.owner})
}

// ownsStop reports whether err carries this run's own `core.stop`: a
// *stopError the run raised. One a Handler returns, from a run it started
// itself, is not this run's.
func (p *persister) ownsStop(err error) bool {
	return ownedStop(err, p.runOwner()) != nil
}

// runOwner is the identity this run marks its `core.fail`s and `core.stop`s
// with, nil for a nil *persister.
func (p *persister) runOwner() *runOwner {
	if p == nil {
		return nil
	}
	return p.owner
}

// refreshVars reads the live variables into the Run State, copying only those
// written since their snapshot in it was made.
func (p *persister) refreshVars() {
	if vars, changed := p.snapshotIfWritten(p.rootVars); changed {
		p.state.Vars = vars
	}
	for path, live := range p.frameVars {
		if vars, changed := p.snapshotIfWritten(live); changed {
			frame := p.state.Frames[path]
			frame.Vars = vars
			p.state.Frames[path] = frame
		}
	}
}

// snapshotIfWritten is a snapshot of vars, and true, unless the Run State
// already holds one taken at the number of writes vars has now.
func (p *persister) snapshotIfWritten(vars *variables) (map[string]any, bool) {
	if seen, ok := p.snapped[vars]; ok && seen == vars.written() {
		return nil, false
	}
	snapshot, writes := vars.snapshotAt()
	if p.snapped == nil {
		p.snapped = map[*variables]uint64{}
	}
	p.snapped[vars] = writes
	return snapshot, true
}

// dropFrameVars forgets the live variables of the Block call at path.
func (p *persister) dropFrameVars(path Path) {
	delete(p.snapped, p.frameVars[path])
	delete(p.frameVars, path)
}

// start notes that the Step at path starts now.
func (p *persister) start(path Path) {
	if p == nil || p.session == nil {
		return
	}
	p.started[path] = p.clock()
}

// succeeded enters the success of step at path, with the output it recorded
// under `steps.<id>`, in the Run State and the journal, for the next commit.
// A Step that holds others — a container or a Block call — has finished with
// them, so everything beneath it is dropped: its own output is what a re-walk
// replays, and nothing its children recorded is readable after it.
func (p *persister) succeeded(step hatua.Step, path Path, output map[string]any) {
	if p == nil {
		return
	}
	if p.session != nil {
		output = copyMap(normalizeMap(output))
		if p.state.Outputs == nil {
			p.state.Outputs = map[Path]map[string]any{}
		}
		p.state.Outputs[path] = output
		p.track(path)
	}
	if holdsSteps(step) {
		p.prune(path, true)
		delete(p.state.Forks, path)
		delete(p.state.Loops, path)
		delete(p.state.Tries, path)
		delete(p.state.Frames, path)
		p.dropFrameVars(path)
	}
	if p.session != nil {
		p.pending = append(p.pending, p.entry(step, path, hatua.StepSucceeded, output))
	}
}

// ended notes that the Step at path handed control back, with err when it
// did not succeed. A failure is entered in the journal for the next commit; a
// Step a cancelled run or the run's own lost Session stopped is not, because
// it was interrupted rather than failed.
func (p *persister) ended(step hatua.Step, path Path, err error) {
	if p == nil || p.session == nil {
		return
	}
	if err != nil && !p.interrupted(err) {
		p.pending = append(p.pending, p.entry(step, path, hatua.StepFailed, nil))
	}
	delete(p.started, path)
}

// interrupted reports whether err stopped a Step without the Step failing:
// the run was cancelled or its own Session was lost.
func (p *persister) interrupted(err error) bool {
	var cancelled *cancelError
	return errors.As(err, &cancelled) || p.ownsLoss(err)
}

// entry is the journal entry of step ending at path with status and output.
func (p *persister) entry(step hatua.Step, path Path, status hatua.StepStatus, output map[string]any) JournalEntry {
	return JournalEntry{
		Path:       path,
		StepID:     step.ID,
		Use:        step.Use,
		Status:     status,
		Output:     output,
		StartedAt:  p.started[path],
		FinishedAt: p.clock(),
	}
}

// holdsSteps reports whether step runs Steps of its own: a container, or a
// Block call.
func holdsSteps(step hatua.Step) bool {
	if _, call := hatua.BlockIDOf(step.Use); call {
		return true
	}
	return len(step.Steps) > 0 || len(step.Branches) > 0 || len(step.Handler) > 0
}

// beginAttempt counts one more attempt of the Host Step at path and commits
// it, returning its 1-based number.
func (p *persister) beginAttempt(ctx context.Context, path Path) (int, error) {
	if p == nil {
		return 1, nil
	}
	if p.state.Attempts == nil {
		p.state.Attempts = map[Path]int{}
	}
	p.state.Attempts[path]++
	p.track(path)
	return p.state.Attempts[path], p.commit(ctx)
}

// abandonAttempt uncounts the attempt beginAttempt last counted at path, for
// an attempt whose Handler never ran, so the run's next commit stores the
// count of attempts that did. A count already committed stays durable until
// that commit, as after a crash between the two.
func (p *persister) abandonAttempt(path Path) {
	if p == nil {
		return
	}
	if p.state.Attempts[path]--; p.state.Attempts[path] <= 0 {
		delete(p.state.Attempts, path)
	}
}

// handlerContext is the context the Handler of the Step at path runs its
// attempt on: carrying its idempotency key and attempt number, its Checkpoint
// when the run has a Store, and the Engine's Resources when it was given any.
// A Checkpoint call the Session refuses as lost loses the run.
func (p *persister) handlerContext(ctx context.Context, path Path, attempt int) context.Context {
	if p == nil {
		return ctx
	}
	ctx = withAttempt(ctx, p.runID, path, attempt)
	if p.session != nil {
		ctx = withRunCheckpointScope(ctx, p.session, path, p.lose)
	}
	if p.resources != nil {
		ctx = withResourcesContext(ctx, p.resources)
	}
	return ctx
}

// forked enters the Branch the condition fork at path took, -1 for none.
func (p *persister) forked(path Path, branch int) {
	if p == nil {
		return
	}
	if p.state.Forks == nil {
		p.state.Forks = map[Path]int{}
	}
	p.state.Forks[path] = branch
	p.track(path)
}

// enterLoop enters the `core.for_each` at path with the list it resolved,
// which a resume iterates as stored. Only a run with a Session stores the
// list: a run without one never enters the same Path twice, so nothing would
// read it back.
func (p *persister) enterLoop(path Path, items []any) {
	if p == nil {
		return
	}
	if p.state.Loops == nil {
		p.state.Loops = map[Path]LoopState{}
	}
	var loop LoopState
	if p.session != nil {
		loop.Items = copyValue(items).([]any)
	}
	p.state.Loops[path] = loop
	p.track(path)
}

// passed commits that the loop at path has completed n passes, dropping
// everything its last pass's body entered: a later pass reads nothing an
// earlier one recorded.
func (p *persister) passed(ctx context.Context, path Path, n int) error {
	if p == nil {
		return nil
	}
	if p.state.Loops == nil {
		p.state.Loops = map[Path]LoopState{}
	}
	loop := p.state.Loops[path]
	loop.Next = n
	p.state.Loops[path] = loop
	p.track(path)
	p.prune(path.pass(n-1), true)
	return p.commit(ctx)
}

// untilHeld commits that the `core.repeat` at path has run n passes and its
// `until` held after the last, dropping everything that pass's body entered.
// It commits before the repeat's own completion, so a run that stops between
// the two resumes into a repeat that completes without evaluating `until`
// again.
func (p *persister) untilHeld(ctx context.Context, path Path, n int) error {
	if p == nil {
		return nil
	}
	if p.state.Loops == nil {
		p.state.Loops = map[Path]LoopState{}
	}
	p.state.Loops[path] = LoopState{Next: n, Done: true}
	p.track(path)
	p.prune(path.pass(n-1), true)
	return p.commit(ctx)
}

// enterBody notes that the body of the `core.try` at path is running.
func (p *persister) enterBody(path Path) {
	if p == nil {
		return
	}
	p.bodies = append(p.bodies, path)
}

// leaveBody notes that the body of the `core.try` at path is done with. It
// does nothing when that body is not the innermost one running, so a try
// leaves its body once whichever way it ends.
func (p *persister) leaveBody(path Path) {
	if p == nil || len(p.bodies) == 0 || p.bodies[len(p.bodies)-1] != path {
		return
	}
	p.bodies = p.bodies[:len(p.bodies)-1]
}

// retry drops everything the failed attempt of the try at path entered beneath
// it, so a re-walk during the next attempt runs its body afresh. The attempt
// numbers stay: they count across retries.
func (p *persister) retry(path Path) {
	if p == nil {
		return
	}
	p.prune(path, false)
}

// handling enters that the try at path is running its handler, which reads
// failure as `steps.<id>.error`, and drops what its body entered.
func (p *persister) handling(path Path, failure map[string]any) {
	if p == nil {
		return
	}
	p.prune(path, true)
	if p.state.Tries == nil {
		p.state.Tries = map[Path]TryState{}
	}
	p.state.Tries[path] = TryState{Handling: true, Error: copyMap(failure)}
	p.track(path)
}

// enterFrame enters the Block call at path, of block with params, whose
// variables are vars. Only a run with a Session stores the params, for the
// reason enterLoop stores its list only then.
func (p *persister) enterFrame(path Path, block string, params map[string]any, vars *variables) {
	if p == nil {
		return
	}
	if p.state.Frames == nil {
		p.state.Frames = map[Path]Frame{}
	}
	frame := Frame{Block: block}
	if p.session != nil {
		frame.Params = copyMap(normalizeMap(params))
	}
	p.state.Frames[path] = frame
	p.frameVars[path] = vars
	// The Frame holds no snapshot of vars yet, whatever vars has taken.
	delete(p.snapped, vars)
	p.track(path)
}

// outcome enters entries, what the `core.end` stopping the run resolved, as
// the run's outcome, for the final commit; none when entries is empty.
func (p *persister) outcome(entries map[string]any) {
	if p == nil {
		return
	}
	p.state.Outcome = nil
	if len(entries) > 0 {
		p.state.Outcome = copyMap(normalizeMap(entries))
	}
}

// endedWith is the outcome the run's `core.end` entered, nil when it entered
// none.
func (p *persister) endedWith() map[string]any {
	if p == nil {
		return nil
	}
	return copyMap(p.state.Outcome)
}

// finish ends the run's persistence with its final commit, flushing the
// journal. A run that succeeded is marked so, and is never resumed; any other
// is left unfinished, so a resume runs again what failed or was interrupted.
func (p *persister) finish(ctx context.Context, status Status) error {
	if p == nil {
		return nil
	}
	if status == StatusSucceeded {
		p.state.Status = StatusSucceeded
	}
	return p.commit(ctx)
}

// prune drops what the Run State holds beneath root. It drops the attempt
// numbers there too when attempts is set, unless root is inside a try body
// still running, whose retry would run those Paths again.
//
// It visits root's descendants in the index and nothing else, so its work
// does not grow with what the run holds elsewhere.
func (p *persister) prune(root Path, attempts bool) {
	attempts = attempts && !p.inBody(root)
	for child := range p.children[root] {
		if !p.dropBeneath(child, attempts) {
			delete(p.children[root], child)
		}
	}
	if len(p.children[root]) == 0 {
		delete(p.children, root)
	}
}

// dropBeneath drops what the Run State holds at path and beneath it, the
// attempt numbers only when attempts is set, and reports whether anything is
// left there: an attempt number kept, at path or beneath. What is left stays
// indexed; everything else leaves the index.
func (p *persister) dropBeneath(path Path, attempts bool) (kept bool) {
	delete(p.state.Outputs, path)
	delete(p.state.Forks, path)
	delete(p.state.Loops, path)
	delete(p.state.Tries, path)
	delete(p.state.Frames, path)
	p.dropFrameVars(path)
	if attempts {
		delete(p.state.Attempts, path)
	}
	_, kept = p.state.Attempts[path]
	for child := range p.children[path] {
		if p.dropBeneath(child, attempts) {
			kept = true
		} else {
			delete(p.children[path], child)
		}
	}
	if len(p.children[path]) == 0 {
		delete(p.children, path)
	}
	return kept
}

// track indexes path, and each of its ancestors not yet indexed, under its
// parent.
func (p *persister) track(path Path) {
	for path != "" {
		parent := path.parent()
		siblings := p.children[parent]
		if siblings == nil {
			siblings = map[Path]struct{}{}
			p.children[parent] = siblings
		}
		if _, indexed := siblings[path]; indexed {
			return
		}
		siblings[path] = struct{}{}
		path = parent
	}
}

// inBody reports whether path is the body of a running try, or inside one.
func (p *persister) inBody(path Path) bool {
	for _, body := range p.bodies {
		if path == body || path.within(body) {
			return true
		}
	}
	return false
}

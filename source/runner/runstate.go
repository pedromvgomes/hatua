package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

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
// what a run decided — the instant it runs at, the Branches a fork selected,
// the list a `core.for_each` resolved, how many passes a `core.repeat` has run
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
	// Definition is the Workflow Definition the run executes, as YAML source
	// hatua.LoadDefinition reads, the value of each `kind: secret` field
	// sealed by the Runner's Sealer. Every resume opens and executes it, so no
	// resume meets a definition other than the one the run started with; a
	// Run State without one is an *InvalidRunStateError.
	Definition string `json:"definition"`
	// StartedAt is when the run's first walk started, as its record's
	// `started_at` reads it: a resumed run's record starts there too. It is
	// zero until a walk has begun: a run a Runner queued starts when a worker
	// takes it, not when it was queued, and a resume of a Run State with a
	// zero StartedAt is the run's first walk, not a resumed one.
	StartedAt time.Time `json:"started_at"`
	// Status is empty while the run is unfinished, and how it finished once
	// it has. A finished run is never resumed.
	Status Status `json:"status,omitempty"`
	// Outcome is the entries of the `core.end` that finished the run, keyed by
	// their keys. It is empty while the run is unfinished, and for a run that
	// ended by running out of Steps or at a `core.end` declaring no entries.
	Outcome map[string]any `json:"outcome,omitempty"`

	// Trigger and Payload are the Trigger that fired and what it delivered,
	// which the record names; an empty payload stays one, not none.
	Trigger string         `json:"trigger"`
	Payload map[string]any `json:"payload"`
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
	// Records is the account the run's record gave each committed Step as it
	// succeeded, by Path, followed by the account of each Step listed flat
	// after it: a container's Branches, body and handler. A re-walk restores
	// them in place of the Step's, so a resumed run's record shows what an
	// uninterrupted run's does. A Step of a Block has none: the record does not
	// list it.
	Records map[Path][]StepRecord `json:"records,omitempty"`
	// Forks is the progress of each `core.fork` the run is inside, by Path.
	Forks map[Path]ForkState `json:"forks,omitempty"`
	// Loops is the progress of each `core.repeat` and `core.for_each` the
	// run is inside, by Path.
	Loops map[Path]LoopState `json:"loops,omitempty"`
	// Tries is the handling state of each `core.try` the run is inside, by
	// Path.
	Tries map[Path]TryState `json:"tries,omitempty"`
	// Frames is each Block call in progress, by the call's Path.
	Frames map[Path]Frame `json:"frames,omitempty"`
	// Waits is the condition of each `core.wait` and `core.signal` that has
	// parked the run and not yet ended, by Path. A resumed one reads it as
	// stored, so its wake time or deadline is fixed when it first waits and a
	// spurious resume does not move it.
	Waits map[Path]WaitState `json:"waits,omitempty"`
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
	// Record is the loop's own account in the run's record, without its
	// passes: a resumed loop restores it before running its next pass, with
	// one pass for each of the Next it completed, succeeded and holding none of
	// its body's accounts. The Run State keeps no pass's body, so what a pass
	// boundary stores and every commit copies does not grow with the passes
	// already run; a loop resumed mid-way records the resolved input and
	// output of only the passes run since the resume.
	Record []StepRecord `json:"record,omitempty"`
}

// ForkState is how far one `core.fork` has run.
type ForkState struct {
	// Branches is the index of every Branch the fork selected as it started —
	// each whose `when` held, and each with none — in declaration order. A
	// resumed fork runs these and evaluates no `when` again: a `when` calling
	// an impure function may answer differently the second time.
	Branches []int `json:"branches,omitempty"`
	// Concurrent reports that the fork runs Branches at the same time. Such a
	// fork has no Next, Vars or Wrote, and stores no variables of any Branch:
	// its Branches finish in no order, and a sibling's commit could snapshot a
	// Branch between a write and the commit of its success. What each Branch
	// has finished is the outputs its Steps committed, and a resumed fork
	// starts every Branch from Base (see resume).
	Concurrent bool `json:"concurrent,omitempty"`
	// Next is how many of Branches a fork with `concurrent: false` has
	// finished. Their writes are in the Board's variables, so a resumed fork
	// runs Branches[Next] onwards and none before it again.
	Next int `json:"next,omitempty"`
	// Base is the Board's variables as the fork started: every Branch starts
	// from a copy of them, never from what a sibling wrote.
	Base map[string]any `json:"base,omitempty"`
	// Vars is the variables of the Branch a fork with `concurrent: false` is
	// running, Branches[Next], as the last commit inside it left them, and
	// Wrote the keys that Branch has written. Both are empty until a commit is
	// made inside that Branch, and a resumed Branch with no Vars starts from
	// Base.
	Vars  map[string]any `json:"vars,omitempty"`
	Wrote []string       `json:"wrote,omitempty"`
	// Record is the account in the run's record of a fork with
	// `concurrent: false`, and of every Step of its Branches, as the last of
	// its Next Branches finished. The Run State keeps nothing else of a
	// finished Branch, so a resumed fork restores it before running the next.
	Record []StepRecord `json:"record,omitempty"`
}

// TryState is how far one `core.try` has run.
type TryState struct {
	// Attempt is the attempt the try's body is running, counted from 1. It is
	// stored from the second attempt on, and a resumed try that is not handling
	// carries on at it, so a park in the body does not restart the budget of
	// `attempts`.
	Attempt int `json:"attempt,omitempty"`
	// Attempts and BackoffMS are the budget the try resolved on entry, its
	// `attempts` and `backoff_ms` with their defaults and floors applied. A
	// resumed try runs against them and resolves neither again: the body may
	// have written a variable either reads, and a try that resolved them again
	// would retry against another budget than the one it started with.
	Attempts  int     `json:"attempts,omitempty"`
	BackoffMS float64 `json:"backoff_ms,omitempty"`
	// Input is the try's fields as it resolved them on entry, every secret
	// field masked as the record masks it, which a resumed try records as its
	// resolved input.
	Input map[string]any `json:"input,omitempty"`
	// Handling reports that the try's body failed its last attempt and its
	// handler has started. A resumed try that is handling runs its handler
	// and never its body again.
	Handling bool `json:"handling,omitempty"`
	// Error is the failure the handler reads as `steps.<id>.error`, set once
	// Handling is.
	Error map[string]any `json:"error,omitempty"`
	// Record is the account in the run's record of the try, and of every
	// Step of its body and handler, as its handler started: the body's
	// accounts are of the attempt that failed last, which the Run State keeps
	// nothing else of. A resumed try that is handling restores it.
	Record []StepRecord `json:"record,omitempty"`
}

// WaitState is when one parked `core.wait` or `core.signal` ends.
type WaitState struct {
	// Wake is a `core.wait`'s wake time, or a `core.signal`'s deadline, zero
	// for a `core.signal` with no `timeout`. It is absolute, the Runner's clock
	// at the first wait plus the Step's duration, so it means the same to every
	// worker and across a restart.
	Wake time.Time `json:"wake"`
	// Signal is the name a `core.signal` waits for, as it resolved at the first
	// wait; empty for a `core.wait`.
	Signal string `json:"signal,omitempty"`
	// Input is the Step's fields as it resolved them at the first wait, every
	// secret field masked as the record masks it, which a resumed wait records
	// as its resolved input. Only a run with a Session stores it, for the
	// reason enterLoop stores its list only then.
	Input map[string]any `json:"input,omitempty"`
}

// StepRecord is one Step's account in a run's record, as a Run State keeps
// it: what the record's `steps` entry for the Step holds.
type StepRecord struct {
	ID         string           `json:"id"`
	Status     hatua.StepStatus `json:"status"`
	DurationMS float64          `json:"duration_ms,omitempty"`
	// Input is the Step's `resolved_input`, every secret field masked as the
	// record masks it, and Output its `output`. Each keeps an empty object
	// apart from none.
	Input  any            `json:"input"`
	Output any            `json:"output"`
	Error  *RecordedError `json:"error,omitempty"`
	// Passes is each pass of a loop, in the order they ran.
	Passes []PassRecord `json:"passes,omitempty"`
}

// PassRecord is one pass of a loop in a StepRecord: what the record's
// iteration holds.
type PassRecord struct {
	Index      int              `json:"index"`
	Status     hatua.StepStatus `json:"status"`
	DurationMS float64          `json:"duration_ms,omitempty"`
	Steps      []StepRecord     `json:"steps,omitempty"`
	Error      *RecordedError   `json:"error,omitempty"`
}

// RecordedError is the `error` a StepRecord or a PassRecord holds.
type RecordedError struct {
	Message string         `json:"message"`
	Code    string         `json:"code,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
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
	if s.Records != nil {
		out.Records = make(map[Path][]StepRecord, len(s.Records))
		for path, records := range s.Records {
			out.Records[path] = copyRecords(records)
		}
	}
	if s.Forks != nil {
		out.Forks = make(map[Path]ForkState, len(s.Forks))
		for path, fork := range s.Forks {
			fork.Branches = slices.Clone(fork.Branches)
			fork.Base = copyMap(fork.Base)
			fork.Vars = copyMap(fork.Vars)
			fork.Wrote = slices.Clone(fork.Wrote)
			fork.Record = copyRecords(fork.Record)
			out.Forks[path] = fork
		}
	}
	out.Attempts = maps.Clone(s.Attempts)
	if s.Loops != nil {
		out.Loops = make(map[Path]LoopState, len(s.Loops))
		for path, loop := range s.Loops {
			if loop.Items != nil {
				loop.Items = copyValue(loop.Items).([]any)
			}
			loop.Record = copyRecords(loop.Record)
			out.Loops[path] = loop
		}
	}
	if s.Tries != nil {
		out.Tries = make(map[Path]TryState, len(s.Tries))
		for path, try := range s.Tries {
			try.Error = copyMap(try.Error)
			try.Input = copyMap(try.Input)
			try.Record = copyRecords(try.Record)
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
	if s.Waits != nil {
		out.Waits = make(map[Path]WaitState, len(s.Waits))
		for path, wait := range s.Waits {
			wait.Input = copyMap(wait.Input)
			out.Waits[path] = wait
		}
	}
	return out
}

// copyRecords is a deep copy of records, sharing no map or slice with it.
func copyRecords(records []StepRecord) []StepRecord {
	if records == nil {
		return nil
	}
	out := make([]StepRecord, len(records))
	for i, record := range records {
		record.Input, record.Output = copyValue(record.Input), copyValue(record.Output)
		record.Error = record.Error.clone()
		if record.Passes != nil {
			passes := make([]PassRecord, len(record.Passes))
			for j, pass := range record.Passes {
				pass.Steps = copyRecords(pass.Steps)
				pass.Error = pass.Error.clone()
				passes[j] = pass
			}
			record.Passes = passes
		}
		out[i] = record
	}
	return out
}

// clone is a deep copy of e, sharing no map with it.
func (e *RecordedError) clone() *RecordedError {
	if e == nil {
		return nil
	}
	out := *e
	out.Payload = copyMap(e.Payload)
	return &out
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
// Branches, a `for_each` list, a Block call's params, a try's handling — is
// durable before the Handler can cause anything, and that a resumed Step is
// numbered one attempt higher than the one that was interrupted.
//
// A Step's failure is entered in the journal and committed with the next
// commit. A Step stopped by a cancelled run or the run's own lost Session is
// entered nowhere: it was interrupted, not failed.
//
// Variables are not tracked as they are written: every commit reads the live
// variables of the root Board, of each Block call in progress and of each
// Branch a fork in progress is running. A failed
// `core.try` attempt's writes therefore stay in the variables of an
// uninterrupted run, and a resume reads them as the last commit left them.
//
// A persister with no Session keeps the Run State in memory and commits
// nothing, so attempt numbers count the same with or without a Store. It keeps
// no journal and reads the clock only for the run's start, which the record
// takes from it, so a run without a Store reads the clock exactly as its
// record does. Nor does it snapshot variables or copy anything: a run without
// a Store never revisits a Path whose output, list, params or account in the
// record it would read back, so it keeps no outputs, no `core.for_each` lists,
// no Block call params and no records at all. A nil *persister keeps nothing.
//
// Each Path an entry is made at is indexed under its parent's, so pruning
// what lies beneath a Path visits only that Path's descendants, never the
// entries of the rest of the run.
//
// What is particular to one walk — the `core.try` bodies it is running, and
// the variables of the Branch it runs — is kept by its *walk, so what one
// Branch enters and leaves never changes how a sibling's entries are pruned.
//
// The walk of each Branch may call a persister from a goroutine of its own,
// so every method guards the persister with mu. mu is held across each
// Session.Commit too: a Commit reads the Run State nothing else changes while
// it runs, and commits racing from several walks reach the Session one at a
// time, each expecting the Version the one before it stored. Without that, two
// commits expect one Version and the second fails as a lost Session. lose,
// and ownsLoss, ownsStop, run, runOwner and handlerContext, reading only what is
// fixed before the walk starts, take no lock: the Session's keepalive and a
// Handler's Checkpoint calls also call lose.
type persister struct {
	// mu guards every field below it.
	mu sync.Mutex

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
	// schedule is the Schedule every commit records: running until finish sets
	// how the run ended.
	schedule Schedule
	// park is the wake condition of the Step that parked the run, which the
	// commit scheduling it parked records; zero until a Step parks it.
	park Park
	// consumed is the ids of the inbox entries the next commit consumes: the
	// Signal a `core.signal` read, consumed by the commit of its success.
	consumed []string
	// committed is the Schedule the last Commit the Store accepted recorded,
	// "" before the first.
	committed Schedule
	// result is the Result walk built as its final commit returned, kept
	// before any Host code runs after that commit; its Execution is empty.
	result Result
	// pending is the journal entries the next commit appends, in order.
	pending []JournalEntry
	// started is when the Step running at each Path started.
	started map[Path]time.Time
	// rootVars is the root Board's live variables, and frameVars each Block
	// call's in progress, by the call's Path; every commit reads them.
	rootVars  *variables
	frameVars map[Path]*variables
	// forkVars is the live variables of the Branch each fork with
	// `concurrent: false` in progress is running, by the fork's Path and the
	// Branch's walk; every commit reads them too.
	forkVars map[Path]map[*walk]*variables
	// snapped is the number of writes each live variables had taken when its
	// snapshot now in the Run State was made. A commit copies only the
	// variables written since, so the frames of Block calls the walk is not
	// inside cost nothing per commit.
	snapped map[*variables]uint64
	// bodies is the Path of each `core.try` whose body a walk is running,
	// outermost first, by walk; a walk running none has no entry. Only a
	// try's retry runs a Path again, so the attempt numbers beneath one stay
	// until its body is done with.
	bodies map[*walk][]Path
	// children indexes every Path the Run State holds an entry at, or holds
	// one beneath, under its parent Path, the root Board's Steps under "".
	// prune walks it from the Path it prunes, so its work is the size of what
	// lies beneath that Path. A Path may stay indexed after its own entries
	// are gone; it leaves the index when an ancestor is pruned.
	children map[Path]map[Path]struct{}
}

// roundTrip is def written as YAML and reloaded by the SDK, the definition a
// Resume of the run reloads from its Run State, secrets aside. Run executes it
// rather than def on a Runner with a Store: a `with:` value or a variable's
// default def holds as a Go value the YAML does not keep (a float32, a named
// type) reaches a Handler as the reload decodes it, so a fresh run and its
// resume see the same values. The plaintext copy is never persisted; the Run
// State holds it sealed (see newPersister).
func roundTrip(def hatua.Definition, runID string) (hatua.Definition, error) {
	source, err := yaml.Marshal(def)
	if err != nil {
		return hatua.Definition{}, fmt.Errorf("runner: run %q: write the definition: %w", runID, err)
	}
	reloaded, err := hatua.LoadDefinition(source)
	if err != nil {
		return hatua.Definition{}, fmt.Errorf("runner: run %q: the definition does not reload: %w", runID, err)
	}
	return *reloaded, nil
}

// newPersister starts the Run State of the run of def fired as in, at the
// instant now, reading the root Board's variables from scope. The run starts
// as the Runner's clock reads now. It holds no Session until the run is given
// one, and its Run State is not yet created: its first commit creates it, at
// Version 0.
//
// On a Runner with a Store the Run State holds def as YAML source, which the
// SDK reloads as def, with the value of every `kind: secret` field sealed
// through the Runner's Sealer (see sealSecrets), so no plaintext secret is
// ever committed. It fails with a *SecretFieldError matching
// ErrSecretUnsealable when a secret field cannot be sealed, a Runner given no
// Sealer refusing every non-blank one, when def cannot be written as YAML, and
// when the written source does not load, which is a run Resume could never
// pick up.
func newPersister(ctx context.Context, e *engine, def hatua.Definition, in RunInput, now time.Time, scope *Scope, cancel context.CancelCauseFunc) (*persister, error) {
	var source []byte
	if e.store != nil {
		sealed, err := sealSecrets(ctx, def, e.byUse, in.RunID, e.secretSealer())
		if err != nil {
			return nil, fmt.Errorf("runner: run %q: %w", in.RunID, err)
		}
		if source, err = yaml.Marshal(sealed); err != nil {
			return nil, fmt.Errorf("runner: run %q: write the definition: %w", in.RunID, err)
		}
		if _, err := hatua.LoadDefinition(source); err != nil {
			return nil, fmt.Errorf("runner: run %q: the definition does not reload: %w", in.RunID, err)
		}
	}
	return &persister{
		runID:     in.RunID,
		clock:     e.clock,
		ttl:       e.sessionTTL,
		resources: e.resources,
		cancel:    cancel,
		owner:     &runOwner{runID: in.RunID},
		schedule:  ScheduleRunning,
		state: RunState{
			Version:    NoRunStateVersion,
			RunID:      in.RunID,
			Definition: string(source),
			StartedAt:  e.clock(),
			Trigger:    in.Trigger,
			Payload:    copyMap(normalizeMap(in.Payload)),
			Run:        copyMap(normalizeMap(in.Run)),
			Now:        now,
		},
		started:   map[Path]time.Time{},
		rootVars:  scope.vars,
		frameVars: map[Path]*variables{},
		forkVars:  map[Path]map[*walk]*variables{},
		children:  map[Path]map[Path]struct{}{},
	}, nil
}

// startedAt is when the run started.
func (p *persister) startedAt() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state.StartedAt
}

// resumedPersister carries on the Run State state, loaded through session,
// reading the root Board's variables from scope. Its commits continue from
// state's Version and its journal from state's JournalSeq, and it indexes
// every Path state holds an entry at.
func resumedPersister(e *engine, state RunState, session Session, scope *Scope, cancel context.CancelCauseFunc) *persister {
	p := &persister{
		runID:     state.RunID,
		clock:     e.clock,
		session:   session,
		ttl:       e.sessionTTL,
		resources: e.resources,
		cancel:    cancel,
		owner:     &runOwner{runID: state.RunID},
		schedule:  ScheduleRunning,
		state:     state,
		started:   map[Path]time.Time{},
		rootVars:  scope.vars,
		frameVars: map[Path]*variables{},
		forkVars:  map[Path]map[*walk]*variables{},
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
	for path := range state.Waits {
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
	p.mu.Lock()
	defer p.mu.Unlock()
	output, ok := p.state.Outputs[path]
	return output, ok
}

// recordAt is the account the run's record gave the Step at path, and each
// Step listed flat after it, as its success was committed; nil when the Run
// State holds none.
func (p *persister) recordAt(path Path) []StepRecord {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state.Records[path]
}

// forkAt is the progress of the fork at path, and whether it has any: a fork
// that has progressed runs the Branches it selected from its Next rather than
// evaluating their conditions.
func (p *persister) forkAt(path Path) (ForkState, bool) {
	if p == nil {
		return ForkState{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	fork, ok := p.state.Forks[path]
	return fork, ok
}

// loopAt is the progress of the loop at path, and whether it has any: a loop
// that has progressed continues at its Next pass, and a `core.for_each`
// iterates its Items rather than resolving its list. Its Record lists each of
// the Next passes the loop completed, at most most of them, as succeeded,
// holding none of its body's accounts, which the Run State does not keep. A
// loop that is still running passes the most it can run, so a stored Next it
// never reaches allocates no pass each; a Done loop passes math.MaxInt, as it
// completed every pass it stored.
func (p *persister) loopAt(path Path, most int) (LoopState, bool) {
	if p == nil {
		return LoopState{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	loop, ok := p.state.Loops[path]
	if len(loop.Record) > 0 {
		own := loop.Record[0]
		own.Passes = nil
		for i := range min(max(loop.Next, 0), most) {
			own.Passes = append(own.Passes, PassRecord{Index: i, Status: hatua.StepSucceeded})
		}
		loop.Record = []StepRecord{own}
	}
	return loop, ok
}

// tryAt is the handling state of the `core.try` at path, and whether it has
// one.
func (p *persister) tryAt(path Path) (TryState, bool) {
	if p == nil {
		return TryState{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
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
	p.mu.Lock()
	defer p.mu.Unlock()
	frame, ok := p.state.Frames[path]
	return frame, ok
}

// waitAt is the condition the `core.wait` or `core.signal` at path parked the
// run on, and whether it has parked it.
func (p *persister) waitAt(path Path) (WaitState, bool) {
	if p == nil {
		return WaitState{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	wait, ok := p.state.Waits[path]
	return wait, ok
}

// parkAt enters wait as the condition of the Step at path and parks the run on
// it, for the commit that schedules the run parked.
func (p *persister) parkAt(path Path, wait WaitState) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Waits == nil {
		p.state.Waits = map[Path]WaitState{}
	}
	if p.session != nil {
		wait.Input = copyMap(normalizeMap(wait.Input))
	} else {
		wait.Input = nil
	}
	p.state.Waits[path] = wait
	p.park = Park{Wake: wait.Wake, Signal: wait.Signal}
	p.track(path)
}

// dropWait forgets the condition of the Step at path, which failed, so a walk
// that runs it again waits afresh.
func (p *persister) dropWait(path Path) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.state.Waits, path)
}

// inbox is the run's inbox as its Session reads it, oldest delivery first, and
// none without a Session. The read is bounded by the Session's ttl and not by
// the run's cancellation, as a Commit is. A read that fails loses the Session:
// the run cannot tell whether a Signal is waiting for it.
func (p *persister) inbox(ctx context.Context) ([]SignalEntry, error) {
	if p == nil || p.session == nil {
		return nil, nil
	}
	readCtx, cancel := detached(ctx, p.ttl)
	defer cancel()
	entries, err := p.session.Inbox(readCtx)
	if err != nil {
		return nil, p.lose(err)
	}
	return entries, nil
}

// consume names the inbox entry id for the next commit to consume, the commit
// of the success of the `core.signal` that read it.
func (p *persister) consume(id string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.consumed = append(p.consumed, id)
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
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writeLocked(ctx)
}

// writeLocked is write for a caller holding mu.
func (p *persister) writeLocked(ctx context.Context) error {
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
	change := Change{Schedule: p.schedule, Consumed: p.consumed}
	if p.schedule == ScheduleParked {
		change.Park = p.park
	}
	commitCtx, cancel := detached(ctx, p.ttl)
	defer cancel()
	if err := p.session.Commit(commitCtx, p.state.Version, next, change, entries); err != nil {
		return err
	}
	p.state = next
	p.pending = nil
	p.consumed = nil
	p.committed = p.schedule
	return nil
}

// keep holds result as the Result walk built for the run.
func (p *persister) keep(result Result) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.result = result
}

// stored is the Schedule the run's last accepted Commit recorded and the
// Result walk kept, so a worker recovering a panic out of the walk can tell a
// run the Store holds as succeeded or failed from one it still holds running.
func (p *persister) stored() (Schedule, Result) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.committed, p.result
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
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.commitLocked(ctx)
}

// commitLocked is commit for a caller holding mu.
func (p *persister) commitLocked(ctx context.Context) error {
	if err := p.writeLocked(ctx); err != nil {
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

// run is the id of the run, "" for a nil *persister.
func (p *persister) run() string {
	if p == nil {
		return ""
	}
	return p.runID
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
	for path, branches := range p.forkVars {
		for _, live := range branches {
			if vars, changed := p.snapshotIfWritten(live); changed {
				fork := p.state.Forks[path]
				fork.Vars = vars
				fork.Wrote = live.wroteKeys()
				p.state.Forks[path] = fork
			}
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

// dropForkVars forgets the live variables of every Branch the fork at path is
// running.
func (p *persister) dropForkVars(path Path) {
	for _, live := range p.forkVars[path] {
		delete(p.snapped, live)
	}
	delete(p.forkVars, path)
}

// start notes that the Step at path starts now.
func (p *persister) start(path Path) {
	if p == nil || p.session == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started[path] = p.clock()
}

// succeeded enters the success of step at path, with the output it recorded
// under `steps.<id>`, in the Run State and the journal, for the next commit,
// with its account in rec, the record of the Board it ran on. A Step that
// holds others — a container or a Block call — has finished with them, so
// everything beneath it is dropped: its own output and account are what a
// re-walk replays, and nothing its children recorded is readable after it. w
// is the walk step ran on.
func (p *persister) succeeded(rec *record, w *walk, step hatua.Step, path Path, output map[string]any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var now time.Time
	if p.session != nil {
		now = p.clock()
		output = copyMap(normalizeMap(output))
		if p.state.Outputs == nil {
			p.state.Outputs = map[Path]map[string]any{}
		}
		p.state.Outputs[path] = output
		if account := rec.completed(w, step, output, now); account != nil {
			if p.state.Records == nil {
				p.state.Records = map[Path][]StepRecord{}
			}
			p.state.Records[path] = account
		}
		p.track(path)
	}
	delete(p.state.Waits, path)
	if holdsSteps(step) {
		p.prune(w, path, true)
		delete(p.state.Forks, path)
		delete(p.state.Loops, path)
		delete(p.state.Tries, path)
		delete(p.state.Frames, path)
		p.dropFrameVars(path)
		p.dropForkVars(path)
	}
	if p.session != nil {
		p.pending = append(p.pending, p.entry(step, path, hatua.StepSucceeded, output, now))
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil && !p.interrupted(err) {
		p.pending = append(p.pending, p.entry(step, path, hatua.StepFailed, nil, p.clock()))
	}
	delete(p.started, path)
}

// interrupted reports whether err stopped a Step without the Step failing:
// the run was cancelled or its own Session was lost. A Step a concurrent
// fork stopped because a sibling Branch failed was not interrupted: the run
// goes on, and the Step failed.
func (p *persister) interrupted(err error) bool {
	var cancelled *cancelError
	return (errors.As(err, &cancelled) && !stoppedBySibling(err)) || p.ownsLoss(err)
}

// entry is the journal entry of step ending at path, at finished, with status
// and output.
func (p *persister) entry(step hatua.Step, path Path, status hatua.StepStatus, output map[string]any, finished time.Time) JournalEntry {
	return JournalEntry{
		Path:       path,
		StepID:     step.ID,
		Use:        step.Use,
		Status:     status,
		Output:     output,
		StartedAt:  p.started[path],
		FinishedAt: finished,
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Attempts == nil {
		p.state.Attempts = map[Path]int{}
	}
	p.state.Attempts[path]++
	p.track(path)
	return p.state.Attempts[path], p.commitLocked(ctx)
}

// abandonAttempt uncounts the attempt beginAttempt last counted at path, for
// an attempt whose Handler never ran, so the run's next commit stores the
// count of attempts that did. A count already committed stays durable until
// that commit, as after a crash between the two.
func (p *persister) abandonAttempt(path Path) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Attempts[path]--; p.state.Attempts[path] <= 0 {
		delete(p.state.Attempts, path)
	}
}

// handlerContext is the context the Handler of the Step at path runs its
// attempt on: carrying its idempotency key and attempt number, its Checkpoint
// when the run has a Store, and the Runner's Resources when it was given any.
// Resources the run was not given are shadowed rather than left to the context
// the run started on: a run started from an outer Handler's context would
// otherwise hand its Handlers the outer Runner's Resources. The Checkpoint
// needs no shadowing: a run on a Runner always has a Store, so its own
// Checkpoint replaces the outer Step's.
// A Checkpoint call the Session refuses as lost loses the run, and each
// Checkpoint saved is told to saved when it is set.
func (p *persister) handlerContext(ctx context.Context, path Path, attempt int, saved func(context.Context)) context.Context {
	if p == nil {
		return ctx
	}
	ctx = withAttempt(ctx, p.runID, path, attempt)
	if p.session != nil {
		ctx = withRunCheckpointScope(ctx, p.session, path, p.lose, saved)
	}
	return withResourcesContext(ctx, p.resources)
}

// forked enters the fork at path with the Branches it selected, by index in
// declaration order, base, the Board's variables as it started, and whether
// it runs them concurrently. Only a run with a Session stores base, for the
// reason enterLoop stores its list only then.
func (p *persister) forked(path Path, branches []int, base map[string]any, concurrent bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Forks == nil {
		p.state.Forks = map[Path]ForkState{}
	}
	fork := ForkState{Branches: slices.Clone(branches), Concurrent: concurrent}
	if p.session != nil {
		fork.Base = copyMap(base)
	}
	p.state.Forks[path] = fork
	p.track(path)
}

// enterBranch notes that the fork with `concurrent: false` at w's fork Path is
// running a Branch, on w, whose variables are vars, which every commit reads
// into the fork's Vars until the Branch finishes. A concurrent fork's Branches
// are never entered: the fork stores no variables of theirs.
func (p *persister) enterBranch(w *walk, vars *variables) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.forkVars == nil {
		p.forkVars = map[Path]map[*walk]*variables{}
	}
	if p.forkVars[w.fork] == nil {
		p.forkVars[w.fork] = map[*walk]*variables{}
	}
	p.forkVars[w.fork][w] = vars
	// The fork holds no snapshot of vars yet, whatever vars has taken.
	delete(p.snapped, vars)
}

// branched commits that the fork step with `concurrent: false` at path has
// finished next of the Branches it selected, the last of them merged into the
// Board's variables, dropping everything that Branch entered beneath the fork.
// The Board's variables, the count and the fork's account in rec are
// committed together, so a resume neither runs that Branch again nor loses
// what it wrote or recorded. w is the walk the fork runs on.
func (p *persister) branched(ctx context.Context, rec *record, w *walk, step hatua.Step, path Path, next int) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropForkVars(path)
	fork := p.state.Forks[path]
	fork.Next, fork.Vars, fork.Wrote = next, nil, nil
	if p.session != nil {
		fork.Record = rec.progress(w, step)
	}
	p.state.Forks[path] = fork
	p.prune(w, path, true)
	return p.commitLocked(ctx)
}

// enterLoop enters the `core.for_each` at path with the list it resolved,
// which a resume iterates as stored. Only a run with a Session stores the
// list: a run without one never enters the same Path twice, so nothing would
// read it back.
func (p *persister) enterLoop(path Path, items []any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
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

// passed commits that the loop step at path has completed n passes, with its
// own account in rec as LoopState.Record keeps it, dropping everything its
// last pass's body entered: a later pass reads nothing an earlier one
// recorded. w is the walk the loop runs on.
func (p *persister) passed(ctx context.Context, rec *record, w *walk, step hatua.Step, path Path, n int) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Loops == nil {
		p.state.Loops = map[Path]LoopState{}
	}
	loop := p.state.Loops[path]
	loop.Next = n
	if p.session != nil && loop.Record == nil {
		loop.Record = rec.loopProgress(w, step)
	}
	p.state.Loops[path] = loop
	p.track(path)
	p.prune(w, path.pass(n-1), true)
	return p.commitLocked(ctx)
}

// untilHeld commits that the `core.repeat` step at path has run n passes and
// its `until` held after the last, with its own account in rec as
// LoopState.Record keeps it, dropping everything that pass's body entered. It
// commits before the repeat's own completion, so a run that stops between the
// two resumes into a repeat that completes without evaluating `until` again.
// w is the walk the repeat runs on.
func (p *persister) untilHeld(ctx context.Context, rec *record, w *walk, step hatua.Step, path Path, n int) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Loops == nil {
		p.state.Loops = map[Path]LoopState{}
	}
	loop := LoopState{Next: n, Done: true, Record: p.state.Loops[path].Record}
	if p.session != nil && loop.Record == nil {
		loop.Record = rec.loopProgress(w, step)
	}
	p.state.Loops[path] = loop
	p.track(path)
	p.prune(w, path.pass(n-1), true)
	return p.commitLocked(ctx)
}

// enterBody notes that w is running the body of the `core.try` at path.
func (p *persister) enterBody(w *walk, path Path) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bodies == nil {
		p.bodies = map[*walk][]Path{}
	}
	p.bodies[w] = append(p.bodies[w], path)
}

// leaveBody notes that w is done with the body of the `core.try` at path. It
// does nothing when that body is not the innermost one w is running, so a try
// leaves its body once whichever way it ends.
func (p *persister) leaveBody(w *walk, path Path) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	bodies := p.bodies[w]
	if len(bodies) == 0 || bodies[len(bodies)-1] != path {
		return
	}
	if len(bodies) == 1 {
		delete(p.bodies, w)
		return
	}
	p.bodies[w] = bodies[:len(bodies)-1]
}

// enterTry enters the `core.try` at path with the budget it resolved, which a
// resume runs against as stored, and input, the fields it resolved it from.
// Only a run with a Session stores input, for the reason enterLoop stores its
// list only then. The attempt the Run State stores for the try is kept: a try
// is entered only when it stores no budget, and one resumed at an attempt
// would otherwise restart its budget at the next commit.
func (p *persister) enterTry(path Path, attempts int, backoffMS float64, input map[string]any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Tries == nil {
		p.state.Tries = map[Path]TryState{}
	}
	try := p.state.Tries[path]
	try.Attempts, try.BackoffMS = attempts, backoffMS
	if p.session != nil {
		try.Input = copyMap(normalizeMap(input))
	}
	p.state.Tries[path] = try
	p.track(path)
}

// retry drops everything the failed attempt of the try at path, on w, entered
// beneath it, so a re-walk during the next attempt runs its body afresh, and
// enters that the try is on attempt, keeping the budget it entered with. The
// attempt numbers stay: they count across retries.
func (p *persister) retry(w *walk, path Path, attempt int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(w, path, false)
	if p.state.Tries == nil {
		p.state.Tries = map[Path]TryState{}
	}
	try := p.state.Tries[path]
	p.state.Tries[path] = TryState{Attempt: attempt, Attempts: try.Attempts, BackoffMS: try.BackoffMS, Input: try.Input}
	p.track(path)
}

// handling enters that the try step at path, on w, is running its handler,
// which reads failure as `steps.<id>.error`, with its account in rec, and
// drops what its body entered.
func (p *persister) handling(rec *record, w *walk, step hatua.Step, path Path, failure map[string]any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(w, path, true)
	if p.state.Tries == nil {
		p.state.Tries = map[Path]TryState{}
	}
	entered := p.state.Tries[path]
	try := TryState{Attempts: entered.Attempts, BackoffMS: entered.BackoffMS, Input: entered.Input, Handling: true, Error: copyMap(failure)}
	if p.session != nil {
		try.Record = rec.progress(w, step)
	}
	p.state.Tries[path] = try
	p.track(path)
}

// enterFrame enters the Block call at path, of block with params, whose
// variables are vars. Only a run with a Session stores the params, for the
// reason enterLoop stores its list only then.
func (p *persister) enterFrame(path Path, block string, params map[string]any, vars *variables) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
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
	p.mu.Lock()
	defer p.mu.Unlock()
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
	p.mu.Lock()
	defer p.mu.Unlock()
	return copyMap(p.state.Outcome)
}

// finish ends the run's persistence with its final commit, flushing the
// journal. A run that succeeded is marked so and scheduled succeeded, and is
// never resumed; one that failed is scheduled failed; one that waits is
// scheduled parked on the condition its parked Step set; a cancelled one stays
// running, so it is due again.
func (p *persister) finish(ctx context.Context, status Status) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch status {
	case StatusSucceeded:
		p.state.Status = StatusSucceeded
		p.schedule = ScheduleSucceeded
	case StatusFailed:
		p.schedule = ScheduleFailed
	case StatusWaiting:
		p.schedule = ScheduleParked
	}
	return p.commitLocked(ctx)
}

// prune drops what the Run State holds beneath root, which w reached. It
// drops the attempt numbers there too when attempts is set, unless root is
// inside a try body w is still running, whose retry would run those Paths
// again.
//
// It visits root's descendants in the index and nothing else, so its work
// does not grow with what the run holds elsewhere.
func (p *persister) prune(w *walk, root Path, attempts bool) {
	attempts = attempts && !p.inBody(w, root)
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
	delete(p.state.Records, path)
	delete(p.state.Forks, path)
	delete(p.state.Loops, path)
	delete(p.state.Tries, path)
	delete(p.state.Frames, path)
	delete(p.state.Waits, path)
	p.dropFrameVars(path)
	p.dropForkVars(path)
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

// inBody reports whether path is the body of a try w is running, or inside
// one. A walk is inside every body the walk it branched from is running.
func (p *persister) inBody(w *walk, path Path) bool {
	for {
		for _, body := range p.bodies[w] {
			if path == body || path.within(body) {
				return true
			}
		}
		if w == nil {
			return false
		}
		w = w.from
	}
}

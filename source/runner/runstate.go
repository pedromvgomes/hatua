package runner

import (
	"strconv"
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

// RunState is what the engine persists of one run through a Session, so a
// worker that did not start the run can carry it on: everything a re-walk of
// the definition from the root needs to skip what has succeeded and reach
// what has not, as of the last Commit.
//
// It holds decisions, not only results. A host function may be impure, so
// what a run decided — the instant it runs at, the Branch a fork took, the
// list a `core.for_each` resolved, how many passes a `core.repeat` has run,
// what a `core.try` caught — is read back as stored, never computed again.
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
	out.Payload = copyMap(s.Payload)
	out.Run = copyMap(s.Run)
	out.Vars = copyMap(s.Vars)
	if s.Outputs != nil {
		out.Outputs = make(map[Path]map[string]any, len(s.Outputs))
		for path, output := range s.Outputs {
			out.Outputs[path] = copyMap(output)
		}
	}
	out.Forks = copyValue(s.Forks).(map[Path]int)
	out.Attempts = copyValue(s.Attempts).(map[Path]int)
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

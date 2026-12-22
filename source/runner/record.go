package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"sync"
	"time"

	hatua "hatua.dev/go"
	"hatua.dev/go/expressions"
)

// WithRecorder hands the Host the Workflow Execution of every run as it is
// built. emit is called synchronously with an independent deep copy of the
// record each time it changes: when the run starts, when each Step starts,
// completes or fails, when each pass of a loop starts and ends, and when the
// run ends. Nothing the run does afterwards changes a copy it has handed out,
// so emit may keep it.
//
// emit runs synchronously and one call at a time, so an emit that blocks holds
// up every Branch of a concurrent fork in the run at its next record change. A
// Host doing slow work in emit hands the copy off, through a channel or a
// queue.
//
// A run calls emit one call at a time, each copy after the one before it, but
// not always from the goroutine running the run: the record changes on
// whichever goroutine walks the Step that changed it. A Runner running
// several runs at once calls emit from each of them concurrently, so an emit
// that shares state across runs guards it itself.
func WithRecorder(emit func(hatua.Execution)) Option {
	return func(e *engine) { e.emit = emit }
}

// WithClock sets the wall clock a run's record reads for `started_at`,
// `finished_at` and every `duration_ms`; time.Now when not given. It is not
// the instant dt.now() reads, which RunInput.Now sets.
func WithClock(now func() time.Time) Option {
	return func(e *engine) { e.clock = now }
}

// SecretPlaceholder is what a run's record holds in place of the value of
// every field its Component Manifest declares `kind: secret`, in the
// `resolved_input` of each Step using it. The Handler receives the real value;
// the record, every copy WithRecorder hands out, and Result.Execution never
// carry it, so a secret never reaches run history.
const SecretPlaceholder = "***"

// secretKind is the field kind whose value the record never holds.
const secretKind = "secret"

// stampLayout is how the record writes an instant: UTC, to the millisecond.
const stampLayout = "2006-01-02T15:04:05.000Z07:00"

// record builds the Workflow Execution of one run while the run proceeds. A
// boardRun tells it when a Step starts, completes, fails or is skipped, at the
// places it already traces, so it never walks a Board of its own.
//
// Its `steps` are flat: the children of a `core.fork`'s Branches, and of a
// `core.try`'s body and handler, are listed after their container in the
// container's own list. Only a loop nests, through its iterations, each pass
// with a list of its own. A Block call is one entry, and the Steps of the
// Block are not listed.
//
// A list is entered with every Step in it `pending`. A Step is `running` from
// its start until it completes or fails; one still `pending` when the region
// holding it stops — a fork's untaken Branch, a try's handler that did not
// run, everything after a failure or a `core.end` — is `skipped`.
//
// Each walk enters a Step's account in the list it stands in: the run's root
// list, or the list of the innermost loop pass it is inside. A walk that
// branched from another stands, until it begins a pass of its own, in the list
// the walk it branched from stands in, which is where a fork's Branches are
// listed.
//
// Every method may be called from any walk's goroutine. mu guards the whole
// record, and is held while emit runs, so the copies emit receives are handed
// out one at a time and in the order the record changed. A blocked emit
// therefore holds mu, and with it every walk that next changes the record.
//
// A nil *record records nothing: the Steps of a Block run on a boardRun
// without one.
type record struct {
	mu    sync.Mutex
	clock func() time.Time
	emit  func(hatua.Execution)
	// byUse is the manifest each verb's fields are typed by, read for the
	// fields whose value the record masks.
	byUse    map[string]hatua.Manifest
	runID    string
	workflow hatua.WorkflowRef
	trigger  string
	payload  map[string]any
	status   hatua.RunStatus
	// outcome is the entries of the `core.end` that stopped the run, set as
	// the record ends.
	outcome map[string]any
	// err is why the run did not succeed, as the Step that stopped it records
	// it, set as the record ends; nil for a run that succeeded.
	err      *hatua.RunError
	started  time.Time
	finished time.Time
	root     *frame
	// lost reports whether an error is the run's own lost Session.
	lost func(error) bool
	// owner is the run's own identity, which tells its `core.fail`s and
	// `core.stop`s from another run's.
	owner *runOwner
	// passes is each loop pass a walk is inside, outermost first, by walk:
	// the innermost one's steps are the list that walk's Steps are found in.
	// A walk inside no pass of its own has no entry.
	passes map[*walk][]*iterationEntry
}

// frame is one flat list of Step entries: the run's `steps`, or one loop
// pass's. A Step id is unique on its Board, so it names one entry in a frame.
type frame struct {
	steps []*stepEntry
	byID  map[string]*stepEntry
}

// stepEntry is one Step's account in a frame.
type stepEntry struct {
	id      string
	status  hatua.StepStatus
	started time.Time
	// succeeded is the instant the Step's success was committed at, which
	// its account in the Run State was measured to; zero until then.
	succeeded  time.Time
	durationMS float64
	input      any
	output     any
	err        *hatua.RunError
	iterations []*iterationEntry
}

// iterationEntry is one pass of a loop.
type iterationEntry struct {
	index      int
	status     hatua.StepStatus
	started    time.Time
	durationMS float64
	err        *hatua.RunError
	steps      *frame
}

// newRecord starts the record of a run of def fired as in, which started at
// started, with every Step of the root list pending, and emits it. lost
// reports whether an error is the run's own lost Session, and owner marks the
// run's own `core.fail`s and `core.stop`s.
func newRecord(e *engine, def hatua.Definition, in RunInput, started time.Time, lost func(error) bool, owner *runOwner) *record {
	r := &record{
		clock:    e.clock,
		emit:     e.emit,
		byUse:    e.byUse,
		runID:    in.RunID,
		workflow: hatua.WorkflowRef{ID: def.ID, Version: def.Version},
		trigger:  in.Trigger,
		payload:  copyMap(normalizeMap(in.Payload)),
		status:   hatua.RunRunning,
		started:  started,
		root:     newFrame(def.Steps),
		lost:     lost,
		owner:    owner,
	}
	r.changed()
	return r
}

// newFrame is a frame holding list, and the flat children of every container
// in it, each pending.
func newFrame(list []hatua.Step) *frame {
	f := &frame{byID: map[string]*stepEntry{}}
	for _, step := range flatList(list) {
		entry := &stepEntry{id: step.ID, status: hatua.StepPending}
		f.steps = append(f.steps, entry)
		f.byID[step.ID] = entry
	}
	return f
}

// flatList is list with the flat children of each Step after it, depth first.
func flatList(list []hatua.Step) []hatua.Step {
	var out []hatua.Step
	for _, step := range list {
		out = append(out, step)
		out = append(out, flatChildren(step)...)
	}
	return out
}

// flatChildren is every Step listed flat after step: each Branch of a fork,
// and a try's body then its handler, in order, with their own flat children.
// A loop's body is recorded in its iterations, and a Block call's Steps not at
// all, so neither has flat children.
func flatChildren(step hatua.Step) []hatua.Step {
	switch step.Use {
	case hatua.ForkVerb:
		var out []hatua.Step
		for _, branch := range step.Branches {
			out = append(out, flatList(branch.Steps)...)
		}
		return out
	case hatua.TryVerb:
		return append(flatList(step.Steps), flatList(step.Handler)...)
	}
	return nil
}

// list is the list w stands in: the steps of the innermost loop pass it, or
// the walk it branched from, is inside, or the root list.
func (r *record) list(w *walk) *frame {
	for {
		if passes := r.passes[w]; len(passes) > 0 {
			return passes[len(passes)-1].steps
		}
		if w == nil {
			return r.root
		}
		w = w.from
	}
}

// entry is step's account in the list w stands in, or nil when there is none.
func (r *record) entry(w *walk, step hatua.Step) *stepEntry {
	return r.list(w).byID[step.ID]
}

// start marks step, walked by w, running.
func (r *record) start(w *walk, step hatua.Step) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entry(w, step)
	if entry == nil {
		return
	}
	*entry = stepEntry{id: entry.id, status: hatua.StepRunning, started: r.clock()}
	r.changed()
}

// finish marks step succeeded, or failed with err, and skips each of its
// flat children still pending: a Branch the fork did not take, a handler the
// try did not run, and whatever a failure or a `core.end` left unstarted.
func (r *record) finish(w *walk, step hatua.Step, err error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entry(w, step)
	if entry == nil {
		return
	}
	end := entry.succeeded
	if err != nil || end.IsZero() {
		end = r.clock()
	}
	entry.durationMS = since(entry.started, end)
	entry.status, entry.err = outcome(err, r.lost(err), r.owner)
	r.skip(w, flatChildren(step))
	r.changed()
}

// park marks step waiting: it parked the run, or holds the Step that did. Its
// flat children keep their status, so a Step not yet reached stays pending
// rather than skipped: the run carries on to it once it resumes.
func (r *record) park(w *walk, step hatua.Step) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entry(w, step)
	if entry == nil {
		return
	}
	entry.durationMS = since(entry.started, r.clock())
	entry.status, entry.err = hatua.StepWaiting, nil
	r.changed()
}

// cancelBefore marks step, which a cancelled run stopped before starting,
// failed with err: it is the Step the run stopped at, and the record has no
// other place to say why.
func (r *record) cancelBefore(w *walk, step hatua.Step, err error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entry(w, step)
	if entry == nil {
		return
	}
	entry.status, entry.err = outcome(err, r.lost(err), r.owner)
	r.changed()
}

// input records what step's `with:` map resolved to, with the value of each
// field step's manifest declares `kind: secret` replaced by
// SecretPlaceholder. resolved itself is left as it is: it is what the Handler
// receives.
func (r *record) input(w *walk, step hatua.Step, resolved map[string]any) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entry(w, step); entry != nil {
		entry.input = copyValue(expressions.Normalize(masked(resolved, r.byUse[step.Use])))
	}
}

// recordable reports whether the input a Step's record will hold, resolved
// masked and normalised, encodes as JSON. A run with a Store commits that
// record through the Store, which may serialise it with encoding/json; an
// input it cannot encode, such as an infinite or NaN number, would fail the
// commit after the Handler's side effect has run. It returns nil on a run
// without a Store.
func (p *persister) recordable(resolved map[string]any, manifest hatua.Manifest) error {
	if p == nil || p.session == nil {
		return nil
	}
	if _, err := json.Marshal(expressions.Normalize(masked(resolved, manifest))); err != nil {
		return fmt.Errorf("runner: the step's input cannot be recorded in the Run State: %w", err)
	}
	return nil
}

// masked is resolved with the value of every field manifest declares
// `kind: secret` replaced, whole, by SecretPlaceholder, so nothing nested in
// it survives either. A secret field left absent or null stays so: there is
// no value to hide, and a placeholder would claim one was given. resolved is
// returned unchanged when manifest declares no secret field it holds.
func masked(resolved map[string]any, manifest hatua.Manifest) map[string]any {
	var out map[string]any
	for _, field := range manifest.Fields {
		if field.Kind != secretKind || resolved[field.K] == nil {
			continue
		}
		if out == nil {
			out = maps.Clone(resolved)
		}
		out[field.K] = SecretPlaceholder
	}
	if out == nil {
		return resolved
	}
	return out
}

// output records what step recorded under `steps.<id>`.
func (r *record) output(w *walk, step hatua.Step, output map[string]any) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entry(w, step); entry != nil && output != nil {
		entry.output = copyValue(expressions.Normalize(output))
	}
}

// attempt returns a try's body, and the flat children of everything in it, to
// pending, so the record holds only the attempt that runs last. Before the first
// attempt every entry is already pending, so the call changes nothing.
func (r *record) attempt(w *walk, step hatua.Step) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, child := range flatList(step.Steps) {
		if entry := r.entry(w, child); entry != nil {
			*entry = stepEntry{id: entry.id, status: hatua.StepPending}
		}
	}
}

// skip marks each of steps, in the list w stands in, still pending skipped.
func (r *record) skip(w *walk, steps []hatua.Step) {
	for _, step := range steps {
		if entry := r.entry(w, step); entry != nil && entry.status == hatua.StepPending {
			entry.status = hatua.StepSkipped
		}
	}
}

// progress is step's account in the list w stands in, followed by the account
// of each Step listed flat after it, as they stand: what a resume restores of
// a container in progress. It is nil for a nil *record, and for a step the
// list does not hold.
func (r *record) progress(w *walk, step hatua.Step) []StepRecord {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accountLocked(w, step, true)
}

// loopProgress is the loop step's own account in the list w stands in, without
// its passes: what a Run State keeps of a loop in progress, whose own account
// does not change from one pass to the next. Leaving the passes out keeps a
// pass boundary's work from growing with the passes already run. It is nil for
// a nil *record, and for a step the list does not hold.
func (r *record) loopProgress(w *walk, step hatua.Step) []StepRecord {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entry(w, step)
	if entry == nil {
		return nil
	}
	own := *entry
	own.iterations = nil
	return []StepRecord{own.stored(true)}
}

// completed is progress for step succeeding at the instant at with output:
// step marked succeeded, and each Step listed flat after it still pending
// skipped, as finish marks them. finish measures step's success to at too, so
// the account a resume restores is the one an uninterrupted run's record
// holds. A loop's passes are kept by index, status, duration and error, without
// their body's accounts: a completed loop's entry stays in every later commit,
// so keeping the accounts would grow each commit with the passes run.
func (r *record) completed(w *walk, step hatua.Step, output map[string]any, at time.Time) []StepRecord {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	account := r.accountLocked(w, step, false)
	if account == nil {
		return nil
	}
	entry := r.entry(w, step)
	entry.succeeded = at
	own := &account[0]
	own.Status, own.Error = hatua.StepSucceeded, nil
	own.DurationMS = since(entry.started, at)
	if output != nil {
		own.Output = copyValue(expressions.Normalize(output))
	}
	for i := range account[1:] {
		if child := &account[i+1]; child.Status == hatua.StepPending {
			child.Status = hatua.StepSkipped
		}
	}
	return account
}

// accountLocked is progress for a caller holding mu. withBodies says whether a
// loop's passes keep their body's accounts.
func (r *record) accountLocked(w *walk, step hatua.Step, withBodies bool) []StepRecord {
	entry := r.entry(w, step)
	if entry == nil {
		return nil
	}
	account := []StepRecord{entry.stored(withBodies)}
	for _, child := range flatChildren(step) {
		if entry := r.entry(w, child); entry != nil {
			account = append(account, entry.stored(withBodies))
		}
	}
	return account
}

// restore enters each of account, as progress or completed made it, in place
// of the entry of the same id in the list w stands in. An entry keeps when it
// started, so one still running ends with the time it ran since.
func (r *record) restore(w *walk, account []StepRecord) {
	if r == nil || len(account) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.list(w)
	for _, stored := range account {
		if entry := list.byID[stored.ID]; entry != nil {
			restored := restoredEntry(stored)
			restored.started = entry.started
			*entry = *restored
		}
	}
	r.changed()
}

// stored is the entry as a Run State keeps it. Without bodies a loop's passes
// carry no Steps, and the pass bodies are never visited.
func (e *stepEntry) stored(withBodies bool) StepRecord {
	out := StepRecord{
		ID:         e.id,
		Status:     e.status,
		DurationMS: e.durationMS,
		Input:      copyValue(e.input),
		Output:     copyValue(e.output),
		Error:      storedError(e.err),
	}
	for _, pass := range e.iterations {
		stored := PassRecord{Index: pass.index, Status: pass.status, DurationMS: pass.durationMS, Error: storedError(pass.err)}
		if withBodies {
			for _, step := range pass.steps.steps {
				stored.Steps = append(stored.Steps, step.stored(true))
			}
		}
		out.Passes = append(out.Passes, stored)
	}
	return out
}

// restoredEntry is the entry stored keeps.
func restoredEntry(stored StepRecord) *stepEntry {
	entry := &stepEntry{
		id:         stored.ID,
		status:     stored.Status,
		durationMS: stored.DurationMS,
		input:      copyValue(stored.Input),
		output:     copyValue(stored.Output),
		err:        restoredError(stored.Error),
	}
	for _, pass := range stored.Passes {
		steps := &frame{byID: map[string]*stepEntry{}}
		for _, step := range pass.Steps {
			restored := restoredEntry(step)
			steps.steps = append(steps.steps, restored)
			steps.byID[restored.id] = restored
		}
		entry.iterations = append(entry.iterations, &iterationEntry{
			index: pass.Index, status: pass.Status, durationMS: pass.DurationMS, err: restoredError(pass.Error), steps: steps,
		})
	}
	return entry
}

func storedError(err *hatua.RunError) *RecordedError {
	if err == nil {
		return nil
	}
	return &RecordedError{Message: err.Message, Code: err.Code, Payload: copyMap(err.Payload)}
}

func restoredError(err *RecordedError) *hatua.RunError {
	if err == nil {
		return nil
	}
	return &hatua.RunError{Message: err.Message, Code: err.Code, Payload: copyMap(err.Payload)}
}

// beginPass starts pass index of loop, walked by w, with every Step of its
// body pending, and makes its list the one w stands in until endPass. It
// returns the pass and hands the Host nothing: the caller registers endPass for
// the pass, then announces it, so a recorder that panics on that first snapshot
// leaves no pass on the stack.
func (r *record) beginPass(w *walk, loop hatua.Step, index int) *iterationEntry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pass := &iterationEntry{index: index, status: hatua.StepRunning, started: r.clock(), steps: newFrame(loop.Steps)}
	if entry := r.entry(w, loop); entry != nil {
		entry.iterations = append(entry.iterations, pass)
	}
	if r.passes == nil {
		r.passes = map[*walk][]*iterationEntry{}
	}
	r.passes[w] = append(r.passes[w], pass)
	return pass
}

// announce hands the Host the record as it stands.
func (r *record) announce() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changed()
}

// endPass ends pass, which beginPass started on w: succeeded, or failed with
// err, and every Step of it still pending skipped. The pass's status is written
// and the pass leaves the stack before any Host call, the clock or the
// recorder, and a pass no longer on the stack is left alone. A Host callback
// that panics while the pass closes therefore leaves it closed, and cannot make
// a second call end the pass enclosing it.
func (r *record) endPass(w *walk, pass *iterationEntry, err error) {
	r.closePass(w, pass, func() {
		pass.status, pass.err = outcome(err, r.lost(err), r.owner)
		pass.steps.skipPending()
	})
}

// parkPass ends pass, which beginPass started on w, as waiting: a Step in it
// parked the run. Its Steps not yet reached stay pending, as park leaves a
// container's.
func (r *record) parkPass(w *walk, pass *iterationEntry) {
	r.closePass(w, pass, func() { pass.status, pass.err = hatua.StepWaiting, nil })
}

// closePass is endPass and parkPass, which mark pass's status through mark
// before it leaves the stack.
func (r *record) closePass(w *walk, pass *iterationEntry, mark func()) {
	if r == nil || pass == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	passes := r.passes[w]
	at := -1
	for i, p := range passes {
		if p == pass {
			at = i
		}
	}
	if at < 0 {
		return
	}
	mark()
	if len(passes) == 1 {
		delete(r.passes, w)
	} else {
		r.passes[w] = append(passes[:at:at], passes[at+1:]...)
	}
	pass.durationMS = since(pass.started, r.clock())
	r.changed()
}

// end closes the record, as settle does, and hands the Host the closed record.
func (r *record) end(status Status, ended map[string]any, failure error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleLocked(status, ended, failure)
	r.changed()
}

// settle closes the record without handing the Host anything: the run's
// status, its outcome, why it failed, when it finished, and every Step still
// pending skipped. failure is the error that stopped a run that did not
// succeed, recorded as outcome records it on a Step, so the run's `error` is
// the one its failing Step carries and is redacted alike. announce hands the
// Host the settled record.
//
// A run that waits has not finished: the record is `waiting`, with no
// `finished_at`, and every Step it has not reached stays pending.
func (r *record) settle(status Status, ended map[string]any, failure error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleLocked(status, ended, failure)
}

// settleLocked is settle for a caller holding mu.
func (r *record) settleLocked(status Status, ended map[string]any, failure error) {
	r.finished = r.clock()
	if status == StatusWaiting {
		r.status = hatua.RunWaiting
		return
	}
	r.outcome = copyMap(ended)
	r.status = hatua.RunFailed
	if status == StatusSucceeded {
		r.status = hatua.RunSucceeded
	} else if failure != nil {
		_, r.err = outcome(failure, r.lost(failure), r.owner)
	}
	r.root.skipPending()
}

// skipPending marks every entry still pending skipped, in every pass of every
// loop in the frame too.
func (f *frame) skipPending() {
	for _, entry := range f.steps {
		if entry.status == hatua.StepPending {
			entry.status = hatua.StepSkipped
		}
		for _, pass := range entry.iterations {
			pass.steps.skipPending()
		}
	}
}

// changed hands the Host a copy of the record, when it asked for one. Its
// caller holds mu, so emit runs one call at a time.
func (r *record) changed() {
	if r.emit != nil {
		r.emit(r.executionLocked())
	}
}

// execution is the record as a Workflow Execution, sharing nothing with it.
func (r *record) execution() hatua.Execution {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.executionLocked()
}

// executionLocked is execution for a caller holding mu.
func (r *record) executionLocked() hatua.Execution {
	x := hatua.Execution{
		RunID:     r.runID,
		Status:    r.status,
		Workflow:  r.workflow,
		Trigger:   &hatua.TriggerFired{ID: r.trigger, Payload: copyMap(r.payload)},
		StartedAt: stamp(r.started),
		Steps:     r.root.runs(),
		Outcome:   copyMap(r.outcome),
		Error:     copyError(r.err),
	}
	if r.status == hatua.RunSucceeded || r.status == hatua.RunFailed {
		x.FinishedAt = stamp(r.finished)
		x.DurationMS = since(r.started, r.finished)
	}
	return x
}

// runs is the frame's entries as StepRuns.
func (f *frame) runs() []hatua.StepRun {
	out := make([]hatua.StepRun, 0, len(f.steps))
	for _, entry := range f.steps {
		run := hatua.StepRun{
			ID:            entry.id,
			Status:        entry.status,
			DurationMS:    entry.durationMS,
			ResolvedInput: copyValue(entry.input),
			Output:        copyValue(entry.output),
			Error:         copyError(entry.err),
		}
		for _, pass := range entry.iterations {
			run.Iterations = append(run.Iterations, hatua.Iteration{
				Index:      pass.index,
				Status:     pass.status,
				DurationMS: pass.durationMS,
				Steps:      pass.steps.runs(),
				Error:      copyError(pass.err),
			})
		}
		out = append(out, run)
	}
	return out
}

// outcome is the status a Step or a pass ends with, and the error it records:
// succeeded with none when err is nil, failed with err otherwise. The record
// reaches whoever reads the run's history, so two failures are recorded with a
// fixed message rather than err's text. lost reports that err is the run's own
// lost Session, recorded with sessionLostMessage: its text carries the Store's
// error. A cancelled run is recorded with the message its *cancelError built:
// its text carries the context's cause, which is whatever the Host cancelled
// it with.
//
// A `core.fail` or `core.stop` owner raised is recorded with its own
// `message`, not the text of the error wrapping it, and its entries as the
// payload. Another run's, which a Handler returned, is an ordinary failure:
// recorded under the error's text, with no payload.
func outcome(err error, lost bool, owner *runOwner) (hatua.StepStatus, *hatua.RunError) {
	if err == nil {
		return hatua.StepSucceeded, nil
	}
	message := err.Error()
	var payload map[string]any
	var cancelled *cancelError
	switch {
	case lost:
		message = sessionLostMessage
	case errors.As(err, &cancelled):
		message = cancelled.recorded
	default:
		if raised, entries, ok := outcomeError(err, owner); ok {
			message, payload = raised, copyMap(entries)
		}
	}
	return hatua.StepFailed, &hatua.RunError{Message: message, Code: recordedCode(err, lost, owner), Payload: payload}
}

// recordedCode is the code the record gives err: ErrorCodeSessionLost when
// lost reports err as the run's own lost Session, ErrorCodeCancelled for a
// cancelled run, ErrorCodeRepeatCeiling for a breached repeat ceiling,
// ErrorCodeAttemptsLimit for a try whose `attempts` is above maxTryAttempts,
// ErrorCodeStop for a `core.stop` owner raised, and the error's type as
// errorType reads it otherwise — ErrorTypeFail for a `core.fail` owner raised,
// and ErrorTypeError for another run's `core.fail` or `core.stop`.
//
// A lost Session is checked first: it stops the run by cancelling its
// context, so its error is a *cancelError too.
func recordedCode(err error, lost bool, owner *runOwner) string {
	if lost {
		return ErrorCodeSessionLost
	}
	var cancelled *cancelError
	if errors.As(err, &cancelled) {
		return ErrorCodeCancelled
	}
	var ceiling *RepeatCeilingError
	if errors.As(err, &ceiling) {
		return ErrorCodeRepeatCeiling
	}
	var limit *attemptsLimitError
	if errors.As(err, &limit) {
		return ErrorCodeAttemptsLimit
	}
	if ownedStop(err, owner) != nil {
		return ErrorCodeStop
	}
	return errorType(err, owner)
}

// since is the milliseconds from start to end, never below 0.
func since(start, end time.Time) float64 {
	return max(0, float64(end.Sub(start))/float64(time.Millisecond))
}

// stamp writes t as the record writes an instant.
func stamp(t time.Time) string {
	return t.UTC().Format(stampLayout)
}

func copyError(err *hatua.RunError) *hatua.RunError {
	if err == nil {
		return nil
	}
	out := *err
	out.Payload = copyMap(err.Payload)
	return &out
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return copyValue(m).(map[string]any)
}

// copyValue is a deep copy of v: every map and slice in it, at any depth, is
// a new one of the same type. Anything else — a pointer, a struct — is copied
// as Go copies it, so a value behind a pointer, and a struct's pointer fields,
// are shared with the copy: a Handler that puts a pointer in its output treats
// it as immutable once returned.
func copyValue(v any) any {
	switch value := v.(type) {
	case nil:
		return nil
	case map[string]any:
		out := make(map[string]any, len(value))
		for k, item := range value {
			out[k] = copyValue(item)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = copyValue(item)
		}
		return out
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), copyAs(rv.Type().Elem(), iter.Value()))
		}
		return out.Interface()
	case reflect.Slice:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := range rv.Len() {
			out.Index(i).Set(copyAs(rv.Type().Elem(), rv.Index(i)))
		}
		return out.Interface()
	}
	return v
}

// copyAs is a deep copy of v, an element of type t.
func copyAs(t reflect.Type, v reflect.Value) reflect.Value {
	c := copyValue(v.Interface())
	if c == nil {
		return reflect.Zero(t)
	}
	return reflect.ValueOf(c)
}

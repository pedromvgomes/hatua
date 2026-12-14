---
about: "The runner marks a Run State finished only on success; a failed run leaves Status empty so Resume can re-run the failed step, and Resume refuses only a succeeded run"
saw:
  - source/runner/runstate.go
  - source/runner/resume.go
  - docs/adr/0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md
---
- `persister.finish` writes `Status = StatusSucceeded` only when the run succeeded
  (runstate.go:657-663); a failed or cancelled run's Run State keeps `Status == ""`, and its failed
  step's journal entry is flushed.
- `Engine.Resume` returns `ErrRunFinished` only for a stored succeeded status, so a failed run is
  resumable and re-runs the failed step with a higher attempt number. Recording `failed` as a
  finished status would make a failed run impossible to retry.
- A resumed `core.try` whose body was in flight restarts at attempt 1 (retry budget is Go-local, not
  persisted), so a try interrupted in a later attempt can run its body more times in total than an
  uninterrupted run (ADR 0035).

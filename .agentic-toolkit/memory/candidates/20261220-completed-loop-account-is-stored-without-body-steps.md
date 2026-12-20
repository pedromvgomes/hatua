---
about: "A completed loop's stored account keeps each pass's index, status, duration and error but no body Steps, because the entry stays in every later commit; a resumed record lists those passes with empty Steps"
saw:
  - source/runner/record.go
  - source/runner/runstate.go
  - source/runner/resume_test.go
  - docs/adr/0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md
---
- `record.completed` clears `Steps` on every pass of every loop entry in the account it returns for
  the Run State; the live record is unchanged. A root-level loop's entry in `RunState.Records` is not
  pruned before the run ends, so keeping the body accounts would grow every later commit with the
  passes run.
- A fork or try in progress still stores its `rec.progress` account, which can hold a completed
  loop's body accounts; they are not stripped there.
- The resume-at-every-commit tests accept a pass with no Steps only for a loop whose stored account is
  in `Records` at the resume commit; every other pass is compared whole. A container in progress at
  the resume reports its duration from the resume, so those tests use fixed clocks and compare no
  durations.

---
about: "A failed run's Run State is unfinished (empty Status), so only the Schedule from Session.Load tells a worker holding a stale Due result not to walk it again"
saw:
  - source/runner/resume.go
  - source/runner/store.go
  - source/runner/memorystore.go
  - source/runner/scheduler.go
---

A run that failed commits Schedule `failed` but its Run State keeps an empty `Status`, so `resumable`
(source/runner/resume.go) cannot refuse it the way it refuses a `succeeded` run with `ErrRunFinished`.
Two Runners that both saw the run in `Due` would therefore walk it twice. `Session.Load` returns the
Schedule beside the Run State (source/runner/store.go), and the worker's resume (`due` set) refuses a
stopped Schedule with `errRunStopped`; only `Runner.Resume` re-queues a failed run.

Likewise `Due` omits a run whose Session another worker holds live (source/runner/memorystore.go), so a
short `Due` batch does not prove a run left the queue: the scheduler's refused set
(source/runner/scheduler.go) forgets a run only after it has been absent from short batches for longer
than a Session TTL.

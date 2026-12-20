---
about: "Resume commits Schedule failed only for refusals every worker makes alike (no definition, invalid loop progress, an unresumable Branch); a definition the worker's SDK cannot load leaves the run due and is flagged InvalidRunStateError.WorkerDependent"
saw:
  - source/runner/resume.go
  - source/runner/errors.go
  - source/runner/store.go
---
- `resumable` hands `Resume` the loaded state only for refusals that do not depend on the worker, and
  `Resume` calls `stopUnresumable` (a Version+1 commit with `ScheduleFailed`) only when it has one.
  `snapshot` loads the stored definition with the worker's own `hatua.LoadDefinition`, so whether it
  loads depends on the SDK the worker was built with; failing the run for it would let an older
  worker end, for good, a run a newer one could resume during a rolling deploy.
- `InvalidDefinitionError` from `e.check` (this worker's Handlers and manifests) and
  `ErrSecretUnopenable` are worker-dependent too and commit nothing.
- A run no worker can load (damaged bytes, every worker on a stricter SDK) therefore stays due and,
  since its Schedule never changes, heads every `Store.Due` batch; the Host expires it, recognising it
  by `InvalidRunStateError.WorkerDependent`. The engine has no horizon after which it fails a run.
- `ErrRunFinished` is checked before `snapshot`, so a finished run with an unloadable definition is
  refused as finished and its stored Schedule is not rewritten.

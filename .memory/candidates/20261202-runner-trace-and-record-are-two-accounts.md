---
about: "Result.Steps (completion order, every try attempt and loop pass counted) and Result.Execution (last attempt only, containers stopped by core.end marked succeeded) are different accounts of a run, so the corpus asserts both expect.trace and expect.execution"
saw:
  - source/runner/result.go
  - source/runner/record.go
  - source/runner/conformance_test.go
  - source/conformance/runner/try-retries-until-the-body-succeeds.yaml
---
- `Result.Steps` lists Steps in the order they completed. A retried `core.try` body lists its Steps
  once per attempt, and a container whose children stopped at `core.end` is not listed. The record
  (`record.go`) keeps only the last attempt (`attempt()` resets the body's entries to pending) and
  shows a `core.end`-stopped container as `succeeded`, so neither order nor count can be rebuilt
  from it.
- Every corpus case in `source/conformance/runner/*.yaml` therefore carries both `expect.trace`
  and `expect.execution`; `conformance_test.go` fails a non-refused case with no `execution` block.
  Dropping `Result.Steps` means rewriting every `expect.trace`.

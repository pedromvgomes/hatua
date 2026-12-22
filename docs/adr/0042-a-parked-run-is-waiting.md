# A parked run is waiting

A run parked at `core.wait` or `core.signal` is neither running nor finished, and a person reading a
run needs to see which **Step** it is parked at. The **Workflow Execution** gains the status
`waiting` on the run and on the **Step**: the parked **Step**, and every container above it, carries
`waiting`. A **Block** call is a doorway into another **Board** and its **Steps** never appear in the
caller's record, so a run parked inside a **Block** shows the call itself as the waiting **Step**; the run is `running` again once it resumes and ends `succeeded` or `failed` as before. A
**Step** that was `waiting` becomes `succeeded`, or `failed` with the catchable error code
`signal_timeout` when a `core.signal` **Step**'s `timeout` passes. Cancellation is still `failed` with
code `cancelled`.

This supersedes the sentence in
[ADR-0035](0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md) that the
**Workflow Execution** has no `waiting` status. `waiting` is a status of the derived record; the
**Run State** stays opaque to the **Store** and the record stays derived from it, so the status
changes no persistence contract.

The **Run State** carries the run's start time and the record of each succeeded **Step** that a resume
does not rebuild, so a resumed run's **Workflow Execution** is continuous in its statuses and timing. A
**Loop** keeps no body for a pass that ended before the resume, so that pass appears as an index and a
`succeeded` status without its **Steps**: the **Run State** written at a pass boundary stays the same
size however many passes have run.

A `core.wait` or `core.signal` that can run inside a `concurrent` **Fork** **Branch** is an invalid
definition. A parked **Branch** needs a third **Branch** outcome and a per-**Branch** resume state, and
it would put every parked **Fork** under the `UnresumableBranchError` audit. Sequential **Forks**,
**Loops**, `core.try` bodies and handlers, and **Blocks** called from them already have stored cursors
and resume.

## Considered options

- **`waiting` on the run only**, the **Step** left `running`: the Executions view could not say which
  **Step** a waiting run is parked at.
- **`core.signal` has a timeout exit**, a second **Branch**-like region: it introduces a third
  multi-region container shape that the schema, layout, canvas and return analysis would all carry,
  where the catchable error reuses `core.try`.

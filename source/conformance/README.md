# conformance

Fixtures both the TypeScript and Go implementations must agree on.

This matters more than the codegen does. Generation guarantees the two languages
share a _shape_; nothing guarantees they share _behaviour_. The rules that decide
whether a workflow is valid — a required field left empty, a `ref` field with no
reference, a `core.return` in a branch of a concurrent fork, a connection whose
type does not match its field — are cross-field and manifest-dependent. None is
expressible in JSON Schema. Each is implemented once per language, and this
corpus is the only thing keeping those implementations honest.

The expression language's semantics are pinned here too, under `expression/`: an
evaluator that agrees on syntax but disagrees on, say, null coercion produces a
workflow that looks right in the builder and does the wrong thing in production.
Those scenarios have their own README, and their own harness — `make test` in
`tools/expression` runs both languages and compares how many scenarios each one
actually ran.

## Layout

```
definition/valid/*.yaml     must parse and validate clean
definition/invalid/*.yaml   must fail the SCHEMA; the expected result is in the
                            file's own `# expect:` header
definition/rules/*.yaml     documents that parse and are still wrong — a required
                            field empty, a fork with one branch, a block that
                            calls itself. Each scenario carries a definition and
                            the diagnostics both languages must report for it,
                            compared as a sorted set. A file's `about:` states
                            the rules its scenarios pin: fork-concurrency.yaml,
                            for one, is which branches a fork runs, where a
                            terminator may sit in them, and what crosses the
                            join
execution/*.yaml            must parse, the run-level `outcome` and `error` included
manifest/*.yaml             must parse; which schema a file is held to comes
                            from its own `kind`, since a Run Context is a
                            different file with a different shape. Also served
                            by the playground, which reads them at build time so
                            its Components tab shows the same catalogue both
                            SDKs are held to
expression/                 the {{ … }} language — see its own README
runner/*.yaml               behaviour cases for the Go runner alone: a definition, the
                            results its host Steps are scripted to return, what happens to
                            the run once it parks or ends (a `script:`), and the
                            status, step trace and error it must end with, and the Workflow
                            Execution it records: its `outcome`, its `error` with its
                            payload, and the state of every Step. Read
                            by source/runner's tests; the TypeScript side does not
                            load them
```

Invalid fixtures carry their expectation inline rather than in a sidecar file, so
a fixture and its expected result cannot drift apart.

## Runner scripted host results

A runner case's `host:` maps each Host verb, with its version, to the results its
Handler returns, one entry per call, in order. A Handler cannot tell which Step called it, so a
verb's list is shared by every Step that uses the verb, and every attempt of a
retried Step — by a `core.try` or by the Step's own `policy:` — consumes the
next entry. A call past the end of the list fails the case, so a list one entry
long also asserts the Handler was called once.

```yaml
host:
  component.crm.lookup@1:
    - output: { customer: cust-Ada }
    - error: { message: crm is busy, type: unavailable }
    - error: { message: no such customer, type: invalid, non_retryable: true }
```

An entry is an `output`, the Handler's result, or an `error`, which it fails
with. An error's `type` is what it names as `error.type`, `error` when left out.
`non_retryable: true` marks it as one no further attempt can change, so a Step's
`policy:` fails the Step at once instead of retrying it; it changes nothing
else about the error. A case cannot script a Handler that blocks, so a Step's
`timeout_ms` is not exercised here.

A fork without `concurrent: false` runs its Branches at the same time, so give
each Branch its own verb: calls to one verb are matched to its entries in the
order they arrive, which overlapping Branches do not fix. The trace lists a
concurrent fork's Branches in declaration order whichever finishes first. A case
does not assert what a Branch reached when a failed sibling cancelled it.

## Runner scripts

A run that reaches a `core.wait` or `core.signal` parks with the status
`waiting`, and a case's `expect.status` may be `waiting`: its record has the
status `waiting`, no `finished_at`, and the Step it is parked at `waiting`. A
case's `script:` says what happens to the run after that, one entry at a time.
The runner's clock moves only when an entry advances it, so a case is not timed.

```yaml
script:
  - { status: waiting }
  - { signal: { name: approval, payload: { by: Grace } }, status: succeeded }
```

An entry holds any of these actions, played in this order, and may end with a
check:

- **`restart: true`** replaces the Runner with a fresh one over the same Store.
  It carries on nothing by itself.
- **`advance: <ms>`** moves the clock forward.
- **`signal:`** delivers a Signal through `Runner.Signal`: a bare name, or
  `{ name, payload }`.
- **`resume: true`** calls `Runner.Resume`. A bare `resume` or `restart` is
  written for either alone.
- **`status:`** is the run's status once the entry has played. An entry with a
  `status` and no action only checks.
- **`refused:`** is a substring of the error the `signal` or `resume` must fail
  with, as a Signal to a succeeded run does. The run is not carried on.

After its actions, the run is carried on if the Store lists it as due, and the
entry waits for it to park, fail or succeed. A Signal its `core.signal` is not
waiting for, or an `advance` short of its wake time, leaves the run as it was;
a `core.signal` consumes the oldest Signal of its name already delivered. A
Signal and a deadline in one entry reach the run together, and the Signal wins.

`expect` holds what the run is after the last entry. Its `trace` lists the
Steps the last walk completed, which after a wake is the Steps it replayed in
the frame it was parked in and everything after, not the Steps of earlier walks.
A loop's record keeps the Steps of a pass only when the pass ended in the last
walk.

## Rule scenario inputs

A scenario under `definition/rules/` carries a `definition`, the `expect`ed
diagnostics, and optionally `manifests` (a file-level `manifests:` is the
default for every scenario that states none). Two more inputs stand for what the
Host supplies rather than what the document stores. Only the two harnesses —
`sdk/go/rules_test.go` and `packages/model/src/rules.conformance.test.ts` —
read these files, so no schema describes them; this section does.

- **`connections:`** — what the Host reports for each established connection, as
  `{ ref, type }` pairs. Absent and empty are different scenarios: absent is a
  checker that cannot describe a connection and leaves the two type-dependent
  codes unreported; empty is a Host answering that it has established none.
- **`functions:`** — the Host's own function declarations, as flat specs in the
  checker's shape:

  ```yaml
  functions:
    - namespace: crm
      name: score
      summary: Scores a customer.
      params:
        - { name: email, type: text }
        - { name: weight, type: number, description: How much it counts. }
      returns: number
  ```

  A spec states no qualified name: both harnesses derive it as
  `namespace.name`. A parameter's `description`, `optional` and `variadic` may
  be left out and read as empty and false. Absent and empty read the same — a
  caller with no Host functions, where a Template may call only Hatua's.

# Outcome nodes end a run with a payload and one error shape

`core.end` ends a run succeeded, `core.fail` ends it failed with an error a `core.try` can catch,
and `core.stop` ends it failed with an error nothing can catch. Each carries a payload. This
decision fixes the payload's shape, how a payload becomes an error, and where the ending is
recorded.

## The payload is a map field

Each verb declares an `outcome` field of kind `map`: typed key/value entries resolved and
type-checked by the same slot machinery `core.map` uses
([ADR-0006](0006-schemas-are-the-source-of-truth.md)). `core.fail` and `core.stop` also declare a
required text `message`. `outcome` is optional on all three.

A single free-form object field was rejected: it needs a new field kind or an untyped escape hatch,
and templates inside it are not checked per entry.

## One error shape, with a payload

The error a failed run carries and the `error` binding of `core.try`
([ADR-0013](0013-control-flow-nests.md)) gain a `payload` member beside the existing ones.

| | `core.try` `error` | record error |
|---|---|---|
| `message` | the Step's `message` | the Step's `message` |
| `type` / `code` | `fail` or `stop` | `fail` or `stop` |
| `step` | the outcome Step's id | not present |
| `payload` | the `outcome` entries as an object | the `outcome` entries as an object |

A handler reads `{{steps.<try id>.error.payload.<key>}}`. The payload of a caught failure cannot be
typed from the handler, since any failure may reach it, so its members resolve as untyped.

Flattening the payload into `message` was rejected: it makes the payload unqueryable, and a payload
only on the record would leave a handler unable to read what the definition put in the failure it
catches.

## `core.stop` is uncatchable by name

`core.stop` raises its own error type, which `isCatchable` names beside the repeat ceiling and a
cancel, so a `core.try` neither runs its handler nor retries it. Like them it ends the run `failed`
with no new status value. A Host-returned error cannot claim it, because the type is the runner's.

## The ending is recorded on the run

The execution record gains an optional run-level `outcome` (set when `core.end` ends the run) and
`error` (`message`, `code`, optional `payload`; set when the run fails by any cause). The runner's
`Result` carries the outcome and `RunState` persists it, so a finished run reads the same after a
reload. A Host reads how a run ended without scanning Steps.

## Resume

`core.end`, `core.fail` and `core.stop` never replay a committed output: each re-evaluates its
payload from the restored variables, as `core.end` and `core.return` already do
([ADR-0035](0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)). A run that
ended by `core.fail` or `core.stop` keeps an empty `RunState` status like any failed run, so
resuming it raises the same error again. A `core.stop` that finished the run as failed was rejected:
it adds a status to `RunState` and to the Store contract for a run whose resume would fail
identically.

## The outcome nodes end a path

`core.return`, `core.end`, `core.fail` and `core.stop` are the path terminators. A Step after one in
the same list is unreachable (`STEP_AFTER_END`; `STEP_AFTER_RETURN` stays for `core.return`), and a
Block path that ends in one discharges its `core.return` obligation. A `core.try` still terminates
the path only when its body and its handler each end in a terminator, so a body ending in
`core.fail` does not terminate the path when the handler does not. A call to a Block never
terminates the caller's path: validation does not cross Boards.

`STEP_AFTER_END` blocks publish, like `STEP_AFTER_RETURN`, and the runner refuses any definition the
validator rejects. A Published Version holding a Step after a `core.end`, `core.fail` or `core.stop`
in the same list (the root Board included) is therefore refused by the engine's Run and Resume with
an `InvalidDefinitionError` naming the Step; the Host republishes it without the unreachable Step.
Treating the code as advisory in the runner was rejected: the engine starts only definitions the
validator accepts.

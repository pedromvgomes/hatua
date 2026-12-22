# schemas

Hand-authored JSON Schema, in YAML. **This is the source of truth for the contract** — the zod in
`packages/schema/src/generated/` and the Go structs in `sdk/go/` are both generated from here and
must never be edited directly.

## Why not author in zod

Zod is far pleasanter to write, and it was the original plan. It does not survive the round trip:

| Rule                                     | Survives `z.toJSONSchema()`                                         |
| ---------------------------------------- | ------------------------------------------------------------------- |
| `minLength`, `enum`, `required`, min/max | yes                                                                 |
| Custom error messages                    | **dropped silently**                                                |
| `.refine()` cross-field rules            | **dropped silently — no error, even with `unrepresentable: "any"`** |

A dropped refinement is not a cosmetic loss. It means the Go SDK _accepts_ input the TypeScript
builder rejects: a workflow that fails validation in the editor and passes in the runner. Authoring
once, here, removes that whole class of divergence.

## What this cannot express

Shape only. The validation rules that matter most are cross-field and manifest-dependent, and none
of them belongs in a schema:

- a required field left empty
- a `ref` field with no reference
- a `concurrent` key on a Step that is not a `core.fork` (`CONCURRENT_ON_NON_FORK`)
- a `core.return` or `core.end` inside a branch of a concurrent fork (`RETURN_IN_CONCURRENT_BRANCH`)
- a `use` outside the grammar — `core.<verb>@N`, `component.<dotted path>@N` or `block.<slug>`,
  with N a positive integer and no version on a `block.` (`COMPONENT_MALFORMED`)
- a `core.wait` or `core.signal` inside a branch of a concurrent fork (`WAIT_IN_CONCURRENT_BRANCH`)
- a `core.wait` with both or neither of `for` and `until` (`WAIT_DURATION_AMBIGUOUS`)
- a literal `until` that is not an RFC 3339 date-time, or a literal `for` or `timeout` that is not a
  number above zero (`WAIT_VALUE_INVALID`)
- an empty loop
- a `conn` field pointing at a connection whose type does not match its `conn_type`
- a connection with a null `ref` (blocks publish, not editing)

Those live in `@hatua/model`, are implemented once per language, and are kept honest by
`../conformance/` — which matters more than the codegen does.

A Step carries `concurrent` as a structural boolean beside `branches`, not under `with:`. Absent
means true: the branches whose `when` holds run at the same time, and `concurrent: false` runs them
one after another in declaration order. A branch with no `when` always runs, so selection (`when`)
and timing (`concurrent`) are separate settings (ADR-0039).

## Data, not schema

Three files here are not schemas but data the SDKs carry, generated into both languages from one
source so neither can drift from the other:

- `definition-diagnostics.yaml` — the document's diagnostic codes and what each blocks, emitted to
  `packages/model/src/generated/diagnostics.ts` and `sdk/go/diagnostics.gen.go`.
- `core-manifests.yaml` — the Component Manifests for the verbs under `core.`: the twelve step verbs
  (`core.fork`, `core.repeat`, `core.for_each`, `core.try`, `core.end`, `core.fail`,
  `core.stop`, `core.map`, `core.set_var`, `core.return`, `core.wait`, `core.signal`) and the two triggers (`core.manual`, `core.schedule`). No Host
  may declare a `core.` verb (ADR-0014), so Hatua ships these itself. The file is validated
  against `component-manifest.schema.yaml` at generation time and emitted as `coreManifests` in
  `packages/schema/src/generated/core.ts` and as `coreManifests` in `sdk/go/core.gen.go`.

  Everything in it is rendered to an end user, so its names, blurbs, labels and hints follow the
  same rule as any other on-screen copy. The schema has no field defaults: where an empty field
  means a value, the hint says which and the placeholder shows it.
- `timezones.yaml` — the IANA time zone names a schedule may name (ADR-0044): every name in one
  tzdata release's `zone.tab` and `backward` files, plus `UTC`. It is emitted as `timeZones` in
  `packages/schema/src/generated/timezones.ts` and behind `TimeZones()` in
  `sdk/go/timezones.gen.go`. It is not edited by hand: from `source/`,
  `node tools/codegen/src/refresh-timezones.js <release>` writes it from that release, and its
  `release` key records which one it holds.

## Regenerating

```sh
pnpm codegen     # every file above -> packages/schema, packages/model and sdk/go
```

CI regenerates and fails on any diff, so a stale committed artefact cannot merge.

# Core trigger contracts

A **Trigger** has no code in Hatua: it declares what starts a workflow and what that start hands over.
The two triggers Hatua ships, `core.manual` and `core.schedule`, are Component Manifests the SDKs
supply ([ADR-0014](0014-namespace-roots-are-closed.md)). This decision fixes what each one declares.
Hatua never executes either; it defines the contract a runner honours and a builder reads.

## `core.manual`: the payload is declared per workflow

A manual start carries whatever the person starting it fills in, and that differs for every workflow,
so the manifest cannot list it. The workflow does:

```yaml
triggers:
  - id: by_hand
    use: core.manual@1
    with:
      inputs:
        - { k: customer, label: Customer, t: text }
        - { k: items,    label: Items,    t: list, of: [ { k: sku, label: SKU, t: text } ] }
```

`with.inputs` is a list of `{k, label, t, of}`, the Declaration shape a **Block**'s `params` use. The
trigger's outputs are derived from it, one per entry, the way `core.map`'s outputs come from its
entries; the manifest itself declares none. `{{triggers.by_hand.customer}}` reads one.

Three diagnostics, all publish-blocking, hold the shape (`source/schemas/definition-diagnostics.yaml`):

- `TRIGGER_INPUT_KEY_MISSING` — an entry with no usable `k`. Nothing could address it, so it is left
  out of the outputs and the rest of the entry is not checked.
- `TRIGGER_INPUT_KEY_DUPLICATE` — a second entry under one `k`. The first wins and is the output the
  trigger carries; every later one is reported.
- `TRIGGER_INPUT_TYPE_INVALID` — a `t` that is absent or not one of `text`, `number`, `boolean`,
  `datetime`, `object`, `list`. The input stays in the outputs, typed `unknown`, so a step reading it
  is not also told the reference names nothing. `item` is outside the set because an input is not the
  output of anything.

## `core.schedule`: a cron and the zone it is read in

- `cron` — five fields, required.
- `timezone` — an IANA name, optional, UTC when absent. The zone the cron is read in.
- One output, `at`: the instant the run was scheduled for, a `datetime`, always UTC whatever
  `timezone` says.

A cron expression has no meaning until it is placed in a zone: `0 7 * * 1-5` is a different instant in
Lisbon and in Tokyo. The zone therefore belongs with the cron.

The rejected alternative is a schedule that is UTC only, leaving the author to convert. "7:00 local"
is not a fixed UTC time: under daylight saving it moves by an hour twice a year, so a UTC cron that
is right in winter fires an hour off in summer, and the author learns it from a missed run. Reading
the cron in the author's zone is the only way "7:00" stays 7:00. `at` is UTC regardless, so what a
step receives is one unambiguous instant.

## Consequences

- **Defaults live in prose.** The manifest schema has no `default` on a field. Where absence means a
  value, the field's placeholder shows it and its hint says it (`UTC`, once), and a runner applies the
  same value.
- **`inputs` is a `map` field holding declarations.** `core.manual` declares `inputs` as a
  `map`-kind field with `entry_types`, because `map` is the kind whose value decides a step's
  outputs. Its entries are declarations, not map entries, so the kind is borrowed rather than
  accurate. A dedicated field kind for a list of declarations would say what it is; it is not
  introduced because it would be a second way to spell what a Block's `params` already are, for one
  verb. It is a known wart, not a settled design.

import { parseWorkflow, type WorkflowDocument } from '@hatua/document'
import { describe, expect, it } from 'vitest'
import type { EditCommand } from './command'
import { sequence } from './command'
import {
  addTrigger,
  addTriggerInput,
  declareConnection,
  removeTrigger,
  removeTriggerInput,
  renameTriggerInput,
  restoreContent,
  setTriggerField,
  setTriggerInputLabel,
  setTriggerInputType,
  setTriggerName,
  setWorkflowName,
  setWorkflowSlug,
} from './workflow'

/**
 * The identity and Trigger commands against a document directly.
 *
 * A Trigger is not a Step: it is one entry of a top-level list, reachable by id
 * and nothing else. `removeStep` cannot find one, `walkSteps` does not yield
 * one, and neither can this file's commands reach into `steps:`.
 */

const SOURCE = `# Runs before anyone is awake.
id: wf_morning
name: "Morning inbox triage"
version: 4
status: draft

triggers:
  # Every weekday at six.
  - id: t1
    use: component.schedule.cron@1
    name: "Every morning"
    with:
      at: "0 6 * * 1-5"
  - id: t2
    use: component.email.received@1
    name: "When mail arrives"

steps:
  - id: s1
    use: component.email.fetch@1
`

const apply = (yaml: string, ...commands: EditCommand[]): WorkflowDocument => {
  const document = parseWorkflow(yaml)
  for (const command of commands) command.apply(document)
  return document
}

const definitionOf = (yaml: string) => {
  const projected = parseWorkflow(yaml).validate()
  if (!projected.success) throw new Error(projected.error.issues[0]?.message)
  return projected.data
}

describe('identity', () => {
  it('renames the workflow, keeping the quoting the user wrote', () => {
    // Hatua does not own the file's formatting (ADR-0001), so a rename must not
    // arrive as a change of quoting style as well.
    const text = apply(SOURCE, setWorkflowName('Overnight triage')).toString()
    expect(definitionOf(text).name).toBe('Overnight triage')
    expect(text).toContain('name: "Overnight triage"')
  })

  it('sets the slug, which is the `id:` key the top bar renders', () => {
    const text = apply(SOURCE, setWorkflowSlug('overnight-triage')).toString()
    expect(definitionOf(text).id).toBe('overnight-triage')
  })

  it('leaves everything around it alone', () => {
    const text = apply(
      SOURCE,
      setWorkflowName('Overnight triage'),
      setWorkflowSlug('overnight-triage'),
    ).toString()

    expect(text).toContain('# Runs before anyone is awake.')
    expect(text).toContain('# Every weekday at six.')
    expect(text).toContain('at: "0 6 * * 1-5"')
    // Key order is the user's, and neither command reorders the mapping.
    expect(text.indexOf('id:')).toBeLessThan(text.indexOf('name:'))
  })
})

describe('addTrigger', () => {
  it('appends and mints the next free id', () => {
    const text = apply(
      SOURCE,
      addTrigger({ use: 'component.http.webhook@1', name: 'On a call' }),
    ).toString()
    const triggers = definitionOf(text).triggers ?? []

    expect(triggers.map((t) => t.id)).toEqual(['t1', 't2', 't3'])
    expect(triggers[2]?.use).toBe('component.http.webhook@1')
    expect(triggers[2]?.name).toBe('On a call')
  })

  it('keeps minting past the ids the document already has', () => {
    let text = SOURCE
    for (let n = 0; n < 3; n++)
      text = apply(text, addTrigger({ use: 'component.http.webhook@1' })).toString()

    expect((definitionOf(text).triggers ?? []).map((t) => t.id)).toEqual([
      't1',
      't2',
      't3',
      't4',
      't5',
    ])
  })

  it('writes `id`, `use`, `name` in the order the schema documents them', () => {
    // A Workflow Definition lives in the Host's repository and a person reads
    // the diff.
    const text = apply(
      SOURCE,
      addTrigger({ use: 'component.http.webhook@1', name: 'On a call' }),
    ).toString()
    const added = text.slice(text.indexOf('- id: t3'))
    expect(added.indexOf('use:')).toBeLessThan(added.indexOf('name:'))
  })

  it('writes the values it is given under `with:`, and no `with:` for none', () => {
    const use = 'core.schedule@1'
    const text = apply(
      SOURCE,
      addTrigger({ use, name: 'Nightly', with: { timezone: 'Europe/Lisbon' } }),
      addTrigger({ use, with: {} }),
    ).toString()
    const [, , filled, empty] = definitionOf(text).triggers ?? []

    expect(filled?.with).toEqual({ timezone: 'Europe/Lisbon' })
    expect(empty).not.toHaveProperty('with')
    expect(text).toContain('    name: Nightly\n    with:\n      timezone: Europe/Lisbon')
  })

  it('creates `triggers:` in its schema position when the document has none', () => {
    const bare = 'id: wf\nname: n\nversion: 1\nstatus: draft\nsteps: []\n'
    const text = apply(bare, addTrigger({ use: 'component.schedule.cron@1' })).toString()

    expect(text.indexOf('triggers:')).toBeGreaterThan(text.indexOf('status:'))
    expect(text.indexOf('triggers:')).toBeLessThan(text.indexOf('steps:'))
    expect(definitionOf(text).triggers?.[0]?.id).toBe('t1')
  })

  it('refuses a `triggers:` key holding something that is not a list', () => {
    // Half-typed, not absent. Replacing it would discard text the user is in
    // the middle of writing.
    const half = 'id: wf\nname: n\nversion: 1\nstatus: draft\ntriggers: tomorrow\nsteps: []\n'
    expect(() => apply(half, addTrigger({ use: 'component.schedule.cron@1' }))).toThrow(
      /not a list/,
    )
  })

  it('refuses a `triggers:` key written as a mapping, and leaves it intact', () => {
    // A mapping carries an `items` array too, so recognising a sequence by
    // shape accepts this — and the spliced node then makes the whole document
    // unserialisable, from a `toString()` no caller expects to fail.
    const mapping = 'id: wf\nname: n\nversion: 1\nstatus: draft\ntriggers:\n  cron: daily\n'
    const document = parseWorkflow(mapping)

    expect(() => addTrigger({ use: 'component.schedule.cron@1' }).apply(document)).toThrow(
      /not a list/,
    )
    expect(document.toString()).toBe(mapping)
  })

  it('keeps every comment in the file', () => {
    const text = apply(SOURCE, addTrigger({ use: 'component.http.webhook@1' })).toString()
    expect(text).toContain('# Runs before anyone is awake.')
    expect(text).toContain('# Every weekday at six.')
  })
})

describe('removeTrigger', () => {
  it('removes the one named and leaves its neighbour', () => {
    const text = apply(SOURCE, removeTrigger('t2')).toString()
    expect((definitionOf(text).triggers ?? []).map((t) => t.id)).toEqual(['t1'])
  })

  it('labels adding a Trigger by its verb without the version', () => {
    expect(addTrigger({ use: 'component.schedule.cron@1' }).label).toBe(
      'Add component.schedule.cron',
    )
  })

  it('takes the comment above it, rather than leaving it to label the next one', () => {
    const text = apply(SOURCE, removeTrigger('t1')).toString()
    expect((definitionOf(text).triggers ?? []).map((t) => t.id)).toEqual(['t2'])
    expect(text).not.toContain('# Every weekday at six.')
    expect(text).toContain('# Runs before anyone is awake.')
  })

  it('throws for a Trigger that is not there, so the store records nothing', () => {
    expect(() => apply(SOURCE, removeTrigger('t9'))).toThrow(/no trigger with id/i)
  })

  it('cannot reach a Step, because a Trigger is not one', () => {
    expect(() => apply(SOURCE, removeTrigger('s1'))).toThrow(/no trigger with id/i)
    expect(definitionOf(apply(SOURCE).toString()).steps).toHaveLength(1)
  })
})

describe('setTriggerName', () => {
  it('renames without disturbing the comments or the id a Reference points at', () => {
    const text = apply(SOURCE, setTriggerName('t1', 'Weekday mornings')).toString()
    const [first] = definitionOf(text).triggers ?? []

    expect(first?.name).toBe('Weekday mornings')
    expect(first?.id).toBe('t1')
    expect(text).toContain('# Every weekday at six.')
    expect(text).toContain('at: "0 6 * * 1-5"')
  })

  /*
   * The other door onto the same defect the Block name guards: writing a scalar
   * beside a collection already under the key leaves two `name:` pairs in one
   * mapping. `yaml` resolves that last-wins, so the document still projects and
   * nothing downstream reports it — and the next open of the file throws out of
   * `toString()`.
   */
  it('refuses to rename a Trigger whose `name:` holds a collection', () => {
    const handWritten = `id: wf
name: n
version: 1
status: draft

triggers:
  - id: t1
    use: component.schedule.cron@1
    name:
      - a list somebody wrote by hand

steps: []
`
    const document = parseWorkflow(handWritten)
    expect(() => setTriggerName('t1', 'Weekday mornings').apply(document)).toThrow(/not a scalar/i)
    expect(document.toString()).toBe(handWritten)
  })
})

describe('setTriggerField', () => {
  it('writes into `with:` under the manifest’s key', () => {
    const text = apply(SOURCE, setTriggerField('t1', 'at', '0 7 * * *')).toString()
    expect((definitionOf(text).triggers ?? [])[0]?.with?.at).toBe('0 7 * * *')
  })

  it('creates `with:` for a Trigger that has none yet', () => {
    const text = apply(SOURCE, setTriggerField('t2', 'folder', 'INBOX')).toString()
    expect((definitionOf(text).triggers ?? [])[1]?.with?.folder).toBe('INBOX')
  })

  it('stores a Template verbatim, holes and all', () => {
    const text = apply(SOURCE, setTriggerField('t2', 'folder', '{{ var.mailbox }}')).toString()
    expect((definitionOf(text).triggers ?? [])[1]?.with?.folder).toBe('{{ var.mailbox }}')
  })
})

describe('setTriggerField on a value that is not a scalar', () => {
  const half = (value: string) =>
    `id: wf\ntriggers:\n  - id: t1\n    use: core.manual@1\n    with: ${value}\nsteps: []\n`

  it.each([
    ['a list', '{ inputs: [ { k: a } ] }', /not a scalar/],
    ['a mapping', '{ inputs: { k: a } }', /not a scalar/],
    ['a `with:` that is a list', '[ a ]', /not a mapping/],
    ['a `with:` that is text', 'tomorrow', /not a mapping/],
  ])('refuses %s and leaves it intact', (_what, value, message) => {
    const document = parseWorkflow(half(value))
    const before = document.toString()
    expect(() => setTriggerField('t1', 'inputs', 'x').apply(document)).toThrow(message)
    expect(document.toString()).toBe(before)
  })
})

describe('the inputs of a manual Trigger', () => {
  /** A blank entry at 1 and a repeated key at 3, which only a raw position tells apart. */
  const MANUAL = `id: wf
name: n
version: 1
status: draft

triggers:
  - id: t1
    use: core.manual@1
    with:
      inputs:
        # Who it is for.
        - { k: customer, label: "Customer", t: text }
        - { k: "", label: Blank, t: text }
        - k: items
          label: Items
          t: list
          of: [ { k: sku, label: SKU, t: text } ]
          note: mine
        - { k: customer, label: Again, t: number }
        -
  - id: t2
    use: core.manual@1
    with:
      inputs: [ { k: customer, label: Customer, t: text } ]

vars:
  - { key: who, t: text, value: "{{ triggers.t1.customer }}" }

blocks:
  - id: b
    steps:
      - { id: s1, use: component.x@1, with: { a: "{{ triggers.t1.customer }}" } }

steps:
  - id: s1
    use: core.fork@1
    branches:
      - label: Yes
        when: '{{ triggers.t1["customer"] == "x" }}'
        steps:
          - id: s2
            use: component.x@1
            with:
              a: Hi {{ triggers["t1"].customer }}
              b: "{{ triggers.t2.customer }}"
              c: "{{ triggers.t1.items[].sku }}"
`

  type Entry = Record<string, unknown> | null
  const inputsOf = (document: WorkflowDocument): Entry[] =>
    document.ast.toJS().triggers[0].with.inputs
  const readers = (document: WorkflowDocument) => {
    const text = document.toString()
    return text.slice(text.indexOf('vars:'))
  }

  it('adds one last, past a blank entry', () => {
    const document = apply(MANUAL, addTriggerInput('t1', { k: 'due', label: 'Due', t: 'datetime' }))
    expect(inputsOf(document)).toHaveLength(6)
    expect(inputsOf(document)[5]).toEqual({ k: 'due', label: 'Due', t: 'datetime' })
  })

  it.each(['', '    with:\n', '    with:\n      inputs:\n', '    with:\n      inputs: []\n'])(
    'adds the first one to a Trigger holding %j',
    (held) => {
      const bare = `id: wf\ntriggers:\n  - id: t1\n    use: core.manual@1\n${held}steps: []\n`
      const document = apply(bare, addTriggerInput('t1', { k: 'a', label: 'A', t: 'text' }))
      expect(inputsOf(document)).toEqual([{ k: 'a', label: 'A', t: 'text' }])
      expect(document.toString()).toContain('inputs:\n        - k: a\n')
    },
  )

  it('refuses to replace an `inputs:` that is not a list', () => {
    const half =
      'id: wf\ntriggers:\n  - id: t1\n    use: core.manual@1\n    with: { inputs: { k: a } }\n'
    expect(() => apply(half, addTriggerInput('t1', { k: 'b', label: 'B', t: 'text' }))).toThrow(
      /not a list/,
    )
  })

  it.each(['', 'two words', '1st', 'a-b'])('refuses %j as a key', (k) => {
    expect(() => apply(MANUAL, addTriggerInput('t1', { k, label: 'L', t: 'text' }))).toThrow(
      /not a usable name/,
    )
    expect(() => apply(MANUAL, renameTriggerInput('t1', 0, k))).toThrow(/not a usable name/)
  })

  it('refuses a key another input holds', () => {
    expect(() =>
      apply(MANUAL, addTriggerInput('t1', { k: 'items', label: 'L', t: 'text' })),
    ).toThrow(/already exists/)
    expect(() => apply(MANUAL, renameTriggerInput('t1', 0, 'items'))).toThrow(/already exists/)
  })

  it('removes the one at a raw position, leaving what read it', () => {
    const document = apply(MANUAL, removeTriggerInput('t1', 2))
    expect(inputsOf(document).map((entry) => entry?.label)).toEqual([
      'Customer',
      'Blank',
      'Again',
      undefined,
    ])
    expect(readers(document)).toContain('{{ triggers.t1.items[].sku }}')
  })

  it('renames the key and every Reference to it, on every Board', () => {
    const document = apply(MANUAL, renameTriggerInput('t1', 0, 'client'))
    expect(inputsOf(document)[0]).toEqual({ k: 'client', label: 'Customer', t: 'text' })

    const expected = readers(apply(MANUAL))
      .replaceAll('triggers.t1.customer', 'triggers.t1.client')
      .replace('"customer"', '"client"')
      .replace('triggers["t1"].customer', 'triggers["t1"].client')
    expect(readers(document)).toBe(expected)
    expect(expected).toContain('{{ triggers.t2.customer }}')
    expect(document.toString()).toContain('# Who it is for.')
  })

  it.each([
    ['a later duplicate', 3],
    ['a blank entry', 1],
    ['a bare `-`', 4],
  ])('rewrites nothing when renaming %s', (_what, index) => {
    const document = apply(MANUAL, renameTriggerInput('t1', index, 'client'))
    expect(inputsOf(document)[index]?.k).toBe('client')
    expect(readers(document)).toBe(readers(apply(MANUAL)))
  })

  it('sets the label and the type, keeping every other key', () => {
    const document = apply(
      MANUAL,
      renameTriggerInput('t1', 2, 'lines'),
      setTriggerInputLabel('t1', 2, 'Lines'),
      setTriggerInputType('t1', 2, 'object'),
    )
    expect(inputsOf(document)[2]).toEqual({
      k: 'lines',
      label: 'Lines',
      t: 'object',
      of: [{ k: 'sku', label: 'SKU', t: 'text' }],
      note: 'mine',
    })
  })

  it('refuses to write over a list or a mapping', () => {
    const odd = `id: wf
triggers:
  - id: t1
    use: core.manual@1
    with:
      inputs:
        - { k: [ a ], label: { en: A }, t: [ text ] }
        - customer
`
    const document = parseWorkflow(odd)
    const before = document.toString()
    for (const command of [
      renameTriggerInput('t1', 0, 'b'),
      setTriggerInputLabel('t1', 0, 'B'),
      setTriggerInputType('t1', 0, 'text'),
    ]) {
      expect(() => command.apply(document)).toThrow(/not a scalar/)
    }
    expect(() => setTriggerInputLabel('t1', 1, 'B').apply(document)).toThrow(/not a mapping/)
    expect(document.toString()).toBe(before)
  })

  it('refuses a position or a Trigger that is not there', () => {
    expect(() => apply(MANUAL, setTriggerInputLabel('t1', 9, 'L'))).toThrow(/no input at/i)
    expect(() => apply(MANUAL, removeTriggerInput('t1', 9))).toThrow(/no entry at/i)
    expect(() => apply(MANUAL, renameTriggerInput('t9', 0, 'a'))).toThrow(/no trigger with id/i)
  })
})

describe('naming a Trigger that was added without one', () => {
  it('writes `name:` under its `use:`, not after the fields it was filled in with', () => {
    // `addTrigger` writes `name:` only when it is given, so the first name a
    // caller sets is a key the mapping does not have — and appended it lands
    // below `with:`, away from the id and verb it identifies.
    const bare = 'id: wf\nname: W\nversion: 1\nstatus: draft\nsteps: []\n'

    // All three against ONE document, which is what the editing store does: it
    // holds the parsed document across every command and re-parses nothing.
    // Re-parsing between them hides the case entirely — `yaml`'s own `setIn`
    // builds the `with:` pair with a plain string key rather than a Scalar, and
    // a round trip through text turns it back into a Scalar. Held in memory it
    // stays a string, reads as an unrecognised key, and lands `name:` after it.
    const named = apply(
      bare,
      addTrigger({ use: 'component.email.received@1' }),
      setTriggerField('t1', 'folder', 'Inbox'),
      setTriggerName('t1', 'When mail arrives'),
    ).toString()

    expect(named).toContain(
      '  - id: t1\n    use: component.email.received@1\n    name: When mail arrives\n    with:',
    )
  })
})

describe('a document that does not project', () => {
  /*
   * The state ADR-0001 forces on every command: someone is halfway through
   * typing in Text Mode, so `toJSON()` throws — and that is exactly when they
   * are trying to edit their way out of it. Every command reads the loose
   * projection instead.
   */
  const HALF = 'name: half written\ntriggers:\n  - id: t1\n    use: component.schedule.cron@1\n'

  it('still finds a Trigger', () => {
    expect(parseWorkflow(HALF).validate().success).toBe(false)
    const text = apply(HALF, setTriggerName('t1', 'Named')).toString()
    expect(text).toContain('name: Named')
  })

  it('still adds and removes one', () => {
    const added = apply(HALF, addTrigger({ use: 'component.email.received@1' })).toString()
    expect(added).toContain('id: t2')
    expect(apply(added, removeTrigger('t1')).toString()).not.toContain('id: t1')
  })

  it('skips a bare `-` rather than compacting the list under it', () => {
    // A null item is what a user halfway through typing has, and the index a
    // command uses has to stay the index the document holds — filtering the
    // list first renumbers everything after the hole and removes the wrong one.
    const hole = 'triggers:\n  -\n  - id: t1\n    use: component.schedule.cron@1\n'
    const text = apply(hole, removeTrigger('t1')).toString()
    expect(text).toMatch(/^ {2}- ?$/m)
    expect(text).not.toContain('id: t1')
  })
})

describe('declareConnection', () => {
  /*
   * A `conn` field stores the workflow-local NAME, never the Host's handle:
   * `connections[]` holds the `ref` once and every field points at the id,
   * which is what lets the Host rename a Connection without touching a field.
   */
  it('binds a handle to a name, in the schema’s key position', () => {
    const bare = 'id: wf\nname: n\nversion: 1\nstatus: draft\nsteps: []\n'
    const text = apply(bare, declareConnection('ops_mailbox', 'ref_ops')).toString()

    expect(definitionOf(text).connections).toEqual([{ id: 'ops_mailbox', ref: 'ref_ops' }])
    // Before `triggers:` and `steps:`, where the schema documents it.
    expect(text.indexOf('connections:')).toBeLessThan(text.indexOf('steps:'))
  })

  it('refuses a handle the workflow already binds, and says what it is called', () => {
    // Two names for one handle is a workflow with connections nobody can tell
    // apart. Refusing rather than returning quietly matters because this is
    // composed with the command that points a field at the new name: a silent
    // no-op would leave the field naming a Connection nothing declares.
    const once = apply(SOURCE, declareConnection('ops_mailbox', 'ref_ops')).toString()
    expect(() => apply(once, declareConnection('ops_again', 'ref_ops'))).toThrow(
      /already declared as "ops_mailbox"/,
    )
  })

  it('refuses to reuse a name that is taken by another handle', () => {
    const once = apply(SOURCE, declareConnection('mailbox', 'ref_ops')).toString()
    expect(() => apply(once, declareConnection('mailbox', 'ref_other'))).toThrow(/already exists/)
  })

  it('keeps every comment in the file', () => {
    const text = apply(SOURCE, declareConnection('ops_mailbox', 'ref_ops')).toString()
    expect(text).toContain('# Runs before anyone is awake.')
    expect(text).toContain('# Every weekday at six.')
  })
})

describe('sequence', () => {
  it('records several commands as one undoable change', () => {
    // Picking a Connection the workflow does not declare yet is two edits and
    // one thing the user did. Left as two, undo puts the field back and leaves
    // a Connection nobody declared behind.
    const command = sequence(
      'Use ops_mailbox',
      declareConnection('ops_mailbox', 'ref_ops'),
      setTriggerField('t1', 'connection', 'ops_mailbox'),
    )
    const text = apply(SOURCE, command).toString()
    const definition = definitionOf(text)

    expect(command.label).toBe('Use ops_mailbox')
    expect(definition.connections).toEqual([{ id: 'ops_mailbox', ref: 'ref_ops' }])
    expect((definition.triggers ?? [])[0]?.with?.connection).toBe('ops_mailbox')
  })

  it('throws out of the member that failed, leaving the store to roll back', () => {
    // All-or-nothing comes from the store restoring the previous text, which
    // ADR-0001 makes lossless — not from anything this helper does.
    expect(() =>
      apply(
        SOURCE,
        sequence(
          'Both',
          declareConnection('ops_mailbox', 'ref_ops'),
          setTriggerField('t9', 'connection', 'ops_mailbox'),
        ),
      ),
    ).toThrow(/No Trigger with id/)
  })
})

describe('restoring a version', () => {
  const EARLIER = `# The first pass.
id: wf_morning
name: "Overnight triage"
version: 2
status: published

steps:
  - id: s9
    use: component.email.archive@1
`

  it('takes the content and keeps the identity the Draft already had', () => {
    const document = apply(SOURCE, restoreContent(2, EARLIER))
    const workflow = definitionOf(document.toString())

    expect(workflow.name).toBe('Overnight triage')
    expect(workflow.steps?.[0]?.id).toBe('s9')
    expect(workflow.triggers).toBeUndefined()
    // ADR-0005 makes these two Hatua's, and the top bar reads them off the open
    // document — so a draft carrying version 2's copies says `v2 · Published`
    // beside a list saying `v4 draft`.
    expect(workflow.version).toBe(4)
    expect(workflow.status).toBe('draft')
    expect(workflow.id).toBe('wf_morning')
  })

  it("brings the restored version's comments and leaves the ones they replace", () => {
    const text = apply(SOURCE, restoreContent(2, EARLIER)).toString()

    expect(text).toContain('The first pass.')
    // That comment described a Trigger the restored version does not have.
    expect(text).not.toContain('Every weekday at six.')
  })

  it('replaces rather than merges, so nothing the earlier version dropped survives', () => {
    const withConnections = `id: wf_morning
name: "Later"
version: 7
status: draft
connections:
  - id: mailbox
    ref: conn_1
steps:
  - id: s1
    use: component.email.fetch@1
`
    const text = apply(withConnections, restoreContent(2, EARLIER)).toString()

    expect(text).not.toContain('mailbox')
    expect(text).toContain('version: 7')
  })

  it('invents no identity the Draft did not have', () => {
    // A document with no `status:` is one this store is built to hold (ADR-0001),
    // and guessing one writes a wrong value into a file Hatua does not own.
    const noStatus = `id: wf_morning
name: "Half typed"
version: 4
steps: []
`
    const text = apply(noStatus, restoreContent(2, EARLIER)).toString()

    expect(text).not.toContain('status:')
    expect(text).toContain('version: 4')
  })

  it('refuses a version that is not a single YAML document, changing nothing', () => {
    const document = parseWorkflow(SOURCE)
    const before = document.toString()

    expect(() => restoreContent(2, 'id: one\n---\nid: two\n').apply(document)).toThrow(
      /single YAML document/,
    )
    expect(document.toString()).toBe(before)
  })

  it('names what an undo control would say', () => {
    expect(restoreContent(3, EARLIER).label).toBe('Restore version 3')
  })
})

import { validate } from '@hatua/expressions'
import {
  coreManifests,
  MAPPABLE_FIELD_KINDS,
  type Manifest,
  type Step,
  type Trigger,
  type WorkflowDefinition,
} from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { DOC, MANIFESTS } from './fixtures'
import { boardScope, scopeFor, triggerOutputType, typeAtPath } from './scope'
import { FIELD_KIND_TYPES, MANUAL_INPUTS_FIELD, MANUAL_VERB, slotsFor, whenSlot } from './slots'

/**
 * The bridge between a manifest and the expression language. It exists so a
 * runner never restates the field-kind to type mapping, and these check the two
 * places that mapping is easy to get wrong: a `map` field, whose value is a list
 * of separately-typed entries, and `core.map`, whose *outputs* come from that
 * same list rather than from any manifest.
 */

const EMAIL_SEND: Manifest = {
  kind: 'component',
  use: 'component.email.send@1',
  name: 'Send email',
  fields: [
    { k: 'connection', label: 'Mailbox', kind: 'conn' },
    { k: 'to', label: 'To', kind: 'text' },
    { k: 'body', label: 'Body', kind: 'textarea' },
    { k: 'retries', label: 'Retries', kind: 'number' },
    { k: 'urgent', label: 'Urgent', kind: 'bool' },
  ],
  outputs: [],
}

const MAPPER: Manifest = {
  kind: 'component',
  use: 'core.map@1',
  name: 'Map values',
  fields: [{ k: 'entries', label: 'Entries', kind: 'map' }],
  outputs: [],
}

describe('slotsFor', () => {
  it('turns each mappable field into a Slot carrying the type the field declares', () => {
    const step: Step = {
      id: 's6',
      use: 'component.email.send@1',
      with: {
        connection: 'mailbox',
        to: '{{ var.digest_to }}',
        body: 'hi',
        retries: '{{ 1 + 1 }}',
      },
    }

    expect(slotsFor(step, EMAIL_SEND)).toEqual([
      { name: 'to', template: '{{ var.digest_to }}', expectedType: 'text' },
      { name: 'body', template: 'hi', expectedType: 'text' },
      { name: 'retries', template: '{{ 1 + 1 }}', expectedType: 'number' },
    ])
  })

  it('leaves non-mappable fields alone — a connection is not a Template', () => {
    const step: Step = { id: 's6', use: 'component.email.send@1', with: { connection: 'mailbox' } }
    expect(slotsFor(step, EMAIL_SEND)).toEqual([])
  })

  it('gives a map field one Slot per entry, each with its own declared type', () => {
    const step: Step = {
      id: 's8',
      use: 'core.map@1',
      with: {
        entries: [
          { key: 'subject', value: '{{ steps.s2.subject }}', type: 'text' },
          { key: 'count', value: '{{ steps.s2.count }}', type: 'number' },
        ],
      },
    }

    expect(slotsFor(step, MAPPER)).toEqual([
      { name: 'entries.subject', template: '{{ steps.s2.subject }}', expectedType: 'text' },
      { name: 'entries.count', template: '{{ steps.s2.count }}', expectedType: 'number' },
    ])
  })

  it('ignores a malformed entry rather than inventing a type for it', () => {
    const step: Step = {
      id: 's8',
      use: 'core.map@1',
      with: { entries: [{ key: 'subject' }, 'nonsense'] },
    }
    expect(slotsFor(step, MAPPER)).toEqual([])
  })

  it('types exactly the kinds that are mappable — no more, no fewer', () => {
    // The compiler enforces this too, since the record is keyed by the union.
    // It is asserted at run time as well because the table is exported through
    // the SDK: a Host reading it must not find a `bool` entry that `isMappable`
    // would have rejected before anything ever read it.
    expect(Object.keys(FIELD_KIND_TYPES).sort()).toEqual([...MAPPABLE_FIELD_KINDS].sort())
  })
})

describe('whenSlot', () => {
  it('declares a branch condition boolean, which is what makes the legacy spelling refusable', () => {
    const slot = whenSlot('{{steps.s2.count}} > 0')
    expect(slot.expectedType).toBe('boolean')

    const scope = scopeFor(DOC, { board: null, id: 's4' }, MANIFESTS)
    const found = validate(slot.template, slot.expectedType, { scope, functions: new Map() })
    expect(found.map((d) => d.code)).toEqual(['EXPR_TYPE_MISMATCH'])
    expect(found[0]?.severity).toBe('error')
  })

  it('accepts the same condition written the way the language means it', () => {
    const scope = scopeFor(DOC, { board: null, id: 's4' }, MANIFESTS)
    expect(
      validate('{{ steps.s2.count > 0 }}', 'boolean', { scope, functions: new Map() }),
    ).toEqual([])
  })
})

describe('scopeFor with manifests', () => {
  it('gives each step the shape its manifest declares', () => {
    const entry = scopeFor(DOC, { board: null, id: 's4' }, MANIFESTS).find(
      (e) => e.path === 'steps.s2',
    )
    expect(entry?.type).toEqual({ type: 'object', members: { count: { type: 'number' } } })
  })

  it('flattens a nested output shape, since `of:` means members either way', () => {
    const manifests: Manifest[] = [
      {
        kind: 'component',
        use: 'component.email.fetch@1',
        name: 'Fetch',
        fields: [],
        outputs: [
          {
            k: 'messages',
            label: 'Messages',
            t: 'list',
            of: [{ k: 'subject', label: 'Subject', t: 'text' }],
          },
        ],
      },
    ]
    const entry = scopeFor(DOC, { board: null, id: 's4' }, manifests).find(
      (e) => e.path === 'steps.s2',
    )
    expect(entry?.type).toEqual({
      type: 'object',
      members: { messages: { type: 'list', members: { subject: { type: 'text' } } } },
    })
  })

  it('derives a core.map step’s outputs from its own entries, not from a manifest', () => {
    const doc: WorkflowDefinition = {
      ...DOC,
      steps: [
        {
          id: 's1',
          use: 'core.map@1',
          with: {
            entries: [
              { key: 'subject', value: '{{ steps.s2.subject }}', type: 'text' },
              { key: 'count', value: '0', type: 'number' },
            ],
          },
        },
        { id: 's2', use: 'component.email.send@1' },
      ],
    }

    const entry = scopeFor(doc, { board: null, id: 's2' }, [MAPPER]).find(
      (e) => e.path === 'steps.s1',
    )
    expect(entry?.type).toEqual({
      type: 'object',
      members: { subject: { type: 'text' }, count: { type: 'number' } },
    })
  })

  it('and those outputs then type-check downstream like any other step’s', () => {
    const doc: WorkflowDefinition = {
      ...DOC,
      steps: [
        {
          id: 's1',
          use: 'core.map@1',
          with: { entries: [{ key: 'count', value: '0', type: 'number' }] },
        },
        { id: 's2', use: 'component.email.send@1' },
      ],
    }
    const scope = scopeFor(doc, { board: null, id: 's2' }, [MAPPER])

    expect(
      validate('{{ steps.s1.count > 0 }}', 'boolean', { scope, functions: new Map() }),
    ).toEqual([])
    expect(
      validate('{{ steps.s1.count }}', 'boolean', { scope, functions: new Map() }).map(
        (d) => d.code,
      ),
    ).toEqual(['EXPR_TYPE_MISMATCH'])
  })
})

/**
 * A `core.manual` Trigger's `with.inputs`: declarations, spelled as a Block's
 * params are, from which `triggers.<id>` takes its members.
 */
const manualTrigger = (...inputs: unknown[]): Trigger => ({
  id: 'by_hand',
  use: MANUAL_VERB,
  with: { [MANUAL_INPUTS_FIELD]: inputs },
})

const coreManifest = (use: string): Manifest => {
  const found = coreManifests.find((candidate) => candidate.use === use)
  if (!found) throw new Error(`no core manifest for ${use}`)
  return found
}

describe('a core.manual trigger', () => {
  it('publishes one member per input, typed and nested by its declaration', () => {
    const doc: WorkflowDefinition = {
      ...DOC,
      triggers: [
        manualTrigger(
          { k: 'name', label: 'Name', t: 'text' },
          { k: 'count', label: 'Count', t: 'number' },
          {
            k: 'customer',
            label: 'Customer',
            t: 'object',
            of: [{ k: 'email', label: 'Email', t: 'text' }],
          },
          { k: 'tags', label: 'Tags', t: 'list', of: [{ k: 'slug', label: 'Slug', t: 'text' }] },
        ),
      ],
    }

    const scope = boardScope(doc, null, coreManifests)
    for (const [path, type] of [
      ['triggers.by_hand.name', 'text'],
      ['triggers.by_hand.count', 'number'],
      ['triggers.by_hand.customer', 'object'],
      ['triggers.by_hand.customer.email', 'text'],
      ['triggers.by_hand.tags', 'list'],
      ['triggers.by_hand.tags.slug', 'text'],
    ] as const) {
      expect(typeAtPath(scope, path)?.type, path).toBe(type)
    }
    expect(typeAtPath(scope, 'triggers.by_hand.missing')).toBeNull()
  })

  // Both languages have to type a malformed list the same way while it is being
  // edited: the first of a repeated key wins, a `t` outside the declaration set
  // is unknown, and an entry with no name is not addressable at all.
  it('types a malformed input list one way', () => {
    const node = triggerOutputType(
      manualTrigger(
        { k: 'dup', label: 'First', t: 'text' },
        { k: 'dup', label: 'Second', t: 'number' },
        { k: 'untyped', label: 'Untyped' },
        { k: 'element', label: 'Element', t: 'item' },
        { label: 'No name', t: 'text' },
        { k: '  ', label: 'Blank', t: 'text' },
        'nonsense',
      ),
      coreManifest(MANUAL_VERB),
    )
    expect(node.members).toEqual({
      dup: { type: 'text' },
      untyped: { type: 'unknown' },
      element: { type: 'unknown' },
    })
  })

  it('takes members from `of` whatever its own `t` says', () => {
    const node = triggerOutputType(
      manualTrigger({
        k: 'raw',
        label: 'Raw',
        t: 'bogus',
        of: [
          { label: 'No name', t: 'text' },
          { k: 'inner', label: 'Inner', t: 'number' },
        ],
      }),
      coreManifest(MANUAL_VERB),
    )
    expect(node.members).toEqual({
      raw: { type: 'unknown', members: { inner: { type: 'number' } } },
    })
  })

  it('reads no inputs when `inputs` is not a list', () => {
    const trigger: Trigger = { id: 'by_hand', use: MANUAL_VERB, with: { inputs: 'nonsense' } }
    expect(triggerOutputType(trigger, coreManifest(MANUAL_VERB))).toEqual({
      type: 'object',
      members: {},
    })
  })

  it('leaves every other trigger publishing what its manifest declares', () => {
    const webhook: Manifest = {
      kind: 'trigger',
      use: 'component.webhook@1',
      name: 'Webhook',
      fields: [],
      outputs: [{ k: 'body', label: 'Body', t: 'text' }],
    }
    const trigger: Trigger = {
      id: 'posted',
      use: 'component.webhook@1',
      with: { inputs: [{ k: 'name', label: 'Name', t: 'text' }] },
    }
    expect(triggerOutputType(trigger, webhook).members).toEqual({ body: { type: 'text' } })
  })

  // Declarations, not Templates: they hold nothing to check, so the manifest's
  // `map` field yields no Slot for them.
  it('yields no slots for its inputs', () => {
    const step: Step = {
      id: 'by_hand',
      use: MANUAL_VERB,
      with: { inputs: [{ k: 'name', label: 'Name', t: 'text' }] },
    }
    expect(slotsFor(step, coreManifest(MANUAL_VERB))).toEqual([])
  })
})

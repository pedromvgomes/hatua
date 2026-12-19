import { describe, expect, it } from 'vitest'
import { entryKind, functionsIn, type ManifestEntry } from './index'

const STEP: ManifestEntry = {
  kind: 'component',
  use: 'component.email.fetch@1',
  name: 'Fetch emails',
  fields: [],
  outputs: [],
}

const TRIGGER: ManifestEntry = {
  kind: 'trigger',
  use: 'component.email.received@1',
  name: 'Email received',
  fields: [],
  outputs: [],
}

const CONTEXT: ManifestEntry = {
  kind: 'context',
  keys: [{ k: 'tenant', label: 'Tenant', t: 'text' }],
}

const CRM: ManifestEntry = {
  kind: 'function',
  namespace: 'crm',
  summary: 'Look things up in the customer list.',
  functions: [
    {
      name: 'owner_of',
      summary: 'Who owns an account.',
      params: [{ name: 'account', type: 'text' }],
      returns: 'text',
    },
    { name: 'today_count', returns: 'number' },
  ],
}

const PRICING: ManifestEntry = {
  kind: 'function',
  namespace: 'pricing',
  functions: [{ name: 'tier', params: [{ name: 'seats', type: 'number' }], returns: 'text' }],
}

describe('entryKind', () => {
  it('recognises a function manifest', () => {
    expect(entryKind(CRM)).toBe('function')
  })

  it('recognises the other three kinds', () => {
    expect([STEP, TRIGGER, CONTEXT].map(entryKind)).toEqual(['component', 'trigger', 'context'])
  })

  it('names nothing for a catalogue shape with no kind', () => {
    expect(entryKind({ namespaces: [CRM] })).toBeNull()
  })
})

describe('functionsIn', () => {
  it('returns each function with the namespace it was declared under', () => {
    expect(functionsIn([CRM, PRICING])).toEqual([
      {
        namespace: 'crm',
        name: 'owner_of',
        summary: 'Who owns an account.',
        params: [{ name: 'account', type: 'text' }],
        returns: 'text',
      },
      { namespace: 'crm', name: 'today_count', returns: 'number' },
      {
        namespace: 'pricing',
        name: 'tier',
        params: [{ name: 'seats', type: 'number' }],
        returns: 'text',
      },
    ])
  })

  it('yields an empty list for a catalogue with no function manifests', () => {
    expect(functionsIn([STEP, TRIGGER, CONTEXT])).toEqual([])
  })

  it('returns only functions when every kind is present', () => {
    const found = functionsIn([STEP, CRM, TRIGGER, CONTEXT])
    expect(found.map((fn) => `${fn.namespace}.${fn.name}`)).toEqual([
      'crm.owner_of',
      'crm.today_count',
    ])
  })

  it('skips an entry it cannot read rather than throwing', () => {
    const entries = [null, { kind: 'from_the_future' }, CRM] as unknown as ManifestEntry[]
    expect(functionsIn(entries)).toHaveLength(2)
  })

  it('reads a function manifest whose functions are not a list as declaring none', () => {
    const served = { kind: 'function', namespace: 'odd', functions: { owner_of: {} } }
    expect(functionsIn([served, CRM] as unknown as ManifestEntry[])).toHaveLength(2)
  })

  it('drops a function row that is not an object with a name', () => {
    const served = {
      kind: 'function',
      namespace: 'odd',
      functions: [null, 'owner_of', { returns: 'text' }, { name: 'tier', returns: 'text' }],
    }
    expect(functionsIn([served] as unknown as ManifestEntry[])).toEqual([
      { namespace: 'odd', name: 'tier', returns: 'text' },
    ])
  })
})

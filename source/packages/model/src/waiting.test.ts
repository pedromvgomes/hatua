import type { WorkflowDefinition } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { validateDefinition } from './validity'

/**
 * A waiting verb's resume time is read when the run parks, so a literal that
 * cannot name a moment — an `until` that is not an RFC 3339 date-time, a `for`
 * or `timeout` that is not above zero — blocks Publish rather than failing when
 * a run reaches the Step. An expression is typed by its Slot and checked at run
 * time, so a Template is never judged here.
 */

const workflow = (steps: WorkflowDefinition['steps']): WorkflowDefinition => ({
  id: 'wf',
  name: 'n',
  version: 1,
  status: 'draft',
  steps,
})

const diagnosticsOn = (step: WorkflowDefinition['steps'][number]) =>
  validateDefinition(workflow([step]), new Map()).all.map(({ code, blocks, fieldKey }) => ({
    code,
    blocks,
    fieldKey,
  }))

const invalid = (fieldKey: string) => [{ code: 'WAIT_VALUE_INVALID', blocks: 'publish', fieldKey }]

describe('waiting verbs refuse a resume time that names no moment', () => {
  it('reports a core.wait `until` that is not a date-time', () => {
    expect(
      diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { until: 'next monday' } }),
    ).toEqual(invalid('until'))
  })

  it('reports a core.wait `until` that is a date with no time', () => {
    expect(
      diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { until: '2030-01-31' } }),
    ).toEqual(invalid('until'))
  })

  it('reports a core.wait `for` that is negative', () => {
    expect(diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { for: -5 } })).toEqual(
      invalid('for'),
    )
  })

  it('reports a core.wait `for` that is zero', () => {
    expect(diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { for: 0 } })).toEqual(
      invalid('for'),
    )
  })

  it('reports a core.signal `timeout` that is zero', () => {
    expect(
      diagnosticsOn({ id: 'hold', use: 'core.signal@1', with: { name: 'approved', timeout: 0 } }),
    ).toEqual(invalid('timeout'))
  })

  it('reports a core.signal `timeout` that is negative', () => {
    expect(
      diagnosticsOn({ id: 'hold', use: 'core.signal@1', with: { name: 'approved', timeout: -5 } }),
    ).toEqual(invalid('timeout'))
  })

  it('accepts a well-formed literal date-time and duration', () => {
    expect(
      diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { until: '2030-01-31T09:00:00Z' } }),
    ).toEqual([])
    expect(
      diagnosticsOn({
        id: 'pause',
        use: 'core.wait@1',
        with: { until: '2030-01-31T09:00:00+02:00' },
      }),
    ).toEqual([])
    expect(diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { for: 60000 } })).toEqual([])
  })

  it('leaves a Template to its Slot', () => {
    expect(
      diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { until: '{{ dt.iso(dt.now()) }}' } }),
    ).toEqual([])
    expect(
      diagnosticsOn({ id: 'pause', use: 'core.wait@1', with: { for: '{{ 0 - 5 }}' } }),
    ).toEqual([])
  })
})

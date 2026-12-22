import { timeZones, type WorkflowDefinition } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { indexManifests } from './connections'
import { malformedSchedules, scheduleRules, validateDefinition } from './validity'

/**
 * The grammar and zone cases live in `conformance/definition/rules/core-verbs.yaml`.
 * These hold what a scenario cannot say.
 */

const scheduled = (values: Record<string, unknown>): WorkflowDefinition => ({
  id: 'wf',
  name: 'Scheduled',
  version: 1,
  status: 'draft',
  triggers: [{ id: 'nightly', use: 'core.schedule@1', with: values }],
  steps: [],
})

describe('a core.schedule Trigger', () => {
  it('takes every listed time zone', () => {
    const refused = timeZones.filter(
      (timezone) => malformedSchedules(scheduled({ cron: '0 7 * * *', timezone })).length > 0,
    )
    expect(refused).toEqual([])
  })

  it.each([
    ['omitted', {}],
    ['blank', { cron: '  ' }],
  ])('requires a cron that is %s once, whatever manifest declares it', (_, values) => {
    const fieldless = indexManifests([
      { kind: 'trigger', use: 'core.schedule@1', name: 'Schedule', fields: [], outputs: [] },
    ])
    // An empty index reads the schema's own manifest, which requires the cron.
    for (const manifests of [fieldless, indexManifests([])]) {
      const { byTrigger } = validateDefinition(scheduled(values), manifests)
      expect(byTrigger.get('nightly')).toMatchObject([{ code: 'FIELD_REQUIRED', fieldKey: 'cron' }])
    }
  })

  it('is held to its schedule under a Host’s own manifest', () => {
    const host = indexManifests([
      { kind: 'trigger', use: 'core.schedule@1', name: 'Schedule', fields: [], outputs: [] },
    ])
    const { byTrigger } = validateDefinition(
      scheduled({ cron: '@daily', timezone: 'Mars/Base' }),
      host,
    )
    expect(byTrigger.get('nightly')?.map(({ code }) => code)).toEqual([
      'TRIGGER_SCHEDULE_CRON_INVALID',
      'TRIGGER_SCHEDULE_TIMEZONE_UNKNOWN',
    ])
  })

  it.each([
    ['no cron', {}],
    ['an unreadable cron', { cron: '@daily' }],
    ['an unknown time zone', { cron: '0 7 * * *', timezone: 'Mars/Base' }],
    ['nothing wrong', { cron: '0 7 * * *', timezone: 'Europe/Lisbon' }],
  ])('is judged the same with no catalogue as with one, given %s', (_, values) => {
    const doc = scheduled(values)
    expect(scheduleRules(doc)).toEqual(validateDefinition(doc, indexManifests([])).all)
  })

  it('is all that is judged when there is no catalogue', () => {
    const doc: WorkflowDefinition = {
      ...scheduled({ cron: '0 7 * * *' }),
      steps: [
        { id: 's1', use: 'component.unknown@1' },
        { id: 's2', use: 'core.set_var@1' },
      ],
    }
    expect(scheduleRules(doc)).toEqual([])
  })

  // The Go SDK's YAML writer drops a leading newline, so the corpus, whose every
  // definition it writes back, cannot hold this one.
  it('refuses a cron that starts with a newline', () => {
    expect(malformedSchedules(scheduled({ cron: '\n0 7 * * 1-5' }))).toMatchObject([
      { code: 'TRIGGER_SCHEDULE_CRON_INVALID', fieldKey: 'cron' },
    ])
  })
})

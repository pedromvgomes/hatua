/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { parse } from 'yaml'
import {
  readTimeZones,
  timeZonesToGo,
  timeZonesToTs,
  timeZonesToYaml,
  tzdataZones,
} from './timezones.js'

const SCHEMAS = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../schemas')

describe('the zone list', () => {
  it('takes zone.tab names, and both ends of a Link and a Zone from backward and etcetera', () => {
    const zoneTab = ['# comment', ['AD', '+4230+00131', 'Europe/Andorra'].join('\t'), ''].join('\n')
    const backward = [
      'Zone\tEST5EDT\t-5:00',
      '\t\t-4:00',
      'Link\tEtc/GMT\t\tGMT+0\t#= Etc/GMT0',
    ].join('\n')
    const etcetera = [
      '# comment',
      'Zone\tEtc/GMT-14\t14\t-\t%z',
      '#Zone\tGMT\t\t0\t-\tGMT',
      'Link\tEtc/GMT\t\t\t\tGMT',
    ].join('\n')
    expect(tzdataZones(zoneTab, backward, etcetera)).toEqual([
      'EST5EDT',
      'Etc/GMT',
      'Etc/GMT-14',
      'Europe/Andorra',
      'GMT',
      'GMT+0',
    ])
  })

  it('refuses a name that could escape a generated literal', () => {
    expect(() => tzdataZones('', "Link\tEtc/UTC\tx'", '')).toThrow('not a zone name')
  })

  it('refuses a zone.tab row with no name column', () => {
    const row = ['AD', '+4230+00131'].join('\t')
    expect(() => tzdataZones(row, '', '')).toThrow('not a zone name')
  })

  it('is written the way the refresh script writes it', () => {
    const source = fs.readFileSync(path.join(SCHEMAS, 'timezones.yaml'), 'utf8')
    const { release } = parse(source)
    expect(source).toBe(timeZonesToYaml(release, readTimeZones(SCHEMAS)))
  })

  it('refuses a file that declares no zones', () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'timezones-'))
    try {
      for (const source of ['release: 2026a', 'zones: []']) {
        fs.writeFileSync(path.join(dir, 'timezones.yaml'), source)
        expect(() => readTimeZones(dir)).toThrow('declares no zones')
      }
    } finally {
      fs.rmSync(dir, { recursive: true, force: true })
    }
  })

  it('generates each zone as a TypeScript and a Go string literal', () => {
    const zones = ['Etc/GMT+1', 'Europe/Andorra']
    const ts = timeZonesToTs(zones)
    const go = timeZonesToGo(zones)
    for (const zone of zones) {
      expect(ts).toContain(`\n  '${zone}',\n`)
      expect(go).toContain(`\n\t"${zone}",\n`)
    }
  })
})

/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { parse } from 'yaml'
import { readTimeZones, timeZonesToYaml, tzdataZones } from './timezones.js'

const SCHEMAS = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../schemas')

describe('the zone list', () => {
  it('takes zone.tab names, both ends of a Link, a backward Zone and UTC', () => {
    const zoneTab = ['# comment', ['AD', '+4230+00131', 'Europe/Andorra'].join('\t'), ''].join('\n')
    const backward = [
      'Zone\tEST5EDT\t-5:00',
      '\t\t-4:00',
      'Link\tEtc/GMT\t\tGMT+0\t#= Etc/GMT0',
    ].join('\n')
    expect(tzdataZones(zoneTab, backward)).toEqual([
      'EST5EDT',
      'Etc/GMT',
      'Europe/Andorra',
      'GMT+0',
      'UTC',
    ])
  })

  it('refuses a name that could escape a generated literal', () => {
    expect(() => tzdataZones('', "Link\tEtc/UTC\tx'")).toThrow('not a zone name')
  })

  it('is written the way the refresh script writes it', () => {
    const source = fs.readFileSync(path.join(SCHEMAS, 'timezones.yaml'), 'utf8')
    const { release } = parse(source)
    expect(source).toBe(timeZonesToYaml(release, readTimeZones(SCHEMAS)))
  })
})

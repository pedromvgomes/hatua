#!/usr/bin/env node
/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
/**
 * A tzdata release -> schemas/timezones.yaml.
 *
 *   node tools/codegen/src/refresh-timezones.js 2026f
 *
 * Run `pnpm codegen` afterwards to carry the list into both SDKs.
 */
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import process from 'node:process'
import { fileURLToPath } from 'node:url'
import { RELEASE, timeZonesToYaml, tzdataZones } from './timezones.js'

const release = process.argv[2] ?? ''
if (!RELEASE.test(release)) {
  throw new Error('usage: refresh-timezones.js <tzdata release, such as 2026f>')
}

const url = `https://data.iana.org/time-zones/releases/tzdata${release}.tar.gz`
const response = await fetch(url, { redirect: 'error' })
if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`)
const archive = Buffer.from(await response.arrayBuffer())

// The members are read to stdout, so nothing the archive holds is written to disk.
const member = (name) =>
  execFileSync('tar', ['-xzOf', '-', name], { input: archive, encoding: 'utf8' })

const zones = tzdataZones(member('zone.tab'), member('backward'), member('etcetera'))
const out = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  '../../../schemas/timezones.yaml',
)
fs.writeFileSync(out, timeZonesToYaml(release, zones), 'utf8')
console.log(`  ✓ timezones.yaml  (tzdata ${release}, ${zones.length} names)`)

/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { parse } from 'yaml'
import {
  COMPILED_PATTERNS,
  coreManifestsToGo,
  coreManifestsToTs,
  readCoreManifests,
  validate,
} from './core-manifests.js'

const SCHEMAS = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../schemas')
const manifests = readCoreManifests(SCHEMAS)
const byUse = new Map(manifests.map((manifest) => [manifest.use, manifest]))

/** The contract of each core verb, reduced to what a reader or runner depends on. */
const fieldsOf = (use) =>
  byUse.get(use).fields.map(({ k, kind, req }) => ({ k, kind, req: req ?? false }))
const outputsOf = (use) => {
  const shape = ({ k, t, of }) => (of ? { k, t, of: of.map(shape) } : { k, t })
  return byUse.get(use).outputs.map(shape)
}

describe('the core manifest set', () => {
  it('declares twelve step verbs and two triggers', () => {
    expect(manifests.filter((manifest) => manifest.kind === 'component').map((m) => m.use)).toEqual(
      expect.arrayContaining([
        'core.fork@1',
        'core.repeat@1',
        'core.for_each@1',
        'core.try@1',
        'core.end@1',
        'core.fail@1',
        'core.stop@1',
        'core.map@1',
        'core.set_var@1',
        'core.return@1',
        'core.wait@1',
        'core.signal@1',
      ]),
    )
    expect(manifests.filter((manifest) => manifest.kind === 'trigger').map((m) => m.use)).toEqual([
      'core.manual@1',
      'core.schedule@1',
    ])
    expect(manifests).toHaveLength(14)
  })

  it('gives the structural verbs no fields and no outputs', () => {
    for (const use of ['core.fork@1', 'core.repeat@1', 'core.set_var@1', 'core.return@1']) {
      expect(fieldsOf(use), use).toEqual([])
      expect(outputsOf(use), use).toEqual([])
    }
  })

  it('carries an optional outcome map on every outcome verb, and no outputs', () => {
    expect(fieldsOf('core.end@1')).toEqual([{ k: 'outcome', kind: 'map', req: false }])
    for (const use of ['core.fail@1', 'core.stop@1']) {
      expect(fieldsOf(use), use).toEqual([
        { k: 'message', kind: 'text', req: true },
        { k: 'outcome', kind: 'map', req: false },
      ])
    }
    for (const use of ['core.end@1', 'core.fail@1', 'core.stop@1']) {
      expect(outputsOf(use), use).toEqual([])
    }
  })

  it('declares the map field a mapping resolves its entries through, and no outputs', () => {
    expect(fieldsOf('core.map@1')).toEqual([{ k: 'entries', kind: 'map', req: false }])
    expect(outputsOf('core.map@1')).toEqual([])
  })

  it('binds a loop item through a required list reference', () => {
    expect(fieldsOf('core.for_each@1')).toEqual([{ k: 'list', kind: 'ref', req: true }])
    expect(outputsOf('core.for_each@1')).toEqual([{ k: 'item', t: 'item' }])
  })

  it('carries a retry policy and binds the failure as an error object', () => {
    expect(fieldsOf('core.try@1')).toEqual([
      { k: 'attempts', kind: 'number', req: false },
      { k: 'backoff_ms', kind: 'number', req: false },
    ])
    expect(outputsOf('core.try@1')).toEqual([
      {
        k: 'error',
        t: 'object',
        of: [
          { k: 'message', t: 'text' },
          { k: 'type', t: 'text' },
          { k: 'step', t: 'text' },
          { k: 'payload', t: 'object' },
        ],
      },
    ])
  })

  it('shows the value an empty retry field means', () => {
    const [attempts, backoff] = byUse.get('core.try@1').fields
    expect(attempts.ph).toBe('1')
    expect(backoff.ph).toBe('0')
  })

  it('declares manual inputs as typed entries that never take item, with no static outputs', () => {
    const [inputs] = byUse.get('core.manual@1').fields
    expect(fieldsOf('core.manual@1')).toEqual([{ k: 'inputs', kind: 'map', req: false }])
    expect(inputs.entry_types).toEqual(['text', 'number', 'boolean', 'datetime', 'list', 'object'])
    expect(outputsOf('core.manual@1')).toEqual([])
  })

  it('takes a required cron and an optional timezone, and delivers the scheduled instant', () => {
    expect(fieldsOf('core.schedule@1')).toEqual([
      { k: 'cron', kind: 'mono', req: true },
      { k: 'timezone', kind: 'text', req: false },
    ])
    expect(byUse.get('core.schedule@1').fields[1].ph).toBe('UTC')
    expect(outputsOf('core.schedule@1')).toEqual([{ k: 'at', t: 'datetime' }])
  })

  it('carries no icon on any manifest', () => {
    for (const manifest of manifests) expect(manifest.icon, manifest.use).toBeUndefined()
  })

  it('never names the library or its integration vocabulary in rendered copy', () => {
    const copy = manifests.flatMap((manifest) => [
      manifest.name,
      manifest.blurb,
      ...manifest.fields.flatMap((field) => [field.label, field.hint, field.ph]),
      ...manifest.outputs.map((output) => output.label),
    ])
    for (const text of copy.filter(Boolean)) {
      expect(text).not.toMatch(/hatua|host|port|manifest/i)
    }
  })
})

describe('validate', () => {
  const schema = {
    $defs: {
      thing: {
        type: 'object',
        additionalProperties: false,
        required: ['k'],
        properties: { k: { type: 'string', minLength: 1 }, t: { enum: ['a', 'b'] } },
      },
    },
    $ref: '#/$defs/thing',
  }

  it('accepts a value the schema describes', () => {
    expect(validate({ k: 'x', t: 'a' }, schema, schema)).toEqual([])
  })

  it('reports a missing key, an unknown key and a value outside an enum', () => {
    expect(validate({ t: 'c', extra: true }, schema, schema)).toEqual([
      '/: missing "k"',
      '/t: "c" is not one of "a", "b"',
      '/: unknown key "extra"',
    ])
  })

  it('reports a string that does not match a pattern', () => {
    const [source] = COMPILED_PATTERNS.keys()
    const pattern = { type: 'string', pattern: source }
    expect(validate('core.try@1', pattern, pattern)).toEqual([])
    expect(validate('core.try', pattern, pattern)).toEqual([
      `/: "core.try" does not match ${source}`,
    ])
  })

  it('refuses a pattern it has no compiled form for', () => {
    const pattern = { type: 'string', pattern: '^x$' }
    expect(() => validate('x', pattern, pattern)).toThrow('no compiled form for pattern "^x$"')
  })

  it('refuses a keyword it does not check rather than passing it silently', () => {
    expect(() => validate('x', { type: 'string', format: 'x' }, {})).toThrow(/format/)
  })
})

describe('the compiled patterns', () => {
  /** Every `pattern` keyword's value anywhere under `node`. */
  const patternsIn = (node) =>
    node === null || typeof node !== 'object'
      ? []
      : Object.entries(node).flatMap(([key, value]) =>
          key === 'pattern' && typeof value === 'string' ? [value] : patternsIn(value),
        )
  const schema = parse(
    fs.readFileSync(path.join(SCHEMAS, 'component-manifest.schema.yaml'), 'utf8'),
  )

  it('compiles every pattern the manifest schema declares', () => {
    const declared = patternsIn(schema)
    expect(declared.length).toBeGreaterThan(0)
    for (const pattern of declared) expect(COMPILED_PATTERNS.has(pattern), pattern).toBe(true)
  })

  it('holds a verb to the grammar the SDK parsers accept', () => {
    const use = schema.$defs.manifest.properties.use.pattern
    const expression = COMPILED_PATTERNS.get(use)
    for (const verb of ['core.wait@1', 'component.email.send@10', 'core.wait@999999999']) {
      expect(expression.test(verb), verb).toBe(true)
    }
    for (const verb of [
      'core.wait',
      'core.wait@0',
      'core.wait@01',
      'core.wait@1234567890',
      'block.greet',
      'acme.send@1',
      'component.Email@1',
    ]) {
      expect(expression.test(verb), verb).toBe(false)
    }
  })
})

describe('the emitted languages', () => {
  it('types the TypeScript set against the generated Manifest', () => {
    const ts = coreManifestsToTs(manifests)
    expect(ts).toContain("import type { Manifest } from './component'")
    expect(ts).toContain('export const coreManifests: readonly Manifest[] = [')
  })

  it('writes every verb into the Go set with its kind constant', () => {
    const go = coreManifestsToGo(manifests)
    expect(go).toContain('var coreManifests = []Manifest{')
    for (const manifest of manifests) {
      expect(go).toMatch(new RegExp(`Use: +"${manifest.use.replace(/[.@]/g, '\\$&')}"`))
    }
    expect(go).toContain('KindTrigger')
  })
})

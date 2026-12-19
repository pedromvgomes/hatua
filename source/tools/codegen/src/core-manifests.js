/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
/**
 * schemas/core-manifests.yaml -> @hatua/schema and the Go SDK.
 *
 * The manifests for the verbs under `core.`, which ship with the SDKs because no
 * Host may declare them (ADR-0014). One source, so the builder and a runner can
 * never hold two different contracts for the same verb.
 *
 * The file is validated against component-manifest.schema.yaml here rather than
 * by trusting the generated zod: the generated TypeScript is typed against
 * `Manifest`, but the Go literal is not checked by anything that knows the
 * schema, and a key the schema refuses would compile in Go and fail in a Host's
 * own manifest loader.
 *
 * Emitting Go source rather than embedding the YAML is forced for the reason
 * tools/expression gives: `go:embed` cannot reach outside its own module, and
 * the Go SDK is a separate one.
 */
import fs from 'node:fs'
import path from 'node:path'
import { parse } from 'yaml'

const SOURCE = 'core-manifests.yaml'
const SCHEMA = 'component-manifest.schema.yaml'

const q = (value) => JSON.stringify(value)

/**
 * The compiled form of each `pattern` the manifest schema declares, keyed by its
 * source, which is the pattern exactly as the schema writes it. Each is a
 * literal rather than a `RegExp` built from the schema's text, so every
 * expression this check runs is one a reader can audit for catastrophic
 * backtracking. A pattern with no entry throws: a schema that grows one cannot
 * pass unchecked.
 */
export const COMPILED_PATTERNS = new Map(
  [/^(core|component)\.[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*@[1-9][0-9]{0,8}$/].map((expression) => [
    expression.source,
    expression,
  ]),
)

const compiled = (pattern) => {
  const expression = COMPILED_PATTERNS.get(pattern)
  if (!expression) throw new Error(`${SCHEMA}: no compiled form for pattern ${q(pattern)}`)
  return expression
}

/**
 * Checks `value` against the JSON Schema subset the manifest schema uses —
 * `$ref`, `oneOf`, `enum`, `type`, `required`, `properties`,
 * `additionalProperties: false`, `items`, `minLength`, `pattern`, `minItems`, `maxItems`.
 * A keyword outside that subset throws rather than passing silently, so the
 * schema cannot grow a rule this check quietly ignores.
 */
export function validate(value, schema, root, at = '') {
  const errors = []
  const known = new Set([
    '$schema',
    '$id',
    '$defs',
    '$ref',
    'title',
    'description',
    'oneOf',
    'enum',
    'type',
    'required',
    'properties',
    'additionalProperties',
    'items',
    'minLength',
    'pattern',
    'minItems',
    'maxItems',
  ])
  for (const keyword of Object.keys(schema)) {
    if (!known.has(keyword)) throw new Error(`${SCHEMA}: unsupported keyword ${q(keyword)}`)
  }

  if (schema.$ref) {
    const name = schema.$ref.replace(/^#\/\$defs\//, '')
    const target = root.$defs?.[name]
    if (!target) throw new Error(`${SCHEMA}: unresolved $ref ${q(schema.$ref)}`)
    return validate(value, target, root, at)
  }

  if (schema.oneOf) {
    const passing = schema.oneOf.filter((option) => validate(value, option, root, at).length === 0)
    if (passing.length !== 1) {
      errors.push(`${at || '/'}: matches ${passing.length} of oneOf, expected exactly 1`)
    }
    return errors
  }

  if (schema.enum && !schema.enum.includes(value)) {
    errors.push(`${at || '/'}: ${q(value)} is not one of ${schema.enum.map(q).join(', ')}`)
    return errors
  }

  const type = schema.type
  if (type === 'object') {
    if (value === null || typeof value !== 'object' || Array.isArray(value)) {
      return [`${at || '/'}: expected an object`]
    }
    for (const key of schema.required ?? []) {
      if (!(key in value)) errors.push(`${at || '/'}: missing ${q(key)}`)
    }
    for (const [key, member] of Object.entries(value)) {
      const declared = schema.properties?.[key]
      if (!declared) {
        if (schema.additionalProperties === false) {
          errors.push(`${at || '/'}: unknown key ${q(key)}`)
        }
        continue
      }
      errors.push(...validate(member, declared, root, `${at}/${key}`))
    }
  } else if (type === 'array') {
    if (!Array.isArray(value)) return [`${at || '/'}: expected an array`]
    if (schema.minItems !== undefined && value.length < schema.minItems) {
      errors.push(`${at || '/'}: fewer than ${schema.minItems} items`)
    }
    if (schema.maxItems !== undefined && value.length > schema.maxItems) {
      errors.push(`${at || '/'}: more than ${schema.maxItems} items`)
    }
    if (schema.items) {
      value.forEach((item, index) => {
        errors.push(...validate(item, schema.items, root, `${at}/${index}`))
      })
    }
  } else if (type === 'string') {
    if (typeof value !== 'string') return [`${at || '/'}: expected a string`]
    if (schema.minLength !== undefined && value.length < schema.minLength) {
      errors.push(`${at || '/'}: shorter than ${schema.minLength}`)
    }
    if (schema.pattern !== undefined && !compiled(schema.pattern).test(value)) {
      errors.push(`${at || '/'}: ${q(value)} does not match ${schema.pattern}`)
    }
  } else if (type === 'boolean') {
    if (typeof value !== 'boolean') return [`${at || '/'}: expected a boolean`]
  } else if (type !== undefined) {
    throw new Error(`${SCHEMA}: unsupported type ${q(type)}`)
  }

  return errors
}

/**
 * Reads and checks the core set. Beyond the schema: every verb sits under
 * `core.` and appears once, and none carries an icon — an icon is a URL a Host
 * serves, and the SDK has nothing to serve one from.
 */
export function readCoreManifests(schemasDir) {
  const schema = parse(fs.readFileSync(path.join(schemasDir, SCHEMA), 'utf8'))
  const source = parse(fs.readFileSync(path.join(schemasDir, SOURCE), 'utf8'))

  const errors = validate(source, schema, schema)
  if (errors.length > 0) {
    throw new Error(`${SOURCE} does not satisfy ${SCHEMA}:\n  ${errors.join('\n  ')}`)
  }

  const manifests = source.components ?? []
  if (manifests.length === 0) throw new Error(`${SOURCE} declares no manifests`)

  const seen = new Set()
  for (const manifest of manifests) {
    if (!manifest.use.startsWith('core.')) {
      throw new Error(`${SOURCE}: ${q(manifest.use)} is not a core verb`)
    }
    if (seen.has(manifest.use)) throw new Error(`${SOURCE}: ${manifest.use} is declared twice`)
    seen.add(manifest.use)
    if (manifest.icon !== undefined) {
      throw new Error(`${SOURCE}: ${manifest.use} declares an icon, which no core verb carries`)
    }
  }
  return manifests
}

/** The banner each language's neighbouring generated files carry. */
const TS_BANNER = [
  '// GENERATED — do not edit.',
  `// Source: schemas/${SOURCE}`,
  '// Regenerate: pnpm codegen',
]
const GO_BANNER = [
  '// Code generated by tools/codegen. DO NOT EDIT.',
  `// Source: schemas/${SOURCE}`,
  '',
]

/** A TypeScript literal, keys unquoted where they are identifiers. */
const tsLiteral = (value, indent = '') => {
  const inner = `${indent}  `
  if (Array.isArray(value)) {
    if (value.length === 0) return '[]'
    return `[\n${value.map((item) => `${inner}${tsLiteral(item, inner)},`).join('\n')}\n${indent}]`
  }
  if (value !== null && typeof value === 'object') {
    const entries = Object.entries(value)
    if (entries.length === 0) return '{}'
    const lines = entries.map(([key, member]) => {
      const name = /^[A-Za-z_$][\w$]*$/.test(key) ? key : q(key)
      return `${inner}${name}: ${tsLiteral(member, inner)},`
    })
    return `{\n${lines.join('\n')}\n${indent}}`
  }
  return q(value)
}

export function coreManifestsToTs(manifests) {
  return [
    ...TS_BANNER,
    "import type { Manifest } from './component'",
    '',
    '/**',
    ' * The manifests for the verbs under `core.`, which no Host may declare',
    ' * (ADR-0014). A Host serves its own manifests and the builder reads these',
    ' * beside them; the Go SDK carries the same set from the same source.',
    ' */',
    `export const coreManifests: readonly Manifest[] = ${tsLiteral(manifests)}`,
    '',
  ].join('\n')
}

/** Go field names for each manifest key, in the order the structs declare them. */
const GO_MANIFEST = [
  ['kind', 'Kind'],
  ['use', 'Use'],
  ['name', 'Name'],
  ['group', 'Group'],
  ['icon', 'Icon'],
  ['blurb', 'Blurb'],
  ['once', 'Once'],
  ['fixed', 'Fixed'],
  ['fields', 'Fields'],
  ['outputs', 'Outputs'],
  ['metadata', 'Metadata'],
]
const GO_FIELD = [
  ['kind', 'Kind'],
  ['k', 'K'],
  ['label', 'Label'],
  ['conn_type', 'ConnType'],
  ['req', 'Req'],
  ['hint', 'Hint'],
  ['ph', 'Placeholder'],
  ['mono', 'Mono'],
  ['options', 'Options'],
  ['toggleLabel', 'ToggleLabel'],
  ['entry_types', 'EntryTypes'],
  ['when', 'When'],
]
const GO_OPTION = [
  ['value', 'Value'],
  ['label', 'Label'],
  ['hint', 'Hint'],
]
const GO_OUTPUT = [
  ['k', 'K'],
  ['label', 'Label'],
  ['t', 'T'],
  ['of', 'Of'],
]
const GO_DESCRIPTOR = [
  ['k', 'K'],
  ['label', 'Label'],
  ['t', 'T'],
  ['role', 'Role'],
  ['unit', 'Unit'],
]

const GO_KIND = { component: 'KindComponent', trigger: 'KindTrigger' }
const GO_ROLE = { measure: 'RoleMeasure', dimension: 'RoleDimension' }

/**
 * One struct's keyed elements, in struct order. A key the mapping does not name
 * throws: the schema accepting a key the Go struct cannot hold is exactly the
 * drift that makes `LoadManifests` reject a whole catalogue.
 */
const goPairs = (value, mapping, what, render) => {
  const names = new Map(mapping)
  for (const key of Object.keys(value)) {
    if (!names.has(key)) throw new Error(`${what}: key ${q(key)} has no Go field`)
  }
  return mapping
    .filter(([key]) => value[key] !== undefined)
    .map(([key, name]) => [name, render(key, value[key])])
}

const goStrings = (values) => `[]string{${values.map(q).join(', ')}}`

const goOutput = (output) =>
  `{${goPairs(output, GO_OUTPUT, 'output', (key, value) =>
    key === 'of' ? `[]Output${goOutputs(value)}` : q(value),
  )
    .map(([name, rendered]) => `${name}: ${rendered}`)
    .join(', ')}}`

const goOutputs = (outputs) => `{${outputs.map(goOutput).join(', ')}}`

const goField = (field) =>
  `{${goPairs(field, GO_FIELD, 'field', (key, value) => {
    if (key === 'req' || key === 'mono') return String(value)
    if (key === 'entry_types' || key === 'when') return goStrings(value)
    if (key === 'options') {
      return `[]FieldOption{${value
        .map(
          (option) =>
            `{${goPairs(option, GO_OPTION, 'option', (_, member) => q(member))
              .map(([name, rendered]) => `${name}: ${rendered}`)
              .join(', ')}}`,
        )
        .join(', ')}}`
    }
    return q(value)
  })
    .map(([name, rendered]) => `${name}: ${rendered}`)
    .join(', ')}}`

const goDescriptor = (descriptor) =>
  `{${goPairs(descriptor, GO_DESCRIPTOR, 'metadata', (key, value) =>
    key === 'role' ? GO_ROLE[value] : q(value),
  )
    .map(([name, rendered]) => `${name}: ${rendered}`)
    .join(', ')}}`

/** A list of struct literals, one element per line, or `{}` when empty. */
const goList = (type, items, render) =>
  items.length === 0
    ? [`[]${type}{}`]
    : [`[]${type}{`, ...items.map((item) => `\t${render(item)},`), '}']

/**
 * gofmt aligns the values of consecutive single-line keyed elements and breaks
 * the run at any element spanning several lines. Writing the same alignment here
 * keeps the output byte-identical with or without a Go toolchain on the machine.
 */
const goKeyed = (pairs, indent) => {
  const lines = []
  let run = []
  const flush = () => {
    const width = Math.max(...run.map(([name]) => name.length))
    for (const [name, [only]] of run) {
      lines.push(`${indent}${`${name}:`.padEnd(width + 2)}${only},`)
    }
    run = []
  }
  for (const pair of pairs) {
    const [name, rendered] = pair
    if (rendered.length === 1) {
      run.push(pair)
      continue
    }
    if (run.length > 0) flush()
    lines.push(`${indent}${name}: ${rendered[0]}`)
    for (const line of rendered.slice(1, -1)) lines.push(`${indent}${line}`)
    lines.push(`${indent}${rendered.at(-1)},`)
  }
  if (run.length > 0) flush()
  return lines
}

const goManifest = (manifest) => {
  const pairs = goPairs(manifest, GO_MANIFEST, manifest.use, (key, value) => {
    if (key === 'kind') return [GO_KIND[value]]
    if (key === 'once' || key === 'fixed') return [String(value)]
    if (key === 'fields') return goList('Field', value, goField)
    if (key === 'outputs') return goList('Output', value, goOutput)
    if (key === 'metadata') return goList('Descriptor', value, goDescriptor)
    return [q(value)]
  })
  return ['\t{', ...goKeyed(pairs, '\t\t'), '\t},']
}

export function coreManifestsToGo(manifests) {
  return [
    ...GO_BANNER,
    'package hatua',
    '',
    '// coreManifests declares the verbs under core., which no Host may declare',
    '// (ADR-0014). The TypeScript builder carries the same set from the same',
    '// source, so a runner and the builder hold one contract for every core verb.',
    '//',
    '// Unexported because it is a shared slice: a caller appending to or editing',
    '// what it was handed would change the set for every other caller.',
    'var coreManifests = []Manifest{',
    ...manifests.flatMap(goManifest),
    '}',
    '',
  ].join('\n')
}

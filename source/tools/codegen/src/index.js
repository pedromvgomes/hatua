#!/usr/bin/env node
/** biome-ignore-all lint/correctness/noNodejsModules: Node-side tooling, never bundled for a browser — the built-ins are the point. */
/**
 * schemas/*.schema.yaml -> packages/schema/src/generated/*.ts
 * schemas/core-manifests.yaml -> packages/schema/src/generated/core.ts, sdk/go/core.gen.go
 * schemas/timezones.yaml -> packages/schema/src/generated/timezones.ts, sdk/go/timezones.gen.go
 * schemas/definition-diagnostics.yaml -> packages/model/src/generated/diagnostics.ts, sdk/go/diagnostics.gen.go
 *
 * The data files (core manifests, time zones, diagnostics) are generated into
 * both languages. The Go structs for the *.schema.yaml files are written by hand
 * in sdk/go and kept honest by conformance/.
 */
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { parse } from 'yaml'
import { coreManifestsToGo, coreManifestsToTs, readCoreManifests } from './core-manifests.js'
import {
  definitionDiagnosticsToGo,
  definitionDiagnosticsToTs,
  readDefinitionDiagnostics,
} from './definition-diagnostics.js'
import { generateModule } from './json-schema-to-zod.js'
import { readTimeZones, timeZonesToGo, timeZonesToTs } from './timezones.js'

const here = path.dirname(fileURLToPath(import.meta.url))
const ROOT = path.resolve(here, '../../..')
const SCHEMAS = path.join(ROOT, 'schemas')
const OUT = path.join(ROOT, 'packages/schema/src/generated')
const MODEL_OUT = path.join(ROOT, 'packages/model/src/generated')
const GO_OUT = path.join(ROOT, 'sdk/go')

const FILES = [
  { file: 'workflow-definition.schema.yaml', out: 'definition.ts' },
  { file: 'workflow-execution.schema.yaml', out: 'execution.ts' },
  { file: 'component-manifest.schema.yaml', out: 'component.ts' },
  { file: 'function-manifest.schema.yaml', out: 'function.ts' },
  { file: 'context-manifest.schema.yaml', out: 'context.ts' },
]

fs.mkdirSync(OUT, { recursive: true })

console.log('\nhatua · schemas -> zod\n')
for (const { file, out } of FILES) {
  const schema = parse(fs.readFileSync(path.join(SCHEMAS, file), 'utf8'))
  const code = generateModule(schema, { sourceFile: file })
  fs.writeFileSync(path.join(OUT, out), code, 'utf8')
  console.log(`  ✓ ${out}  (${code.split('\n').length} lines)`)
}

// The core manifests are data rather than a schema, but they ship from the same
// package: the `Manifest` type they are checked against lives beside them.
const core = readCoreManifests(SCHEMAS)
fs.writeFileSync(path.join(OUT, 'core.ts'), coreManifestsToTs(core), 'utf8')
fs.writeFileSync(path.join(GO_OUT, 'core.gen.go'), coreManifestsToGo(core), 'utf8')
console.log(`  ✓ core.ts  (${core.length} manifests, both languages)`)

const zones = readTimeZones(SCHEMAS)
fs.writeFileSync(path.join(OUT, 'timezones.ts'), timeZonesToTs(zones), 'utf8')
fs.writeFileSync(path.join(GO_OUT, 'timezones.gen.go'), timeZonesToGo(zones), 'utf8')
console.log(`  ✓ timezones.ts  (${zones.length} names, both languages)`)

const BARREL = [
  ...FILES,
  { file: 'core-manifests.yaml', out: 'core.ts' },
  { file: 'timezones.yaml', out: 'timezones.ts' },
]

// Two schemas naming the same `$def` collide in the barrel below, and the
// resulting error names the barrel rather than either schema. Catching it here
// says which two files disagree and about what.
const exported = new Map()
for (const { file, out } of BARREL) {
  const source = fs.readFileSync(path.join(OUT, out), 'utf8')
  for (const [, name] of source.matchAll(/^export const (\w+)/gm)) {
    const owner = exported.get(name)
    if (owner) throw new Error(`${file} and ${owner} both export "${name}" — rename one $def`)
    exported.set(name, file)
  }
}

const index = [
  '// GENERATED — do not edit.',
  '// Regenerate: pnpm codegen',
  ...BARREL.map(({ out }) => `export * from './${out.replace(/\.ts$/, '')}'`),
  '',
].join('\n')
fs.writeFileSync(path.join(OUT, 'index.ts'), index, 'utf8')
console.log('  ✓ index.ts')

// The document's diagnostics reach @hatua/model and the Go SDK rather than the
// schema package: they are rules over a parsed definition, not a shape in one.
const diagnostics = readDefinitionDiagnostics(SCHEMAS)
fs.mkdirSync(MODEL_OUT, { recursive: true })
fs.writeFileSync(
  path.join(MODEL_OUT, 'diagnostics.ts'),
  definitionDiagnosticsToTs(diagnostics),
  'utf8',
)
fs.writeFileSync(
  path.join(GO_OUT, 'diagnostics.gen.go'),
  definitionDiagnosticsToGo(diagnostics),
  'utf8',
)
// gofmt is a convenience, not a correctness step: the emitter already writes
// formatted Go. A machine with no Go toolchain must still be able to generate,
// so a missing binary is a note rather than a half-written tree.
let formatted = true
try {
  execFileSync(
    'gofmt',
    [
      '-w',
      ...['diagnostics.gen.go', 'core.gen.go', 'timezones.gen.go'].map((f) => path.join(GO_OUT, f)),
    ],
    { stdio: 'pipe' },
  )
} catch {
  formatted = false
}
console.log(
  `  ✓ diagnostics  (${diagnostics.length} codes, both languages${formatted ? '' : ', gofmt unavailable'})`,
)

// Format the output. Generated code still gets read and reviewed, and leaving
// it unformatted would make `biome ci` fail on files nobody is allowed to edit
// by hand. Doing it here also makes generation idempotent: regenerating twice
// produces identical bytes, which is what the CI drift check depends on.
execFileSync('pnpm', ['biome', 'check', '--write', '--files-ignore-unknown=true', OUT, MODEL_OUT], {
  cwd: ROOT,
  stdio: 'pipe',
})
console.log('  ✓ formatted\n')

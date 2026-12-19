import type { Slot } from '@hatua/expressions'
import type { Block, Declaration, Manifest, Step, WorkflowDefinition } from '@hatua/schema'
import type { Diagnostic } from './diagnostic'
import { own, regionsOf, type StepRef, walkDocument } from './tree'

/**
 * Blocks: what a call takes, what a return publishes, and which Blocks reach
 * which.
 *
 * A Block is invoked as `use: block.<id>` rather than by a verb of its own —
 * ADR-0014 gives the verb namespace three roots, and "declared in this document"
 * is one of them, so calling costs a namespace rather than a fourth structural
 * verb (ADR-0013).
 */

/** The root that says a verb names a Block in this document. */
export const BLOCK_PREFIX = 'block.'

/** The verb that publishes a Block's declared outputs and ends it. */
export const RETURN_VERB = 'core.return@1'

/** The verbs that end the run — succeeded, failed and catchable, failed and not. */
export const RUN_TERMINATORS: ReadonlySet<string> = new Set([
  'core.end@1',
  'core.fail@1',
  'core.stop@1',
])

/**
 * The verbs after which nothing in the same list runs: `core.return` ends a
 * Block, and the run terminators end the run.
 */
export const PATH_TERMINATORS: ReadonlySet<string> = new Set([RETURN_VERB, ...RUN_TERMINATORS])

/** The Block a verb names, or null when it names something else. */
export const blockIdOf = (use: string): string | null =>
  use.startsWith(BLOCK_PREFIX) ? use.slice(BLOCK_PREFIX.length) : null

/** A verb read against the grammar: a root, a name and, for a versioned root, a version. */
export interface Use {
  root: 'core' | 'component' | 'block'
  name: string
  /** The `@N` of a `core` or `component` verb; 0 for a Block, which has none. */
  version: number
}

const BLOCK_IDENTIFIER = /^[A-Za-z_][A-Za-z0-9_]*$/
const VERSIONED_USE =
  /^(core|component)\.([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*)@([1-9][0-9]{0,8})$/

/**
 * A verb read against the grammar, or null when it is not a use.
 *
 * `core.<verb>@N` and `component.<dotted path>@N` carry a positive version of at
 * most nine digits with no leading zero, which is exact in every language; `block.<id>` carries none. A bare verb, a versioned Block, a
 * zero, zero-padded or ten-digit version and trailing text after the version are not uses.
 */
export function parseUse(use: string): Use | null {
  const id = blockIdOf(use)
  if (id !== null) return BLOCK_IDENTIFIER.test(id) ? { root: 'block', name: id, version: 0 } : null
  const match = VERSIONED_USE.exec(use)
  if (!match) return null
  const version = Number(match[3])
  return { root: match[1] as 'core' | 'component', name: match[2] as string, version }
}

/** A verb without its `@N` suffix: the name a user reads. */
export const displayVerb = (use: string): string => {
  const at = use.lastIndexOf('@')
  return at >= 0 ? use.slice(0, at) : use
}

/**
 * The manifests of `kind` that declare the same root and verb as `use`, whatever
 * their version, highest version first. A `use` outside the grammar, or a Block,
 * has none.
 */
export function versionsOf(
  manifests: ReadonlyMap<string, Manifest>,
  use: string,
  kind: Manifest['kind'],
): Manifest[] {
  const wanted = parseUse(use)
  if (!wanted || wanted.root === 'block') return []
  const found: { manifest: Manifest; version: number }[] = []
  for (const [declared, manifest] of manifests) {
    const parsed = parseUse(declared)
    if (manifest.kind !== kind || !parsed) continue
    if (parsed.root === wanted.root && parsed.name === wanted.name) {
      found.push({ manifest, version: parsed.version })
    }
  }
  return found.sort((a, b) => b.version - a.version).map((entry) => entry.manifest)
}

/**
 * The entries a catalogue offers for picking: one per versioned `root.name`, the
 * one with the highest version, in order of first appearance. An entry whose `use`
 * is not a versioned verb has no version to compare and is kept as it is.
 */
export function latestVersions<T extends { use: string }>(entries: readonly T[]): T[] {
  const slots: (T | string)[] = []
  const best = new Map<string, { entry: T; version: number }>()
  for (const entry of entries) {
    const use = typeof entry.use === 'string' ? parseUse(entry.use) : null
    if (!use || use.root === 'block') {
      slots.push(entry)
      continue
    }
    const key = `${use.root}.${use.name}`
    const held = best.get(key)
    if (!held) slots.push(key)
    if (!held || use.version > held.version) best.set(key, { entry, version: use.version })
  }
  return slots.map((slot) =>
    typeof slot === 'string' ? (best.get(slot) as { entry: T }).entry : slot,
  )
}

/** One Block by id. */
export const blockOf = (doc: WorkflowDefinition, id: string): Block | undefined =>
  doc.blocks?.find((block) => block.id === id)

/**
 * The Slots a call's `with:` map resolves into: one per declared parameter,
 * typed by the declaration.
 *
 * Deliberately NOT routed through a synthesized Component Manifest. A manifest
 * field carries a rendering `kind` and no type, so
 * `slotsFor` recovers the expected type from `FIELD_KIND_TYPES` — and that
 * vocabulary cannot express "a Template that must produce a boolean" at all,
 * because `bool` holds a literal rather than a Template. Synthesizing a manifest
 * would therefore have thrown away exactly the half of the contract the call
 * site exists to check. A declaration's `t` IS the expected type, which is what
 * a Slot has always been (CONTEXT.md): a Template together with the type it must
 * produce.
 *
 * The rendering kind is a screen's problem and is derived where the screen is.
 */
export const callSlots = (step: Step, block: Block): Slot[] => declaredSlots(block.params, step)

/**
 * The Slots a `core.return`'s `with:` map resolves into: one per declared
 * output of the Block it sits on.
 *
 * `core.return` is the mirror of `core.map`. A mapping's *outputs* come from its
 * own field values because no manifest can declare them; a return's *inputs*
 * come from the enclosing Block's `outputs:` for the same reason — they are
 * whatever that Block promised, and no manifest knows which Block a step is on.
 */
export const returnSlots = (step: Step, block: Block): Slot[] => declaredSlots(block.outputs, step)

const declaredSlots = (declarations: readonly Declaration[] | undefined, step: Step): Slot[] => {
  const values = (step.with ?? {}) as Record<string, unknown>
  const slots: Slot[] = []

  for (const declaration of declarations ?? []) {
    const template = own(values, declaration.k)
    // A parameter nobody filled in is reported as missing by its own rule.
    // Resolving `undefined` as a Template would report a parse error instead,
    // which names the wrong problem in a place the user cannot act on.
    if (typeof template !== 'string') continue
    slots.push({ name: declaration.k, template, expectedType: declaration.t })
  }

  return slots
}

/**
 * Which Blocks a Block reaches directly, in document order.
 *
 * Reads the whole Board rather than its top level: a call nested inside a Fork
 * branch, a loop body or a `core.try`'s handler still reaches, which is the
 * entire point of asking. A region missing from this walk is a region recursion
 * can hide in: the call graph comes out short an edge, the cycle is not found,
 * and the document publishes.
 */
export function callsOf(steps: readonly Step[]): string[] {
  const found: string[] = []
  const walk = (list: readonly Step[]) => {
    for (const step of list) {
      const id = blockIdOf(step.use)
      if (id !== null) found.push(id)
      for (const region of regionsOf(step)) walk(region.steps)
    }
  }
  walk(steps)
  return found
}

/**
 * The Blocks that take part in a cycle, by id.
 *
 * ADR-0013 refuses recursion because "unbounded recursion is the jump problem
 * wearing a contract's clothes" — so this is a design-time answer rather than a
 * depth limit a runner discovers. Direct and indirect are one question: a Block
 * that reaches itself through any chain is in a cycle, and a colour-marked
 * depth-first walk answers both without a second traversal.
 */
export function cyclicBlocks(doc: WorkflowDefinition): Set<string> {
  // First-wins, matching `blockOf` — `Map.set` would let the LAST block under a
  // repeated id decide what the call graph is while every other reader acts on
  // the first, so recursion would be analysed against one block's steps and
  // reported against another's.
  const edges = new Map<string, string[]>()
  for (const block of doc.blocks ?? []) {
    if (edges.has(block.id)) continue
    edges.set(block.id, callsOf(block.steps))
  }

  /*
   * Tarjan's strongly connected components, and not the path-slice walk this
   * question invites.
   *
   * A depth-first walk that marks "everything from where this id reappears" is
   * right about the cycle it is standing on and blind to every cycle that closes
   * through a node it has already finished. With `b1 → b2`, `b2 → b3, b4`,
   * `b3 → b1` and `b4 → b3`, the walk proves `b1 → b2 → b3 → b1`, finishes `b3`,
   * and then meets `b3` again from `b4` as a *finished* node — so `b4` is never
   * marked, though `b4 → b3 → b1 → b2 → b4` is as much a cycle as the first.
   *
   * An SCC is exactly the right shape for the question: two Blocks are in one
   * component when each reaches the other, which is what "takes part in a cycle"
   * means. A Block that merely *reaches* a cycle is a component of its own and
   * stays unmarked, which is the distinction the old walk got right and this
   * keeps.
   */
  const cyclic = new Set<string>()
  const index = new Map<string, number>()
  const low = new Map<string, number>()
  const stack: string[] = []
  const onStack = new Set<string>()
  let counter = 0

  const visit = (id: string) => {
    index.set(id, counter)
    low.set(id, counter)
    counter += 1
    stack.push(id)
    onStack.add(id)

    for (const next of edges.get(id) ?? []) {
      // A call to a block nothing declares is not an edge: BLOCK_UNKNOWN reports
      // it, and following it here would invent a node with no calls of its own.
      if (!edges.has(next)) continue
      if (!index.has(next)) {
        visit(next)
        low.set(id, Math.min(low.get(id) ?? 0, low.get(next) ?? 0))
      } else if (onStack.has(next)) {
        low.set(id, Math.min(low.get(id) ?? 0, index.get(next) ?? 0))
      }
    }

    if (low.get(id) !== index.get(id)) return

    const component: string[] = []
    let member: string | undefined
    do {
      member = stack.pop()
      if (member === undefined) break
      onStack.delete(member)
      component.push(member)
    } while (member !== id)

    // A component of one is a cycle only when the Block calls itself: every
    // other single Block reaches a cycle at most, and is not on one.
    const callsItself = component.length === 1 && (edges.get(id) ?? []).includes(id)
    if (component.length > 1 || callsItself) for (const one of component) cyclic.add(one)
  }

  for (const id of edges.keys()) if (!index.has(id)) visit(id)
  return cyclic
}

/**
 * Every Step that calls a Block, on every Board including the Block's own.
 *
 * The other direction from `callsOf`, and it walks the whole document rather
 * than one Board: a call sits wherever somebody wrote it, and a count that only
 * looked at the root would tell a user deleting a Block that nothing calls it
 * while two other Blocks do.
 */
export function callSitesOf(doc: WorkflowDefinition, id: string): StepRef[] {
  const found: StepRef[] = []
  for (const { step, board, id: stepId } of walkDocument(doc)) {
    if (blockIdOf(step.use) === id) found.push({ board, id: stepId })
  }
  return found
}

/**
 * What a Block takes and publishes, in a line: `1 param · 2 outputs`.
 *
 * One definition because two surfaces say it — the canvas's root node for the
 * Board a Block opens, and the card that Board is reached from. Two spellings
 * of the same count read as two different facts about one Block.
 *
 * An absent Block reads as a contract of nothing rather than as an empty
 * string: a Board resolved against a document that no longer declares it still
 * draws a node, and a summary that vanishes reads as a Board with no contract
 * instead of one that is not there.
 */
export const contractSummary = (block: Block | undefined): string => {
  const params = block?.params?.length ?? 0
  const outputs = block?.outputs?.length ?? 0
  return `${params} ${params === 1 ? 'param' : 'params'} · ${outputs} ${outputs === 1 ? 'output' : 'outputs'}`
}

/**
 * Every Block that will not run: one with a diagnostic on its own Board, and
 * one that calls another such Block, however far down.
 *
 * A call is a **doorway** (ADR-0013), and a doorway says nothing about what is
 * behind it. So a Board holding nothing but a clean-looking call can be a Board
 * that cannot run, and the only way to find out is to walk through — which
 * nobody does, because there is nothing on screen suggesting they should. That
 * is the same invisibility a Reference naming nothing had before
 * `validateDefinition` grew its expression family, one level of nesting up.
 *
 * **Derived, and never a diagnostic.** Every problem here is already reported,
 * on the Board that holds it and by the rule that found it. Raising a second one
 * at each call site would report one problem twice — so a Publish gate counting
 * what it found would count the same fault once per doorway, and a Block called
 * from five places would look five times as broken as one called from one.
 * This says which Blocks are affected; the surfaces decide what to draw.
 *
 * **Transitive**, because the alternative is not honest. A Block whose own
 * Steps are all fine but which calls a broken one is a Block that does not run,
 * and marking only the immediate caller leaves every Board above it clean —
 * with nothing to suggest walking down to the level that says so.
 *
 * Terminates on a document whose Blocks call each other, because a caller
 * already in the set is not queued again. Such a document also has
 * `BLOCK_RECURSION` against every Block on the cycle, so they are seeded here
 * in any case.
 */
export function troubledBlocks(
  doc: WorkflowDefinition,
  diagnostics: readonly Diagnostic[],
): ReadonlySet<string> {
  const troubled = new Set<string>()
  // `blockId` is set alongside `stepId` for a Step on a Block's Board, and on
  // its own when the subject is the Block itself. Both say the same thing here.
  for (const one of diagnostics) {
    if (one.blockId) troubled.add(one.blockId)
  }

  // Reversed, because the question is "who reaches this", and the edges the
  // document holds point the other way.
  const callers = new Map<string, string[]>()
  for (const block of doc.blocks ?? []) {
    for (const called of callsOf(block.steps)) {
      const held = callers.get(called)
      if (held) held.push(block.id)
      else callers.set(called, [block.id])
    }
  }

  const queue = [...troubled]
  for (let next = queue.pop(); next !== undefined; next = queue.pop()) {
    for (const caller of callers.get(next) ?? []) {
      if (troubled.has(caller)) continue
      troubled.add(caller)
      queue.push(caller)
    }
  }
  return troubled
}

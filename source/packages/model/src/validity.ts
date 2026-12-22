import {
  CORE_FUNCTIONS,
  diagnostic,
  type FunctionDeclarations,
  type FunctionSpec,
  isInstantText,
  type ParamSpec,
  type ScopeEntry,
  type Slot,
  sourceReference,
  type TypeNode,
  typeOf,
  type Value,
  validate,
} from '@hatua/expressions'
import {
  type Block,
  type ContextKey,
  type Declaration,
  type Manifest,
  type Step,
  timeZones,
  type WorkflowDefinition,
} from '@hatua/schema'
import {
  blockIdOf,
  blockOf,
  cyclicBlocks,
  displayVerb,
  PATH_TERMINATORS,
  parseUse,
  RETURN_VERB,
  RUN_TERMINATORS,
  versionsOf,
} from './blocks'
import {
  type ConnectionTypes,
  mismatchedConnections,
  unresolvedConnections,
  withCoreManifests,
} from './connections'
import { type Diagnostic, raise } from './diagnostic'
import { validCron } from './schedule'
import { newScopeMemo, scopeFor, typeAtPath } from './scope'
import {
  asMapping,
  CORE_STEP_VERBS,
  CORE_TRIGGER_VERBS,
  declarableType,
  FOR_EACH_LIST_FIELD,
  FOR_EACH_VERB,
  FORK_VERB,
  MANUAL_INPUTS_FIELD,
  MANUAL_VERB,
  repeatSlot,
  SCHEDULE_VERB,
  SET_VAR_VERB,
  SIGNAL_VERB,
  slotsForStep,
  WAIT_VERB,
  whenSlot,
} from './slots'
import {
  type BoardId,
  boards,
  conditional,
  own,
  REPEAT_VERB,
  regionsOf,
  stepKey,
  TRY_VERB,
  varsOn,
  walkDocument,
  walkSteps,
} from './tree'

/**
 * Whether a Workflow Definition is filled in enough to run — the rules that read
 * a Step against its Component Manifest, the verbs Hatua interprets
 * structurally, the contract a Block declares, and the Connections a `conn`
 * field may hold.
 *
 * Here rather than in @hatua/services for the same reason `tree.ts` is: these
 * are pure domain rules over the typed projection, so a Host's runner can hold
 * a definition to exactly what the builder held it to. The store that watches
 * them and the region that draws a dot are separate concerns and live
 * elsewhere.
 *
 * Every code and what it blocks is declared in
 * `schemas/definition-diagnostics.yaml` and generated into both languages,
 * because `blocks` is part of the contract: a code that stopped Publish here and
 * merely informed in Go would let a workflow publish from one builder and not
 * another.
 *
 * Nothing below walks `doc.steps`. `walkDocument` yields every Step on every
 * Board, so a rule written here covers a Block's steps by construction — the
 * alternative is a validator that reports nothing about three Blocks, silently,
 * because it only ever looked at the root.
 */

type ManifestIndex = ReadonlyMap<string, Manifest>

/**
 * Whether a field is shown, and therefore whether it can be missing.
 *
 * `when: [otherKey, value]` shows a field only while another field equals a
 * value — it is how one trigger component reshapes its form across schedule,
 * API and upstream modes. Counting a hidden field as unfilled would mark a Step
 * invalid for a field the user cannot see, let alone fill.
 *
 * Exported because the form that draws the fields has to ask the same question,
 * and two copies of it are two answers waiting to disagree: a hidden field that
 * starts blocking Publish, or a visible required one that stops being reported.
 * `reference.ts` and `slots.ts` refuse the same duplication for the same
 * reason — the rule lives once, in the package that owns the domain.
 */
export const fieldVisible = (
  field: Manifest['fields'][number],
  values: Record<string, unknown>,
): boolean => {
  if (!field.when) return true
  const [key, expected] = field.when
  return String(own(values, key as string) ?? '') === expected
}

/**
 * Empty means empty: absent, null, or a string of nothing but whitespace.
 *
 * `false` and `0` are values. A `bool` field left off is genuinely unset, but a
 * `bool` field set to false is answered — and treating a falsy value as missing
 * would make "no" impossible to say.
 */
const unfilled = (value: unknown): boolean => {
  if (value === undefined || value === null) return true
  if (typeof value === 'string') return value.trim() === ''
  if (Array.isArray(value)) return value.length === 0
  return false
}

/**
 * Scalar absence for the waiting verbs' resume fields and a schedule's cron:
 * absent, null, or a whitespace-only string. Any other value, an empty list
 * included, is supplied and has to be valid.
 */
const resumeAbsent = (value: unknown): boolean =>
  value === undefined || value === null || (typeof value === 'string' && value.trim() === '')

/**
 * Required fields with nothing in them, per Step.
 *
 * A call and a `core.return` are checked against a declaration rather than a
 * manifest — `block.<id>`'s fields are the Block's `params`, and a return's are
 * the Block's `outputs`. Every parameter is required: a declaration IS the
 * contract, and an optional one would be a second concept for a Block to carry.
 */
export function missingRequiredFields(
  doc: WorkflowDefinition,
  manifests: ManifestIndex,
): Diagnostic[] {
  const out: Diagnostic[] = []

  const declared = (
    subject: Partial<Diagnostic>,
    declarations: readonly Declaration[] | undefined,
    values: Record<string, unknown>,
  ) => {
    for (const declaration of declarations ?? []) {
      if (!unfilled(own(values, declaration.k))) continue
      out.push(
        raise(
          'FIELD_REQUIRED',
          { ...subject, fieldKey: declaration.k },
          {
            label: declaration.label,
          },
        ),
      )
    }
  }

  const fromManifest = (
    subject: Partial<Diagnostic>,
    use: string,
    values: Record<string, unknown>,
  ) => {
    const manifest = manifests.get(use)
    // Unknown components are reported once, by their own rule. Guessing that
    // every field is missing would bury that one diagnostic under ten.
    if (!manifest) return

    for (const field of manifest.fields ?? []) {
      if (!field.req || !fieldVisible(field, values)) continue
      if (!unfilled(own(values, field.k))) continue
      out.push(raise('FIELD_REQUIRED', { ...subject, fieldKey: field.k }, { label: field.label }))
    }
  }

  for (const { step, board } of walkDocument(doc)) {
    const subject: Partial<Diagnostic> = { stepId: step.id, ...boardOn(board) }
    const values = (step.with ?? {}) as Record<string, unknown>

    const called = blockIdOf(step.use)
    if (called !== null) {
      // A call to a block nothing declares has its own rule; there is no
      // contract to hold its fields to.
      declared(subject, blockOf(doc, called)?.params, values)
      continue
    }

    if (step.use === RETURN_VERB) {
      declared(subject, blockOn(doc, board)?.outputs, values)
      continue
    }

    if (step.use === SET_VAR_VERB) {
      // Structural, for the reason a return's fields are: what a `core.set_var`
      // takes is a var key and a value typed by the var that key names, and no
      // manifest knows which Board a Step is on. Its manifest declares no
      // fields at all, so without this a set_var with nothing in it reports
      // nothing.
      for (const [key, label] of SET_VAR_FIELDS) {
        if (!unfilled(own(values, key))) continue
        out.push(raise('FIELD_REQUIRED', { ...subject, fieldKey: key }, { label }))
      }
      continue
    }

    fromManifest(subject, step.use, values)
  }

  for (const trigger of doc.triggers ?? []) {
    const values = (trigger.with ?? {}) as Record<string, unknown>
    const before = out.length
    fromManifest({ triggerId: trigger.id }, trigger.use, values)

    // Structural, as a set_var's fields are: a schedule needs a cron (ADR-0031)
    // under a Host's manifest that omits, hides or leaves it optional.
    if (
      trigger.use === SCHEDULE_VERB &&
      unfilled(own(values, 'cron')) &&
      !out.slice(before).some(({ fieldKey }) => fieldKey === 'cron')
    ) {
      out.push(
        raise('FIELD_REQUIRED', { triggerId: trigger.id, fieldKey: 'cron' }, { label: 'Schedule' }),
      )
    }
  }

  return out
}

/**
 * A Step or a Trigger whose verb is malformed or nothing declares. A verb
 * outside the grammar is COMPONENT_MALFORMED and is looked up no further.
 *
 * The two roots fail differently, so they are two codes. A `component.*` verb
 * nothing declares blocks editing, because building cannot produce it: the
 * catalogue only offers what it declares, so it means a hand-edit or a Host that
 * dropped a component — and in the second case the fields are gone too, so there
 * is nothing to fill in. A `block.*` verb naming nothing blocks Publish only:
 * renaming or deleting a block is ordinary building, and locking the document
 * for editing over a name the user can fix three lines away would be absurd.
 *
 * Triggers are checked alongside Steps because the same mistake is possible in
 * `triggers:` and has the same consequence: `missingRequiredFields` returns
 * early for a manifest it cannot find, so without this a Trigger naming a verb
 * nothing declares produces no diagnostic at all, while the Board panel draws
 * it as a card that says its type is unknown.
 */
export function unknownComponents(doc: WorkflowDefinition, manifests: ManifestIndex): Diagnostic[] {
  const out: Diagnostic[] = []
  // The highest declared version's name, so the problem names the Component by
  // what the user reads; the verb itself when no version is declared.
  const nameOf = (use: string, kind: 'component' | 'trigger'): string => {
    const name = versionsOf(manifests, use, kind)[0]?.name
    return typeof name === 'string' && name !== '' ? name : displayVerb(use)
  }

  for (const { step, board } of walkDocument(doc)) {
    const parsed = parseUse(step.use)
    if (!parsed) {
      out.push(
        raise('COMPONENT_MALFORMED', { stepId: step.id, ...boardOn(board) }, { use: step.use }),
      )
      continue
    }

    const called = blockIdOf(step.use)

    if (called !== null) {
      if (blockOf(doc, called)) continue
      out.push(raise('BLOCK_UNKNOWN', { stepId: step.id, ...boardOn(board) }, { name: called }))
      continue
    }

    const unimplementedCore = parsed.root === 'core' && !CORE_STEP_VERBS.has(step.use)
    if (manifests.get(step.use)?.kind === 'component' && !unimplementedCore) continue
    out.push(
      raise(
        'COMPONENT_UNKNOWN',
        { stepId: step.id, ...boardOn(board) },
        { name: nameOf(step.use, 'component') },
      ),
    )
  }

  for (const trigger of doc.triggers ?? []) {
    const parsed = parseUse(trigger.use)
    if (!parsed) {
      out.push(raise('COMPONENT_MALFORMED', { triggerId: trigger.id }, { use: trigger.use }))
      continue
    }
    const unimplementedCore = parsed.root === 'core' && !CORE_TRIGGER_VERBS.has(trigger.use)
    if (manifests.get(trigger.use)?.kind === 'trigger' && !unimplementedCore) continue
    out.push(
      raise(
        'COMPONENT_UNKNOWN',
        { triggerId: trigger.id },
        { name: nameOf(trigger.use, 'trigger') },
      ),
    )
  }

  return out
}

/**
 * The verbs Hatua interprets structurally, held to what they mean.
 *
 * These are read from the tree rather than from a manifest, because a manifest
 * cannot express them: `core.fork`'s Branches and `core.for_each`'s body are
 * positions in the document, not fields under `with:`.
 */
export function malformedContainers(
  doc: WorkflowDefinition,
  manifests: ManifestIndex = new Map(),
): Diagnostic[] {
  const out: Diagnostic[] = []
  const catalogue = [...manifests.values()]

  for (const { step, board } of walkDocument(doc)) {
    const subject: Partial<Diagnostic> = { stepId: step.id, ...boardOn(board) }

    if (step.use === FORK_VERB) {
      const branches = step.branches ?? []
      // CONTEXT.md defines a Fork as "holding two or more Branches". One branch
      // is not a fork — it is the same path with a condition on it, which is
      // not a thing the runtime can do anything useful with.
      // Two codes rather than one message with a branch in it: an empty fork
      // was never configured, a one-branch fork is half-built, and the sentence
      // that helps differs.
      if (branches.length === 0) out.push(raise('FORK_HAS_NO_BRANCHES', subject))
      else if (branches.length < 2) out.push(raise('FORK_NEEDS_TWO_BRANCHES', subject))
    }

    // Only a fork has branches to run at the same time. Publish-blocking rather
    // than refused by the schema, so the document still loads and the
    // diagnostic sits on the Step carrying the key.
    if (step.concurrent !== undefined && step.use !== FORK_VERB) {
      out.push(raise('CONCURRENT_ON_NON_FORK', subject))
    }

    // Exactly one of `for` and `until` says when the run resumes, and no
    // manifest can state "one of". Both are manifest fields, so an empty string
    // and an absent key read the same.
    const waitWith = step.with as Record<string, unknown> | undefined
    if (
      step.use === WAIT_VERB &&
      resumeAbsent(own(waitWith, 'for')) === resumeAbsent(own(waitWith, 'until'))
    ) {
      out.push(raise('WAIT_DURATION_AMBIGUOUS', subject))
    }

    const resumeFields =
      step.use === WAIT_VERB ? WAIT_FIELDS : step.use === SIGNAL_VERB ? SIGNAL_FIELDS : []
    for (const [key, expected] of resumeFields) {
      const value = own(waitWith, key)
      if (!resumeAbsent(value) && !RESUME_VALUE_VALID[expected](value)) {
        out.push(
          raise(
            'WAIT_VALUE_INVALID',
            { ...subject, fieldKey: key },
            { expected: RESUME_VALUE_EXPECTED[expected] },
          ),
        )
      }
    }

    // One code for both loop verbs: the mistake is the same and so is the fix,
    // and the message names neither.
    if (
      (step.use === FOR_EACH_VERB || step.use === REPEAT_VERB) &&
      (step.steps ?? []).length === 0
    ) {
      out.push(raise('LOOP_HAS_NO_BODY', subject))
    }

    // Read from the tree rather than from `with:`, because that is where it
    // lives: `FIELD_KIND_TYPES` has no mappable boolean, so a condition under
    // `with:` would type-check as text — see `repeatSlot`.
    if (step.use === REPEAT_VERB && (step.until ?? '').trim() === '') {
      out.push(raise('REPEAT_HAS_NO_CONDITION', subject))
    }

    /*
     * A `core.try` is two regions, so it is two codes.
     *
     * Not LOOP_HAS_NO_BODY, which reads "this loop repeats nothing" — the right
     * sentence about a for_each and the wrong one about a verb that is not a
     * loop. The Fork's pair settled this shape already: separate codes where the
     * missing half differs, because the sentence that helps differs with it.
     */
    if (step.use === TRY_VERB) {
      if ((step.steps ?? []).length === 0) out.push(raise('TRY_HAS_NO_BODY', subject))
      if ((step.handler ?? []).length === 0) out.push(raise('TRY_HAS_NO_HANDLER', subject))
    }

    /*
     * The rule that makes `t: item` observable.
     *
     * `list` is a `ref` field and `FIELD_KIND_TYPES` maps `ref` to `unknown`, so
     * the ordinary Slot check accepts anything written there — which is how a
     * loop pointed at a number type-checks clean while `item` quietly resolves
     * to nothing and matches everything downstream. Only a statically-KNOWN
     * conflict is reported, matching the lattice everywhere else: an expression
     * with no static type is accepted with the run-time check every unknown
     * gets.
     */
    if (step.use === FOR_EACH_VERB) {
      const named = loopListType(doc, board, step, catalogue)
      if (named && named.type !== 'list' && named.type !== 'unknown' && named.type !== 'item') {
        out.push(
          raise(
            'LOOP_LIST_NOT_A_LIST',
            { ...subject, fieldKey: FOR_EACH_LIST_FIELD },
            {
              name: listReferenceOf(step) ?? FOR_EACH_LIST_FIELD,
              actual: named.type,
            },
          ),
        )
      }
    }

    if (step.use === SET_VAR_VERB) {
      const key = own((step.with ?? {}) as Record<string, unknown>, 'key')
      // A missing key is FIELD_REQUIRED's to report. Resolving `undefined`
      // against the Board would say no variable is called "undefined", which
      // names a variable the user never wrote.
      if (typeof key === 'string' && key !== '' && !varsOn(doc, board).some((v) => v.key === key)) {
        out.push(raise('VAR_UNKNOWN', { ...subject, fieldKey: 'key' }, { name: key }))
      }
    }
  }

  return out
}

/**
 * The fields a `core.set_var` takes. Labels rather than keys in the message,
 * matching every other required-field diagnostic — the sentence is read by
 * someone looking at a form, not at YAML.
 */
const SET_VAR_FIELDS: readonly (readonly [string, string])[] = [
  ['key', 'Variable'],
  ['value', 'Value'],
]

/** The path a loop's `list` names, when it names exactly one and nothing else. */
function listReferenceOf(step: Step): string | null {
  const template = own(step.with as Record<string, unknown> | undefined, FOR_EACH_LIST_FIELD)
  return typeof template === 'string' ? sourceReference(template) : null
}

/**
 * The declared type of what a loop's `list` names, or null when the document
 * does not say.
 *
 * Deliberately the same read `loopElementType` performs, one step short of
 * taking the element: the diagnostic and the binding must agree about which
 * lists are lists, and two readings of one field are two answers waiting to
 * disagree — a loop reported as iterating a number while `item` resolved
 * anyway, or the reverse.
 */
function loopListType(
  doc: WorkflowDefinition,
  board: BoardId,
  step: Step,
  manifests: readonly Manifest[],
): TypeNode | null {
  const path = listReferenceOf(step)
  if (path === null) return null
  return typeAtPath(scopeFor(doc, { board, id: step.id }, manifests), path)
}

/**
 * Whether a step list, read from its own root level, always reaches a path
 * terminator — a return, or a Step that ends the run, which discharges a
 * Block's obligation to return as surely as a return does.
 *
 * A call to a Block never terminates the caller's path, even when every path
 * through the Block ends the run: validation reads one Board at a time.
 *
 * A `core.fork` discharges the obligation only when a branch with no `when`
 * does. A fork runs every branch whose condition holds, and a branch with one
 * may not run, so only an unconditional branch is guaranteed to.
 *
 * The two loop verbs answer differently, and the difference is the whole rule.
 * A `core.for_each` never discharges it: a return inside its body exits the
 * Block early and is perfectly legal, but the list may be empty and the body
 * may never run. A `core.repeat` does, because it tests its `until` after the
 * body and therefore always runs it once. One question — is this region
 * guaranteed to run at all — which is the sibling-branch argument applied to
 * time rather than to paths.
 */
function alwaysReturns(steps: readonly Step[]): boolean {
  return alwaysEnds(steps, PATH_TERMINATORS)
}

/** Whether a step list always reaches one of `terminators`, by the rules `alwaysReturns` states. */
export function alwaysEnds(steps: readonly Step[], terminators: ReadonlySet<string>): boolean {
  return steps.some((step) => {
    if (terminators.has(step.use)) return true

    // A repeat tests its `until` AFTER the body, so the body always runs — and
    // a region guaranteed to run discharges what it guarantees. This is the one
    // line separating the two loop verbs, and it is the same question asked of
    // both: a `core.for_each`'s list may be empty, a repeat's first pass is
    // unconditional.
    if (step.use === REPEAT_VERB) return alwaysEnds(step.steps ?? [], terminators)

    /*
     * A `core.try` discharges the obligation only when BOTH regions do,
     * whichever terminator each ends in. A body ending in `core.fail` hands the
     * path to the handler, so it is the handler that decides whether the path
     * stays open.
     *
     * The body always runs, so on its own it would look like a repeat. But a
     * failure part-way through the body is exactly what a try exists to admit,
     * and that path leaves the body without finishing it and enters the handler
     * instead. So the guarantee is the conjunction: every path out of a try goes
     * through the body OR through the handler, and a region that may skip its
     * return leaves one of them open.
     */
    if (step.use === TRY_VERB) {
      return (
        alwaysEnds(step.steps ?? [], terminators) && alwaysEnds(step.handler ?? [], terminators)
      )
    }

    if (step.use !== FORK_VERB) return false

    /*
     * ONE unconditional branch that always ends is enough, because it always
     * runs. A branch with a `when` may not run, so it never counts. Asking every
     * branch instead refuses publish to a Block that does return on every path,
     * and leaves a Step after such a fork unreported when it can never run.
     */
    return (step.branches ?? []).some(
      (branch) => !conditional(branch) && alwaysEnds(branch.steps, terminators),
    )
  })
}

/** The verb that ends the run and carries its outcome out. */
const END_VERB = 'core.end@1'

/**
 * What a waiting verb's resume field holds: a duration in milliseconds, or the
 * instant to resume at. Listed in the order WAIT_VALUE_INVALID reports them.
 */
type ResumeValue = 'duration' | 'instant'
const WAIT_FIELDS: readonly (readonly [string, ResumeValue])[] = [
  ['for', 'duration'],
  ['until', 'instant'],
]
const SIGNAL_FIELDS: readonly (readonly [string, ResumeValue])[] = [['timeout', 'duration']]

/**
 * Whether a filled resume field can name a moment. Any string under a `number`
 * field is a Template, and its Slot check owns it; a `text` field's value is
 * judged only when it holds no `{{ }}`, because an expression is typed by its
 * Slot and checked when it runs.
 */
const RESUME_VALUE_VALID: Readonly<Record<ResumeValue, (value: unknown) => boolean>> = {
  duration: (value) =>
    typeof value === 'string' || (typeof value === 'number' && Number.isFinite(value) && value > 0),
  instant: (value) => typeof value === 'string' && (value.includes('{{') || isInstantText(value)),
}

const RESUME_VALUE_EXPECTED: Readonly<Record<ResumeValue, string>> = {
  duration: 'a number of milliseconds above zero',
  instant: 'a date and time with an offset, such as 2030-01-31T09:00:00Z',
}

/**
 * Anywhere in a branch of a concurrent fork, nested forks included, a
 * `core.return` or `core.end` (RETURN_IN_CONCURRENT_BRANCH) and a `core.wait`
 * or `core.signal` (WAIT_IN_CONCURRENT_BRANCH). The first two carry a value
 * out, and which branch's would win depends on timing; a parked branch would
 * need a resume state of its own beside the others. `core.fail` and
 * `core.stop` stay legal: the first failure cancels the siblings and fails the
 * fork.
 *
 * A `core.return` in a Block a branch calls returns from that Block, not from
 * the fork's Board, so it is not reported. A `core.end` or a wait in that
 * Block, or in any Block it calls in turn, ends or parks the whole run, so it
 * races exactly as one written in the branch does: it is reported once, on the
 * call, because the same Block may be called legally from outside a concurrent
 * branch (ADR-0039, ADR-0042).
 */
export function returnsInConcurrentBranches(doc: WorkflowDefinition): Diagnostic[] {
  const out: Diagnostic[] = []
  // Whether a step matching is reachable from a Block, through every region
  // and every Block it calls. `seen` holds the Blocks this search has entered,
  // so a cycle terminates; an unknown id is BLOCK_UNKNOWN's to report.
  const blockReaches = (
    id: string,
    matching: (use: string) => boolean,
    seen: Set<string>,
  ): boolean => {
    const block = blockOf(doc, id)
    if (block === undefined || seen.has(id)) return false
    seen.add(id)
    for (const step of walkSteps(block.steps)) {
      const called = blockIdOf(step.use)
      if (matching(step.use) || (called !== null && blockReaches(called, matching, seen))) {
        return true
      }
    }
    return false
  }
  const ends = (use: string) => use === END_VERB
  const waits = (use: string) => use === WAIT_VERB || use === SIGNAL_VERB
  const walk = (board: BoardId, steps: readonly Step[], concurrent: boolean) => {
    for (const step of steps) {
      const called = blockIdOf(step.use)
      const subject = { stepId: step.id, ...boardOn(board) }
      if (
        concurrent &&
        (step.use === RETURN_VERB ||
          ends(step.use) ||
          (called !== null && blockReaches(called, ends, new Set())))
      ) {
        out.push(raise('RETURN_IN_CONCURRENT_BRANCH', subject))
      }
      if (
        concurrent &&
        (waits(step.use) || (called !== null && blockReaches(called, waits, new Set())))
      ) {
        out.push(raise('WAIT_IN_CONCURRENT_BRANCH', subject))
      }
      // Once inside a concurrent branch, everything below is: a nested
      // `concurrent: false` fork still runs beside its enclosing siblings.
      const inBranch = concurrent || (step.use === FORK_VERB && step.concurrent !== false)
      for (const region of regionsOf(step)) {
        walk(board, region.steps, region.kind === 'branch' ? inBranch : concurrent)
      }
    }
  }
  for (const board of boards(doc)) walk(board.id, board.steps, false)
  return out
}

/**
 * A Policy on a Step that makes no handler call.
 *
 * A Policy retries one Host handler call in place, and a `core.*` or `block.*`
 * Step makes none: an outcome node or a container is control flow, and
 * retrying a region is `core.try`'s (ADR-0038). Read from the verb's root
 * alone, so it needs no manifest and a caller holding none gets it too.
 */
export function misplacedPolicies(doc: WorkflowDefinition): Diagnostic[] {
  const out: Diagnostic[] = []
  for (const { step, board } of walkDocument(doc)) {
    if (step.policy === undefined) continue
    if (step.use.startsWith('core.') || blockIdOf(step.use) !== null) {
      out.push(raise('POLICY_NOT_ALLOWED', { stepId: step.id, ...boardOn(board) }))
    }
  }
  return out
}

/**
 * The rules a Block carries: recursion, where a return may sit, and whether one
 * is reached.
 *
 * Recursion is answered here rather than by a runner's depth limit because
 * ADR-0013 refuses it at design time — "unbounded recursion is the jump problem
 * wearing a contract's clothes" — so both builders refuse the same document
 * rather than one of them discovering it in production.
 */
export function blockRules(doc: WorkflowDefinition): Diagnostic[] {
  const out: Diagnostic[] = []

  const declared = new Set<string>()
  for (const block of doc.blocks ?? []) {
    // A call resolves to the first block under an id, so a second is
    // unreachable — and every other reader would have to agree about which one
    // `block.x` meant. Reported rather than silently resolved.
    if (declared.has(block.id)) {
      out.push(raise('BLOCK_ID_DUPLICATE', { blockId: block.id }, { name: block.id }))
    }
    declared.add(block.id)
  }

  for (const block of doc.blocks ?? []) {
    for (const [side, declarations] of [
      ['parameter', block.params],
      ['output', block.outputs],
    ] as const) {
      const named = new Set<string>()
      for (const declaration of declarations ?? []) {
        if (named.has(declaration.k)) {
          out.push(
            raise(
              'DECLARATION_KEY_DUPLICATE',
              { blockId: block.id },
              { side, block: block.id, name: declaration.k },
            ),
          )
        }
        named.add(declaration.k)
      }
    }
  }

  for (const id of cyclicBlocks(doc)) {
    out.push(raise('BLOCK_RECURSION', { blockId: id }, { name: id }))
  }

  for (const board of boards(doc)) {
    const seen = new Set<string>()
    for (const step of walkSteps(board.steps)) {
      // Ids are scoped to a Board, so two blocks may each hold a `ret`. Two on
      // ONE board make `{{steps.ret}}` name two things, which is the one case a
      // Board cannot disambiguate.
      if (seen.has(step.id)) {
        out.push(
          raise('STEP_ID_DUPLICATE', { stepId: step.id, ...boardOn(board.id) }, { name: step.id }),
        )
      }
      seen.add(step.id)

      if (step.use === RETURN_VERB && board.id === null) {
        out.push(raise('RETURN_OUTSIDE_BLOCK', { stepId: step.id }))
      }
    }

    for (const list of stepLists(board.steps)) unreachableAfterTerminator(list, board.id, out)

    // A block that declares nothing publishes nothing and needs no return at
    // all: blocks used for their effects alone are the ordinary case.
    if (board.block && (board.block.outputs ?? []).length > 0) {
      if (!alwaysReturns(board.steps)) {
        out.push(
          raise(
            'BLOCK_PATH_WITHOUT_RETURN',
            { blockId: board.id ?? undefined },
            { name: board.block.id },
          ),
        )
      }
    }
  }

  return out
}

/**
 * A `core.manual` Trigger's inputs that cannot be read as declarations.
 *
 * Structural, for the reason `core.map`'s outputs are: the inputs ARE the
 * Trigger's outputs, and `with:` is a loose map the document schema cannot hold
 * to a declaration's shape. Every level of `of` is held to the same three rules,
 * and each diagnostic names its input by the dotted path from the top level.
 *
 * An entry with no name is reported and nothing else about it is: there is no
 * path to name it by, and `manualInputs` drops it. A named entry is checked for
 * a repeated key and for its type independently, so one entry can carry both.
 * The Go SDK's `MalformedTriggerInputs` raises the same sequence.
 */
export function malformedTriggerInputs(doc: WorkflowDefinition): Diagnostic[] {
  const out: Diagnostic[] = []
  for (const trigger of doc.triggers ?? []) {
    if (trigger.use !== MANUAL_VERB) continue
    const subject: Partial<Diagnostic> = { triggerId: trigger.id, fieldKey: MANUAL_INPUTS_FIELD }
    malformedInputs(
      out,
      subject,
      own(trigger.with as Record<string, unknown> | undefined, MANUAL_INPUTS_FIELD),
      '',
    )
  }
  return out
}

function malformedInputs(
  out: Diagnostic[],
  subject: Partial<Diagnostic>,
  value: unknown,
  prefix: string,
) {
  if (!Array.isArray(value)) return
  const named = new Set<string>()
  for (const item of value) {
    const fields = asMapping(item)
    const key = own(fields, 'k')
    if (typeof key !== 'string' || key.trim() === '') {
      out.push(raise('TRIGGER_INPUT_KEY_MISSING', subject))
      continue
    }
    const path = prefix + key
    if (named.has(key)) out.push(raise('TRIGGER_INPUT_KEY_DUPLICATE', subject, { name: path }))
    named.add(key)
    if (!declarableType(own(fields, 't'))) {
      out.push(raise('TRIGGER_INPUT_TYPE_INVALID', subject, { name: path }))
    }
    malformedInputs(out, subject, own(fields, 'of'), `${path}.`)
  }
}

/**
 * A `core.schedule` Trigger whose cron cannot be read or whose time zone is not
 * one Hatua knows (ADR-0044).
 *
 * An absent cron is FIELD_REQUIRED's to report, and an absent or empty time zone
 * means UTC. A zone of nothing but whitespace is not empty: a runner looks the
 * name up as written. The Go SDK's `MalformedSchedules` raises the same sequence.
 */
export function malformedSchedules(doc: WorkflowDefinition): Diagnostic[] {
  const out: Diagnostic[] = []
  for (const trigger of doc.triggers ?? []) {
    if (trigger.use !== SCHEDULE_VERB) continue
    const values = (trigger.with ?? {}) as Record<string, unknown>
    const cron = own(values, 'cron')
    if (!resumeAbsent(cron) && (typeof cron !== 'string' || !validCron(cron))) {
      out.push(raise('TRIGGER_SCHEDULE_CRON_INVALID', { triggerId: trigger.id, fieldKey: 'cron' }))
    }
    const zone = own(values, 'timezone') ?? ''
    if (zone !== '' && (typeof zone !== 'string' || !timeZones.includes(zone))) {
      out.push(
        raise('TRIGGER_SCHEDULE_TIMEZONE_UNKNOWN', { triggerId: trigger.id, fieldKey: 'timezone' }),
      )
    }
  }
  return out
}

/**
 * What stops a `core.schedule` Trigger firing, for a caller with no catalogue: a
 * missing cron, one that cannot be read, or an unknown time zone.
 *
 * `validateDefinition` raises all of these too, so a caller holding its answer
 * must not add this one. Narrowing the document to its schedules is what lets
 * the shared rules run against the schema's own manifests alone: nothing left in
 * it is a component only a Host could declare.
 */
export function scheduleRules(doc: WorkflowDefinition): Diagnostic[] {
  const schedules: WorkflowDefinition = {
    ...doc,
    triggers: (doc.triggers ?? []).filter((trigger) => trigger.use === SCHEDULE_VERB),
    steps: [],
    blocks: [],
  }
  return [
    ...missingRequiredFields(schedules, withCoreManifests(new Map())),
    ...malformedSchedules(schedules),
  ]
}

/**
 * Every step list in a tree — the root, each Branch's, each loop body's, and
 * each `core.try`'s handler.
 *
 * A region missing from here is a region the unreachable-step rule never looks
 * at, so a Step sitting after a terminator inside a handler would be reported
 * by neither language and published by both.
 */
function* stepLists(steps: readonly Step[]): Generator<readonly Step[]> {
  yield steps
  for (const step of steps) {
    for (const region of regionsOf(step)) yield* stepLists(region.steps)
  }
}

/**
 * Steps sitting after one that always terminates the path can never run.
 *
 * The Step that stops the list names the failure: one that ends the run on
 * every path finishes the workflow, and any other — a return, or a Fork mixing
 * a return with an end — hands back a Block.
 */
function unreachableAfterTerminator(steps: readonly Step[], board: BoardId, out: Diagnostic[]) {
  const stops = steps.findIndex((step) => alwaysReturns([step]))
  if (stops === -1) return
  const code = alwaysEnds(steps.slice(stops, stops + 1), RUN_TERMINATORS)
    ? 'STEP_AFTER_END'
    : 'STEP_AFTER_RETURN'
  for (const step of steps.slice(stops + 1)) {
    out.push(raise(code, { stepId: step.id, ...boardOn(board) }))
  }
}

const boardOn = (board: BoardId) => (board === null ? {} : { blockId: board })

const blockOn = (doc: WorkflowDefinition, board: BoardId): Block | undefined =>
  board === null ? undefined : blockOf(doc, board)

/*
 * Deliberately NOT a rule: a Branch with no Steps.
 *
 * "Do nothing on this path" is a legitimate design, and the schema allows it
 * (`steps` has no `minItems`). Flagging it would put a permanent error on a
 * workflow that is finished and correct, which is how a validation marker stops
 * being read at all.
 */

/** Every step-level rule, in one pass, indexed by the Step it belongs to. */
export interface Validity {
  /**
   * Diagnostics for each Step that has any, keyed by `stepKey` — Board and id
   * together, because a Block's `ret` and another Block's `ret` are two Steps.
   */
  byStep: ReadonlyMap<string, Diagnostic[]>
  /** The same, for Triggers, which are not Steps and are drawn by another region. */
  byTrigger: ReadonlyMap<string, Diagnostic[]>
  /** The same, for what belongs to a Block rather than to any Step in it. */
  byBlock: ReadonlyMap<string, Diagnostic[]>
  /**
   * The same, for what belongs to a Connection rather than to any Step using it.
   *
   * Only CONNECTION_NOT_ESTABLISHED files here: the other connection codes are
   * raised at a field, so they name a Step or a Trigger as well and belong on
   * the row the user can act on. A Connection declared and never wired is at
   * fault on its own — it is unfinished whether or not anything points at it
   * yet — and there is no Step to hang it on.
   *
   * A fourth map for the reason the second and third exist, and the fault is
   * filed once here rather than raised again at every field that points at the
   * Connection — the duplication `troubledBlocks` refuses for a call, one seam
   * over: a Publish gate counting faults must not count one Connection five
   * times because five Steps use it. The `conn` field that draws it looks the
   * Connection up by the id it holds.
   */
  byConnection: ReadonlyMap<string, Diagnostic[]>
  /**
   * Everything, in the order the rules ran.
   *
   * Returned rather than left to a caller to flatten out of `byStep`: a
   * diagnostic about a Trigger has no `stepId`, so flattening the Step map
   * silently drops it — and a Publish gate counting what it found there would
   * pass a workflow whose Trigger is missing a required field.
   */
  all: readonly Diagnostic[]
}

/**
 * Every Template on every Board, checked against the type its field declares
 * and the scope its Step can see.
 *
 * The fifth rule family, and the one that reaches into a different package:
 * `@hatua/expressions` owns the grammar and the checking, and has done since
 * before anything called it. What was missing was the walk — "which Templates
 * are there, and what may each of them address" is a question about a Workflow
 * Definition, which is this package's subject and not that one's.
 *
 * **Errors only.** An expression diagnostic carries a severity, and a warning
 * informs without blocking anything (ADR-0009's gradual typing: an unprovable
 * type defers to run time). A `Diagnostic` here carries `blocks` instead, whose
 * two values both block something, so a warning has nothing to become. The
 * Inspector calls `validate` itself and renders every severity; this pass exists
 * to mark cards and gate Publish, and neither is a warning's business.
 *
 * **Steps only.** A Trigger's fields and a Variable's initial value are
 * Templates too, and neither has a scope anyone has defined — `scopeFor` takes a
 * `StepRef` because a scope is a position in a tree, and a Trigger is upstream
 * of every position. Checking them against a scope invented here would be a
 * second answer to a question the model has not been asked yet.
 *
 * The manifests are read with the core set behind them, as `validateDefinition`
 * reads them, so a `core.for_each`'s `item` and a `core.try`'s `error` are in
 * scope whether or not the caller declares those verbs.
 *
 * The functions are the Host's declarations, laid over Hatua's own; with none, a
 * Template may call only Hatua's. A collision between them is reported here,
 * once, beside the Templates checked against the declarations it leaves.
 */
export function expressionRules(
  doc: WorkflowDefinition,
  manifests: ManifestIndex,
  context: readonly ContextKey[] = [],
  hostFunctions: readonly FunctionSpec[] = [],
): Diagnostic[] {
  manifests = withCoreManifests(manifests)
  const { functions, collisions } = functionDeclarations(hostFunctions)
  const out: Diagnostic[] = [...collisions]
  const catalogue = [...manifests.values()]
  // One memo for the whole document. A scope is positional, so every Step's
  // names each Step upstream of it — recomputing those per Step is what makes a
  // pass over a thousand Steps cost a second rather than a millisecond, and
  // this runs on every keystroke.
  const memo = newScopeMemo()

  for (const { step, board } of walkDocument(doc)) {
    const subject: Partial<Diagnostic> = { stepId: step.id, ...boardOn(board) }
    // Built once per Step and shared by every Slot on it: a Step's scope is a
    // fact about where it sits, and a `with:` map of ten fields is ten Templates
    // resolved against one answer.
    let scope: ScopeEntry[] | undefined

    const check = (slot: Slot) => {
      // A blank Template is not a wrong one. Whether a field may be left empty
      // is `req:`'s business, and whether a repeat may have no condition is
      // REPEAT_HAS_NO_CONDITION's — both already say so. Type-checking it too
      // reports "blank is not a boolean" beside "this has no condition", which
      // is one gap described twice. Whitespace and not just `''`, because the
      // rules that own the question all trim and two spellings of empty would
      // put the second sentence back for a field holding a space.
      if (slot.template.trim() === '') return
      scope ??= scopeFor(doc, { board, id: step.id }, catalogue, context, memo)
      for (const found of validate(slot.template, slot.expectedType, { scope, functions })) {
        if (found.severity !== 'error') continue
        out.push({
          code: found.code,
          message: found.message,
          blocks: 'publish',
          fieldKey: slot.name,
          ...subject,
        })
      }
    }

    for (const slot of slotsForStep(doc, board, step, manifests.get(step.use))) check(slot)

    // A `core.try` retry field's text is a Template, checked above; any other
    // literal has no Slot and has to be a number as written.
    for (const key of step.use === TRY_VERB ? ['attempts', 'backoff_ms'] : []) {
      const value = step.with?.[key]
      if (value === undefined || value === null) continue
      if (typeof value === 'number' || typeof value === 'string') continue
      const found = diagnostic('EXPR_TYPE_MISMATCH', 0, {
        name: key,
        expected: 'number',
        actual: typeOf(value as Value),
      })
      out.push({
        code: found.code,
        message: found.message,
        blocks: 'publish',
        fieldKey: key,
        ...subject,
      })
    }

    // A Branch's condition and a loop's termination test sit beside `steps:`
    // rather than under `with:`, which is what lets them be boolean at all —
    // `FIELD_KIND_TYPES` has no mappable boolean. So no manifest names them and
    // `slotsForStep` cannot yield them.
    for (const branch of step.branches ?? []) {
      if (conditional(branch)) check(whenSlot(branch.when ?? ''))
    }
    if (typeof step.until === 'string') check(repeatSlot(step.until))
  }

  return out
}

/**
 * What `validateDefinition` reads besides the document and its manifests.
 *
 * Each comes from the caller's environment rather than from the document, and
 * each may legitimately be absent.
 */
export interface ValidationInputs {
  /**
   * The Run Context keys. Scope rather than a verb: `run.*` is on every Board,
   * and a checker that was not given them would report every one as naming
   * nothing.
   */
  context?: readonly ContextKey[]
  /**
   * What the Host says each established Connection is. Absent, the two
   * connection codes that need a type go unreported; every other rule runs
   * either way.
   */
  connections?: ConnectionTypes
  /**
   * The Host's own function declarations, checked beside Hatua's: a call to one
   * gets arity and argument-type checking and its declared return type.
   * Declarations only — validation never runs a function, so no implementation
   * is asked for (ADR-0010).
   */
  functions?: readonly FunctionSpec[]
}

/**
 * Every rule family over every Board, filed by the subject each one names.
 *
 * Manifests are read with the schema's manifest for every core verb the caller
 * does not declare itself (`withCoreManifests`); a caller's own `core.*`
 * manifest wins. A caller holding no manifests still gets every rule over core
 * Steps and Triggers; for a Host verb it holds no manifest for, the rules that
 * read a manifest report nothing rather than guessing.
 *
 * `inputs` is everything that is not the document or a manifest. A Connection
 * stores an opaque `ref` and nothing more (ADR-0007), so its type comes from the
 * Host, asynchronously, and may never come at all — a Host that wires no
 * `ConnectionSource` is correctly configured, not broken. The Run Context keys
 * and the Host's functions are the same kind of input: the caller's to supply,
 * and correct to leave out.
 *
 * **Absence narrows this pass; it never stops it.** Handed no types, the two
 * connection codes that need one go unreported and every other family runs
 * exactly as it would have. The alternative — returning nothing until the
 * Connections arrive — would leave a Host that wires no `ConnectionSource` with
 * no validation whatsoever, silently, including the rules that have nothing to
 * do with Connections. See ADR-0022.
 */
export function validateDefinition(
  doc: WorkflowDefinition,
  manifests: ManifestIndex,
  inputs: ValidationInputs = {},
): Validity {
  manifests = withCoreManifests(manifests)
  const all = [
    ...unknownComponents(doc, manifests),
    ...missingRequiredFields(doc, manifests),
    ...malformedContainers(doc, manifests),
    ...returnsInConcurrentBranches(doc),
    ...misplacedPolicies(doc),
    ...blockRules(doc),
    ...malformedTriggerInputs(doc),
    ...malformedSchedules(doc),
    ...expressionRules(doc, manifests, inputs.context, inputs.functions),
    ...unresolvedConnections(doc),
    ...mismatchedConnections(doc, manifests, inputs.connections),
  ]

  const byStep = new Map<string, Diagnostic[]>()
  const byTrigger = new Map<string, Diagnostic[]>()
  const byBlock = new Map<string, Diagnostic[]>()
  const byConnection = new Map<string, Diagnostic[]>()

  const file = (map: Map<string, Diagnostic[]>, id: string, diagnostic: Diagnostic) => {
    const held = map.get(id)
    if (held) held.push(diagnostic)
    else map.set(id, [diagnostic])
  }

  for (const diagnostic of all) {
    if (diagnostic.stepId) {
      file(
        byStep,
        stepKey({ board: diagnostic.blockId ?? null, id: diagnostic.stepId }),
        diagnostic,
      )
    } else if (diagnostic.triggerId) file(byTrigger, diagnostic.triggerId, diagnostic)
    else if (diagnostic.blockId) file(byBlock, diagnostic.blockId, diagnostic)
    // Last, because a Connection is the subject of a fault only when no Step or
    // Trigger is. A `conn` field's diagnostic names both, and the row holding
    // the field is where somebody can act on it.
    else if (diagnostic.connectionId) file(byConnection, diagnostic.connectionId, diagnostic)
  }
  return { byStep, byTrigger, byBlock, byConnection, all }
}

/**
 * Hatua's own functions, as declarations without implementations: the base
 * `functionDeclarations` lays a Host's declarations over.
 *
 * Built from `CORE_FUNCTIONS` rather than `coreFunctions()`, which pairs each
 * declaration with the code that runs it: a builder validating a document never
 * calls one, and reaching for the registry would put all thirty-four
 * implementations in every Host's bundle to answer questions about arity.
 */
const CORE_DECLARATIONS: FunctionDeclarations = new Map(
  CORE_FUNCTIONS.map((spec) => [spec.qualified, { spec }]),
)

/**
 * Every function a Template may call: Hatua's, and the Host's laid over them.
 *
 * A Host spec is keyed by its `namespace` and `name`, and its `qualified` is
 * derived from the two rather than read — a `qualified` that disagreed with them
 * would check a call under one name and run it under another.
 *
 * A key declared twice, against a core function or between two Host specs, is a
 * collision, reported rather than settled: either answer is a workflow that
 * checks differently depending on which declaration came first, and neither is
 * discoverable from the workflow itself. The first declaration stays the one
 * calls are checked against, so a collision is one diagnostic and not one more
 * at every call. It has no Step to sit on, so it carries no subject. The Go
 * SDK's `functionDeclarations` is the same rule.
 */
function functionDeclarations(host: readonly FunctionSpec[]): {
  functions: FunctionDeclarations
  collisions: Diagnostic[]
} {
  if (host.length === 0) return { functions: CORE_DECLARATIONS, collisions: [] }
  const functions = new Map(CORE_DECLARATIONS)
  const collisions: Diagnostic[] = []
  for (const declared of host) {
    const spec: FunctionSpec = { ...declared, qualified: `${declared.namespace}.${declared.name}` }
    if (functions.has(spec.qualified)) {
      const found = diagnostic('EXPR_FUNCTION_COLLISION', 0, { name: spec.qualified })
      collisions.push({ code: found.code, message: found.message, blocks: 'publish' })
      continue
    }
    functions.set(spec.qualified, { spec })
  }
  return { functions, collisions }
}

/**
 * One function as a Function Manifest declares it: its namespace beside it,
 * and every field the manifest leaves optional still optional.
 */
export interface NamespacedFunction {
  readonly namespace: string
  readonly name: string
  readonly summary?: string
  readonly params?: readonly {
    readonly name: string
    readonly type: ParamSpec['type']
    readonly description?: string
    readonly optional?: boolean
    readonly variadic?: boolean
  }[]
  readonly returns: FunctionSpec['returns']
}

/**
 * Function Manifest declarations as the checker reads them.
 *
 * `qualified` is `namespace.name`; an absent summary or description is empty,
 * an absent parameter list is no parameters, and a parameter that does not say
 * it is optional or variadic is neither — which is what the manifest means by
 * leaving them out.
 *
 * Nothing checks a manifest's rows before they arrive, so a `params` that is
 * not an array reads as no parameters and a parameter that is not an object is
 * skipped — without this a malformed row throws inside the validation snapshot
 * and every component reading it fails during render.
 */
export const toFunctionSpecs = (functions: readonly NamespacedFunction[]): FunctionSpec[] =>
  functions.map((fn) => ({
    namespace: fn.namespace,
    name: fn.name,
    qualified: `${fn.namespace}.${fn.name}`,
    summary: fn.summary ?? '',
    params: (Array.isArray(fn.params) ? fn.params : [])
      .filter((param) => typeof param === 'object' && param !== null)
      .map((param) => ({
        name: param.name,
        type: param.type,
        description: param.description ?? '',
        optional: param.optional ?? false,
        variadic: param.variadic ?? false,
      })),
    returns: fn.returns,
  }))

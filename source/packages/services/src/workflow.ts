import { parseWorkflow, type WorkflowDocument } from '@hatua/document'
import { displayVerb, MANUAL_INPUTS_FIELD } from '@hatua/model'
import type { Declaration } from '@hatua/schema'
import {
  asObject,
  detachNode,
  entriesOf,
  insertNode,
  KEY_ORDER,
  listIn,
  mapIn,
  type Path,
  readAt,
  rewriteTemplates,
  setScalar,
  setScalarIn,
  TRIGGER_KEY_ORDER,
  topLevelList,
} from './ast'
import type { EditCommand } from './command'
import { requireUsableName } from './names'
import { renameTriggerOutput } from './trigger-references'

/**
 * The commands that address the workflow itself: its identity, its Triggers,
 * and the Connections it declares.
 *
 * Addressed by key, not by tree position. A Step is found by walking a tree and
 * spliced at an `InsertPoint`; `name` is one key on the root mapping and a
 * Trigger is one entry of one top-level list. That difference is why these are
 * not in `steps.ts` — nothing here needs the walk, and nothing there can be
 * written without it.
 *
 * **A Trigger is not a Step.** `triggers` is a top-level list, `scopeFor` emits
 * `triggers.<id>` per entry, and `removeStep` cannot reach one. CONTEXT.md is
 * unambiguous about it and the schema follows, which is what makes `core.start`
 * unnecessary.
 *
 * Every command splices or writes into the node the document already has,
 * rather than rebuilding one from the projection — the reasoning `steps.ts`
 * gives applies verbatim: the node carries the user's comments, key order and
 * quoting, and a rebuilt one would not.
 */

/**
 * Bind a Host's Connection handle to a workflow-local name.
 *
 * A `conn` field stores the NAME, never the handle: `connections[]` holds the
 * `ref` once, and every field that uses it points at the id. That is what lets
 * a Connection be renamed by the Host without touching a field, and it is why
 * picking one the workflow has not declared yet is two edits rather than one —
 * `sequence` makes them a single undo.
 *
 * The id is the caller's to choose, because the caller is the only thing that
 * knows what the other ids are and what this Connection is called. Nothing here
 * can mint one without reading a projection a command must not depend on.
 */
export function declareConnection(id: string, ref: string): EditCommand {
  return {
    label: `Add ${id}`,
    apply(document) {
      for (const { entry } of entriesOf(document, 'connections')) {
        // Both refuse rather than no-op, and the ref one matters most: this
        // command is composed with the one that points a field at `id`
        // (`sequence`), so returning quietly would leave the field naming a
        // Connection the workflow never declared — the `blocks: 'edit'` state
        // `@hatua/model` says only a hand-edit can produce. A caller that finds
        // the handle already bound wants the existing name, not a second one.
        if (entry.ref === ref) {
          throw new Error(`That connection is already declared as "${String(entry.id)}"`)
        }
        if (entry.id === id) throw new Error(`A connection named "${id}" already exists`)
      }

      const listPath = topLevelList(document, 'connections')
      const list = asObject(document).connections
      const index = Array.isArray(list) ? list.length : 0
      insertNode(document, listPath, index, document.ast.createNode({ id, ref }))
    },
  }
}

/** Enough to write a Trigger; the rest of its `with:` is the Workflow tab's to fill in. */
export interface NewTrigger {
  /** The manifest verb, e.g. `component.schedule.cron`. */
  use: string
  name?: string
  /** Minted from the ids already in the document when omitted. */
  id?: string
  /** Field values the Trigger starts with, under the keys its manifest declares. */
  with?: Record<string, unknown>
}

/**
 * Rename the workflow. `name` is free to change and nothing references it — a
 * Reference addresses a Step by id, never the document by name.
 */
export function setWorkflowName(name: string): EditCommand {
  return {
    label: 'Rename the workflow',
    apply(document) {
      setScalar(document, ['name'], name)
    },
  }
}

/**
 * Set the workflow's slug — the `id:` key, which is what the design calls the
 * slug and what the top bar renders beside the name.
 *
 * The schema calls it stable "across every version", and that is what it is:
 * publishing a Draft does not mint a new one, so every version of a workflow
 * carries the same slug. It is not immutable. A Host addresses a workflow
 * through its own `workflowId`, and whether that tracks this key is the Host's
 * to decide — the same bargain as a Trigger's id, and the same one ADR-0001
 * draws around the file generally: the user may write anything into it in Text
 * Mode, so a builder that refused to would only be harder to use than a text
 * editor.
 */
/**
 * Write the workflow's slug.
 *
 * Refuses an empty one, and nothing more: the schema spells a workflow's `id`
 * as a non-empty string rather than as an `identifier`, unlike a Block's or a
 * variable's key. Nothing addresses it from inside the document — it is the
 * Host's handle on the file — so the tighter rule the other names carry would
 * be this command inventing a constraint the contract does not have.
 */
export function setWorkflowSlug(slug: string): EditCommand {
  return {
    label: 'Change the slug',
    apply(document) {
      if (slug === '') throw new Error('A workflow needs a slug')
      setScalar(document, ['id'], slug)
    },
  }
}

/** The index of the Trigger under `id`, against the list as the document holds it. */
function locateTrigger(document: WorkflowDocument, id: string): number {
  for (const { entry, index } of entriesOf(document, 'triggers')) {
    if (entry.id === id) return index
  }
  throw new Error(`No Trigger with id "${id}"`)
}

/**
 * Ids are minted rather than random, so the same edits produce the same
 * document twice — which is what makes the round-trip tests assertable and
 * keeps a diff in the Host's repository readable. `t1`, `t2`… beside the `s1`,
 * `s2` a Step gets, because `{{ triggers.t1.at }}` and `{{ steps.s1.count }}` are
 * read side by side.
 */
function mintTriggerId(document: WorkflowDocument): string {
  const taken = new Set<string>()
  for (const { entry } of entriesOf(document, 'triggers')) {
    if (typeof entry.id === 'string') taken.add(entry.id)
  }
  for (let n = 1; ; n++) {
    const id = `t${n}`
    if (!taken.has(id)) return id
  }
}

/**
 * Add a Trigger. The Workflow tab's type picker is the consumer: a Manifest
 * names the `use`. A value the picker already knows goes in `with`, so adding the
 * Trigger is one undo; the rest follow one command at a time.
 */
export function addTrigger(trigger: NewTrigger): EditCommand {
  return {
    label: `Add ${trigger.name ?? displayVerb(trigger.use)}`,
    apply(document) {
      const listPath = topLevelList(document, 'triggers')
      const id = trigger.id ?? mintTriggerId(document)

      // Written key by key rather than spread from an object literal so the
      // order in the file is the order the schema documents — `id`, `use`,
      // `name`, `with`.
      const value: Record<string, unknown> = { id, use: trigger.use }
      if (trigger.name) value.name = trigger.name
      if (trigger.with && Object.keys(trigger.with).length > 0) value.with = trigger.with

      const list = asObject(document).triggers
      const index = Array.isArray(list) ? list.length : 0
      insertNode(document, listPath, index, document.ast.createNode(value))
    },
  }
}

/**
 * Remove a Trigger, and with it everything a Template addressed through
 * `{{ triggers.<id>.… }}`.
 *
 * Those References are not rewritten and not blocked. They go stale and the
 * checker reports them, exactly as it does for a Step that was removed — the
 * decision `docs/handoff.md` settles for a renamed variable, made for the same
 * reason: a repair pass would edit the user's file in places they are not
 * looking.
 */
export function removeTrigger(id: string): EditCommand {
  return {
    label: `Remove ${id}`,
    apply(document) {
      detachNode(document, ['triggers'], locateTrigger(document, id))
    },
  }
}

/** Rename a Trigger. Its `id` is what a Reference points at, so a rename breaks nothing. */
export function setTriggerName(id: string, name: string): EditCommand {
  return {
    label: `Rename ${id}`,
    apply(document) {
      setScalarIn(
        document,
        ['triggers', locateTrigger(document, id)],
        'name',
        TRIGGER_KEY_ORDER,
        name,
      )
    },
  }
}

/**
 * Write one of a Trigger's field values, under the key its Component Manifest
 * declares as `FieldSpec.k`.
 *
 * The value is whatever the field's kind holds — a Template for the kinds that
 * accept an Expression, a literal for the rest. Which is which is the
 * manifest's to say and never this command's: it is handed a value and writes
 * it, exactly as a Step's `with:` entry is.
 *
 * **A key already holding a list or a mapping is refused**, and so is a `with:`
 * that is not a mapping: replacing either discards everything the user wrote
 * under it. `setStepField` refuses the same.
 */
export function setTriggerField(
  id: string,
  key: string,
  value: string | number | boolean,
): EditCommand {
  return {
    label: `Edit ${id}`,
    apply(document) {
      const withPath = triggerWith(document, id)
      // No key order inside `with:`, so a created key is appended.
      setScalarIn(document, withPath, key, [], value)
    },
  }
}

/** The path of a Trigger's `with:`, created in its documented place when there is none. */
function triggerWith(document: WorkflowDocument, id: string): Path {
  return mapIn(document, ['triggers', locateTrigger(document, id)], 'with', TRIGGER_KEY_ORDER)
}

/** The order an input's keys are written in, which is a Declaration's. */
const INPUT_KEY_ORDER = ['k', 'label', 't', 'of']

/*
 * The commands on a manual Trigger's inputs.
 *
 * An input is addressed by its position in `with.inputs` as the document holds
 * it, never by its key: a hand-written list may hold a blank entry or two under
 * one key, and those are the rows a user most needs to edit. `manualInputs`
 * drops blank entries, so a position in what it returns is not one of these.
 */

const inputsPath = (document: WorkflowDocument, id: string): Path => [
  'triggers',
  locateTrigger(document, id),
  'with',
  MANUAL_INPUTS_FIELD,
]

/**
 * The path of one input, whose entry is a mapping by the time this returns.
 *
 * A bare `-` becomes an empty one, so a row that is there to be filled in can
 * be. An entry holding anything else is refused rather than replaced.
 */
function inputPath(document: WorkflowDocument, id: string, index: number): Path {
  const listPath = inputsPath(document, id)
  const list = readAt(document, listPath)
  if (!Array.isArray(list) || !(index in list)) {
    throw new Error(`No input at position ${index} on "${id}"`)
  }

  const path = [...listPath, index]
  const entry: unknown = list[index]
  if (entry === null) document.ast.setIn(path, document.ast.createNode({}))
  else if (typeof entry !== 'object' || Array.isArray(entry)) {
    throw new Error(`The input at position ${index} on "${id}" is not a mapping`)
  }
  return path
}

/** Throws when an input other than the one at `except` is already under `k`. */
function requireFreeInputKey(document: WorkflowDocument, id: string, k: string, except?: number) {
  for (const { entry, index } of entriesOf(document, inputsPath(document, id))) {
    if (index !== except && entry.k === k) throw new Error(`An input named "${k}" already exists`)
  }
}

/** Add an input to a manual Trigger, at the end of its list. */
export function addTriggerInput(id: string, input: Declaration): EditCommand {
  return {
    label: `Add ${input.label}`,
    apply(document) {
      requireUsableName(input.k)
      requireFreeInputKey(document, id, input.k)

      const withPath = triggerWith(document, id)
      const path = [...withPath, MANUAL_INPUTS_FIELD]
      // `inputs:` with nothing under it is an empty list, as `mapIn` reads a
      // dangling `with:`. `listIn` refuses it as a scalar.
      if (readAt(document, path) === null) document.ast.setIn(path, document.ast.createNode([]))
      const listPath = listIn(document, withPath, MANUAL_INPUTS_FIELD, [])

      const value: Record<string, unknown> = { k: input.k, label: input.label, t: input.t }
      if (input.of) value.of = input.of

      // The raw length, so a blank entry counts and the new one lands last.
      const list = readAt(document, listPath)
      const index = Array.isArray(list) ? list.length : 0
      insertNode(document, listPath, index, document.ast.createNode(value))
    },
  }
}

/**
 * Remove an input. References to it are left in place for the checker to
 * report, as `removeTrigger`'s are: there is nothing to point them at instead.
 */
export function removeTriggerInput(id: string, index: number): EditCommand {
  return {
    label: 'Remove an input',
    apply(document) {
      detachNode(document, inputsPath(document, id), index)
    },
  }
}

/**
 * Rename an input's key, and every `{{ triggers.<id>.<k> }}` that read it
 * (ADR-0021).
 *
 * Only the entry References resolve to takes them along. The first entry under
 * a key is the one a Trigger publishes, so renaming a later duplicate, or
 * keying an entry that had no key, rewrites nothing.
 */
export function renameTriggerInput(id: string, index: number, to: string): EditCommand {
  return {
    label: 'Rename an input',
    apply(document) {
      requireUsableName(to)
      requireFreeInputKey(document, id, to, index)

      const path = inputPath(document, id, index)
      const from = readAt(document, [...path, 'k'])
      const published = [...entriesOf(document, inputsPath(document, id))].find(
        ({ entry }) => entry.k === from,
      )
      setScalarIn(document, path, 'k', INPUT_KEY_ORDER, to)

      if (typeof from !== 'string' || from.trim() === '' || published?.index !== index) return
      // The whole document: a Trigger's id means one thing on every Board.
      rewriteTemplates(document, [], (source) => renameTriggerOutput(source, id, from, to))
    },
  }
}

/** Write an input's friendly label, which nothing references. */
export function setTriggerInputLabel(id: string, index: number, label: string): EditCommand {
  return {
    label: 'Rename an input',
    apply(document) {
      setScalarIn(document, inputPath(document, id, index), 'label', INPUT_KEY_ORDER, label)
    },
  }
}

/**
 * Write an input's declared type.
 *
 * `of` stays whatever the new type is. A user trying a type and going back
 * would otherwise lose a shape only the text of the file can restore.
 */
export function setTriggerInputType(id: string, index: number, t: Declaration['t']): EditCommand {
  return {
    label: 'Retype an input',
    apply(document) {
      setScalarIn(document, inputPath(document, id, index), 't', INPUT_KEY_ORDER, t)
    },
  }
}

/**
 * The keys that say WHICH document this is, as opposed to what is in it.
 *
 * ADR-0005 puts `version:` and `status:` in the YAML and makes them Hatua's,
 * and the top bar reads both straight off the open document. `id` addresses the
 * workflow on the port. None of the three is content a **Restore** may bring
 * across.
 */
const IDENTITY = ['id', 'version', 'status'] as const

/**
 * Write a whole YAML source into the **Draft**, keeping the **Draft**'s own
 * identity.
 *
 * Both whole-document edits take this shape: a **Restore** carrying an earlier
 * version's bytes, and a **Text Mode** edit carrying what the user typed. One
 * command, so either is one entry on the undo stack and one autosave rather
 * than a rewrite the user watches happen in pieces.
 *
 * ## Why the identity keys do not come across
 *
 * `version:` and `status:` live in the YAML (ADR-0005) and the bar renders them
 * as the readout, so a draft carrying version 3's copies says `v3 · Published`
 * beside a list saying `v6 draft` — one screen disagreeing with itself about
 * what is open. Worse, `publish()` sends the document's own bytes, so the
 * promoted version would claim to be an older, already-published one. `id` is
 * how the **Host** addresses the workflow, and a version that names a different
 * one is a version served in error rather than a rename to honour.
 *
 * A key the **Draft** does not have is not invented: the restored document is
 * left exactly as ill-formed as the one it replaced, because guessing an
 * identity is how a wrong one gets written to a file Hatua does not own.
 *
 * ## Why the contents are swapped rather than merged
 *
 * A restore is not a diff. Merging would leave keys the earlier version had
 * dropped — a Connection it no longer declares, a Trigger it retired — standing
 * in a document that is meant to BE that version, which is neither the old one
 * nor the new one and is what nobody asked for.
 *
 * The document-level comments travel with the contents for the same reason:
 * they are that version's, and the ones they replace described steps that are
 * no longer here.
 */
/**
 * Give `incoming` the identity the **Draft** holds, and touch it otherwise not
 * at all.
 *
 * The "not at all" is the point. `@hatua/document` returns a document that
 * stringifies byte-identically *while untouched*, so a single write anywhere in
 * the tree costs the whole file its comment alignment, its blank lines and its
 * flow style. A text edit is exactly where that matters, because the user IS the
 * serialiser: they typed the bytes, and handing back a re-serialisation is Hatua
 * rewriting a file it does not own.
 *
 * So each key is compared before it is written. The overwhelmingly common case —
 * a reader editing a document that already carries the right `id`, `version` and
 * `status`, and not touching any of them — writes nothing and keeps every byte.
 * A reader who DID change one gets it put back, and pays a re-serialisation for
 * it, which is the honest cost of correcting a key that is not theirs
 * (ADR-0005).
 */
export function alignIdentity(incoming: WorkflowDocument, from: WorkflowDocument): void {
  for (const key of IDENTITY) {
    const wanted = readAt(from, [key])
    if (readAt(incoming, [key]) === wanted) continue

    if (typeof wanted === 'string' || typeof wanted === 'number' || typeof wanted === 'boolean') {
      setScalarIn(incoming, [], key, KEY_ORDER, wanted)
    } else {
      // A key the Draft does not have is not invented — it is removed from what
      // was typed, so the two documents disagree about nothing.
      incoming.ast.deleteIn([key])
    }
  }
}

export function replaceContent(label: string, yaml: string): EditCommand {
  return {
    label,
    apply(document) {
      // Parsed BEFORE anything is written, so a source the Host cannot serve —
      // or a user cannot yet type — as a single YAML document throws with the
      // draft untouched. The store then changes nothing and reports the
      // refusal, which is what every command here does when it cannot address
      // what it was given.
      const incoming = parseWorkflow(yaml)

      const kept = IDENTITY.map((key) => [key, readAt(document, [key])] as const)

      document.ast.contents = incoming.ast.contents
      document.ast.comment = incoming.ast.comment
      document.ast.commentBefore = incoming.ast.commentBefore

      for (const [key, value] of kept) {
        if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
          setScalarIn(document, [], key, KEY_ORDER, value)
        } else {
          document.ast.deleteIn([key])
        }
      }
    },
  }
}

/**
 * Replace the **Draft**'s content with an earlier version's, keeping the
 * **Draft**'s own identity.
 *
 * One command, so it is one entry on the undo stack and one autosave, rather
 * than a rewrite the user watches happen in pieces.
 */
export function restoreContent(version: number, yaml: string): EditCommand {
  return replaceContent(`Restore version ${version}`, yaml)
}

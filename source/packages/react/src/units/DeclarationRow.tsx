import type { Ref } from 'react'
import { Select } from '../primitives/Select'
import { useReadOnly } from '../theme/readOnly'
import { CommittedInput } from './CommittedInput'
import { NameInput, RowCard, RowField, RowSummary } from './RowCard'
import styles from './RowCard.module.css'

/**
 * The types a `t` may name, in the order the schema lists them.
 *
 * One list for a variable and a declaration because the schema spells their `t`
 * identically "so one function reads both" — the six values, and `item`
 * deliberately absent from either, because `item` resolves by following a loop's
 * `list` back to a source output and neither of these is the output of anything.
 */
export const DECLARED_TYPES = ['text', 'number', 'boolean', 'datetime', 'object', 'list'] as const

/** What an input's type is called to the person choosing what will be asked for. */
const TYPE_WORDS: Record<string, string> = {
  text: 'text',
  number: 'number',
  boolean: 'yes / no',
  datetime: 'date and time',
  object: 'object',
  list: 'list',
}

/**
 * The friendly name a minted key deserves: `new_parameter_2` → `New parameter 2`.
 *
 * Derived rather than left equal to the key, because a row seeded with the key
 * in both boxes is two identical boxes holding identical text, and the caption
 * is then the only thing telling them apart. Derived rather than constant so
 * two new rows do not arrive under one name.
 */
export function labelFor(key: string): string {
  const words = key.replace(/_/g, ' ')
  return words.charAt(0).toUpperCase() + words.slice(1)
}

/** `new_parameter`, then `new_parameter_2` — the shape `addVariable` mints. */
export function mintKey(seed: string, taken: readonly string[]): string {
  const first = `new_${seed}`
  if (!taken.includes(first)) return first
  for (let n = 2; ; n++) {
    const key = `new_${seed}_${n}`
    if (!taken.includes(key)) return key
  }
}

export interface DeclarationRowProps {
  /**
   * A contract's row is named by its key and leads with the friendly name. An
   * input's is named by its position, `Input 2`, leads with the key and words
   * its types for whoever will be asked.
   */
  position?: number
  declaration: { k: string; label: string; t: string }
  /** Why the typed key cannot be used here, or null. */
  refuseKey: (next: string) => string | null
  /** The key box, for a caller that moves focus to a new row. */
  keyRef?: Ref<HTMLInputElement>
  onRemove: () => void
  onRename: (to: string) => void
  onLabel: (label: string) => void
  onType: (t: string) => void
}

/**
 * One declaration — a Block's parameter or output, or one of a manual Trigger's
 * inputs: a friendly name, the key every Reference names, and the declared type.
 *
 * In a contract **the name is first and the key is second**, which is the order
 * a Trigger's card uses and the order they are read in: the name is what shows
 * on the call site's field and in the reference tree, and the key is what a
 * Template writes. Both are editable and neither explains the other, so both
 * are captioned — a name box above a key box with nothing saying which is which
 * is two identical boxes.
 */
export function DeclarationRow({
  position,
  declaration,
  refuseKey,
  keyRef,
  onRemove,
  onRename,
  onLabel,
  onType,
}: DeclarationRowProps) {
  const readOnly = useReadOnly()
  const { k, label, t } = declaration
  const input = position !== undefined
  const subject = input ? `input ${position}` : k
  const word = (type: string) => (input ? (TYPE_WORDS[type] ?? type) : type)

  const nameBox = (
    <CommittedInput
      label={input ? `Label of ${subject}` : `Name of ${subject}`}
      value={label}
      disabled={readOnly}
      // A contract's `label` is required by the document's schema; an input's
      // may be left blank.
      onCommit={(next) => (input || next) && onLabel(next)}
    />
  )
  const keyBox = (
    <NameInput
      ref={keyRef}
      label={`Key of ${subject}`}
      value={k}
      mono
      refuse={refuseKey}
      onCommit={(next) => next !== k && onRename(next)}
    />
  )

  return (
    <RowCard
      title={subject}
      caption={input ? `Input ${position}` : 'Name'}
      summary={<RowSummary name={label || k || subject} meta={`${k} · ${word(t)}`} />}
      removeLabel={`Remove ${subject}`}
      onRemove={onRemove}
      name={input ? <RowField caption="Key">{keyBox}</RowField> : nameBox}
    >
      <RowField caption={input ? 'Label' : 'Key'}>{input ? nameBox : keyBox}</RowField>

      <RowField caption="Type">
        <Select
          aria-label={`Type of ${subject}`}
          className={styles.control}
          value={t}
          disabled={readOnly}
          onChange={(event) => onType(event.target.value)}
        >
          {/* A hand-written type outside the list stays selectable: without an
              option of its own the box would show the first one, which the
              document does not say. */}
          {(DECLARED_TYPES as readonly string[]).includes(t) ? null : (
            <option value={t}>{t || '—'}</option>
          )}
          {DECLARED_TYPES.map((type) => (
            <option key={type} value={type}>
              {word(type)}
            </option>
          ))}
        </Select>
      </RowField>
    </RowCard>
  )
}

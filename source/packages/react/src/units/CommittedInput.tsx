import { type ComponentPropsWithRef, useState } from 'react'
import { cx } from '../primitives/classNames'
import { Input } from '../primitives/Input'
import styles from './CommittedInput.module.css'
import css from './CommittedInput.module.css?inline'

/**
 * An input that holds what the user is typing and commits on blur.
 *
 * Controlled from the document it would fight the user: every keystroke is a
 * command, a command is a write, and a write re-parses — so the caret jumps to
 * the end on every letter. Held locally and committed once, the document sees
 * the value the user settled on.
 *
 * It still follows the document when the document moves under it — an undo, or
 * another region's edit. `committed` is the last value this input either
 * received or sent, so a change arriving from anywhere else is distinguishable
 * from the echo of its own edit.
 */
export function CommittedInput({
  value,
  onCommit,
  label,
  mono = false,
  ...rest
}: {
  value: string
  onCommit: (next: string) => void
  label: string
  mono?: boolean
} & Omit<ComponentPropsWithRef<'input'>, 'value' | 'onChange' | 'onBlur'>) {
  const [draft, setDraft] = useState(value)
  const [committed, setCommitted] = useState(value)

  if (value !== committed) {
    // Set during render rather than in an effect: an effect would paint the
    // stale value first, so an undo would flash the old text before correcting
    // itself. React re-renders immediately when state is set during render.
    setCommitted(value)
    setDraft(value)
  }

  const commit = () => {
    if (draft === committed) return
    setCommitted(draft)
    onCommit(draft)
  }

  return (
    <>
      <style href="hatua-committed-input" precedence="hatua">
        {css}
      </style>
      <Input
        {...rest}
        aria-label={label}
        className={cx(mono && styles.mono, rest.className)}
        value={draft}
        onChange={(event) => setDraft(event.target.value)}
        onBlur={commit}
        onKeyDown={(event) => {
          if (event.key === 'Enter') commit()
          if (event.key === 'Escape') setDraft(committed)
        }}
      />
    </>
  )
}

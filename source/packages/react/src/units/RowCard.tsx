import { type ComponentPropsWithRef, type ReactNode, useId, useState } from 'react'
import { cx } from '../primitives/classNames'
import { useReadOnly } from '../theme/readOnly'
import { CommittedInput } from './CommittedInput'
import { RemoveButton } from './RemoveButton'
import styles from './RowCard.module.css'
import css from './RowCard.module.css?inline'

/**
 * One captioned control inside a row card.
 *
 * The caption is a `<span>` and **not** a `<label>`. Every control here already
 * carries an accessible name saying which row it belongs to — `Name of thread`,
 * `Type of digest_to` — and a real `<label>` would put four controls on one
 * panel all answering to "Name". So the caption is what a reader sees, the
 * `aria-label` is what a reader hears, and the first is a prefix of the second.
 *
 * Without it the rows are three boxes of identical shape: a key, a label and a
 * type read as one six-box run the moment a second row appears, and nothing on
 * screen says which box is which.
 */
export function RowField({
  caption,
  aside,
  children,
}: {
  caption: string
  /** A control belonging to the row rather than to the box — the bin. */
  aside?: ReactNode
  children: ReactNode
}) {
  return (
    <div className={styles.field}>
      <div className={styles.fieldHead}>
        <span className={styles.label}>{caption}</span>
        {aside}
      </div>
      {children}
    </div>
  )
}

/**
 * One row of the panel — a Trigger, a parameter, an output, a variable — as a
 * card that folds.
 *
 * **Folded, the row is one line and not just its name.** A contract with six
 * parameters is a page of boxes expanded and six lines folded, and a line
 * carrying only the name spends the width without answering the question the
 * user came with: the summary is `Thread · thread · text`, which is the whole
 * declaration. The canvas already says a Board's root this way — `2 params · 1
 * output` — so it is the panel agreeing with the map rather than a new idea.
 *
 * **Open by default.** Folding is a user managing clutter; a tab that opens
 * folded hides the editor from somebody who came to edit, and a Block with one
 * parameter would hide its only field for nothing.
 *
 * The state is the card's own. Nothing outside this panel draws a declaration,
 * so there is no second surface to keep in step — which is the whole reason the
 * canvas's collapse is lifted into `views/Build` and this is not. It resets
 * when the row's key changes, because the key is the React key: that is a row
 * somebody has just renamed and is still working on.
 *
 * The chevron is a button of its own rather than the whole header. The summary
 * holds a key a user may want to select, and text inside a button cannot be
 * selected — and an icon button with an `aria-label` is what the bin beside it
 * already is.
 */
export function RowCard({
  title,
  summary,
  caption,
  name,
  note,
  removeLabel,
  onRemove,
  children,
}: {
  /** Which row this is, for the fold and remove controls to name. */
  title: string
  /** The whole row on one line, for when it is folded. */
  summary: ReactNode
  /** The first field's caption, which the header carries while open. */
  caption: string
  /** The first field's control. */
  name: ReactNode
  /**
   * What is wrong with this row, if anything.
   *
   * Outside the fold and not inside it: a folded row that hid its own
   * diagnostic would let somebody tidy a problem off their screen, and the
   * fold is for managing height rather than for silencing the checker.
   *
   * Given the fold's state, because a row whose body is on screen has somewhere
   * better to put a diagnostic that names a field — under the control it is
   * about — and a folded one has not. The invariant is what the row SAYS, not
   * where it says it.
   */
  note?: ReactNode | ((open: boolean) => ReactNode)
  removeLabel: string
  onRemove: () => void
  children?: ReactNode
}) {
  const readOnly = useReadOnly()
  const [open, setOpen] = useState(true)
  const bodyId = useId()

  return (
    <li className={styles.card}>
      <style href="hatua-row-card" precedence="hatua">
        {css}
      </style>
      <div className={styles.cardHead}>
        <button
          type="button"
          className={styles.disclosure}
          aria-expanded={open}
          // Only while the body exists. Pointing at an id that is not rendered
          // gives a screen reader a region it cannot navigate to.
          aria-controls={open ? bodyId : undefined}
          aria-label={`Collapse ${title}`}
          onClick={() => setOpen((was) => !was)}
        >
          {/*
            Drawn rather than typed, for the reason the canvas's is: a Host
            chooses the face this renders in and the theme's own draws `▾` at
            four pixels wide. It turns to point at the row it is holding shut
            instead of swapping for a second character, so the two states are
            one shape at two angles.
          */}
          <svg
            className={cx(styles.chevron, !open && styles.shut)}
            viewBox="0 0 10 10"
            width="10"
            height="10"
            focusable="false"
            aria-hidden="true"
          >
            <path
              d="M2 4 5 7 8 4"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.4"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
        </button>
        {open ? <span className={styles.label}>{caption}</span> : summary}
        {/* On the header's line rather than beside the box below, so the box
            keeps the whole width — a key, a Template and a friendly name each
            need it, and a bin in a second column takes 32px off every one. */}
        {/* Not drawn once the session has ended: a bin exists only to change
            the document, so an inert one is a control with nothing behind it.
            What it would have removed stays readable. */}
        {readOnly ? null : <RemoveButton label={removeLabel} onClick={onRemove} />}
      </div>
      {typeof note === 'function' ? note(open) : note}
      {open ? (
        <div id={bodyId} className={styles.cardBody}>
          {name}
          {children}
        </div>
      ) : null}
    </li>
  )
}

/**
 * A folded row on one line: what it is called, then what it is.
 *
 * The name gives way before the rest does. A long name is the half a reader
 * recognises from its start and can hover or unfold to finish; a key truncated
 * to nothing is the row losing the thing that identifies it.
 */
export function RowSummary({ name, meta, mono }: { name: string; meta: string; mono?: boolean }) {
  return (
    <p className={styles.summary}>
      {/* `title` because a 304px panel cannot always hold three facts on one
          line, and the name is the one that gives way: the key beside it is
          what every call site writes, so the row stays identifiable while the
          prose is a hover and an unfold away. */}
      <span className={cx(styles.summaryName, mono && styles.mono)} title={name}>
        {name}
      </span>
      <span className={styles.summaryMeta}>{meta}</span>
    </p>
  )
}

/**
 * A name box that refuses a name the document cannot hold, and says so.
 *
 * Every command that writes a name throws on one it cannot use — a duplicate
 * key, or a name the schema's `identifier` refuses — and `EditingStore.apply`
 * turns a throw into a no-op. That is the right thing to do with a command
 * built against a tree that has moved on, and the wrong thing to do to a person
 * typing: the field appears to reject characters at random and says nothing
 * about why.
 *
 * So the box asks the same question the command will and declines to commit.
 * The name goes back to the one that is still true and the reason sits under
 * the field, which is the half that was missing: a box that reverts and says
 * nothing is indistinguishable from one that is broken.
 */
export function NameInput({
  value,
  refuse,
  onCommit,
  className,
  ...rest
}: {
  value: string
  /** Why the typed name cannot be used, or null. */
  refuse: (next: string) => string | null
  onCommit: (next: string) => void
  label: string
  mono?: boolean
} & Omit<ComponentPropsWithRef<'input'>, 'value' | 'onChange' | 'onBlur'>) {
  const readOnly = useReadOnly()
  const [clash, setClash] = useState<string | null>(null)
  const noteId = useId()

  return (
    // One element and not a fragment. Every row this sits in is a grid — a key
    // box beside a bin button — so a loose message would take the bin's column
    // and push it onto a line of its own.
    <div className={cx(styles.unique, className)}>
      <style href="hatua-row-card" precedence="hatua">
        {css}
      </style>
      <CommittedInput
        {...rest}
        disabled={readOnly}
        // `aria-describedby` only while there is something to describe:
        // pointing at an element that is not rendered describes nothing and
        // gives a screen reader a dangling reference.
        aria-describedby={clash ? noteId : rest['aria-describedby']}
        aria-invalid={clash ? true : undefined}
        value={value}
        onCommit={(next) => {
          const why = refuse(next)
          if (why) {
            setClash(why)
            return
          }
          setClash(null)
          onCommit(next)
        }}
      />
      {clash ? (
        // `role="status"` rather than `alert`: this is a correction to
        // something the user is in the middle of, not an interruption, and the
        // same line ADR-0009 draws for a Trigger that is not filled in.
        <p className={styles.problems} id={noteId} role="status">
          {clash}
        </p>
      ) : null}
    </div>
  )
}

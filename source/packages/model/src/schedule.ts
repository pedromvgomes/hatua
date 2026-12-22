/**
 * The grammar a `core.schedule` cron is held to, and nothing a cron library adds
 * to it: macros, `L`, `W`, `#` and `?` are read differently by different
 * libraries, so two runners would fire at different times (ADR-0044).
 *
 * The Go SDK's `schedule.go` is the mirror of this file, pattern for pattern.
 */

/**
 * The numbers one field holds and the names that may stand for them: the nth
 * name is `min` + n.
 */
interface CronField {
  readonly min: number
  readonly max: number
  readonly names?: readonly string[]
}

const CRON_FIELDS: readonly CronField[] = [
  { min: 0, max: 59 },
  { min: 0, max: 23 },
  { min: 1, max: 31 },
  {
    min: 1,
    max: 12,
    names: ['JAN', 'FEB', 'MAR', 'APR', 'MAY', 'JUN', 'JUL', 'AUG', 'SEP', 'OCT', 'NOV', 'DEC'],
  },
  { min: 0, max: 7, names: ['SUN', 'MON', 'TUE', 'WED', 'THU', 'FRI', 'SAT'] },
]

/**
 * `*`, a value or a range, then an optional step. The letters are spelled out in
 * both cases: upper-casing maps U+017F to `S`, which would read `ſUN` as a
 * Sunday.
 */
const CRON_ITEM =
  /^(?:\*|([0-9]{1,2}|[A-Za-z]{3})(?:-([0-9]{1,2}|[A-Za-z]{3}))?)(?:\/([0-9]{1,2}))?$/

export function validCron(cron: string): boolean {
  // Not `\s` or `trim()`: only spaces and tabs separate fields.
  const parts = cron.split(/[ \t]+/).filter((part) => part !== '')
  return (
    parts.length === CRON_FIELDS.length &&
    CRON_FIELDS.every((field, i) =>
      (parts[i] as string).split(',').every((item) => holds(field, item)),
    )
  )
}

function holds(field: CronField, item: string): boolean {
  const match = CRON_ITEM.exec(item)
  if (!match) return false
  const [, low, high, step] = match
  if (step !== undefined) {
    // A step counts through a range, and a lone value is not one.
    if (low !== undefined && high === undefined) return false
    if (Number(step) < 1 || Number(step) > field.max) return false
  }
  if (low === undefined) return true
  const from = numberOf(field, low)
  const to = numberOf(field, high ?? low)
  return field.min <= from && from <= to && to <= field.max
}

/** The number an item's bound stands for, or -1 for a name the field does not have. */
function numberOf(field: CronField, bound: string): number {
  if (/^[0-9]/.test(bound)) return Number(bound)
  const index = field.names?.indexOf(bound.toUpperCase()) ?? -1
  return index === -1 ? -1 : field.min + index
}

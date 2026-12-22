import type { ReactNode } from 'react'

/**
 * The glyph for each verb under `core.`, as shapes on a 16x16 grid drawn by
 * stroke alone. Keyed without the version: two versions of a verb are one thing
 * to whoever reads the card.
 *
 * A `Map`, because the key comes from a Host's document and catalogue, and a
 * plain object answers `constructor` with a function.
 */
const GLYPHS: ReadonlyMap<string, ReactNode> = new Map([
  // One path splitting in two.
  ['core.fork', <path key="d" d="M8 14V9.5L3.5 5V2M8 9.5 12.5 5V2" />],
  // Around again.
  ['core.repeat', <path key="d" d="M13 8a5 5 0 1 1-1.6-3.7M12 1.5v3H9" />],
  // A list, item by item.
  ['core.for_each', <path key="d" d="M6 4h8M6 8h8M6 12h8M2.5 4h.5M2.5 8h.5M2.5 12h.5" />],
  // A shield: what the steps inside fail against.
  ['core.try', <path key="d" d="M8 1.8 13 3.6V8c0 3-2.2 5.2-5 6.2C5.2 13.2 3 11 3 8V3.6Z" />],
  // A finishing flag.
  ['core.end', <path key="d" d="M3.5 14.5V2.5h9l-2 3 2 3h-9" />],
  // A cross in a circle.
  ['core.fail', <path key="d" d="M14 8A6 6 0 1 1 2 8a6 6 0 0 1 12 0ZM6 6l4 4M10 6l-4 4" />],
  // An octagon, as on a stop sign.
  ['core.stop', <path key="d" d="M5.5 2h5L14 5.5v5L10.5 14h-5L2 10.5v-5Z" />],
  // Braces: values being shaped.
  [
    'core.map',
    <path
      key="d"
      d="M6 2.5C4 2.5 5 7 2.5 8 5 9 4 13.5 6 13.5M10 2.5c2 0 1 4.5 3.5 5.5-2.5 1-1.5 5.5-3.5 5.5"
    />,
  ],
  // An equals sign in a box.
  ['core.set_var', <path key="d" d="M2.5 2.5h11v11h-11ZM5.5 6.5h5M5.5 9.5h5" />],
  // An arrow leaving a bracket.
  ['core.return', <path key="d" d="M10 2.5h3.5v11H10M10 8H2.5M5.5 5l-3 3 3 3" />],
  // An hourglass.
  ['core.wait', <path key="d" d="M4 2h8M4 14h8M5 2v2.5L8 8l3-3.5V2M5 14v-2.5L8 8l3 3.5V14" />],
  // Something arriving from outside.
  [
    'core.signal',
    <path
      key="d"
      d="M8 9.5v.1M5.5 12a3.5 3.5 0 0 1 0-5M10.5 7a3.5 3.5 0 0 1 0 5M3.5 14a6.5 6.5 0 0 1 0-9M12.5 5a6.5 6.5 0 0 1 0 9"
    />,
  ],
  // A play mark: started by hand.
  ['core.manual', <path key="d" d="M5 3v10l8-5Z" />],
  // A clock.
  ['core.schedule', <path key="d" d="M14 8A6 6 0 1 1 2 8a6 6 0 0 1 12 0ZM8 4.5V8l2.5 1.5" />],
])

/** The shapes for a core verb, or undefined for any other. */
export const coreGlyph = (use: string): ReactNode => GLYPHS.get(use.replace(/@.*$/, ''))

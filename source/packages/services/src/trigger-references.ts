import { type Expression, referencesIn, tryParseTemplate } from '@hatua/expressions'

/**
 * Rewrite every Reference to one of a Trigger's outputs, and return the Template.
 *
 * `renamePath` compares a Reference with one dotted spelling. The grammar has
 * more: `triggers.t1.k`, `triggers.t1["k"]`, `triggers["t1"].k` and
 * `(triggers.t1).k` all read the same value. The checker does not know what an
 * index into an object names, so a bracketed Reference left behind by a rename
 * is not even reported: the workflow publishes and then fails when it runs.
 *
 * So the segments are compared in the tree, where every spelling is the same
 * chain, and the source decides only which characters the key occupies. Those
 * are replaced and nothing around them is: brackets, quotes and spacing stay as
 * the user wrote them (ADR-0021). `to` is an `identifier`, so it is valid as a
 * member and inside either quote.
 *
 * A key the expression computes, `triggers.t1[var.which]`, names nothing until
 * it runs and is left alone, as is a Template that does not parse.
 */
export function renameTriggerOutput(source: string, id: string, from: string, to: string): string {
  const parsed = tryParseTemplate(source)
  if (!parsed.ok) return source

  const swaps: { start: number; end: number }[] = []
  for (const segment of parsed.template.segments) {
    if (segment.kind !== 'Hole') continue
    for (const node of referencesIn(segment.expr)) {
      const [root, trigger, output] = chainOf(node)
      if (root?.kind !== 'Name' || root.name !== 'triggers') continue
      if (!trigger || keyOf(trigger) !== id || !output || keyOf(output) !== from) continue
      const span = keySpan(source, root.at, output)
      if (span) swaps.push(span)
    }
  }

  // Applied last-first, so an earlier swap cannot move a later one's offset.
  let out = source
  for (const { start, end } of swaps.sort((a, b) => b.start - a.start)) {
    out = out.slice(0, start) + to + out.slice(end)
  }
  return out
}

/** A Reference's nodes from its root outwards: `a.b["c"]` is `a`, `a.b`, `a.b["c"]`. */
function chainOf(node: Expression): Expression[] {
  return 'object' in node ? [...chainOf(node.object), node] : [node]
}

/** The key one node reads off its object, however it is spelled. */
function keyOf(node: Expression): string | undefined {
  if (node.kind === 'Member') return node.name
  if (node.kind === 'Index' && node.index.kind === 'Literal') {
    return typeof node.index.value === 'string' ? node.index.value : undefined
  }
  return undefined
}

const QUOTED = String.raw`(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`

/** One quoted key. */
const QUOTED_KEY = new RegExp(QUOTED, 'y')

/** `triggers` and the segment naming the Trigger, with any parentheses closed after each. */
const TRIGGER_PREFIX = new RegExp(
  String.raw`triggers[\s)]*(?:\.\w+|\[[\s(]*${QUOTED}[\s)]*\])[\s)]*`,
  'y',
)

/** The characters `output`'s key occupies, given where the Reference's root starts. */
function keySpan(source: string, rootAt: number, output: Expression) {
  if (output.kind === 'Index') {
    // The literal knows where it starts; the key is what sits inside its quotes.
    const end = matchEnd(QUOTED_KEY, source, output.index.at)
    return end === undefined ? undefined : { start: output.index.at + 1, end: end - 1 }
  }
  // A Member's `at` is where the whole path starts, so its name is found by
  // reading past what comes before it.
  const dot = matchEnd(TRIGGER_PREFIX, source, rootAt)
  if (dot === undefined || output.kind !== 'Member') return undefined
  return { start: dot + 1, end: dot + 1 + output.name.length }
}

/** Where a sticky pattern stops matching from `at`, or undefined when it does not match there. */
function matchEnd(pattern: RegExp, source: string, at: number): number | undefined {
  pattern.lastIndex = at
  return pattern.test(source) ? pattern.lastIndex : undefined
}

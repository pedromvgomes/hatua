import type { Step } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { isContainer, nameOf, regionKey, regionsOf, summaryOf } from './tree'

/**
 * The region vocabulary: which regions a Step nests, what each one is called,
 * and what a card or a row says about the Step itself.
 *
 * All of it is here rather than at each surface. `<StepList>`, `@hatua/layout`
 * and `<FlowMap>` are three readers of one question, and a word each of them
 * worked out for itself is a word two of them can disagree about.
 */

const fork = (branches: { label: string; when?: string }[]): Step => ({
  id: 'sort',
  use: 'core.fork@1',
  branches: branches.map((branch) => ({ ...branch, steps: [] })),
})

const keywords = (step: Step) => [...regionsOf(step)].map((region) => region.keyword)

describe('the word over a region', () => {
  it('says `if` over a Branch with a condition and `always` over one without', () => {
    expect(
      keywords(fork([{ label: 'A', when: 'x' }, { label: 'B' }, { label: 'C', when: 'y' }])),
    ).toEqual(['if', 'always', 'if'])
    expect(keywords(fork([{ label: 'A' }, { label: 'B' }]))).toEqual(['always', 'always'])
  })

  it('says the same words whether or not the fork runs its Branches at the same time', () => {
    const sequential = { ...fork([{ label: 'A', when: 'x' }, { label: 'B' }]), concurrent: false }
    expect(keywords(sequential)).toEqual(['if', 'always'])
  })

  /*
   * A blank condition is read as an absent one, as the Go SDK reads it: a blank
   * Template is never checked, so a Branch that ran on it would run on text
   * nothing validated.
   */
  it('reads an empty or blank condition as no condition at all', () => {
    expect(
      keywords(
        fork([
          { label: 'A', when: '' },
          { label: 'B', when: '   ' },
        ]),
      ),
    ).toEqual(['always', 'always'])
  })

  it('says `attempt` over a try’s body and `loop` over everything else’s', () => {
    // `steps:` is one key holding two ideas. Reading "loop" over the Steps a
    // try is protecting would name the wrong control flow.
    expect(keywords({ id: 't', use: 'core.try@1', steps: [] })).toEqual(['attempt'])
    expect(keywords({ id: 'e', use: 'core.for_each@1', steps: [] })).toEqual(['loop'])
    expect(keywords({ id: 'r', use: 'core.repeat@1', steps: [] })).toEqual(['loop'])
  })

  it('says `on failure` over a handler, on any verb', () => {
    // A `handler:` on a fork is meaningless and no runner reads it, but
    // `walkSteps` yields the Steps inside it — so a surface that refused to
    // name the region would make them unreachable rather than absent.
    expect(keywords({ id: 'f', use: 'core.fork@1', handler: [] })).toEqual(['on failure'])
  })

  it('names every region a Step carries, in document order', () => {
    const confused: Step = {
      id: 'c',
      use: 'core.fork@1',
      branches: [{ label: 'One', when: 'x', steps: [] }],
      steps: [],
      handler: [],
    }
    expect([...regionsOf(confused)].map((region) => region.kind)).toEqual([
      'branch',
      'body',
      'handler',
    ])
    expect(keywords(confused)).toEqual(['if', 'loop', 'on failure'])
  })
})

describe('whether a region always runs', () => {
  const always = (step: Step) => [...regionsOf(step)].map((region) => region.always)

  it('is false for a Branch with a `when`, which is answered at run time, and true without', () => {
    expect(always(fork([{ label: 'A', when: 'x' }, { label: 'B' }]))).toEqual([false, true])
    expect(always(fork([{ label: 'A', when: ' ' }]))).toEqual([true])
  })

  it("is true for a `core.try`'s body and false for its handler", () => {
    expect(always({ id: 't', use: 'core.try@1', steps: [], handler: [] })).toEqual([true, false])
  })

  it('separates the two loop verbs, because a repeat tests `until` after its body', () => {
    expect(always({ id: 'r', use: 'core.repeat@1', steps: [] })).toEqual([true])
    expect(always({ id: 'e', use: 'core.for_each@1', steps: [] })).toEqual([false])
  })

  it('is false for a body under a verb nothing declares, which guarantees nothing', () => {
    expect(always({ id: 'x', use: 'component.thing.do@1', steps: [] })).toEqual([false])
  })
})

describe('regionKey', () => {
  it('separates two regions of one Step, which `stepKey` alone cannot', () => {
    expect(regionKey({ board: null, id: 't', kind: 'body' })).not.toBe(
      regionKey({ board: null, id: 't', kind: 'handler' }),
    )
  })

  it("separates a Fork's Branches by index, because they share a kind", () => {
    expect(regionKey({ board: null, id: 'f', kind: 'branch', branchIndex: 0 })).not.toBe(
      regionKey({ board: null, id: 'f', kind: 'branch', branchIndex: 1 }),
    )
  })

  it('separates the same region on two Boards, because ids are Board-local', () => {
    expect(regionKey({ board: null, id: 't', kind: 'body' })).not.toBe(
      regionKey({ board: 'blk', id: 't', kind: 'body' }),
    )
  })

  it('gives one region one spelling, so two readers cannot pick two separators', () => {
    expect(regionKey({ board: 'blk', id: 'f', kind: 'branch', branchIndex: 2 })).toBe(
      'blk/f#branch:2',
    )
  })
})

describe('nameOf', () => {
  it('falls back to the id, which is what a Step always has', () => {
    expect(nameOf({ id: 's1', use: 'core.end@1', name: 'Stop' })).toBe('Stop')
    expect(nameOf({ id: 's1', use: 'core.end@1' })).toBe('s1')
    expect(nameOf({ id: 's1', use: 'core.end@1', name: '' })).toBe('s1')
  })
})

describe('summaryOf', () => {
  it('is the verb alone on a leaf', () => {
    expect(summaryOf({ id: 's1', use: 'component.email.fetch@1' })).toBe('component.email.fetch')
  })

  it('counts a fork’s Branches', () => {
    expect(summaryOf(fork([{ label: 'A' }, { label: 'B' }]))).toBe('core.fork · 2 branches')
    expect(summaryOf(fork([{ label: 'A' }]))).toBe('core.fork · 1 branch')
  })

  /*
   * Enumerated off `regionsOf` rather than off `steps:`. Read off the body
   * alone, a `core.try` carrying only a handler says `core.try` and nothing
   * more — a card with a chevron and an `on failure` region under it,
   * describing itself as a leaf.
   */
  it('says a try has a handler even when it has no body', () => {
    const step: Step = { id: 't', use: 'core.try@1', handler: [{ id: 'h', use: 'core.end@1' }] }
    expect(isContainer(step)).toBe(true)
    expect(summaryOf(step)).toBe('core.try · handler')
  })

  it('says both regions of a try that has both', () => {
    expect(
      summaryOf({
        id: 't',
        use: 'core.try@1',
        steps: [{ id: 'a', use: 'core.end@1' }],
        handler: [{ id: 'h', use: 'core.end@1' }],
      }),
    ).toBe('core.try · 1 step · handler')
  })

  it('reports a region that is present and empty, which is not an absent one', () => {
    expect(summaryOf({ id: 'e', use: 'core.for_each@1', steps: [] })).toBe(
      'core.for_each · 0 steps',
    )
  })

  it('gains a region by construction, rather than by remembering to ask', () => {
    // Every region the walk yields is in the summary, on a Step carrying all
    // three keys at once — the shape no verb owns and nothing refuses.
    const confused: Step = {
      id: 'c',
      use: 'core.fork@1',
      branches: [{ label: 'One', steps: [] }],
      steps: [{ id: 'b', use: 'core.end@1' }],
      handler: [],
    }
    expect(summaryOf(confused)).toBe('core.fork · 1 branch · 1 step · handler')
  })
})

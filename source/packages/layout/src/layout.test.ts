/** biome-ignore-all lint/correctness/noProcessGlobal: a Node test measuring the CPU time a pass costs; nothing here ships to a browser. */
import { type Board, boards, regionKey, regionsOf, stepKey, walkSteps } from '@hatua/model'
import type { Step, WorkflowDefinition } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import {
  ALL_REGIONS,
  DEEP,
  EMPTY_BOARD,
  EMPTY_REGIONS,
  MANIFESTS,
  MIXED_REGIONS,
  SHAPES,
  TWO_RETS,
} from './fixtures'
import { type Band, LAYOUT, layout, type Placement, placementOf, type Rect } from './layout'

const boardsOf = (doc: WorkflowDefinition): Board[] => [...boards(doc)]

const at = (map: ReturnType<typeof layout>, id: string): Placement => {
  const found = placementOf(map, { board: map.board, id })
  if (!found) throw new Error(`No Placement for "${id}"`)
  return found
}

const overlaps = (a: Rect, b: Rect) =>
  a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height

describe('layout', () => {
  // A glob or a list that quietly matched nothing makes every property below
  // pass while checking none of them.
  it('has shapes to lay out', () => {
    expect(SHAPES.length).toBeGreaterThan(0)
    expect(SHAPES.flatMap(({ doc }) => boardsOf(doc)).length).toBeGreaterThan(SHAPES.length)
  })

  describe('every Step is placed exactly once', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          const walked = [...walkSteps(board.steps)].map((step) =>
            stepKey({ board: board.id, id: step.id }),
          )
          const placed = map.placements.map((placement) => stepKey(placement.ref))

          // Sorted sets first: when a region is forgotten, that is the readable
          // failure. Then the counts, which is what catches a Step placed twice.
          expect([...placed].sort()).toEqual([...walked].sort())
          expect(placed.length).toBe(walked.length)
        }
      })
    }
  })

  it('covers all four regions in the fixture that cross-checks the walk', () => {
    const ids = [...walkSteps(ALL_REGIONS.steps)].map((step) => step.id)
    // A Step from each region: a Branch's, the other Branch's, a loop body's, a
    // try's body and a try's handler.
    expect(ids).toEqual(expect.arrayContaining(['each', 'quiet', 'guarded', 'triage', 'shelve']))
  })

  it('gives two Blocks that each hold a `ret` two addressable Placements', () => {
    const [, alpha, beta] = boardsOf(TWO_RETS)
    if (!alpha || !beta) throw new Error('fixture lost a Block')

    const one = at(layout(alpha), 'ret')
    const other = at(layout(beta), 'ret')

    expect(stepKey(one.ref)).toBe('alpha/ret')
    expect(stepKey(other.ref)).toBe('beta/ret')
    expect(stepKey(one.ref)).not.toBe(stepKey(other.ref))
  })

  describe('the same Board laid out twice is the same map', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          // Serialised rather than field-checked: ADR-0001's promise is that the
          // map is a function of the document, and spot-checking a few numbers
          // is not that promise.
          expect(JSON.stringify(layout(board))).toBe(JSON.stringify(layout(board)))
        }
      })
    }
  })

  describe('no two cards overlap', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          for (const [i, a] of map.placements.entries()) {
            expect(overlaps(a, map.root)).toBe(false)
            for (const b of map.placements.slice(i + 1)) {
              expect({ a: stepKey(a.ref), b: stepKey(b.ref), hit: overlaps(a, b) }).toEqual({
                a: stepKey(a.ref),
                b: stepKey(b.ref),
                hit: false,
              })
            }
          }
        }
      })
    }
  })

  describe('the totals describe the map that was drawn', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          for (const box of [map.root, ...map.placements]) {
            expect(box.x).toBeGreaterThanOrEqual(0)
            expect(box.y).toBeGreaterThanOrEqual(0)
            expect(box.x + box.width).toBeLessThanOrEqual(map.width)
            expect(box.y + box.height).toBeLessThanOrEqual(map.height)
          }
        }
      })
    }
  })

  it('draws the Board root above every Step on it', () => {
    const [board] = boardsOf(ALL_REGIONS)
    if (!board) throw new Error('fixture lost its root Board')
    const map = layout(board)

    expect(map.root.y).toBe(0)
    for (const placement of map.placements) {
      expect(placement.y).toBeGreaterThanOrEqual(map.root.y + map.root.height)
    }
  })

  it('is the root node and the gap that holds its one `+` on an empty Board', () => {
    const [board] = boardsOf(EMPTY_BOARD)
    if (!board) throw new Error('fixture lost its root Board')
    const map = layout(board)

    expect(map.placements).toEqual([])
    expect(map.width).toBe(LAYOUT.nodeWidth)
    // Not the node alone. `linksOf` closes every step list including an empty
    // one, so the gap under the root holds the only way to add a first Step —
    // and a height stopping at the node is a box that does not contain the map.
    expect(map.height).toBe(LAYOUT.nodeHeight + LAYOUT.verticalGap)
  })

  /*
   * The property the number above is for: everything the map draws is inside
   * the box the map reports, because that box is what `fitView` fits. An
   * insert dot below the reported height is a control nobody can reach by
   * pressing Fit.
   */
  it('reports a box that contains every link it emits', () => {
    for (const { name, doc } of SHAPES) {
      for (const board of boardsOf(doc)) {
        const map = layout(board)
        for (const link of map.links) {
          // `dotAt` is present exactly when `at` is: a join link is drawn and
          // inserts nowhere, so it carries neither.
          const lowest = Math.max(link.from.y, link.to.y, link.dotAt?.y ?? 0)
          expect(lowest, `${name} / ${board.id ?? 'root'} / ${link.kind}`).toBeLessThanOrEqual(
            map.height,
          )
        }
      }
    }
  })
})

describe('regions', () => {
  const rootOf = (doc: WorkflowDefinition) => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return layout(board)
  }

  it('lays a Fork out as columns', () => {
    const map = rootOf(ALL_REGIONS)
    const left = at(map, 'each')
    const right = at(map, 'quiet')

    expect(left.x).not.toBe(right.x)
    // Side by side means neither column's cards reach into the other's band.
    expect(Math.abs(left.x - right.x)).toBeGreaterThanOrEqual(LAYOUT.branchGap)
  })

  it('draws a `core.try`’s body and handler as two columns, not one spine', () => {
    const map = rootOf(ALL_REGIONS)
    const body = at(map, 'triage')
    const handler = at(map, 'shelve')

    // Both regions begin at the same y under the card, however large the body
    // grows. Stacked, the only thing saying "or else" was the gap between two
    // frames — an absence, and one that decays with distance (ADR-0015).
    expect(handler.y).toBe(body.y)
    expect(handler.x).not.toBe(body.x)
    expect(Math.abs(handler.x - body.x)).toBeGreaterThanOrEqual(LAYOUT.branchGap)
  })

  it('leaves each region room for the word that names it, above its own edge', () => {
    const map = rootOf(ALL_REGIONS)
    const container = at(map, 'guarded')
    const body = at(map, 'triage')

    // `regionLabel` between the card and the Band's top edge is the strip the
    // legend sits in; half a `verticalGap` inside it is the first gap of the
    // list, which is between a card and a frame rather than between two cards.
    expect(body.y - (container.y + container.height)).toBe(
      LAYOUT.regionLabel + LAYOUT.verticalGap / 2,
    )
  })

  it('lays out every region a Step carries, not the ones its verb implies', () => {
    const map = rootOf(MIXED_REGIONS)
    // Two Branches, a `steps:` body and a `handler:` on one Step: *n* + 2
    // columns, in document order, with no region reading the verb to get a
    // shape. The geometry never asks what kind a region is.
    const across = [
      at(map, 'in_branch'),
      at(map, 'in_other'),
      at(map, 'in_body'),
      at(map, 'in_handler'),
    ]

    for (const one of across) expect(one.y).toBe(across[0]?.y)
    const xs = across.map((one) => one.x)
    expect(new Set(xs).size).toBe(across.length)
    expect([...xs].sort((a, b) => a - b)).toEqual(xs)
  })

  it('keeps a container with two empty regions a container, and reserves both bands', () => {
    const map = rootOf(EMPTY_REGIONS)
    const container = at(map, 'try_nothing')
    const below = at(map, 'wide')

    // `steps: []` and `handler: []` are regions with nothing in them, not absent
    // regions: each band still takes its room, so an empty `handler:` is
    // somewhere a Step can be dropped.
    const boxes = map.bands.filter((band) => band.owner.id === 'try_nothing')
    expect(boxes).toHaveLength(2)
    for (const band of boxes) expect(band.height).toBe(LAYOUT.emptyRegion)

    // One row of boxes and the mark under it, not two rows: a try added from
    // the catalogue is born with an empty body AND an empty handler, so it is a
    // card over two small boxes rather than a column of them.
    const row = LAYOUT.regionLabel + LAYOUT.emptyRegion + LAYOUT.regionInset + LAYOUT.joinMarker
    expect(below.y - (container.y + container.height)).toBe(
      row + LAYOUT.regionInset + LAYOUT.verticalGap,
    )
  })
})

/**
 * A card is the taller one when it has something to say below its name, and what
 * it has to say is its filled Slots — which only a Component Manifest names.
 *
 * `isContainer` was the rule and it is not: `core.fork` declares `fields: []`, so
 * a Fork has nothing to show and is the short card, while a `core.for_each`
 * declares `list` and is the tall one. Both are containers.
 */
describe('the two heights', () => {
  const laid = (doc: WorkflowDefinition) => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return layout(board, { manifests: MANIFESTS })
  }
  const bare = (doc: WorkflowDefinition) => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return layout(board)
  }
  const heightOfId = (map: ReturnType<typeof layout>, id: string) =>
    map.placements.find((one) => one.ref.id === id)?.height

  it('gives a Step with a filled Slot the taller card', () => {
    // `core.for_each` declares `list`, and this one fills it.
    expect(heightOfId(laid(ALL_REGIONS), 'each')).toBe(LAYOUT.nodeHeightWithMeta)
  })

  it('gives a container with no fields the shorter card, the same as a leaf', () => {
    const map = laid(ALL_REGIONS)
    // A Fork is a container and has nothing to show; `core.end` is a leaf with
    // nothing to show. One rule, and it is not about nesting.
    expect(heightOfId(map, 'sort')).toBe(LAYOUT.nodeHeight)
    expect(heightOfId(map, 'quiet')).toBe(LAYOUT.nodeHeight)
  })

  it('gives a Step whose declared Slot is empty the shorter card', () => {
    // `component.agent.act` declares `prompt` and this Step fills nothing, so
    // there is no chip to reserve a row for.
    expect(heightOfId(laid(ALL_REGIONS), 'triage')).toBe(LAYOUT.nodeHeight)
  })

  it('gives every card the shorter one before a catalogue arrives', () => {
    // A verb no manifest declares has no contract to state, so reserving a row
    // for it would be the taller card with nothing in it.
    for (const placement of bare(ALL_REGIONS).placements) {
      expect(placement.height).toBe(LAYOUT.nodeHeight)
    }
  })
})

describe('bands', () => {
  const rootOf = (doc: WorkflowDefinition) => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return layout(board)
  }

  const bandFor = (map: ReturnType<typeof layout>, id: string, keyword: string): Band => {
    const found = map.bands.find((band) => band.owner.id === id && band.keyword === keyword)
    if (!found) throw new Error(`No "${keyword}" band under "${id}"`)
    return found
  }

  /**
   * The bands are the same enumeration the cards are.
   *
   * A canvas draws a region because a band says there is one, so a band the
   * layout forgets is a region the map has no frame and no word for — the same
   * failure as a Step nothing places, one level up.
   */
  describe('one band per region the walk yields', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          const expected = [...walkSteps(board.steps)].flatMap((step) =>
            [...regionsOf(step)].map((region) => `${step.id}:${region.kind}:${region.keyword}`),
          )
          const drawn = map.bands.map((band) => `${band.owner.id}:${band.kind}:${band.keyword}`)

          expect([...drawn].sort()).toEqual([...expected].sort())
          expect(drawn.length).toBe(expected.length)
        }
      })
    }
  })

  it('has bands to check', () => {
    expect(rootOf(ALL_REGIONS).bands.length).toBeGreaterThan(0)
  })

  it('says the word `regionsOf` says, and never works one out for itself', () => {
    const map = rootOf(ALL_REGIONS)
    expect(bandFor(map, 'guarded', 'attempt').kind).toBe('body')
    expect(bandFor(map, 'guarded', 'on failure').kind).toBe('handler')
    expect(bandFor(map, 'each', 'loop').kind).toBe('body')
    expect(
      map.bands.filter((band) => band.owner.id === 'sort').map((band) => band.keyword),
    ).toEqual(['if', 'always'])
  })

  it('encloses every card in the region, inset from all four edges', () => {
    const map = rootOf(ALL_REGIONS)
    const band = bandFor(map, 'guarded', 'attempt')
    const card = at(map, 'triage')

    // The frame is the region's own edge, so a card inside it clears that edge
    // on every side. Without the inset a card's border and its region's border
    // stack into one line and the frame stops saying where the region reaches.
    expect(card.y).toBe(band.y + LAYOUT.verticalGap / 2)
    expect(card.y + card.height).toBeLessThan(band.y + band.height)
    expect(card.x - band.x).toBe(LAYOUT.regionInset)
    expect(band.x + band.width - (card.x + card.width)).toBe(LAYOUT.regionInset)
  })

  it('is a frame with room for a `+` in it where the region is empty', () => {
    // The one place the band is the only thing on screen. A canvas recomputing
    // this from the Placements inside it would have nothing to work from — and
    // at a label strip's height the `+` inside it is something to aim at rather
    // than a drop target.
    const map = rootOf(EMPTY_REGIONS)
    const band = bandFor(map, 'try_nothing', 'on failure')

    expect(band.height).toBe(LAYOUT.emptyRegion)
    expect(band.width).toBe(LAYOUT.nodeWidth + 2 * LAYOUT.regionInset)
  })

  it('gives the columns showing lists one height, so their bottom edges line up', () => {
    // Level among the lists, so the lines into the mark are symmetric and it
    // sits under a straight run of edges rather than a ragged one.
    const map = rootOf(EMPTY_REGIONS)
    const columns = map.bands.filter((band) => band.kind === 'branch' && band.owner.id === 'wide')
    const lists = columns.filter((band) => band.branchIndex !== 1)

    expect(lists.length).toBeGreaterThan(1)
    expect(new Set(lists.map((band) => band.height)).size).toBe(1)
  })

  it('makes a column with nothing in it a box rather than its siblings’ height', () => {
    // An empty handler beside a 2000px body would otherwise be a 2000px empty
    // frame, which is dead space in the other axis. Equal height applies only
    // among the columns that are lists.
    const map = rootOf(EMPTY_REGIONS)
    const columns = map.bands.filter((band) => band.kind === 'branch' && band.owner.id === 'wide')
    const empty = columns.find((band) => band.branchIndex === 1)

    expect(empty?.height).toBe(LAYOUT.emptyRegion)
    expect(Math.max(...columns.map((band) => band.height))).toBeGreaterThan(LAYOUT.emptyRegion)
  })

  it('says whether each region always runs, which is what decides its edge', () => {
    // `regionsOf` answers it and the band carries the answer, because the tier
    // that draws the edge reads no verbs. A try's body always starts; its
    // handler needs a failure; a Branch's `when` is answered at run time.
    const map = rootOf(ALL_REGIONS)
    const always = (id: string, keyword: string) => bandFor(map, id, keyword).always

    expect(always('guarded', 'attempt')).toBe(true)
    expect(always('guarded', 'on failure')).toBe(false)
    expect(always('sort', 'if')).toBe(false)
    expect(always('sort', 'always')).toBe(true)
  })

  it('gives each Branch its own width, because size is a consequence of content', () => {
    // A Branch as wide as its widest sibling puts an empty column the width of
    // a nested Fork beside it, which is dead space no reader can account for.
    const map = rootOf(EMPTY_REGIONS)
    const columns = map.bands.filter((band) => band.kind === 'branch' && band.owner.id === 'wide')

    expect(new Set(columns.map((band) => band.width)).size).toBeGreaterThan(1)
    // The Branch holding nothing is exactly a card wide, whatever its siblings
    // hold — and one of them holds a container, which is wider than a card.
    const empty = columns.find((band) => band.branchIndex === 1)
    expect(empty?.width).toBe(LAYOUT.nodeWidth + 2 * LAYOUT.regionInset)
    expect(Math.max(...columns.map((band) => band.width))).toBeGreaterThan(empty?.width ?? 0)
  })

  it('names which Branch each column is, by index and never by its word', () => {
    // A fork of four conditions carries four bands all reading `if`, so
    // the legend cannot find its own Branch by matching the keyword.
    const map = rootOf(ALL_REGIONS)
    const columns = map.bands.filter((band) => band.owner.id === 'sort')

    expect(columns.map((band) => band.branchIndex)).toEqual([0, 1])
    for (const band of map.bands.filter((one) => one.kind !== 'branch')) {
      expect(band.branchIndex).toBeUndefined()
    }
  })

  it('sits inside the map it belongs to', () => {
    for (const { doc } of SHAPES) {
      for (const board of boardsOf(doc)) {
        const map = layout(board)
        for (const band of [...map.bands, ...map.nests, ...map.joins]) {
          expect(band.x).toBeGreaterThanOrEqual(0)
          expect(band.y).toBeGreaterThanOrEqual(0)
          expect(band.x + band.width).toBeLessThanOrEqual(map.width)
          expect(band.y + band.height).toBeLessThanOrEqual(map.height)
        }
      }
    }
  })

  it('drops a collapsed container’s bands with its cards', () => {
    const [board] = boardsOf(ALL_REGIONS)
    if (!board) throw new Error('fixture lost its root Board')
    const map = layout(board, { collapsed: new Set(['sort']) })

    expect(map.bands.filter((band) => band.owner.id === 'sort')).toEqual([])
    expect(map.joins.filter((join) => join.owner.id === 'sort')).toEqual([])
    // And the regions nested inside those Branches go with them.
    expect(map.bands.filter((band) => band.owner.id === 'guarded')).toEqual([])
  })

  /**
   * A Nest is the container's extent and a Band is one region's. Two, because a
   * `core.try` owns two regions and only one of them is protected: one frame
   * would claim either the handler, which is not protected, or only the body,
   * which leaves the handler outside the Step that owns it.
   */
  describe('nests', () => {
    it('gives every container one, and every leaf none', () => {
      for (const { doc } of SHAPES) {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          const expected = [...walkSteps(board.steps)]
            .filter((step) => !regionsOf(step).next().done)
            .map((step) => step.id)

          expect([...map.nests.map((nest) => nest.owner.id)].sort()).toEqual([...expected].sort())
        }
      }
    })

    it('crosses its own card a fixed distance below the card’s top', () => {
      // Never half the card's height: a card is `nodeHeight` or
      // `nodeHeightWithMeta`, so "the middle" puts the lid in a different place
      // on two cards side by side.
      const map = rootOf(ALL_REGIONS)
      for (const nest of map.nests) {
        const card = at(map, nest.owner.id)
        expect(nest.y).toBe(card.y + LAYOUT.nodeLid)
        expect(nest.y).toBeLessThan(card.y + card.height)
      }
    })

    it('holds every Band it owns, inset from its own edge', () => {
      for (const { doc } of SHAPES) {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          for (const nest of map.nests) {
            const held = map.bands.filter((band) => band.owner.id === nest.owner.id)
            expect(held.length).toBeGreaterThan(0)
            for (const band of held) {
              expect(band.x - nest.x).toBeGreaterThanOrEqual(LAYOUT.regionInset)
              expect(nest.x + nest.width - (band.x + band.width)).toBeGreaterThanOrEqual(
                LAYOUT.regionInset,
              )
              expect(band.y).toBeGreaterThan(nest.y)
              expect(band.y + band.height).toBeLessThanOrEqual(nest.y + nest.height)
            }
          }
        }
      }
    })

    it('closes below a Fork’s Join, because where its Branches converge is its own business', () => {
      const map = rootOf(ALL_REGIONS)
      const nest = map.nests.find((one) => one.owner.id === 'sort')
      const [mark] = map.joins

      expect(nest).toBeDefined()
      expect(mark?.y).toBeGreaterThan(nest?.y ?? 0)
      expect((mark?.y ?? 0) + (mark?.height ?? 0)).toBeLessThanOrEqual(
        (nest?.y ?? 0) + (nest?.height ?? 0),
      )
    })

    it('drops with the container that is collapsed', () => {
      const [board] = boardsOf(ALL_REGIONS)
      if (!board) throw new Error('fixture lost its root Board')
      const map = layout(board, { collapsed: new Set(['sort']) })

      expect(map.nests.map((nest) => nest.owner.id)).toEqual([])
    })
  })

  describe('joins', () => {
    it('marks every Step with two or more columns, whatever its verb', () => {
      // A Join is a Step's and not a Fork's: it exists because columns need to
      // be told where they end, and flow resumes below a `core.try` whether its
      // body finished or its handler ran. Refusing one to a try would make "no
      // mark here" the signal separating it from a Fork.
      const map = rootOf(ALL_REGIONS)
      expect(new Set(map.joins.map((join) => join.owner.id))).toEqual(new Set(['sort', 'guarded']))
    })

    it('refuses a lone column a mark, which would mean nothing under it', () => {
      // One column has nothing to converge on, and the Band's bottom edge
      // already says where it ends — so a loop reserves no room for the mark.
      const map = rootOf(ALL_REGIONS)
      expect(map.joins.map((join) => join.owner.id)).not.toContain('each')
    })

    it('spans the columns, below the last of them', () => {
      const map = rootOf(ALL_REGIONS)
      const mark = map.joins.find((join) => join.owner.id === 'sort')
      if (!mark) throw new Error('the Fork lost its join')

      expect(mark.height).toBe(LAYOUT.joinMarker)
      for (const keyword of ['if', 'always']) {
        const column = bandFor(map, 'sort', keyword)
        expect(mark.y).toBeGreaterThanOrEqual(column.y + column.height)
        expect(mark.x).toBeLessThanOrEqual(column.x)
        expect(mark.x + mark.width).toBeGreaterThanOrEqual(column.x + column.width)
      }
    })
  })
})

/**
 * The gaps. This is what makes the canvas the surface a workflow is built on
 * rather than a picture of one: a Step goes in where a link says it goes.
 */
describe('links', () => {
  const rootOf = (doc: WorkflowDefinition) => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return layout(board)
  }

  /** Every step list on one Board, as the insert-point prefix that names it. */
  const listsOn = (board: Board): number[] => {
    const lengths: number[] = []
    const walk = (steps: readonly Step[]) => {
      lengths.push(steps.length)
      for (const step of steps) for (const region of regionsOf(step)) walk(region.steps)
    }
    walk(board.steps)
    return lengths
  }

  /**
   * One link per gap, and a list of three Steps has four — the same count
   * `<StepList>` draws between its rows. A map offering fewer insert points than
   * the list is a canvas a workflow cannot be built on.
   */
  describe('one per gap in every step list', () => {
    for (const { name, doc } of SHAPES) {
      it(name, () => {
        for (const board of boardsOf(doc)) {
          const map = layout(board)
          const expected = listsOn(board).reduce((total, length) => total + length + 1, 0)
          const insertable = map.links.filter((link) => link.at !== undefined)

          expect(insertable).toHaveLength(expected)
          // Every one names a distinct position: two links onto one gap would be
          // two `+` buttons doing the same thing.
          expect(new Set(insertable.map((link) => JSON.stringify(link.at))).size).toBe(expected)
        }
      })
    }
  })

  it('puts a `+` under the root node of an empty Board, and nothing else', () => {
    const map = rootOf(EMPTY_BOARD)
    expect(map.links).toHaveLength(1)
    expect(map.links[0]?.at).toEqual({ board: null, index: 0 })
    // It leaves from the root node, which is the only thing drawn.
    expect(map.links[0]?.from.y).toBe(map.root.y + map.root.height)
  })

  it('names the Board every insert point is on', () => {
    for (const board of boardsOf(TWO_RETS)) {
      for (const link of layout(board).links) {
        if (link.at) expect(link.at.board).toBe(board.id)
      }
    }
  })

  it('leaves a container below everything it nests, not out of the middle of it', () => {
    // The line out of a loop starts under its body. Taken from the card's own
    // bottom it would cross every region the container owns.
    const map = rootOf(ALL_REGIONS)
    const loop = at(map, 'each')
    const inside = at(map, 'triage')
    const after = map.links.find(
      (link) => link.at?.parentId === undefined && link.at?.index === 2 && link.at.board === null,
    )

    expect(after).toBeDefined()
    expect(loop.y).toBeLessThan(inside.y)
    const leaving = map.links.find((link) => link.at?.parentId === 'each' && link.at.index === 1)
    expect(leaving?.from.y).toBeGreaterThan(inside.y + inside.height)
  })

  it('brings each column back to the join from its own frame’s edge', () => {
    const map = rootOf(ALL_REGIONS)
    const joins = map.links.filter((link) => link.kind === 'join')
    // Two Branches under `sort` and a try's two regions under `guarded`: a
    // column converges because it is one of several, not because it is a Branch.
    expect(joins.map((link) => link.owner?.id).sort()).toEqual([
      'guarded',
      'guarded',
      'sort',
      'sort',
    ])

    // A join is not a gap: it arrives at a mark rather than at a position in a
    // list, so there is nothing there to insert into.
    for (const link of joins) expect(link.at).toBeUndefined()
    expect(joins.filter((link) => link.owner?.id === 'sort').map((one) => one.branchIndex)).toEqual(
      [0, 1],
    )
    // A try's regions are not Branches, so neither is numbered as one.
    for (const link of joins.filter((one) => one.owner?.id === 'guarded')) {
      expect(link.branchIndex).toBeUndefined()
    }

    for (const link of joins) {
      const mark = map.joins.find((one) => one.owner.id === link.owner?.id)
      expect(link.to.y).toBe((mark?.y ?? 0) + (mark?.height ?? 0) / 2)
    }

    // It leaves the Band's bottom edge rather than the last card in it, so an
    // empty column converges from where a full one does and no line crosses a
    // frame it is not leaving.
    for (const link of joins.filter((one) => one.owner?.id === 'sort')) {
      const band = map.bands.find(
        (one) => one.branchIndex === link.branchIndex && one.owner.id === 'sort',
      )
      expect(link.from.y).toBe((band?.y ?? 0) + (band?.height ?? 0))
      expect(link.from.x).toBe((band?.x ?? 0) + (band?.width ?? 0) / 2)
    }
  })

  it('crosses a region’s edge without drawing a line over it', () => {
    // Containment is overlap, so nothing is drawn between a Step and its
    // regions: the gaps at a region's two ends are `enter` and `leave`, and a
    // `run` — the one kind that means "then" — is only ever between two Steps.
    const map = rootOf(ALL_REGIONS)
    const kindAt = (parentId: string, index: number, region?: 'handler') =>
      map.links.find(
        (link) =>
          link.at?.parentId === parentId && link.at.index === index && link.at.region === region,
      )?.kind

    expect(kindAt('guarded', 0)).toBe('enter')
    expect(kindAt('guarded', 1)).toBe('leave')
    expect(kindAt('guarded', 0, 'handler')).toBe('enter')
    expect(kindAt('each', 0)).toBe('enter')

    for (const link of map.links.filter((one) => one.kind === 'run')) {
      const ends = [link.from, link.to]
      for (const band of map.bands) {
        const edges = [band.y, band.y + band.height]
        for (const point of ends) {
          if (point.x !== band.x + band.width / 2) continue
          expect(edges).not.toContain(point.y)
        }
      }
    }
  })

  it('puts every `+` in the middle of its own gap, and hands the point over', () => {
    // The tier that draws the `+` computes no geometry of its own, and a gap at
    // a region's edge has no line for a fraction along it to mean anything on.
    for (const { doc } of SHAPES) {
      for (const board of boardsOf(doc)) {
        for (const link of layout(board).links) {
          if (!link.at) {
            expect(link.dotAt).toBeUndefined()
            continue
          }
          expect(link.dotAt).toEqual({
            x: Math.floor((link.from.x + link.to.x) / 2),
            y: Math.floor((link.from.y + link.to.y) / 2),
          })
        }
      }
    }
  })

  /**
   * The defect this shape exists to remove: two `+` on one spine, one inserting
   * into a loop's body and one into the try holding it, with nothing on screen
   * between them. Every `+` falls inside the frame of the list it inserts into,
   * so a drawn edge separates any two of them.
   */
  it('drops every `+` inside the frame of the list it inserts into', () => {
    for (const { doc } of SHAPES) {
      for (const board of boardsOf(doc)) {
        const map = layout(board)
        for (const link of map.links) {
          const at = link.at
          const dot = link.dotAt
          if (!at?.parentId || !dot) continue
          const band = map.bands.find(
            (one) =>
              one.owner.id === at.parentId &&
              (at.branchIndex !== undefined
                ? one.branchIndex === at.branchIndex
                : one.kind === (at.region === 'handler' ? 'handler' : 'body')),
          )
          expect(band, `no band for ${JSON.stringify(at)}`).toBeDefined()
          if (!band) continue
          expect(dot.y).toBeGreaterThanOrEqual(band.y)
          expect(dot.y).toBeLessThanOrEqual(band.y + band.height)
          expect(dot.x).toBeGreaterThanOrEqual(band.x)
          expect(dot.x).toBeLessThanOrEqual(band.x + band.width)
        }
      }
    }
  })

  /**
   * The line into an empty region has to arrive *in* that region.
   *
   * With nothing inside it there is no card to aim at, so the anchor is the
   * region's own band. Without it the link runs from the container straight to
   * wherever the list ends — down the spine, past the column its own label is
   * sitting over, which is a line that says the Branch is somewhere it is not.
   */
  it('puts the only `+` an empty region has at the middle of its frame', () => {
    const map = rootOf(EMPTY_REGIONS)

    // Every region with nothing in it: the Fork's middle Branch, and a
    // `core.try` whose body and handler are both empty. With no card to aim at,
    // the frame is the only anchor there is.
    const empties = map.bands.filter((band) => band.height === LAYOUT.emptyRegion)
    expect(empties.length).toBeGreaterThanOrEqual(3)

    for (const band of empties) {
      const into = map.links.find(
        (link) =>
          link.at?.parentId === band.owner.id &&
          link.dotAt?.x === band.x + band.width / 2 &&
          link.dotAt.y === band.y + band.height / 2,
      )
      expect(
        into,
        `nothing lands in the empty ${band.keyword} under ${band.owner.id}`,
      ).toBeDefined()
      expect(into?.at?.index).toBe(0)
      expect(into?.kind).toBe('enter')
    }
  })

  it('offers the gap inside an empty region, which is the only way to fill it', () => {
    const map = rootOf(EMPTY_REGIONS)
    const into = map.links.filter((link) => link.at?.parentId === 'try_nothing')
    expect(into.map((link) => link.at?.region)).toEqual([undefined, 'handler'])
    for (const link of into) expect(link.at?.index).toBe(0)
  })

  it('drops a collapsed container’s gaps with its cards', () => {
    const [board] = boardsOf(ALL_REGIONS)
    if (!board) throw new Error('fixture lost its root Board')
    const map = layout(board, { collapsed: new Set(['sort']) })

    expect(map.links.filter((link) => link.at?.parentId === 'sort')).toEqual([])
    expect(map.links.filter((link) => link.kind === 'join')).toEqual([])
  })

  it('stays inside the map it belongs to', () => {
    for (const { doc } of SHAPES) {
      for (const board of boardsOf(doc)) {
        const map = layout(board)
        for (const link of map.links) {
          for (const point of [link.from, link.to]) {
            expect(point.x).toBeGreaterThanOrEqual(0)
            expect(point.y).toBeGreaterThanOrEqual(0)
            expect(point.x).toBeLessThanOrEqual(map.width)
          }
        }
      }
    }
  })
})

describe('collapse', () => {
  const boardOf = (doc: WorkflowDefinition): Board => {
    const [board] = boardsOf(doc)
    if (!board) throw new Error('fixture lost its root Board')
    return board
  }

  it('places nothing for a collapsed container’s children', () => {
    const board = boardOf(ALL_REGIONS)
    const map = layout(board, { collapsed: new Set(['guarded']) })
    const placed = map.placements.map((placement) => stepKey(placement.ref))

    expect(placed).toContain('guarded')
    expect(placed).not.toContain('triage')
    expect(placed).not.toContain('shelve')
  })

  it('collapses every region of a container, not the first one', () => {
    const board = boardOf(DEEP)
    const open = layout(board)
    const shut = layout(board, { collapsed: new Set(['attempt']) })

    for (const id of ['call', 'sweep', 'note']) {
      expect(open.placements.some((one) => one.ref.id === id)).toBe(true)
      expect(shut.placements.some((one) => one.ref.id === id)).toBe(false)
    }
  })

  it('shrinks the map rather than hiding cards inside it', () => {
    const board = boardOf(ALL_REGIONS)
    const open = layout(board)
    const shut = layout(board, { collapsed: new Set(['sort']) })

    expect(shut.height).toBeLessThan(open.height)
    expect(shut.width).toBeLessThanOrEqual(open.width)
  })

  it('folds one column and leaves its siblings drawn, which folding the Step does not', () => {
    // Two different reliefs. Collapsing a Step draws no Nest at all; folding one
    // column leaves its siblings placed and its own frame on screen as a box.
    const board = boardOf(ALL_REGIONS)
    const handler = regionKey({ board: null, id: 'guarded', kind: 'handler' })
    const map = layout(board, { collapsedRegions: new Set([handler]) })

    expect(map.placements.some((one) => one.ref.id === 'shelve')).toBe(false)
    expect(map.placements.some((one) => one.ref.id === 'triage')).toBe(true)
    expect(map.nests.some((nest) => nest.owner.id === 'guarded')).toBe(true)

    const band = map.bands.find((one) => one.owner.id === 'guarded' && one.kind === 'handler')
    expect(band?.collapsed).toBe(true)
    expect(band?.height).toBe(LAYOUT.emptyRegion)
    // An empty column is a box of the same size, so the rect alone does not
    // tell the two apart and the flag is what the ink reads.
    expect(
      map.bands.find((one) => one.owner.id === 'guarded' && one.kind === 'body')?.collapsed,
    ).toBe(false)
  })

  it('gives a folded column no `+`, because nothing would say where a Step landed', () => {
    // A folded column's children get no geometry, so it offers no insert point
    // — the same argument that governs a collapsed container. An EMPTY column
    // keeps its single gap, because that `+` is the only way to fill it.
    const board = boardOf(ALL_REGIONS)
    const handler = regionKey({ board: null, id: 'guarded', kind: 'handler' })
    const gapsIn = (map: ReturnType<typeof layout>, region?: 'handler') =>
      map.links.filter((link) => link.at?.parentId === 'guarded' && link.at.region === region)

    expect(gapsIn(layout(board), 'handler').length).toBeGreaterThan(0)
    const shut = layout(board, { collapsedRegions: new Set([handler]) })
    expect(gapsIn(shut, 'handler')).toHaveLength(0)
    expect(gapsIn(shut, undefined).length).toBeGreaterThan(0)
  })

  it('keeps a folded column’s join link, because the path still runs', () => {
    const board = boardOf(ALL_REGIONS)
    const handler = regionKey({ board: null, id: 'guarded', kind: 'handler' })
    const map = layout(board, { collapsedRegions: new Set([handler]) })

    expect(
      map.links.filter((link) => link.kind === 'join' && link.owner?.id === 'guarded'),
    ).toHaveLength(2)
  })

  it('numbers a Branch over the Branches alone, so the body and the handler take no number', () => {
    // A fold outlives the edits made while it is held, and a body and a handler
    // are named by their kind alone — no ordinal, so nothing moves them. A
    // Branch has only where it is: it carries no id, and the schema refuses its
    // label for identity. Adding one still moves a fold held on a later one.
    const board = boardOf(MIXED_REGIONS)
    const second = regionKey({ board: null, id: 'confused', kind: 'branch', branchIndex: 1 })
    const map = layout(board, { collapsedRegions: new Set([second]) })

    const folded = map.bands.filter((one) => one.owner.id === 'confused' && one.collapsed)
    expect(folded.map((one) => one.kind)).toEqual(['branch'])
    expect(folded[0]?.branchIndex).toBe(1)
    // The body and the handler sit among the same regions and take no Branch's
    // number, so neither of them is what folded.
    expect(map.placements.some((one) => one.ref.id === 'in_other')).toBe(false)
    // And the number is the Branch's own position, not a running count that
    // stalls: a second Branch folded by `branchIndex: 1` is the second one.
    expect(
      map.bands
        .filter((one) => one.owner.id === 'confused' && one.kind === 'branch')
        .map((one) => one.branchIndex),
    ).toEqual([0, 1])
    for (const id of ['in_branch', 'in_body', 'in_handler']) {
      expect(map.placements.some((one) => one.ref.id === id)).toBe(true)
    }
  })

  it('never folds an empty column, because there is nothing behind it to fold', () => {
    // A folded box carries a count instead of the `+` that is the only way to
    // fill an empty one. Honouring the fold would draw a third state that is
    // neither: a box reading "0 steps" with nothing to be done with the region.
    const board = boardOf(EMPTY_REGIONS)
    const handler = regionKey({ board: null, id: 'try_nothing', kind: 'handler' })
    const map = layout(board, { collapsedRegions: new Set([handler]) })

    const band = map.bands.find((one) => one.owner.id === 'try_nothing' && one.kind === 'handler')
    expect(band?.collapsed).toBe(false)
    expect(band?.height).toBe(LAYOUT.emptyRegion)
    // And the `+` survives, which is the whole of what the region offers.
    expect(
      map.links.some(
        (link) => link.at?.parentId === 'try_nothing' && link.at.region === 'handler' && link.dotAt,
      ),
    ).toBe(true)
  })

  it('is a set of region keys and not of Step ids, which name different things', () => {
    // A bare `guarded` in the region set folds nothing: the two sets are read
    // against different keys, so one cannot silently do the other's job.
    const board = boardOf(ALL_REGIONS)
    const map = layout(board, { collapsedRegions: new Set(['guarded']) })

    expect(JSON.stringify(map)).toBe(JSON.stringify(layout(board)))
  })

  it('is a function of the collapsed set, and of nothing else', () => {
    const board = boardOf(ALL_REGIONS)
    const collapsed = new Set(['guarded'])

    expect(JSON.stringify(layout(board, { collapsed }))).toBe(
      JSON.stringify(layout(board, { collapsed: new Set(['guarded']) })),
    )
  })
})

describe('nothing is persisted', () => {
  for (const { name, doc } of SHAPES) {
    it(name, () => {
      const before = structuredClone(doc)
      for (const board of boards(doc)) layout(board, { collapsed: new Set(['guarded', 'sort']) })
      // No position reaches the document, and no Step gains a key it did not
      // have: the map is a reading of the tree (ADR-0001), so a layout call the
      // document could notice is the whole promise gone.
      expect(doc).toEqual(before)
      expect(JSON.stringify(doc)).toBe(JSON.stringify(before))
    })
  }
})

/**
 * Laying out a Board is linear in its Steps, not quadratic.
 *
 * `<FlowMap>` lays the Board out whenever the map changes and the canvas pans on
 * every pointer sample, so a cost that grows with the square of the workflow is
 * a canvas that becomes unusable exactly on the documents worth panning around.
 *
 * A ratio rather than a millisecond budget: absolute timings differ by an order
 * of magnitude between a laptop and a loaded CI box, and what is being protected
 * is the SHAPE of the growth. Quadratic work quadruples when the input doubles;
 * the bound here is generous enough that only a return to that shape trips it.
 */
describe('the cost of laying out a Board', () => {
  /** Containers, because a container is what has an extent to work out. */
  const containers = (n: number): Step[] =>
    Array.from({ length: n }, (_, i) => ({
      id: `c${i}`,
      use: 'core.for_each@1',
      with: { list: '{{ x }}' },
      steps: [
        { id: `a${i}`, use: 'component.email.send@1' },
        { id: `b${i}`, use: 'component.email.send@1' },
      ],
    })) as Step[]

  /**
   * The CPU time of the fastest of several layout passes, in microseconds.
   *
   * CPU time rather than elapsed time, because the suite runs a vitest process
   * per package and there are several times more of them than there are cores.
   * Elapsed time then measures how often this process was handed one: the large
   * pass is long enough to be descheduled partway through on every run, while
   * the small one is short enough to fit between two interruptions, so a
   * minimum rescues one measurement and not the other — and the ratio of the
   * two is what is asserted. This clock does not advance while the process
   * waits for a core, so what it leaves is the work.
   *
   * The fastest of several, still, for the interruptions that do cost cycles: a
   * compilation on a function's first call, a garbage collection, a page fault.
   * Every one of those makes a pass slower and none makes one faster, so the
   * minimum is the least polluted sample.
   */
  const timed = (n: number): number => {
    const board = { id: null, steps: containers(n) } as Board
    let best = Number.POSITIVE_INFINITY
    for (let run = 0; run < 5; run++) {
      const started = process.cpuUsage()
      layout(board, { manifests: new Map() })
      const spent = process.cpuUsage(started)
      best = Math.min(best, spent.user + spent.system)
    }
    return best
  }

  it('grows about as fast as the Board does, rather than as its square', () => {
    // Warmed before either is measured, so neither pays for a compilation the
    // other gets for free.
    timed(200)

    const small = timed(200)
    const large = timed(800)

    // Four times the Steps. Linear predicts about 4×, quadratic about 16×; the
    // bound sits between them so that noise cannot fail it and a quadratic pass
    // cannot pass it. The floor is the clock's resolution, one microsecond, so
    // that a machine fast enough to report nothing divides by something.
    expect(large / Math.max(small, 1)).toBeLessThan(10)
  })
})

import type { Band, Join, Nest, Rect } from '@hatua/layout'
import { hasMeta, heightOf, LAYOUT } from '@hatua/layout'
import { coreManifests, type Manifest, type Step } from '@hatua/schema'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { boxOf } from './box'
import { CanvasControls } from './CanvasControls'
import { Code } from './Code'
import { CommittedInput } from './CommittedInput'
import { JoinMarker } from './JoinMarker'
import { NodeCard } from './NodeCard'
import { RegionBand } from './RegionBand'
import { RegionNest } from './RegionNest'
import { RootNode } from './RootNode'
import { NameInput, RowCard, RowField, RowSummary } from './RowCard'
import { SegmentBar } from './SegmentBar'
import { TextToggle } from './TextToggle'

/**
 * The presentational units the canvas is drawn from: props in, events out.
 *
 * None of them reaches `@hatua/services` and none of them works out where it
 * goes — every box comes from a `Rect`, a `Band` or a `Join` that
 * `@hatua/layout` computed. That is the tier's whole rule, and the reason these
 * are testable without a store, a document or a provider above them.
 */

const rect: Rect = { x: 40, y: 12, width: LAYOUT.nodeWidth, height: LAYOUT.nodeHeight }

const leaf: Step = { id: 's1', use: 'component.email.fetch@1', name: 'Fetch mail', with: {} }
const FETCH: Manifest = {
  kind: 'component',
  use: 'component.email.fetch@1',
  name: 'Fetch mail',
  fields: [{ k: 'query', label: 'Query', kind: 'text' }],
  outputs: [],
}

const container: Step = {
  id: 's2',
  use: 'core.try@1',
  name: 'Publish',
  with: {},
  steps: [leaf],
  handler: [],
}

describe('a core verb', () => {
  const card = (use: string, manifest?: Manifest) =>
    render(<NodeCard step={{ id: 's9', use, with: {} }} rect={rect} manifest={manifest} />)
      .container

  it.each(coreManifests.map((manifest) => [manifest.use, manifest] as const))(
    'draws a glyph for %s, with its manifest or without',
    (use, manifest) => {
      expect(card(use, manifest).querySelector(`[data-glyph="${use}"] path`)).not.toBeNull()
      expect(card(use).querySelector(`[data-glyph="${use}"] path`)).not.toBeNull()
    },
  )

  it('gives way to the icon its manifest names, and returns if that fails to load', () => {
    const manifest = { ...(coreManifests[0] as Manifest), icon: '/icons/branch.svg' }
    const container = card(manifest.use, manifest)
    const image = container.querySelector('img') as HTMLImageElement
    expect(image.getAttribute('src')).toBe('/icons/branch.svg')
    expect(container.querySelector('[data-glyph]')).toBeNull()

    fireEvent.error(image)
    expect(container.querySelector('[data-glyph]')).not.toBeNull()
  })

  it('is the only kind of verb that has one', () => {
    expect(card(leaf.use, FETCH).querySelector('[data-glyph]')).toBeNull()
  })
})

describe('boxOf', () => {
  it('puts a box exactly where the Rect says', () => {
    expect(boxOf(rect)).toEqual({
      position: 'absolute',
      left: 40,
      top: 12,
      width: LAYOUT.nodeWidth,
      height: LAYOUT.nodeHeight,
    })
  })

  it('is physical, so an RTL Host does not draw the map backwards', () => {
    // Logical properties would mirror the whole canvas while the numbers behind
    // it stayed the same, so a Fork's first Branch would be drawn last.
    const style = boxOf(rect) as Record<string, unknown>
    expect(style.insetInlineStart).toBeUndefined()
    expect(style.left).toBe(40)
  })
})

describe('NodeCard', () => {
  it('names the Step and reports a click, without deciding what selection means', () => {
    const onSelect = vi.fn()
    render(<NodeCard step={leaf} rect={rect} onSelect={onSelect} />)

    fireEvent.click(screen.getByText('Fetch mail'))
    expect(onSelect).toHaveBeenCalledTimes(1)
  })

  it('falls back to the id, which is what a Step always has', () => {
    render(<NodeCard step={{ id: 'lonely', use: 'core.end@1' }} rect={rect} />)
    expect(screen.getByText('lonely')).toBeDefined()
  })

  it('shows the verb under the name, on every card', () => {
    render(<NodeCard step={leaf} rect={rect} />)
    expect(screen.getByText('component.email.fetch')).toBeDefined()
    expect(screen.queryByText(/@1/)).toBeNull()
  })

  /*
   * The meta row is the Step's filled Slots, and only a manifest says which
   * keys are Slots. That is one rule for a leaf and a container alike, and it
   * is the same predicate `heightOf` asks — so a card cannot be the short one
   * with a row in it.
   */
  it('shows a filled Slot as a chip', () => {
    render(
      <NodeCard step={{ ...leaf, with: { query: 'is:unread' } }} rect={rect} manifest={FETCH} />,
    )
    expect(screen.getByText('is:unread')).toBeDefined()
  })

  it('shows a bare Reference as the path it names, not as braces', () => {
    // The braces are syntax, and a card is not where anyone edits it.
    render(
      <NodeCard
        step={{ ...leaf, with: { query: '{{ steps.s0.subject }}' } }}
        rect={rect}
        manifest={FETCH}
      />,
    )
    expect(screen.getByText('steps.s0.subject')).toBeDefined()
    expect(screen.queryByText(/\{\{/)).toBeNull()
  })

  it('gives a container with no declared fields no row at all', () => {
    // A Fork declares `fields: []`, so it has nothing to say below its name —
    // which is why it is the short card even though it nests two Branches.
    const fork: Step = {
      id: 'f',
      use: 'core.fork@1',
      branches: [{ label: 'A', steps: [] }],
    }
    render(
      <NodeCard step={fork} rect={rect} manifest={{ ...FETCH, use: 'core.fork@1', fields: [] }} />,
    )
    expect(screen.queryByText('condition')).toBeNull()
  })

  /**
   * A Connection is a chip and is not a Slot.
   *
   * `conn` is not a mappable kind, so `slotsFor` never yields one — and a card
   * whose only filled field is its mailbox still draws a row. The geometry has
   * to reserve it: a card is exactly as tall as the box `heightOf` measured, so
   * a row nobody measured for is drawn into the card's own padding.
   */
  it('shows a chosen Connection as a chip, and is measured tall enough for it', () => {
    const sending: Manifest = {
      kind: 'component',
      use: 'component.email.send@1',
      name: 'Send email',
      fields: [
        { k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email' },
        { k: 'to', label: 'To', kind: 'text' },
      ],
      outputs: [],
    }
    const step: Step = { id: 's9', use: 'component.email.send@1', with: { connection: 'mailbox' } }

    render(
      <NodeCard
        step={step}
        rect={{ ...rect, height: heightOf(step, sending) }}
        manifest={sending}
        connections={new Map([['mailbox', 'Ops mailbox']])}
      />,
    )

    expect(screen.getByText('Ops mailbox')).toBeDefined()
    expect(heightOf(step, sending)).toBe(LAYOUT.nodeHeightWithMeta)
  })

  /*
   * The two halves of one answer, held to each other. `hasMeta` decides the
   * height in `@hatua/layout` and `chipsFor` decides the row in this package,
   * and neither can see the other — so the property is asserted rather than
   * agreed by inspection.
   */
  it('draws a row exactly when the layout reserved one', () => {
    const sending: Manifest = {
      kind: 'component',
      use: 'component.email.send@1',
      name: 'Send email',
      fields: [
        { k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email' },
        { k: 'to', label: 'To', kind: 'text' },
      ],
      outputs: [],
    }

    const cases: { name: string; step: Step; manifest?: Manifest; chips: string[] }[] = [
      {
        name: 'nothing filled',
        step: { id: 'a', use: 'component.email.send@1' },
        manifest: sending,
        chips: [],
      },
      {
        name: 'a connection only',
        step: { id: 'b', use: 'component.email.send@1', with: { connection: 'mailbox' } },
        manifest: sending,
        chips: ['mailbox'],
      },
      {
        name: 'a slot only',
        step: { id: 'c', use: 'component.email.send@1', with: { to: 'x@example.com' } },
        manifest: sending,
        chips: ['x@example.com'],
      },
      {
        name: 'both',
        step: {
          id: 'd',
          use: 'component.email.send@1',
          with: { connection: 'mailbox', to: 'x@example.com' },
        },
        manifest: sending,
        chips: ['mailbox', 'x@example.com'],
      },
      {
        name: 'no manifest',
        step: { id: 'e', use: 'component.email.send@1', with: { connection: 'mailbox' } },
        chips: ['mailbox'],
      },
    ]

    for (const { name, step, manifest, chips } of cases) {
      const { unmount } = render(
        <NodeCard step={step} rect={rect} manifest={manifest} connections={new Map()} />,
      )
      // What the row holds, which is the row: `chipsFor` renders one `<span>`
      // per chip and nothing at all when there are none.
      const drawn = chips.some((text) => screen.queryByText(text) !== null)
      expect({ name, drawn }).toEqual({ name, drawn: hasMeta(step, manifest) })
      unmount()
    }
  })

  it('shows no row before a catalogue arrives, whatever the Step holds', () => {
    render(<NodeCard step={{ ...leaf, with: { query: 'is:unread' } }} rect={rect} />)
    expect(screen.queryByText('is:unread')).toBeNull()
  })

  it('offers a chevron on a container and none on a leaf', () => {
    const onToggle = vi.fn()
    const { unmount } = render(
      <NodeCard step={container} rect={rect} expanded={false} onToggle={onToggle} />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Expand Publish' }))
    expect(onToggle).toHaveBeenCalledTimes(1)
    unmount()

    render(<NodeCard step={leaf} rect={rect} />)
    expect(screen.queryByRole('button', { name: /Collapse|Expand/ })).toBeNull()
  })

  it('offers a doorway only where the caller says there is one', () => {
    // A call is a doorway into another Board (ADR-0013), and which Boards exist
    // is the document's — this unit is handed a Step and has nothing to look a
    // `block.<slug>` up in.
    const onOpen = vi.fn()
    const { unmount } = render(<NodeCard step={leaf} rect={rect} opens="alpha" onOpen={onOpen} />)
    fireEvent.click(screen.getByRole('button', { name: 'Open Fetch mail' }))
    expect(onOpen).toHaveBeenCalledTimes(1)
    unmount()

    render(<NodeCard step={leaf} rect={rect} />)
    expect(screen.queryByRole('button', { name: /^Open / })).toBeNull()
  })

  it('says what is wrong in words, not in colour alone', () => {
    render(
      <NodeCard
        step={leaf}
        rect={rect}
        problems={[{ code: 'FIELD_REQUIRED', blocks: 'publish', message: 'Fill in "to".' }]}
      />,
    )
    expect(screen.getByRole('status').textContent).toBe('Fetch mail: 1 problem. Fill in "to".')
  })

  it('labels a Step that has not started as Queued', () => {
    render(<NodeCard step={leaf} rect={rect} run={{ status: 'pending', passes: 1 }} />)
    expect(screen.getByText('Queued')).toBeDefined()
  })

  it('labels a Step parked on something external as Waiting', () => {
    render(<NodeCard step={leaf} rect={rect} run={{ status: 'waiting', passes: 1 }} />)
    expect(screen.getByText('Waiting')).toBeDefined()
  })
})

describe('RegionBand', () => {
  const band: Band = {
    kind: 'handler',
    keyword: 'on failure',
    owner: { board: null, id: 's2' },
    always: false,
    collapsed: false,
    x: 8,
    y: 90,
    width: 300,
    height: 60,
  }

  it('is the one thing saying the word over its own region', () => {
    // Two things saying one word over one region is the duplication this repo
    // refuses everywhere else, so the legend is the Band's and there is no pill
    // floating on the line as well.
    render(<RegionBand band={band} owner="Publish the digest" count={2} />)
    expect(screen.getByRole('button').textContent).toContain('on failure')
  })

  it('carries a Branch’s own label and its condition beside the keyword', () => {
    render(
      <RegionBand
        band={{ ...band, kind: 'branch', keyword: 'if', branchIndex: 0 }}
        owner="How urgent?"
        label="Has new mail"
        when="{{ steps.fetch.count }} > 0"
        count={1}
      />,
    )
    expect(screen.getByRole('button').textContent).toContain(
      'ifHas new mail{{ steps.fetch.count }} > 0',
    )
  })

  it('is a frame with room in it where the region is empty', () => {
    const { container } = render(
      <RegionBand band={{ ...band, height: LAYOUT.emptyRegion }} owner="Publish the digest" />,
    )
    const box = container.querySelector('div') as HTMLElement
    expect(box.style.height).toBe(`${LAYOUT.emptyRegion}px`)
    expect(box.style.top).toBe('90px')
  })

  it('makes the word the control that folds its own column', () => {
    // The one mark on screen naming this region and nothing else. A separate
    // control would be a second mark over one region.
    const folds: number[] = []
    render(
      <RegionBand
        band={band}
        owner="Publish the digest"
        count={2}
        onToggle={() => folds.push(1)}
      />,
    )
    const legend = screen.getByRole('button')

    expect(legend.getAttribute('aria-expanded')).toBe('true')
    fireEvent.click(legend)
    expect(folds).toHaveLength(1)
  })

  it('says how many Steps a folded column is holding back', () => {
    // A folded box and an empty one are the same rect and mean opposite things:
    // one is somewhere to add a Step, the other is Steps out of sight.
    const { container } = render(
      <RegionBand
        band={{ ...band, collapsed: true, height: LAYOUT.emptyRegion }}
        owner="Publish the digest"
        count={3}
      />,
    )

    expect(screen.getByRole('button').getAttribute('aria-expanded')).toBe('false')
    expect(container.textContent).toContain('3 steps')
  })

  it('names the Step it hangs under, so two of one keyword are told apart', () => {
    // A Board with two `core.try` Steps gives a screen reader two buttons both
    // called "on failure", with nothing saying which Step each one folds.
    render(<RegionBand band={band} owner="Publish the digest" count={2} />)
    render(<RegionBand band={band} owner="Archive the thread" count={2} />)

    expect(screen.getByRole('button', { name: 'on failure in Publish the digest' })).toBeDefined()
    expect(screen.getByRole('button', { name: 'on failure in Archive the thread' })).toBeDefined()
  })

  it('offers no control on an empty column, because there is nothing to fold', () => {
    // Folded, it would be a box reading "0 steps" with the `+` gone — neither of
    // the two states the count exists to separate.
    render(<RegionBand band={band} owner="Publish the digest" count={0} />)

    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.getByText('on failure')).toBeDefined()
  })

  it('draws a dashed edge only when the canvas says so, never off its own kind', () => {
    // Whether a column has a solid sibling to be read against is a question
    // about the Step's OTHER regions, which a Band cannot see (ADR-0015).
    const branch = { ...band, kind: 'branch' as const, keyword: 'if', branchIndex: 0 }
    const box = (node: HTMLElement) => node.querySelector('div') as HTMLElement

    expect(
      box(render(<RegionBand band={branch} owner="How urgent?" />).container).className,
    ).not.toContain('dashed')
    expect(
      box(render(<RegionBand band={branch} owner="How urgent?" dashed />).container).className,
    ).toContain('dashed')
  })
})

describe('RegionNest', () => {
  const nest: Nest = {
    owner: { board: null, id: 's2' },
    x: 4,
    y: 40,
    width: 320,
    height: 200,
  }

  it('names nothing, because the Bands inside it do', () => {
    // A word here would be a second thing saying what the container is, beside
    // the card that already says it.
    const { container } = render(<RegionNest nest={nest} />)
    expect(container.textContent).toBe('')
    expect(container.querySelector('[aria-hidden="true"]')).not.toBeNull()
  })

  it('goes exactly where the geometry says, and works nothing out for itself', () => {
    const { container } = render(<RegionNest nest={nest} />)
    const box = container.querySelector('div') as HTMLElement
    expect(box.style.top).toBe('40px')
    expect(box.style.left).toBe('4px')
    expect(box.style.height).toBe('200px')
  })
})

describe('JoinMarker', () => {
  const join: Join = {
    owner: { board: null, id: 'sort' },
    x: 0,
    y: 300,
    width: 480,
    height: LAYOUT.joinMarker,
  }

  it('says what converges, for everyone a rule on screen says nothing to', () => {
    render(<JoinMarker join={join} name="How urgent?" />)
    expect(screen.getByText('The regions of How urgent? come back together')).toBeDefined()
  })
})

describe('RootNode', () => {
  it('names the Board’s contract and is not a control', () => {
    // It names no Step — which is why `FlowMap.root` is a `Rect` and not a
    // `Placement` — and nothing selects it, so it offers nothing to click.
    const { container } = render(<RootNode rect={rect} title="Triggers" summary="2 triggers" />)
    expect(screen.getByText('Triggers')).toBeDefined()
    expect(screen.getByText('2 triggers')).toBeDefined()
    expect(container.querySelector('button')).toBeNull()
  })
})

describe('CanvasControls', () => {
  const props = {
    scale: 1,
    min: 0.1,
    max: 4,
    levels: [0.5, 1, 2],
    onZoomIn: () => {},
    onZoomOut: () => {},
    onZoomTo: () => {},
    onFit: () => {},
  }

  it('says the scale as whole percent, however it was arrived at', () => {
    render(<CanvasControls {...props} scale={0.8333} />)
    expect(screen.getByRole('button', { name: 'Zoom level: 83%' })).toBeDefined()
  })

  it('greys out the end of the range it is against, and only that end', () => {
    const { rerender } = render(<CanvasControls {...props} scale={0.1} />)
    expect(screen.getByRole('button', { name: 'Zoom out' }).hasAttribute('disabled')).toBe(true)
    expect(screen.getByRole('button', { name: 'Zoom in' }).hasAttribute('disabled')).toBe(false)

    rerender(<CanvasControls {...props} scale={4} />)
    expect(screen.getByRole('button', { name: 'Zoom out' }).hasAttribute('disabled')).toBe(false)
    expect(screen.getByRole('button', { name: 'Zoom in' }).hasAttribute('disabled')).toBe(true)
  })

  it('offers the levels only once opened, and snaps to the one chosen', () => {
    const onZoomTo = vi.fn()
    render(<CanvasControls {...props} scale={0.83} onZoomTo={onZoomTo} />)

    expect(screen.queryByRole('button', { name: '200%' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Zoom level: 83%' }))

    expect(screen.getAllByRole('button', { name: /^\d+%$/ }).map((one) => one.textContent)).toEqual(
      ['50%', '100%', '200%'],
    )
    fireEvent.click(screen.getByRole('button', { name: '200%' }))
    // An absolute scale and never a step: the menu is the way back to a known
    // state after free-form zooming.
    expect(onZoomTo).toHaveBeenCalledWith(2)
    expect(screen.queryByRole('button', { name: '200%' })).toBeNull()
  })

  it('holds one home for fit, and it is not the menu', () => {
    const onFit = vi.fn()
    render(<CanvasControls {...props} onFit={onFit} />)
    fireEvent.click(screen.getByRole('button', { name: 'Zoom level: 100%' }))

    expect(screen.queryAllByRole('button', { name: /fit/i })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Fit to screen' }))
    expect(onFit).toHaveBeenCalledTimes(1)
  })

  it('shuts the menu on Escape and puts focus back where it came from', () => {
    render(<CanvasControls {...props} />)
    const trigger = screen.getByRole('button', { name: 'Zoom level: 100%' })
    fireEvent.click(trigger)
    expect(trigger.getAttribute('aria-expanded')).toBe('true')

    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger)
  })
})

describe('SegmentBar', () => {
  it('says how many Steps the actions apply to, and counts in words', () => {
    // The only thing on screen that says how many are selected once the
    // selection runs past the edge of the viewport.
    const { rerender } = render(<SegmentBar count={3} />)
    expect(screen.getByText('3 steps selected')).toBeDefined()

    rerender(<SegmentBar count={1} />)
    expect(screen.getByText('1 step selected')).toBeDefined()
  })

  it('carries the count into each action name, because the verb alone does not say how much', () => {
    render(<SegmentBar count={3} onRemove={() => {}} onExtract={() => {}} />)
    expect(screen.getByRole('button', { name: 'Remove 3 steps' })).toBeDefined()
    expect(screen.getByRole('button', { name: 'Make a block from 3 steps' })).toBeDefined()
  })

  it('draws only the actions it is handed', () => {
    // A surface offering one and not the other says so by what it hands over,
    // rather than by a flag over a fixed row.
    render(<SegmentBar count={2} onRemove={() => {}} />)
    expect(screen.getByRole('button', { name: 'Remove 2 steps' })).toBeDefined()
    expect(screen.queryByRole('button', { name: /Make a block/ })).toBeNull()
  })

  it('reports each action to the surface that owns it', () => {
    const onRemove = vi.fn()
    const onExtract = vi.fn()
    render(<SegmentBar count={2} onRemove={onRemove} onExtract={onExtract} />)

    fireEvent.click(screen.getByRole('button', { name: 'Make a block from 2 steps' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove 2 steps' }))
    expect(onExtract).toHaveBeenCalledTimes(1)
    expect(onRemove).toHaveBeenCalledTimes(1)
  })

  it('refuses extraction over a Return, and stays where it can be asked why', () => {
    const onExtract = vi.fn()
    render(<SegmentBar count={2} onExtract={onExtract} holdsReturn />)
    const action = screen.getByRole('button', { name: 'Make a block from 2 steps' })

    // `aria-disabled` and not `disabled`: a disabled button cannot be focused,
    // so the explanation would exist for everyone except the readers who most
    // need it. The handler is withheld instead, so the control is inert anyway.
    expect(action.getAttribute('aria-disabled')).toBe('true')
    expect(action.hasAttribute('disabled')).toBe(false)
    fireEvent.click(action)
    expect(onExtract).not.toHaveBeenCalled()
  })

  it('says why, rather than leaving the refusal to be inferred from a control that did nothing', () => {
    render(<SegmentBar count={2} onExtract={() => {}} holdsReturn />)
    const action = screen.getByRole('button', { name: 'Make a block from 2 steps' })
    const reason = document.getElementById(action.getAttribute('aria-describedby') ?? '')

    expect(reason?.textContent).toBe('These steps include a Return, which ends the block it is on.')
    expect(action.getAttribute('title')).toBe(reason?.textContent)
  })

  it('carries no reason while the selection is extractable', () => {
    render(<SegmentBar count={2} onExtract={() => {}} />)
    const action = screen.getByRole('button', { name: 'Make a block from 2 steps' })
    expect(action.hasAttribute('aria-describedby')).toBe(false)
    expect(action.hasAttribute('title')).toBe(false)
  })
})

describe('Code', () => {
  /*
   * The property everything above the unit rests on. In the run pane a dropped
   * character is a payload that lies; under Text Mode's textarea it is a caret
   * sitting between the wrong glyphs, because the coloured layer and the box on
   * top no longer hold the same text.
   */
  it('renders exactly the text it is handed', () => {
    const { container } = render(
      <Code
        tokens={[
          { text: 'id', kind: 'key' },
          { text: ': ', kind: 'punctuation' },
          { text: '"wf', kind: 'string' },
          { text: '{{ a.b }}', kind: 'reference' },
          { text: '"\n', kind: 'string' },
          { text: '  ', kind: 'plain' },
        ]}
      />,
    )
    expect(container.textContent).toBe('id: "wf{{ a.b }}"\n  ')
  })

  it('wraps nothing around a plain run', () => {
    // A span per gap between two coloured tokens triples the node count of a
    // long document for a class that sets nothing.
    const { container } = render(<Code tokens={[{ text: 'plain', kind: 'plain' }]} />)
    expect(container.querySelectorAll('span')).toHaveLength(0)
  })

  it('gives each coloured kind a class of its own', () => {
    const { container } = render(
      <Code
        tokens={[
          { text: 'k', kind: 'key' },
          { text: 's', kind: 'string' },
          { text: 'r', kind: 'reference' },
        ]}
      />,
    )
    const classes = [...container.querySelectorAll('span')].map((span) => span.className)
    expect(new Set(classes).size).toBe(3)
  })
})

describe('TextToggle', () => {
  it('names where it goes, not where you are', () => {
    const { rerender } = render(<TextToggle showing="flow" onToggle={() => {}} />)
    expect(screen.getByRole('button', { name: 'YAML' })).toBeDefined()

    rerender(<TextToggle showing="yaml" onToggle={() => {}} />)
    expect(screen.getByRole('button', { name: 'Flow' })).toBeDefined()
  })

  it('reports no pressed state, because the label already swapped', () => {
    // A control that swaps its verb AND reports pressed announces the state
    // twice — the argument the References control makes, which keeps one label
    // precisely because it opens a panel rather than swapping between two peers.
    render(<TextToggle showing="flow" onToggle={() => {}} />)
    expect(screen.getByRole('button', { name: 'YAML' }).hasAttribute('aria-pressed')).toBe(false)
  })

  it('brings a shell of its own only where there is no strip to sit in', () => {
    const { container, rerender } = render(<TextToggle showing="flow" onToggle={() => {}} />)
    // A member of the zoom strip, which owns the corner and the box.
    expect(container.querySelector('div')).toBeNull()

    rerender(<TextToggle showing="yaml" onToggle={() => {}} />)
    expect(container.querySelector('div')).not.toBeNull()
  })

  it('reports the press and switches nothing itself', () => {
    let pressed = 0
    render(<TextToggle showing="flow" onToggle={() => pressed++} />)
    fireEvent.click(screen.getByRole('button', { name: 'YAML' }))
    expect(pressed).toBe(1)
  })
})

describe('CommittedInput', () => {
  const box = () => screen.getByRole('textbox', { name: 'Name' }) as HTMLInputElement
  const type = (value: string) => fireEvent.change(box(), { target: { value } })

  it('commits what was settled on, once, and not every keystroke', () => {
    const onCommit = vi.fn()
    render(<CommittedInput label="Name" value="a" onCommit={onCommit} />)
    type('ab')
    type('abc')
    expect(onCommit).not.toHaveBeenCalled()

    fireEvent.keyDown(box(), { key: 'Enter' })
    fireEvent.blur(box())
    expect(onCommit.mock.calls).toEqual([['abc']])
  })

  it('commits nothing when nothing changed', () => {
    const onCommit = vi.fn()
    render(<CommittedInput label="Name" value="a" onCommit={onCommit} />)
    fireEvent.blur(box())
    expect(onCommit).not.toHaveBeenCalled()
  })

  it('puts the committed value back on Escape', () => {
    const onCommit = vi.fn()
    render(<CommittedInput label="Name" value="a" onCommit={onCommit} />)
    type('b')
    fireEvent.keyDown(box(), { key: 'Escape' })
    expect(box().value).toBe('a')

    fireEvent.blur(box())
    expect(onCommit).not.toHaveBeenCalled()
  })

  it('follows a value that changes underneath it', () => {
    const { rerender } = render(<CommittedInput label="Name" value="a" onCommit={() => {}} />)
    type('typing')
    rerender(<CommittedInput label="Name" value="undone" onCommit={() => {}} />)
    expect(box().value).toBe('undone')
  })
})

describe('RowCard', () => {
  const row = (note?: (open: boolean) => string, onRemove = () => {}) =>
    render(
      <RowCard
        title="order_id"
        caption="Name"
        summary={<RowSummary name="Order number" meta="order_id · text" />}
        name={<input aria-label="Name of order_id" />}
        note={note}
        removeLabel="Remove order_id"
        onRemove={onRemove}
      >
        <RowField caption="Key">
          <input aria-label="Key of order_id" />
        </RowField>
      </RowCard>,
    )
  const fold = () => screen.getByRole('button', { name: 'Collapse order_id' })

  it('starts open, and folds to its summary', () => {
    row()
    expect(fold().getAttribute('aria-expanded')).toBe('true')
    expect(document.getElementById(fold().getAttribute('aria-controls') ?? '')).not.toBeNull()
    expect(screen.queryByText('order_id · text')).toBeNull()

    fireEvent.click(fold())
    expect(fold().getAttribute('aria-expanded')).toBe('false')
    // A reference to a body that is not rendered is one a screen reader cannot follow.
    expect(fold().hasAttribute('aria-controls')).toBe(false)
    expect(screen.queryByRole('textbox')).toBeNull()
    expect(screen.getByText('order_id · text')).toBeDefined()
    expect(screen.getByTitle('Order number')).toBeDefined()
  })

  it('keeps its note outside the fold, and tells it which way the card is', () => {
    row((open) => (open ? 'Problem, open' : 'Problem, folded'))
    expect(screen.getByText('Problem, open')).toBeDefined()

    fireEvent.click(fold())
    expect(screen.getByText('Problem, folded')).toBeDefined()
  })

  it('reports removal and removes nothing itself', () => {
    const onRemove = vi.fn()
    row(undefined, onRemove)
    fireEvent.click(screen.getByRole('button', { name: 'Remove order_id' }))
    expect(onRemove).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('textbox', { name: 'Key of order_id' })).toBeDefined()
  })
})

describe('NameInput', () => {
  it('reverts a refused name and says why, until one is accepted', () => {
    const onCommit = vi.fn()
    render(
      <NameInput
        label="Key"
        value="order_id"
        refuse={(next) => (next === 'customer' ? 'Already used.' : null)}
        onCommit={onCommit}
      />,
    )
    const box = screen.getByRole('textbox', { name: 'Key' }) as HTMLInputElement
    const enter = (value: string) => {
      fireEvent.change(box, { target: { value } })
      fireEvent.blur(box)
    }

    enter('customer')
    expect(onCommit).not.toHaveBeenCalled()
    expect(box.value).toBe('order_id')
    expect(box.getAttribute('aria-invalid')).toBe('true')
    const reason = document.getElementById(box.getAttribute('aria-describedby') ?? '')
    expect(reason?.textContent).toBe('Already used.')

    enter('order_number')
    expect(onCommit.mock.calls).toEqual([['order_number']])
    expect(screen.queryByRole('status')).toBeNull()
    expect(box.hasAttribute('aria-invalid')).toBe(false)
  })
})

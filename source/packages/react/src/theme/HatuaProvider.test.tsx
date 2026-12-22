import type { EditToken, ManifestSource, WorkflowStore } from '@hatua/services'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { TopBar } from '../layouts/TopBar'
import { HatuaProvider, useManifestStore, usePortalContainer } from './HatuaProvider'

function StoreProbe() {
  const store = useManifestStore()
  return <span data-testid="store">{store.getSnapshot().status}</span>
}

function PortalProbe() {
  const container = usePortalContainer()
  return <span data-testid="probe">{container ? container.className : 'null'}</span>
}

describe('HatuaProvider', () => {
  // State, not a ref. A ref read during render is null through the whole
  // initial mount and never updates, because assigning to one schedules no
  // re-render — so overlays mounted alongside their trigger would see null.
  it('exposes the portal container to consumers after mount', async () => {
    render(
      <HatuaProvider>
        <PortalProbe />
      </HatuaProvider>,
    )
    expect((await screen.findByTestId('probe')).textContent).toBe('hatua-portals')
  })

  it('keeps the portal container inside the themed subtree', async () => {
    const { container } = render(
      <HatuaProvider>
        <span />
      </HatuaProvider>,
    )
    const portals = container.querySelector('.hatua-portals')
    // Must be a descendant of .hatua-root, or it escapes the custom properties.
    expect(portals?.closest('.hatua-root')).not.toBeNull()
  })

  it('applies theme seeds as inline custom properties, scoped to its subtree', () => {
    const { container } = render(
      <HatuaProvider>
        <span />
      </HatuaProvider>,
    )
    const root = container.querySelector('.hatua-root') as HTMLElement
    expect(root.style.getPropertyValue('--hatua-seed-accent')).toBe('oklch(0.63 0.115 195)')
  })

  it('does not pin a colour mode unless asked, so the Host is inherited', () => {
    const { container } = render(
      <HatuaProvider>
        <span />
      </HatuaProvider>,
    )
    expect(container.querySelector('.hatua-root')?.hasAttribute('data-hatua-mode')).toBe(false)
  })

  it('pins the mode when given one', () => {
    const { container } = render(
      <HatuaProvider colorMode="dark">
        <span />
      </HatuaProvider>,
    )
    expect(container.querySelector('.hatua-root')?.getAttribute('data-hatua-mode')).toBe('dark')
  })

  /*
   * The provider is the composition root, not only the theme: <Components /> takes
   * no props in either embedding, so the ports are the only seam the Host path
   * and the <Hatua> path share.
   */
  it('holds a ready manifest store when a Host supplies no source', () => {
    render(
      <HatuaProvider>
        <StoreProbe />
      </HatuaProvider>,
    )
    // A Host that wires nothing declares nothing, and the core manifests need
    // no fetch.
    expect(screen.getByTestId('store').textContent).toBe('ready')
  })

  it('wires a ManifestSource to a store, without reading it itself', () => {
    const loadManifests = vi.fn(async () => [])
    render(
      <HatuaProvider ports={{ manifests: { loadManifests } }}>
        <StoreProbe />
      </HatuaProvider>,
    )

    expect(screen.getByTestId('store').textContent).toBe('loading')
    // The provider composes; the region that renders the catalogue is what
    // asks for it. A Host mounting no such region pays for no request.
    expect(loadManifests).not.toHaveBeenCalled()
  })

  it('keeps the same store across renders that keep the same source', () => {
    const manifests: ManifestSource = { loadManifests: async () => [] }
    let seen: unknown[] = []
    // biome-ignore lint/correctness/noComponentHookFactories: the test component closes over this test's own state
    function Capture() {
      seen.push(useManifestStore())
      return null
    }

    const { rerender } = render(
      <HatuaProvider ports={{ manifests }}>
        <Capture />
      </HatuaProvider>,
    )
    rerender(
      <HatuaProvider ports={{ manifests }}>
        <Capture />
      </HatuaProvider>,
    )

    // A fresh `ports` literal each render is what a Host writes; rebuilding the
    // store on it would throw away a loaded catalogue on every keystroke.
    expect(new Set(seen).size).toBe(1)
    seen = []
  })

  it.each([
    [
      'a schedule nothing can read',
      'triggers:\n  - { id: nightly, use: core.schedule@1, with: { cron: "@daily" } }\nsteps: []\n',
      /cron|schedule/i,
    ],
    [
      'a core Step that is not filled in',
      'steps:\n  - { id: stop, use: core.fail@1 }\n',
      /Message is required/,
    ],
  ])('stops Publish and says why when no catalogue is wired: %s', async (_, body, why) => {
    const token = 'tok' as EditToken
    const lease = { token, expiresAt: '2099-01-01T00:00:00.000Z' }
    const publish = vi.fn(async () => ({ version: 2, publishedAt: '2026-01-01T00:00:00.000Z' }))
    const workflows: WorkflowStore = {
      openDraft: async () => ({
        token,
        lease,
        resumed: false,
        yaml: `id: wf
name: Nightly
version: 1
status: draft
${body}`,
      }),
      saveDraft: async () => {},
      renewLease: async () => lease,
      publish,
      releaseDraft: async () => {},
      discardDraft: async () => {},
      listVersions: async () => ({ items: [] }),
      loadVersion: async () => '',
    }
    render(
      <HatuaProvider ports={{ workflows }} workflowId="wf">
        <TopBar />
      </HatuaProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    const problems = await screen.findByRole('dialog', { name: 'Problems' })
    expect(problems.querySelectorAll('li')).toHaveLength(1)
    expect(problems.textContent).toMatch(why)
    expect(publish).not.toHaveBeenCalled()
  })
})

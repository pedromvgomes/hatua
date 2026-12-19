import type { Diagnostic } from '@hatua/model'
import type { Manifest } from '@hatua/schema'
import type {
  Cursor,
  DraftSession,
  EditToken,
  ExecutionSource,
  Lease,
  ManifestSource,
  PublishedVersion,
  VersionSummary,
  WorkflowStore,
} from '@hatua/services'
import { setStepField, setWorkflowName } from '@hatua/services'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useEffect } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { HatuaProvider, useEditingStore } from '../theme/HatuaProvider'
import { type BarView, TopBar } from './TopBar'

/**
 * The toolbar against a Host's ports.
 *
 * Two of the things asserted here exist nowhere else in the product: that a
 * workflow with an error is refused rather than published (ADR-0023), and that
 * autosave having stopped is on screen at all (ADR-0005). Both were decisions
 * the codebase had already made and never showed anyone.
 */

const VALID = `id: wf_morning
name: "Morning inbox triage"
version: 5
status: draft

steps:
  - id: s1
    use: component.email.send@1
    with:
      to: "ops@example.com"
`

/** The same workflow with the required field emptied — one blocking diagnostic. */
const BROKEN = `id: wf_morning
name: "Morning inbox triage"
version: 5
status: draft

steps:
  - id: s1
    use: component.email.send@1
`

/** Parses as YAML, is not a Workflow Definition. The floor's case. */
const UNREADABLE = 'name: half written\n'

const CATALOGUE: Manifest[] = [
  {
    kind: 'component',
    use: 'component.email.send@1',
    name: 'Send email',
    fields: [{ k: 'to', label: 'To', kind: 'text', req: true }],
    outputs: [],
  },
]

const token = 'tok_bar' as EditToken
const lease: Lease = { token, expiresAt: '2099-01-01T00:00:00.000Z' }

const VERSIONS: VersionSummary[] = [
  { version: 5, status: 'draft', updatedAt: '2026-03-04T09:00:00.000Z' },
  { version: 4, status: 'published', updatedAt: '2026-02-02T09:00:00.000Z' },
  { version: 3, status: 'archived', updatedAt: '2026-01-01T09:00:00.000Z' },
]

interface Host {
  port: WorkflowStore
  writes: string[]
  published: string[]
  released: number
  discarded: number
}

function host(yaml = VALID, overrides: Partial<WorkflowStore> = {}): Host {
  const state: Host = {
    writes: [],
    published: [],
    released: 0,
    discarded: 0,
    port: undefined as unknown as WorkflowStore,
  }

  state.port = {
    async openDraft(): Promise<DraftSession> {
      return { token, lease, yaml, resumed: false }
    },
    async saveDraft(_token, text) {
      state.writes.push(text)
    },
    async renewLease(): Promise<Lease> {
      return lease
    },
    async publish(_token, text): Promise<PublishedVersion> {
      state.published.push(text)
      return { version: 6, publishedAt: '2026-03-05T09:00:00.000Z' }
    },
    async releaseDraft() {
      state.released++
    },
    async discardDraft() {
      state.discarded++
    },
    async listVersions(): Promise<Cursor<VersionSummary>> {
      return { items: VERSIONS }
    },
    async loadVersion() {
      return yaml
    },
    ...overrides,
  }

  return state
}

const serving = (manifests: Manifest[]): ManifestSource => ({
  loadManifests: async () => manifests,
})

/**
 * Makes one edit, so autosave has something outstanding.
 *
 * The toolbar edits nothing itself — the Workflow tab is where a name is
 * changed — so a test about a write still in flight has to make one happen.
 */
function Edits() {
  const store = useEditingStore()

  useEffect(() => {
    if (!store) return
    if (store.getSnapshot().status === 'ready') {
      store.apply(setWorkflowName('Morning inbox triage, revised'))
      return
    }
    return store.subscribe(() => {
      if (store.getSnapshot().status !== 'ready') return
      store.apply(setWorkflowName('Morning inbox triage, revised'))
    })
  }, [store])

  return null
}

/**
 * A control that makes the open document stop projecting, the way Text Mode
 * would. Rendered beside the bar rather than inside it: nothing in the toolbar
 * edits, which is the whole reason this harness exists.
 */
function Breaks() {
  const store = useEditingStore()
  return (
    <button
      type="button"
      onClick={() => {
        const state = store?.getSnapshot()
        if (state?.status !== 'ready') return
        state.workflow.document.ast.delete('steps')
        state.workflow.document.ast.delete('version')
        // One real command, so the store re-reads the document it has just been
        // handed and republishes. A name it does not already carry, or `apply`
        // finds nothing changed and publishes nothing.
        store?.apply(setWorkflowName('Renamed while broken'))
      }}
    >
      break the document
    </button>
  )
}

/** A Host's own Release, driving the store directly rather than through the bar. */
function Releases() {
  const store = useEditingStore()
  return (
    <button type="button" onClick={() => void store?.release()}>
      release it
    </button>
  )
}

/** A control that repairs the workflow, so the count that opened a panel goes. */
function Fixes() {
  const store = useEditingStore()
  return (
    <button
      type="button"
      onClick={() => store?.apply(setStepField({ board: null, id: 's1' }, 'to', 'ops@example.com'))}
    >
      fix the workflow
    </button>
  )
}

/** A Host that serves run history. Only its presence matters to this bar. */
const RUNS: ExecutionSource = {
  async listExecutions() {
    return { items: [] }
  },
  async loadExecution() {
    throw new Error('Not part of this test.')
  },
}

const mount = (
  source?: Host,
  {
    manifests = CATALOGUE,
    onRevealDiagnostic,
    onBrowseWorkflows,
    onViewChange,
    view,
    executions,
  }: {
    manifests?: Manifest[] | null
    onRevealDiagnostic?: (diagnostic: Diagnostic) => void
    onBrowseWorkflows?: () => void
    onViewChange?: (view: BarView) => void
    view?: BarView
    executions?: ExecutionSource
  } = {},
) =>
  render(
    <HatuaProvider
      ports={{
        ...(source ? { workflows: source.port } : {}),
        ...(manifests ? { manifests: serving(manifests) } : {}),
        ...(executions ? { executions } : {}),
      }}
      workflowId={source ? 'wf_morning' : undefined}
    >
      <TopBar
        onRevealDiagnostic={onRevealDiagnostic}
        onBrowseWorkflows={onBrowseWorkflows}
        view={view}
        onViewChange={onViewChange}
      />
    </HatuaProvider>,
  )

describe('what the bar says this document is', () => {
  it('names the workflow, its slug, and which version it is', async () => {
    mount(host())
    expect(await screen.findByText('Morning inbox triage')).toBeDefined()
    expect(screen.getByText('wf_morning')).toBeDefined()
    // `v5 · Draft`, which ADR-0011 puts here and nowhere else.
    expect(screen.getByRole('button', { name: /v5 · Draft/ })).toBeDefined()
  })

  it('tells the integrator what is missing when no workflow is wired up', () => {
    mount()
    // Misconfiguration copy: a shipped product has its ports wired, so the only
    // possible reader is the developer doing the integration.
    expect(screen.getByText(/No workflow is wired up/)).toBeDefined()
    expect(screen.getByText(/workflowId/)).toBeDefined()
  })

  it('says the workflow cannot be read rather than guessing at its identity', async () => {
    mount(host(UNREADABLE))
    expect(await screen.findByText(/cannot be read yet/)).toBeDefined()
  })

  it('draws no breadcrumb when there is nowhere for it to go', async () => {
    mount(host())
    await screen.findByText('Morning inbox triage')
    expect(screen.queryByRole('button', { name: 'Workflows' })).toBeNull()
  })

  it('draws one, and emits, when the Host says where up is', async () => {
    const up = vi.fn()
    mount(host(), { onBrowseWorkflows: up })
    fireEvent.click(await screen.findByRole('button', { name: 'Workflows' }))
    expect(up).toHaveBeenCalledTimes(1)
  })
})

describe('publishing', () => {
  it('publishes a workflow with nothing wrong with it', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    await waitFor(() => expect(source.published).toHaveLength(1))
  })

  /*
   * ADR-0009 says errors block Publish and ADR-0023 puts the refusal in the
   * store. What the bar contributes is saying so — the button is never
   * disabled, because a disabled control cannot explain itself.
   */
  it('never disables Publish, however broken the workflow is', async () => {
    mount(host(BROKEN))
    const publish = await screen.findByRole('button', { name: 'Publish' })
    await waitFor(() => expect(screen.getByRole('button', { name: /problem/ })).toBeDefined())
    expect(publish.hasAttribute('disabled')).toBe(false)
  })

  it('counts what is blocking before anything is pressed', async () => {
    mount(host(BROKEN))
    expect(await screen.findByRole('button', { name: '1 problem' })).toBeDefined()
  })

  it('counts nothing until the catalogue has landed, so a good workflow is not marked', () => {
    // Every Step looks like an unknown component until the manifests arrive.
    mount(host(VALID))
    expect(screen.queryByRole('button', { name: /problem/ })).toBeNull()
  })

  it('refuses, and never reaches the Host', async () => {
    const source = host(BROKEN)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    expect(await screen.findByText('To is required.')).toBeDefined()
    expect(source.published).toHaveLength(0)
  })

  it('lists every problem rather than the first one', async () => {
    const twice = BROKEN.replace(
      '  - id: s1\n    use: component.email.send@1\n',
      '  - id: s1\n    use: component.email.send@1\n  - id: s2\n    use: component.email.send@1\n',
    )
    mount(host(twice))
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    await waitFor(() => expect(screen.getAllByText('To is required.')).toHaveLength(2))
  })

  it('refuses a document that is not a Workflow Definition, with a message and no list', async () => {
    const source = host(UNREADABLE)
    mount(source)
    await screen.findByText(/cannot be read yet/)

    // There is no Publish button to press: the identity cluster has nothing to
    // show either, and the actions still stand.
    fireEvent.click(screen.getByRole('button', { name: 'Publish' }))
    await waitFor(() => expect(screen.getByRole('dialog', { name: 'Problems' })).toBeDefined())
    expect(source.published).toHaveLength(0)
  })

  it('goes to what a problem is about, and closes', async () => {
    const reveal = vi.fn()
    mount(host(BROKEN), { onRevealDiagnostic: reveal })
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    fireEvent.click(await screen.findByRole('button', { name: 'To is required.' }))
    expect(reveal).toHaveBeenCalledTimes(1)
    expect(reveal.mock.calls[0]?.[0]).toMatchObject({ code: 'FIELD_REQUIRED', stepId: 's1' })
    expect(screen.queryByRole('dialog', { name: 'Problems' })).toBeNull()
  })

  it('lists a problem as plain text when nothing was given to follow it with', async () => {
    mount(host(BROKEN))
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    expect(await screen.findByText('To is required.')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'To is required.' })).toBeNull()
  })

  /*
   * ADR-0005 makes publish the one moment a conflict is detected, and the port
   * rejects with a plain error — so what the Host said is the whole of what can
   * be shown, and the session is deliberately left intact behind it.
   */
  it('surfaces a Host’s rejection as something to read and try again after', async () => {
    const source = host(VALID, {
      async publish(): Promise<PublishedVersion> {
        throw new Error('Another session holds the edit on this workflow.')
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    expect(
      await screen.findByText('Another session holds the edit on this workflow.'),
    ).toBeDefined()
    // Still editing: the claim was never given up, so Publish is still there.
    expect(screen.getByRole('button', { name: 'Publish' })).toBeDefined()
  })
})

describe('the versions', () => {
  it('asks the Host for nothing until the list is opened', async () => {
    let asked = 0
    const source = host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        asked++
        return { items: VERSIONS }
      },
    })
    mount(source)
    await screen.findByText('Morning inbox triage')
    expect(asked).toBe(0)

    fireEvent.click(screen.getByRole('button', { name: /v5 · Draft/ }))
    await waitFor(() => expect(asked).toBe(1))
  })

  it('lists them newest first, each status spelled as the schema spells it', async () => {
    mount(host())
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))

    const list = await screen.findByRole('dialog', { name: 'Versions' })
    expect(list.textContent).toContain('draft')
    expect(list.textContent).toContain('published')
    expect(list.textContent).toContain('archived')
    expect([...list.querySelectorAll('li')].map((row) => row.textContent?.slice(0, 2))).toEqual([
      'v5',
      'v4',
      'v3',
    ])
  })

  it('offers the next page, and appends it', async () => {
    const pages: Cursor<VersionSummary>[] = [
      { items: [VERSIONS[0] as VersionSummary], next: 'p2' },
      { items: [VERSIONS[1] as VersionSummary] },
    ]
    let call = 0
    const source = host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        return pages[call++] ?? { items: [] }
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))

    fireEvent.click(await screen.findByRole('button', { name: 'Show more' }))
    await waitFor(() =>
      expect(screen.getByRole('dialog', { name: 'Versions' }).querySelectorAll('li')).toHaveLength(
        2,
      ),
    )
    // Exhausted, so nothing is offered.
    expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull()
  })

  it('offers a retry when the first page fails, rather than an empty list', async () => {
    const source = host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        throw new Error('The workflow service is unreachable.')
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))

    expect(await screen.findByText('The workflow service is unreachable.')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Try again' })).toBeDefined()
  })

  it('closes on Escape, and gives focus back to the control that opened it', async () => {
    mount(host())
    const trigger = await screen.findByRole('button', { name: /v5 · Draft/ })
    fireEvent.click(trigger)
    await screen.findByRole('dialog', { name: 'Versions' })

    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Versions' })).toBeNull())
    expect(document.activeElement).toBe(trigger)
  })
})

describe('when autosave has stopped', () => {
  /*
   * The halt this bar exists to show. A lost lease is a rejected write that has
   * not happened yet, so the store halts on it — and ADR-0005 keeps the
   * in-memory document rather than retrying or discarding, which is correct and
   * was completely invisible until there was somewhere to say it.
   */
  const halting = () => {
    const soon: Lease = { token, expiresAt: new Date(Date.now() + 2000).toISOString() }
    let refuse = true
    const source = host(VALID, {
      async openDraft(): Promise<DraftSession> {
        return { token, lease: soon, yaml: VALID, resumed: false }
      },
      async renewLease(): Promise<Lease> {
        if (refuse) throw new Error('Your lease on this workflow expired.')
        return soon
      },
    })
    return { source, accept: () => (refuse = false) }
  }

  it('says saving has stopped, once a renewal is refused', async () => {
    vi.useFakeTimers()
    try {
      const { source } = halting()
      mount(source)
      await vi.advanceTimersByTimeAsync(0)
      expect(screen.queryByRole('button', { name: /Saving stopped/ })).toBeNull()

      // Renewal is scheduled at the halfway mark of a two-second lease.
      await vi.advanceTimersByTimeAsync(1200)
      expect(screen.getByRole('button', { name: /Saving stopped/ })).toBeDefined()
    } finally {
      vi.useRealTimers()
    }
  })

  it('offers a way back that keeps the work, and clears when the Host accepts', async () => {
    vi.useFakeTimers()
    try {
      const { source, accept } = halting()
      mount(source)
      await vi.advanceTimersByTimeAsync(1200)

      accept()
      fireEvent.click(screen.getByRole('button', { name: /Saving stopped/ }))
      await vi.advanceTimersByTimeAsync(50)

      expect(screen.queryByRole('button', { name: /Saving stopped/ })).toBeNull()
      // Still the same document, still the same version: resuming is not
      // reopening, which would have re-parsed the Host's copy over the top.
      expect(screen.getByRole('button', { name: /v5 · Draft/ })).toBeDefined()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('when the session has ended', () => {
  it('says the workflow was published, and offers to edit it again', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    expect(await screen.findByText('Published as version 6.')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Edit' })).toBeDefined()
    // The three actions are gone: there is no claim left to act on.
    expect(screen.queryByRole('button', { name: 'Publish' })).toBeNull()
  })

  it('opens the draft again on Edit', async () => {
    let opens = 0
    const source = host(VALID, {
      async openDraft(): Promise<DraftSession> {
        opens++
        return { token, lease, yaml: VALID, resumed: false }
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))

    await waitFor(() => expect(opens).toBe(2))
    expect(await screen.findByRole('button', { name: 'Publish' })).toBeDefined()
  })

  it('releases without asking, because nothing is lost', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))

    await waitFor(() => expect(source.released).toBe(1))
    expect(await screen.findByText(/no longer editing/)).toBeDefined()
  })

  it('asks before discarding, because that cannot be undone', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))

    expect(await screen.findByRole('dialog', { name: /Discard this draft/ })).toBeDefined()
    expect(source.discarded).toBe(0)

    fireEvent.click(screen.getByRole('button', { name: 'Discard draft' }))
    await waitFor(() => expect(source.discarded).toBe(1))
  })

  it('keeps the draft when the question is answered no', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))

    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: /Discard this draft/ })).toBeNull(),
    )
    expect(source.discarded).toBe(0)
    expect(screen.getByRole('button', { name: 'Publish' })).toBeDefined()
  })
})

describe('the panels', () => {
  it('closes the problems panel when the count is pressed a second time', async () => {
    // The panel belongs to the control that opened it. Anchored to a different
    // one, the outside-pointer handler treats the count as outside, closes, and
    // the click reopens — a control that cannot be pressed closed.
    mount(host(BROKEN))
    const count = await screen.findByRole('button', { name: '1 problem' })

    fireEvent.click(count)
    expect(await screen.findByRole('dialog', { name: 'Problems' })).toBeDefined()
    expect(count.getAttribute('aria-expanded')).toBe('true')

    fireEvent.pointerDown(count)
    fireEvent.click(count)
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Problems' })).toBeNull())
    expect(count.getAttribute('aria-expanded')).toBe('false')
  })

  it('closes the version list when its control is pressed a second time', async () => {
    mount(host())
    const trigger = await screen.findByRole('button', { name: /v5 · Draft/ })

    fireEvent.click(trigger)
    expect(await screen.findByRole('dialog', { name: 'Versions' })).toBeDefined()

    fireEvent.pointerDown(trigger)
    fireEvent.click(trigger)
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Versions' })).toBeNull())
  })
})

describe('an ending that the Host refused', () => {
  /*
   * `release()` and `discard()` drop the claim BEFORE calling the port — "a Host
   * that fails to record either has still had the claim relinquished on this
   * side" — so the rejection lands on a bar whose action cluster has already
   * gone. A floating panel would have nothing to anchor to and would render off
   * screen; the message belongs beside the ended session.
   */
  it('says what the Host said, where the session it ended is reported', async () => {
    const source = host(VALID, {
      async releaseDraft() {
        throw new Error('The workflow service is unreachable.')
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))

    expect(await screen.findByText('The workflow service is unreachable.')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Edit' })).toBeDefined()
    // Not in a panel: there is no control left for one to belong to.
    expect(screen.queryByRole('dialog', { name: 'Problems' })).toBeNull()
  })

  it('does not caption a release with what an earlier publish produced', async () => {
    // Publish, edit again, release. The version number is from a session two
    // ago and describes none of what just happened.
    const source = host(VALID)
    mount(source)

    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    expect(await screen.findByText('Published as version 6.')).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))

    expect(await screen.findByText(/no longer editing/)).toBeDefined()
    expect(screen.queryByText('Published as version 6.')).toBeNull()
  })
})

describe('the problems list while it stands open', () => {
  /*
   * `checkTemplate` reports per hole, so one field with two bad References is
   * two diagnostics carrying the same code, Step, Board and field. Keyed on the
   * subject alone they collide, React warns, and the rows mis-reconcile on the
   * next validation pass — which is every keystroke.
   */
  it('draws a row per problem when two share a subject', async () => {
    const twoHoles = `id: wf_morning
name: "Morning inbox triage"
version: 5
status: draft

steps:
  - id: s1
    use: component.email.send@1
    with:
      to: "{{ nope }} and {{ alsoNope }}"
`
    const warned = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      mount(host(twoHoles))
      fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

      const panel = await screen.findByRole('dialog', { name: 'Problems' })
      await waitFor(() => expect(panel.querySelectorAll('li').length).toBeGreaterThan(1))
      expect(warned.mock.calls.some((call) => String(call[0]).includes('same key'))).toBe(false)
    } finally {
      warned.mockRestore()
    }
  })

  it('follows the checker rather than the list the press captured', async () => {
    // Opened over a broken workflow, then the store's document is replaced by
    // one with nothing wrong: the panel is showing the checker's answer, so it
    // keeps up.
    const source = host(BROKEN)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: '1 problem' }))
    expect(await screen.findByText('To is required.')).toBeDefined()
  })
})

describe('two ways of ending one session', () => {
  /*
   * `release()` awaits one last write BEFORE dropping the claim, so the claimed
   * cluster — Publish included — is on screen for the length of that write.
   * Pressing Publish inside that window promotes the Draft, and the release then
   * calls `releaseDraft` on a token the publish has already consumed.
   */
  it('does not offer Publish while a release is still going', async () => {
    const source = host(VALID, {
      // Never settles, so the window the race lives in stays open.
      saveDraft: () => new Promise<void>(() => {}),
    })
    // An edit has to be outstanding for the window to exist at all: with
    // nothing to write, `release()` finds the Host's copy already current and
    // drops the claim on the spot.
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Edits />
        <TopBar />
      </HatuaProvider>,
    )
    const release = await screen.findByRole('button', { name: 'Release' })
    await waitFor(() => expect(screen.getByText('Saving…')).toBeDefined())

    fireEvent.click(release)

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Publish' }).hasAttribute('disabled')).toBe(true),
    )
    expect(screen.getByRole('button', { name: 'Discard' }).hasAttribute('disabled')).toBe(true)
  })
})

describe('a panel outliving what it hangs from', () => {
  it('closes the version list when the document stops projecting', async () => {
    // The identity cluster swaps for "cannot be read yet" and takes the version
    // button with it. A panel left open over a detached anchor focuses nothing
    // on Escape, dropping the next Tab to the top of the Host's page.
    const source = host(VALID)
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Breaks />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))
    expect(await screen.findByRole('dialog', { name: 'Versions' })).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'break the document' }))

    await waitFor(() => expect(screen.getByText(/cannot be read yet/)).toBeDefined())
    expect(screen.queryByRole('dialog', { name: 'Versions' })).toBeNull()
  })
})

describe('two decisions cannot both be in flight', () => {
  /*
   * All three end the session and all three spend the same token. `release()`
   * awaits a last write before dropping the claim, so a Publish pressed in that
   * window promotes the Draft while the release goes on to release a token that
   * is gone — surfacing as a claim error captioning a publish that succeeded.
   */
  it('takes the other two down while any one of them is waiting', async () => {
    const source = host(VALID, {
      publish: () => new Promise<never>(() => {}),
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Release' }).hasAttribute('disabled')).toBe(true),
    )
    expect(screen.getByRole('button', { name: 'Discard' }).hasAttribute('disabled')).toBe(true)
    expect(screen.getByRole('button', { name: 'Publish' }).hasAttribute('disabled')).toBe(true)
  })
})

describe('a panel whose control leaves the page', () => {
  /*
   * The count is drawn only while something is blocking, so fixing the last
   * problem with its panel open takes the anchor out from under it. The claim is
   * still held, so no condition about the SESSION notices — which is why the
   * question is asked of the anchor rather than of the conditions that draw it.
   */
  it('closes the problems panel when the count it belongs to goes', async () => {
    const source = host(BROKEN)
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Fixes />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: '1 problem' }))
    expect(await screen.findByRole('dialog', { name: 'Problems' })).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'fix the workflow' }))

    await waitFor(() => expect(screen.queryByRole('button', { name: /problem/ })).toBeNull())
    expect(screen.queryByRole('dialog', { name: 'Problems' })).toBeNull()
  })

  it('keeps it open when Publish opened it, because Publish does not go', async () => {
    // The deliberate other half: an anchor that survives keeps its panel, and
    // the panel says the workflow is clear rather than vanishing under the
    // reader.
    const source = host(BROKEN)
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Fixes />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    expect(await screen.findByRole('dialog', { name: 'Problems' })).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'fix the workflow' }))

    expect(await screen.findByText('Nothing is blocking Publish now.')).toBeDefined()
  })
})

describe('a session ended by something other than this bar', () => {
  /*
   * ADR-0023: "nothing about it requires a toolbar". A Host driving the store
   * itself ends sessions this bar never handled, so a version number cleared
   * only in these handlers outlives the session it belongs to.
   */
  it('does not caption a Host’s own release with an earlier publish', async () => {
    const source = host(VALID)
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Releases />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    expect(await screen.findByText('Published as version 6.')).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    await screen.findByRole('button', { name: 'Publish' })

    // The Host's own control, on the store rather than on this bar.
    fireEvent.click(screen.getByRole('button', { name: 'release it' }))

    expect(await screen.findByText(/no longer editing/)).toBeDefined()
    expect(screen.queryByText('Published as version 6.')).toBeNull()
  })
})

describe('reaching a panel from the keyboard', () => {
  /*
   * The panel portals into the provider's container, which sits after
   * everything the Host rendered — so without moving focus, Tab from the control
   * that opened it walks the whole screen before arriving.
   */
  it('takes focus when it opens, and gives it back on Escape', async () => {
    mount(host())
    const trigger = await screen.findByRole('button', { name: /v5 · Draft/ })

    fireEvent.click(trigger)
    const panel = await screen.findByRole('dialog', { name: 'Versions' })
    await waitFor(() => expect(document.activeElement).toBe(panel))

    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  })
})

describe('an ending the Host refused while the claim still stood', () => {
  /*
   * `release()` awaits a last write BEFORE dropping the claim, so a rejection
   * out of that write leaves the claim held — and the ended cluster, which is
   * where these messages normally land, is not drawn. Pressed Release, nothing
   * happened, nothing said why.
   */
  it('says so against the control that was pressed', async () => {
    const source = host(VALID, {
      async releaseDraft() {
        throw new Error('The workflow service is unreachable.')
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))

    expect(await screen.findByText('The workflow service is unreachable.')).toBeDefined()
  })
})

describe('what the readout says once the session is over', () => {
  /*
   * `publish()` promotes the version and never touches the in-memory document,
   * so the copy on screen still says `status: draft` — and a discard leaves it
   * naming a number that exists nowhere. Neither is the user's file any more, so
   * the readout stops asserting rather than asserting something false beside a
   * list that disagrees.
   */
  it('stops naming a version, and still opens the list', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    await screen.findByText('Published as version 6.')

    expect(screen.queryByRole('button', { name: /v5 · Draft/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Versions' }))
    expect(await screen.findByRole('dialog', { name: 'Versions' })).toBeDefined()
  })

  it('names it again once a Draft is open', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))

    expect(await screen.findByRole('button', { name: /v5 · Draft/ })).toBeDefined()
  })

  it('refetches the list when Edit mints the next Draft', async () => {
    let asked = 0
    const source = host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        asked++
        return { items: VERSIONS }
      },
    })
    mount(source)
    // Opened once, so the store has something to invalidate.
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))
    await waitFor(() => expect(asked).toBe(1))
    fireEvent.keyDown(document, { key: 'Escape' })

    fireEvent.click(screen.getByRole('button', { name: 'Publish' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))

    // Once for the publish, once for the reopen that minted the next Draft.
    await waitFor(() => expect(asked).toBe(3))
  })
})

describe('keeping the history level with the Host', () => {
  /*
   * `reopen()` only STARTS the open, and `openDraft` is what mints the next
   * Draft — so refetching beside the control that asked for the reopen races the
   * very request whose result it wants, and wins.
   */
  it('refetches the list only once the Draft the reopen mints exists', async () => {
    const history: VersionSummary[] = [
      { version: 5, status: 'draft', updatedAt: '2026-03-04T09:00:00.000Z' },
    ]
    const source = host(VALID, {
      async openDraft(): Promise<DraftSession> {
        // What a Host does on open: create-or-resume, and the row appears.
        const next = (history[0]?.version ?? 0) + 1
        if (!history.some((one) => one.status === 'draft')) {
          history.unshift({ version: next, status: 'draft', updatedAt: '2026-03-06T09:00:00.000Z' })
        }
        return { token, lease, yaml: VALID, resumed: false }
      },
      async publish(): Promise<PublishedVersion> {
        const draft = history.find((one) => one.status === 'draft')
        if (draft) draft.status = 'published'
        return { version: draft?.version ?? 6, publishedAt: '2026-03-05T09:00:00.000Z' }
      },
      async listVersions(): Promise<Cursor<VersionSummary>> {
        return { items: history.map((one) => ({ ...one })) }
      },
    })

    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /Draft/ }))
    await screen.findByRole('dialog', { name: 'Versions' })
    fireEvent.keyDown(document, { key: 'Escape' })

    fireEvent.click(screen.getByRole('button', { name: 'Publish' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    await screen.findByRole('button', { name: 'Publish' })

    fireEvent.click(screen.getByRole('button', { name: /Draft/ }))
    const list = await screen.findByRole('dialog', { name: 'Versions' })
    // The Draft the reopen minted is in it. Sent alongside the reopen instead of
    // after it, the refetch lands before that row exists and the list comes back
    // holding only the version just published.
    await waitFor(() => expect(list.textContent).toContain('v6'))
  })

  it('offers a way out of a cursor that will never advance', async () => {
    // A Draft discarded between two pages frees its number, so the cursor names
    // nothing and will fail the same way for ever. Asking again with it is not
    // the recovery; starting over is.
    let call = 0
    const source = host(VALID, {
      async listVersions(_workflowId, cursor): Promise<Cursor<VersionSummary>> {
        call++
        if (cursor !== undefined) throw new Error('That page of versions is no longer there.')
        return { items: VERSIONS.slice(0, 1), next: 'gone' }
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))

    fireEvent.click(await screen.findByRole('button', { name: 'Show more' }))
    expect(await screen.findByText(/no longer there/)).toBeDefined()
    // Not offered again: it cannot work.
    expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull()

    const before = call
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(call).toBe(before + 1))
    expect(await screen.findByRole('button', { name: 'Show more' })).toBeDefined()
  })
})

describe('a message that has outlived what it was about', () => {
  /*
   * A rejected Publish leaves a real message behind, and dismissing its panel
   * did not clear it — so a Host ending the next session through the store had
   * the ended cluster captioned with the reason a publish failed.
   */
  it('does not caption an ending with a publish error the reader dismissed', async () => {
    const source = host(VALID, {
      async publish(): Promise<PublishedVersion> {
        throw new Error('Another session holds the edit on this workflow.')
      },
    })
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Releases />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    expect(await screen.findByText(/Another session holds the edit/)).toBeDefined()

    // Dismissed, not acted on.
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Problems' })).toBeNull())

    fireEvent.click(screen.getByRole('button', { name: 'release it' }))

    expect(await screen.findByText(/no longer editing/)).toBeDefined()
    expect(screen.queryByText(/Another session holds the edit/)).toBeNull()
  })

  it('does not say a workflow has no versions while offering more of them', async () => {
    const source = host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        // Everything in the first page was unusable, but the Host has more.
        return { items: [], next: 'p2' }
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))

    expect(await screen.findByRole('button', { name: 'Show more' })).toBeDefined()
    expect(screen.queryByText('There are no versions yet.')).toBeNull()
  })
})

describe('an ending error and the version list are different subjects', () => {
  /*
   * `attempt` belongs to the problems panel. Cleared on any close, dismissing
   * the VERSION list erases the Host's explanation of a refused ending from the
   * cluster beside it, leaving the generic sentence and nothing saying why.
   */
  it('keeps a refused release on screen when the version list is dismissed', async () => {
    const source = host(VALID, {
      async releaseDraft() {
        throw new Error('The workflow service is unreachable.')
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))
    expect(await screen.findByText('The workflow service is unreachable.')).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Versions' }))
    await screen.findByRole('dialog', { name: 'Versions' })
    fireEvent.keyDown(document, { key: 'Escape' })

    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Versions' })).toBeNull())
    expect(screen.getByText('The workflow service is unreachable.')).toBeDefined()
  })

  it('hands focus to Edit when a confirmed discard takes the controls away', async () => {
    // `discard()` drops the claim synchronously, so the button ConfirmDialog
    // recorded to restore focus to has unmounted by the time it tries.
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Discard draft' }))

    const edit = await screen.findByRole('button', { name: 'Edit' })
    await waitFor(() => expect(document.activeElement).toBe(edit))
  })
})

describe('an ending nothing in the bar asked for', () => {
  /*
   * `attempt` outlives its panel by design — the ended cluster is where a
   * refused Release is read. A rejected Publish left standing therefore captions
   * the NEXT ending, and the three endings this bar drives all clear it first,
   * so only a Host driving the store hits it.
   */
  it('does not caption a Host’s release with a publish error still on screen', async () => {
    const source = host(VALID, {
      async publish(): Promise<PublishedVersion> {
        throw new Error('Another session holds the edit on this workflow.')
      },
    })
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Releases />
        <TopBar />
      </HatuaProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    // Left open, rather than dismissed.
    expect(await screen.findByText(/Another session holds the edit/)).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'release it' }))

    expect(await screen.findByText(/no longer editing/)).toBeDefined()
    expect(screen.queryByText(/Another session holds the edit/)).toBeNull()
  })
})

describe('the count opens a list and writes nothing', () => {
  /*
   * A Release can refuse without ending anything — it keeps the claim when its
   * last write did not land — so the Host's explanation is on screen with the
   * controls still drawn. A count that set its own attempt replaced that
   * message with one carrying no text at all, and nothing led back to it.
   */
  it('keeps a refused release readable after the problem list is opened', async () => {
    const source = host(BROKEN, {
      async saveDraft() {
        throw new Error('Your lease on this workflow expired.')
      },
    })
    render(
      <HatuaProvider
        ports={{ workflows: source.port, manifests: serving(CATALOGUE) }}
        workflowId="wf_morning"
      >
        <Edits />
        <TopBar />
      </HatuaProvider>,
    )

    await screen.findByRole('button', { name: 'Release' })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Saving stopped/ })).toBeDefined(),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Release' }))
    expect(await screen.findByText(/lease on this workflow expired/)).toBeDefined()

    // Opening the list is not a reason to lose it.
    fireEvent.click(screen.getByRole('button', { name: /problem/ }))
    expect(screen.getByText(/lease on this workflow expired/)).toBeDefined()
  })

  it('draws the checker’s answer when nothing has been refused', async () => {
    mount(host(BROKEN))
    fireEvent.click(await screen.findByRole('button', { name: '1 problem' }))

    expect(await screen.findByText('To is required.')).toBeDefined()
  })
})

/** An earlier version, with its own name so the screen can be seen to follow it. */
const EARLIER = `id: wf_morning
name: "Overnight triage"
version: 4
status: published

steps:
  - id: s1
    use: component.email.send@1
    with:
      to: "ops@example.com"
`

const serveVersion = (yaml = EARLIER, overrides: Partial<WorkflowStore> = {}) =>
  host(VALID, {
    async loadVersion() {
      return yaml
    },
    ...overrides,
  })

const openVersions = async () => {
  fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft/ }))
  return screen.findByRole('dialog', { name: 'Versions' })
}

describe('picking a version out of the list', () => {
  it('does not offer the one already on screen, because it goes nowhere', async () => {
    mount(serveVersion())
    const list = await openVersions()

    // Asked of the list, because the identity cluster carries a control reading
    // `v5 · Draft` too — and that one is the button that OPENED this.
    const rows = within(list)
    expect(rows.queryByRole('button', { name: /^v5/ })).toBeNull()
    expect(list.textContent).toContain('current')
    // The other two do.
    expect(rows.getByRole('button', { name: /^v4/ })).toBeDefined()
    expect(rows.getByRole('button', { name: /^v3/ })).toBeDefined()
  })

  it('puts the version on screen, and says which one it is', async () => {
    mount(serveVersion())
    await openVersions()

    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))

    // The identity cluster reads the previewed version, because the snapshot
    // describes it (ADR-0024).
    expect(await screen.findByText('Overnight triage')).toBeDefined()
    expect(screen.getByRole('button', { name: /v4 · Published/ })).toBeDefined()
  })

  it('offers Restore and a way back, and none of the three that act on the draft', async () => {
    mount(serveVersion())
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))

    expect(await screen.findByRole('button', { name: 'Back to the draft' })).toBeDefined()
    expect(screen.getByRole('button', { name: 'Restore this version' })).toBeDefined()
    // A Publish pressed here would promote the Draft, which is not what the
    // reader is looking at.
    expect(screen.queryByRole('button', { name: 'Publish' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Release' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Discard' })).toBeNull()
  })

  it('goes back to the draft, with the claim never having been given up', async () => {
    const source = serveVersion()
    mount(source)
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))

    fireEvent.click(await screen.findByRole('button', { name: 'Back to the draft' }))

    expect(await screen.findByRole('button', { name: 'Publish' })).toBeDefined()
    expect(screen.getByText('Morning inbox triage')).toBeDefined()
    expect(source.released).toBe(0)
  })

  it('leaves the screen where it was when the version cannot be read', async () => {
    const source = serveVersion(EARLIER, {
      async loadVersion(): Promise<string> {
        throw new Error('That version could not be read.')
      },
    })
    mount(source)
    await openVersions()

    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))

    expect(await screen.findByText('That version could not be read.')).toBeDefined()
    // Still the Draft, still editable.
    expect(screen.getByRole('button', { name: 'Publish' })).toBeDefined()
    expect(screen.getByText('Morning inbox triage')).toBeDefined()
  })
})

describe('restoring a version into the draft', () => {
  it('asks first, because the draft is replaced and nothing on screen takes it back', async () => {
    const source = serveVersion()
    mount(source)
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))

    expect(await screen.findByText('Replace the draft with version 4?')).toBeDefined()
    // The version restored FROM is untouched, and the copy says so rather than
    // leaving the danger tone to imply otherwise.
    expect(screen.getByText(/Version 4 itself is not changed/)).toBeDefined()
  })

  it('keeps the draft when the question is answered no', async () => {
    mount(serveVersion())
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))

    expect(await screen.findByRole('button', { name: 'Restore this version' })).toBeDefined()
    expect(screen.getByRole('button', { name: /v4 · Published/ })).toBeDefined()
  })

  it('fills the draft with the version, and goes back to editing it', async () => {
    const source = serveVersion()
    mount(source)
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Replace draft' }))

    // Editing again, on a draft that is still v5 — the restored version's own
    // number and status do not come across (ADR-0005).
    expect(await screen.findByRole('button', { name: 'Publish' })).toBeDefined()
    expect(await screen.findByRole('button', { name: /v5 · Draft/ })).toBeDefined()
    expect(screen.getByText('Overnight triage')).toBeDefined()
  })
})

describe('the version already on screen', () => {
  it('is not offered again once a publish has ended the session', async () => {
    // What is in memory after a publish IS that new Published Version, so a row
    // offering to "open" it would answer with a preview of the thing already in
    // front of the reader — captioned as some other version.
    const source = host(VALID, {
      async publish(): Promise<PublishedVersion> {
        return { version: 4, publishedAt: '2026-03-05T09:00:00.000Z' }
      },
    })
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    await screen.findByText('Published as version 4.')

    fireEvent.click(screen.getByRole('button', { name: 'Versions' }))
    const list = await screen.findByRole('dialog', { name: 'Versions' })
    const rows = within(list)

    expect(rows.queryByRole('button', { name: /^v4/ })).toBeNull()
    expect(list.textContent).toContain('current')
    // The others still go somewhere.
    expect(rows.getByRole('button', { name: /^v3/ })).toBeDefined()
  })

  it('says what a preview is for rather than asserting the version is older', async () => {
    // Any row can be picked, the newest included, so "an earlier version" is a
    // claim the bar cannot make. What the sentence has to explain is why the
    // editing controls are gone.
    mount(serveVersion())
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))

    expect(await screen.findByText(/You are viewing this version, not editing it/)).toBeDefined()
    expect(screen.queryByText(/earlier version/)).toBeNull()
  })
})

describe('restoring when there is no draft to replace', () => {
  /** A workflow nobody is drafting: one live version and one archived. */
  const NO_DRAFT: VersionSummary[] = [
    { version: 4, status: 'published', updatedAt: '2026-02-02T09:00:00.000Z' },
    { version: 3, status: 'archived', updatedAt: '2026-01-01T09:00:00.000Z' },
  ]

  const withoutADraft = () =>
    host(VALID, {
      async listVersions(): Promise<Cursor<VersionSummary>> {
        return { items: NO_DRAFT }
      },
      async loadVersion() {
        return EARLIER
      },
    })

  it('does not ask, because nothing is replaced — a draft is created', async () => {
    // The question the dialog asks is about a draft's contents. With no draft
    // there are none, and the restore opens one at base + 1 and fills it.
    const source = withoutADraft()
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: /v5 · Draft|Versions/ }))
    fireEvent.click(await screen.findByRole('button', { name: /^v3/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))

    expect(screen.queryByText(/Replace the draft/)).toBeNull()
    expect(await screen.findByRole('button', { name: 'Publish' })).toBeDefined()
  })
})

describe('restoring after the session has ended', () => {
  it('still asks, because a released draft is a draft there is something to lose', async () => {
    // `releaseDraft` keeps the draft for whoever picks it up next, and
    // `openDraft` is create-OR-RESUME — so this replaces exactly the work the
    // release preserved. The claim says who holds the edit, not whether there
    // is one.
    const source = serveVersion()
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))
    await waitFor(() => expect(source.released).toBe(1))

    fireEvent.click(await screen.findByRole('button', { name: 'Versions' }))
    fireEvent.click(await screen.findByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))

    expect(await screen.findByText('Replace the draft with version 4?')).toBeDefined()
  })
})

describe('a restore the Host refused', () => {
  /** Serves the preview, then refuses the load the restore makes. */
  const refusingTheSecondLoad = () => {
    let loads = 0
    return host(VALID, {
      async loadVersion(): Promise<string> {
        loads += 1
        if (loads > 1) throw new Error('That version could not be read.')
        return EARLIER
      },
    })
  }

  it('says so, rather than answering the press with silence', async () => {
    mount(refusingTheSecondLoad())
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Replace draft' }))

    // The control the restore was pressed from goes with the preview cluster,
    // so the message is anchored to the version button instead of nowhere.
    expect(await screen.findByText('That version could not be read.')).toBeDefined()
  })

  it('leaves the reader where they were, on the version they asked to restore', async () => {
    mount(refusingTheSecondLoad())
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Replace draft' }))

    await screen.findByText('That version could not be read.')
    // The load failed before the preview was cleared, so nothing moved: the
    // version is still on screen and Restore can be pressed again.
    expect(screen.getByText('Overnight triage')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Restore this version' })).toBeDefined()
  })
})

describe('one decision at a time, on the preview cluster too', () => {
  it('takes Restore and Back down while a restore is waiting on the Host', async () => {
    let release: (() => void) | undefined
    let loads = 0
    const source = host(VALID, {
      async loadVersion(): Promise<string> {
        loads += 1
        if (loads > 1)
          await new Promise<void>((go) => {
            release = go
          })
        return EARLIER
      },
    })
    mount(source)
    await openVersions()
    fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Restore this version' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Replace draft' }))

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Restore this version' })).toHaveProperty(
        'disabled',
        true,
      ),
    )
    expect(screen.getByRole('button', { name: 'Back to the draft' })).toHaveProperty(
      'disabled',
      true,
    )

    release?.()
    expect(await screen.findByRole('button', { name: 'Publish' })).toBeDefined()
  })
})

describe('autosave stopping while a version is on screen', () => {
  it('says so, because a halt is a failure to act on rather than a decision', async () => {
    // Autosave keeps running against the Draft through a preview, so a refused
    // renewal halts it — and a notice drawn inside the cluster the preview
    // replaces would leave the work quietly unsaved.
    vi.useFakeTimers()
    try {
      const soon: Lease = { token, expiresAt: new Date(Date.now() + 2000).toISOString() }
      const source = host(VALID, {
        async openDraft(): Promise<DraftSession> {
          return { token, lease: soon, yaml: VALID, resumed: false }
        },
        async renewLease(): Promise<Lease> {
          throw new Error('Your lease on this workflow expired.')
        },
        async loadVersion() {
          return EARLIER
        },
      })
      mount(source)
      await vi.advanceTimersByTimeAsync(0)

      fireEvent.click(screen.getByRole('button', { name: /v5 · Draft/ }))
      await vi.advanceTimersByTimeAsync(0)
      fireEvent.click(screen.getByRole('button', { name: /^v4/ }))
      await vi.advanceTimersByTimeAsync(0)
      expect(screen.getByRole('button', { name: 'Restore this version' })).toBeDefined()

      // Renewal is scheduled at the halfway mark of a two-second lease.
      await vi.advanceTimersByTimeAsync(1200)
      expect(screen.getByRole('button', { name: /Saving stopped/ })).toBeDefined()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('what became of the draft', () => {
  it('says a release kept it', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))

    await waitFor(() => expect(source.released).toBe(1))
    expect(await screen.findByText(/Your draft is kept/)).toBeDefined()
  })

  it('says a discard threw it away', async () => {
    const source = host(VALID)
    mount(source)
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Discard draft' }))

    await waitFor(() => expect(source.discarded).toBe(1))
    expect(await screen.findByText(/Your draft was discarded/)).toBeDefined()
  })

  it('tells the two apart, which is the whole point of saying either', async () => {
    const released = host(VALID)
    const { unmount } = mount(released)
    fireEvent.click(await screen.findByRole('button', { name: 'Release' }))
    const first = (await screen.findByText(/no longer editing/)).textContent
    unmount()

    const discarded = host(VALID)
    mount(discarded)
    fireEvent.click(await screen.findByRole('button', { name: 'Discard' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Discard draft' }))
    const second = (await screen.findByText(/no longer editing/)).textContent

    expect(first).not.toBe(second)
  })
})

describe('which screen is up', () => {
  it('draws no control when there is nothing above it to switch', async () => {
    mount(host())
    await screen.findByText('Morning inbox triage')

    // A live control that does nothing reads as a fault — the argument
    // `CanvasControls` makes about the ends of the zoom range. A bar mounted
    // bare has nowhere to send anybody.
    expect(screen.queryByRole('group', { name: 'View' })).toBeNull()
  })

  it('draws no control at all when the Host serves no run history', async () => {
    mount(host(), { onViewChange: () => {} })
    await screen.findByText('Morning inbox triage')

    /*
     * `ExecutionSource` says "omit entirely and the Runs view is hidden", and
     * **Runs** is the only thing this control can switch to — so without the
     * port the whole control goes, not just a segment. One segment left alone is
     * a control whose every press does nothing.
     *
     * **Text Mode** is not among the segments either way: this asks which
     * document is on screen, and how it is drawn is the column's own question.
     */
    expect(screen.queryByRole('group', { name: 'View' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'YAML' })).toBeNull()
  })

  it('offers Runs once the port is there', async () => {
    mount(host(), { onViewChange: () => {}, executions: RUNS })
    await screen.findByText('Morning inbox triage')

    expect(screen.getByRole('button', { name: 'Runs' })).toBeDefined()
  })

  it('says which one is up, and reports a press rather than acting on it', async () => {
    const asked: BarView[] = []
    mount(host(), { onViewChange: (next) => asked.push(next), view: 'build', executions: RUNS })
    await screen.findByText('Morning inbox triage')

    // Pressed rather than selected: there is no tabpanel here, and what changes
    // is which document every region under the bar is reading.
    expect(screen.getByRole('button', { name: 'Build' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: 'Runs' }).getAttribute('aria-pressed')).toBe('false')

    fireEvent.click(screen.getByRole('button', { name: 'Runs' }))
    expect(asked).toEqual(['runs'])
  })
})

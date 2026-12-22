import type { Manifest } from '@hatua/schema'
import type {
  ConnectionDescriber,
  ConnectionSource,
  Cursor,
  DraftSession,
  EditToken,
  Lease,
  ManifestSource,
  PublishedVersion,
  VersionSummary,
  WorkflowStore,
} from '@hatua/services'
import type { Meta, StoryObj } from '@storybook/react-vite'
import { Workflow } from './Workflow'

/**
 * Every state the Workflow tab has, against a fake WorkflowStore and a fake
 * ManifestSource.
 *
 * All of them are real. This is the first region other than validation to read
 * two stores, and a Host that supplies one and not the other is a case the
 * ports explicitly allow — every field on `HostPorts` is optional — so the
 * story that wires a workflow and no catalogue is the one worth looking at
 * hardest: the Triggers a document declares are still listed and still
 * editable, and the type picker offers the core Triggers.
 *
 * The ports are set through `parameters.ports` and `parameters.workflowId`,
 * which the preview decorator hands to <HatuaProvider>. The region takes no
 * document prop in any of these stories, because it takes none anywhere.
 */

const FULL = `# The overnight triage. Comments here survive every edit.
id: wf_morning
name: "Morning inbox triage"
version: 4
status: draft

connections:
  # Established outside Hatua; this file holds the handle and nothing else.
  - id: ops_mailbox
    ref: ref_ops

triggers:
  - id: t1
    use: component.schedule.cron@1
    name: "Every morning"
    with:
      at: "0 6 * * 1-5"
      zone: utc
  - id: t2
    use: component.email.received@1
    name: "When mail arrives"
    with:
      folder: INBOX

vars:
  # Where the digest goes.
  - key: digest_to
    t: text
    value: "ops@example.com"
  - key: subject_prefix
    t: text
    value: "[triage]"
  - key: threshold
    t: number
    value: 10
  - key: greeting
    t: text
    value: "Morning, {{ triggers.t1.owner }}"

steps:
  - id: s1
    use: component.email.fetch@1
`

/**
 * A workflow with a Block in it, so the same three sections can be looked at on
 * both Boards. `hollow` declares nothing and keeps nothing, which is the state a
 * Block is in the moment it is created.
 */
const WITH_BLOCKS = `id: wf_morning
name: "Morning inbox triage"
version: 4
status: draft

triggers:
  - id: t1
    use: component.schedule.cron@1
    name: "Every morning"

vars:
  - key: digest_to
    t: text
    value: "ops@example.com"

steps:
  - id: s1
    use: block.archive_entry
    with:
      thread: "{{ triggers.t1.subject }}"

blocks:
  - id: archive_entry
    name: "Archive an entry"
    params:
      - { k: thread, label: "Thread", t: text }
      - { k: urgent, label: "Urgent", t: boolean }
    outputs:
      - { k: url, label: "Where it went", t: text }
    vars:
      - key: attempts
        t: number
        value: 0
    steps: []
  - id: hollow
    name: "Nothing declared yet"
    steps: []
  - id: busy
    name: "Reconcile an invoice"
    params:
      - { k: invoice_id, label: "Invoice", t: text }
      - { k: raised_at, label: "Raised on", t: datetime }
      - { k: amount, label: "Amount", t: number }
      - { k: line_items, label: "Line items", t: list }
      - { k: dry_run, label: "Dry run only", t: boolean }
    outputs:
      - { k: matched, label: "Matched", t: boolean }
      - { k: note, label: "What happened", t: text }
    vars:
      - key: attempts
        t: number
        value: 0
      - key: last_error
        t: text
        value: ""
    steps: []
`

const BARE = `id: wf_new
name: "Untitled workflow"
version: 1
status: draft
steps: []
`

const HALF_WRITTEN = 'name: half written\nsteps:\n  - use: component.email.send@1\n'

const CATALOGUE: Manifest[] = [
  {
    kind: 'trigger',
    use: 'component.schedule.cron@1',
    name: 'On a schedule',
    blurb: 'Starts the workflow at a time you choose.',
    fields: [
      { k: 'at', label: 'Runs at', kind: 'mono', req: true, hint: 'A cron expression.' },
      { k: 'catch_up', label: 'Catch up on missed runs', kind: 'bool' },
      {
        k: 'zone',
        label: 'Time zone',
        kind: 'enum',
        options: [
          { value: 'utc', label: 'UTC' },
          { value: 'local', label: 'The workflow owner’s' },
        ],
      },
    ],
    outputs: [],
  },
  {
    kind: 'trigger',
    use: 'component.email.received@1',
    name: 'When mail arrives',
    blurb: 'Starts the workflow when a message arrives.',
    fields: [
      { k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email', req: true },
      { k: 'folder', label: 'Folder', kind: 'text', ph: 'INBOX' },
      { k: 'from', label: 'Only from', kind: 'mono' },
      { k: 'notes', label: 'Notes', kind: 'textarea', hint: 'Anything worth remembering.' },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'component.email.fetch@1',
    name: 'Fetch mail',
    fields: [],
    outputs: [],
  },
]

const token = 'tok_story' as EditToken
const lease: Lease = { token, expiresAt: '2099-01-01T00:00:00.000Z' }

/**
 * A Host, in as few lines as the port allows. Everything below the seam is
 * faked; the seam itself is exactly what a real Host implements.
 */
const serving = (yaml: string, overrides: Partial<WorkflowStore> = {}): WorkflowStore => ({
  async openDraft(): Promise<DraftSession> {
    return { token, lease, yaml, resumed: false }
  },
  async saveDraft() {},
  async renewLease(): Promise<Lease> {
    return lease
  },
  async publish(): Promise<PublishedVersion> {
    return { version: 5, publishedAt: '2026-01-01T00:00:00.000Z' }
  },
  async releaseDraft() {},
  async discardDraft() {},
  async listVersions(): Promise<Cursor<VersionSummary>> {
    return { items: [] }
  },
  async loadVersion() {
    return yaml
  },
  ...overrides,
})

const catalogue = (manifests: Manifest[]): ManifestSource => ({
  loadManifests: async () => manifests,
})

/**
 * The Host's established Connections. Two ports, because they answer different
 * questions: `listConnections` says what exists, `describe` says what to call
 * it — and a Workflow Definition caches neither, so a renamed Connection can
 * never go stale in the file.
 */
const ESTABLISHED = [
  { ref: 'ref_ops', type: 'email', label: 'Ops mailbox' },
  { ref: 'ref_support', type: 'email', label: 'Support inbox' },
  { ref: 'ref_haiku', type: 'llm', label: 'Claude Code · Haiku 4.5' },
]

const connectionPorts = (
  available = ESTABLISHED,
): { connections: ConnectionSource; describeConnection: ConnectionDescriber } => ({
  connections: {
    async listConnections() {
      return { items: available.map(({ ref, type }) => ({ ref, type })) }
    },
  },
  describeConnection: {
    async describe(ref) {
      const found = available.find((connection) => connection.ref === ref)
      if (!found) throw new Error(`no such connection "${ref}"`)
      return { type: found.type, label: found.label, status: 'ready', details: {} }
    },
  },
})

/**
 * Set per story rather than once on `meta`: Storybook merges parameters, so a
 * story cannot un-set an inherited one — the unconfigured story that tried
 * would silently inherit a workflow and show the fields instead.
 */
const wired = (
  store: WorkflowStore,
  manifests: Manifest[] | null = CATALOGUE,
  connections: ReturnType<typeof connectionPorts> | null = connectionPorts(),
) => ({
  ports: {
    workflows: store,
    ...(manifests ? { manifests: catalogue(manifests) } : {}),
    ...(connections ?? {}),
  },
  workflowId: 'wf',
})

const meta = {
  title: 'Layouts/Workflow',
  component: Workflow,
  decorators: [
    (Story) => (
      <div
        style={{ blockSize: 620, inlineSize: 304, border: '1px solid var(--hatua-border-subtle)' }}
      >
        <Story />
      </div>
    ),
  ],
} satisfies Meta<typeof Workflow>

export default meta
type Story = StoryObj<typeof meta>

/** Two Triggers, four variables, and the identity fields above both. */
export const Populated: Story = { parameters: wired(serving(FULL)) }

/**
 * A workflow nobody has filled in. Nothing starts it and it keeps nothing —
 * neither is a fault, and neither may read as one.
 */
export const Bare: Story = { parameters: wired(serving(BARE)) }

/**
 * A Host that wired storage and no catalogue. Every Trigger the document
 * declares is still here, because the document is what declares them; one whose
 * type only the Host could declare is reported as unknown, and the types to add
 * are the core ones.
 */
export const NoCatalogue: Story = { parameters: wired(serving(FULL), null) }

/** A catalogue with no Trigger in it, which offers the core Triggers alone. */
export const CoreTriggersOnly: Story = {
  parameters: wired(serving(FULL), [CATALOGUE[2] as Manifest]),
}

/**
 * A Trigger whose type nothing declares — a hand-edited verb, or a Host that
 * stopped serving one. The row stays: hiding it would leave nobody able to
 * remove the thing that is blocking Publish.
 */
export const UndeclaredTrigger: Story = {
  parameters: wired(serving(FULL), [CATALOGUE[1] as Manifest, CATALOGUE[2] as Manifest]),
}

/**
 * Parsed, held, and not a Workflow Definition. `toJSON()` throws here, so there
 * are no fields to draw — and the document is still open, still editable and
 * about to be fixed in Text Mode. See ADR-0001.
 */
export const NotAWorkflowYet: Story = { parameters: wired(serving(HALF_WRITTEN)) }

/** Never resolves, so the state stays on screen to be looked at. */
export const Opening: Story = {
  parameters: wired(serving(FULL, { openDraft: () => new Promise<DraftSession>(() => {}) })),
}

export const Failed: Story = {
  parameters: wired(
    serving(FULL, {
      openDraft: async () => {
        throw new Error('Another session holds the draft.')
      },
    }),
  ),
}

/**
 * A Host that says no to every write. Rename the workflow and watch what
 * happens: ADR-0005 has autosave halt and the in-memory document kept — not
 * retried, not discarded — so the panel announces it and every field stays
 * exactly as the edit left it.
 */
export const SavingHalted: Story = {
  parameters: wired(
    serving(FULL, {
      saveDraft: async () => {
        throw new Error('Your lease expired.')
      },
    }),
  ),
}

/**
 * A Host that established no Connections, or wired no `ConnectionSource` at
 * all. The `conn` field says so rather than offering an empty picker — Hatua
 * establishes none itself, and never will: it has no server, so it can hold no
 * client secret and receive no redirect (ADR-0007).
 */
export const NoConnections: Story = { parameters: wired(serving(FULL), CATALOGUE, null) }

/**
 * The list without the describer. A ref is a poor label and a better one than
 * an empty picker — an editor-only Host may implement just `listConnections`,
 * and the run viewer implements just the describer.
 */
export const UndescribedConnections: Story = {
  parameters: {
    ports: {
      workflows: serving(FULL),
      manifests: catalogue(CATALOGUE),
      connections: connectionPorts().connections,
    },
    workflowId: 'wf',
  },
}

/** No WorkflowStore at all — a wiring mistake, told apart from an empty workflow. */
export const Unconfigured: Story = {}

/**
 * A Block's Board: the same three sections, addressed at the Block.
 *
 * Identity is the Block's name and slug, the middle section is its **Contract**
 * rather than the Triggers — a Board's root IS its contract (CONTEXT.md) — and
 * the variables are the Block's own, rebuilt on every invocation and invisible
 * outside it.
 */
export const OnABlockBoard: Story = {
  args: { board: 'archive_entry' },
  parameters: wired(serving(WITH_BLOCKS)),
}

/**
 * A Block that takes nothing and publishes nothing. Neither is a fault and
 * neither may read as one, the same line the bare workflow above draws.
 */
export const BlockWithNothingDeclared: Story = {
  args: { board: 'hollow' },
  parameters: wired(serving(WITH_BLOCKS)),
}

/**
 * A Board naming a Block the document does not declare — what a Block removed
 * in Text Mode leaves a caller holding. "The root Board" and "a Board that is
 * not there" are different screens, so this is not the root's.
 */
export const BoardThatIsNotThere: Story = {
  args: { board: 'deleted' },
  parameters: wired(serving(WITH_BLOCKS)),
}

/**
 * A contract with enough in it to be worth folding.
 *
 * Five parameters, two outputs and two variables is a page of boxes with every
 * row open, which is what every row folding is for: folded, each is one line
 * carrying its name, its key and its type, and the whole Block reads without
 * scrolling. Open by default all the same — folding is a user managing clutter,
 * not a state a tab should open in.
 */
export const ABlockWithPlentyDeclared: Story = {
  args: { board: 'busy' },
  parameters: wired(serving(WITH_BLOCKS)),
}

const CORE_TRIGGERS = `id: wf_morning
name: "Morning inbox triage"
version: 4
status: draft

triggers:
  - id: t1
    use: core.manual@1
    name: "Run by hand"
    with:
      inputs:
        - { k: order_id, label: "Order number", t: text }
        - { k: notify, label: "Notify the customer", t: boolean }
  - id: t2
    use: core.schedule@1
    name: "Every weekday morning"
    with:
      cron: "0 9 * * 1-5"
      timezone: Europe/Lisbon

steps: []
`

/** A manual Trigger's inputs and a schedule's cron and time zone, each with its own editor. */
export const CoreTriggerEditors: Story = { parameters: wired(serving(CORE_TRIGGERS)) }

/** A hand-written Trigger whose values the checker refuses, each reported where it is. */
export const CoreTriggersUnfinished: Story = {
  parameters: wired(
    serving(
      CORE_TRIGGERS.replace('k: notify, ', '')
        .replace('0 9 * * 1-5', 'weekdays')
        .replace('Europe/Lisbon', 'Lisbon'),
    ),
  ),
}

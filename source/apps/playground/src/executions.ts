import type { Cursor, ExecutionSource, ExecutionSummary, WorkflowStore } from '@hatua/react'
import type { Step, WorkflowDefinition, WorkflowExecution } from '@hatua/schema'
import { parse } from 'yaml'

/**
 * A Host's run history, faked well enough to be worth looking at.
 *
 * ## Why the records are derived rather than written down
 *
 * A **Workflow Execution** references its definition by version, and the canvas
 * draws it against that version — so a fixture with hard-coded step ids marks
 * nothing the moment anybody edits the seed, adds a Step, or renames one. Every
 * card comes back unmarked and the view looks broken when it is working
 * perfectly.
 *
 * So this reads the version through the same `WorkflowStore` the designer reads,
 * walks the Steps it actually holds, and mints a record per Step: the root Steps,
 * the Steps of a Fork's first branch, and a loop's Steps once per pass. Edit the
 * workflow, publish, run it again here, and the marks follow.
 *
 * ## What each run is for
 *
 * The list is small and each row is a different thing to look at: one that
 * failed part-way, one still running, and two that succeeded. A history where
 * every run looks the same shows none of what the view is for — which is the
 * same argument the workflow and catalogue switchers on `/host.html` make.
 */

/** How a run went, which decides what its records say. */
type Shape = 'succeeded' | 'failed' | 'running'

interface Plan {
  runId: string
  shape: Shape
  /** Minutes before now, so the list is stable within a session and reads as history. */
  agoMinutes: number
  durationMs?: number
}

/**
 * Deliberately more than one page. `VERSIONS_PER_PAGE`'s argument applies here
 * with more force: run history is the list `ports.ts` names when it says every
 * unbounded list is paged, and a fixture that fits in one page never exercises
 * the cursor a real Host would need.
 */
const PER_PAGE = 3

const PLANS: Plan[] = [
  { runId: 'run_8f215', shape: 'failed', agoMinutes: 12, durationMs: 1470 },
  { runId: 'run_7c9d0', shape: 'running', agoMinutes: 3 },
  { runId: 'run_6b4e1', shape: 'succeeded', agoMinutes: 74, durationMs: 920 },
  { runId: 'run_5a1c7', shape: 'succeeded', agoMinutes: 1_450, durationMs: 74_000 },
  { runId: 'run_4d8b3', shape: 'succeeded', agoMinutes: 2_890, durationMs: 1_130 },
]

/** Fixed at module load, so a run does not creep down the list while it is open. */
const STARTED = Date.now()

const startedAt = (plan: Plan) => new Date(STARTED - plan.agoMinutes * 60_000).toISOString()

/**
 * A number that is the same every time for the same inputs.
 *
 * Durations and token counts have to look plausible and must not change between
 * two reads of one run — a pane that renders different numbers each time it is
 * opened is a fixture teaching the reader to distrust the screen.
 */
const jitter = (seed: string, low: number, high: number): number => {
  let hash = 0x811c9dc5
  for (let i = 0; i < seed.length; i++) {
    hash ^= seed.charCodeAt(i)
    hash = Math.imul(hash, 0x01000193)
  }
  return low + ((hash >>> 0) % (high - low + 1))
}

/** The verbs whose manifests declare metadata in this playground's catalogue. */
const AGENT = 'component.agent.act@1'

const MAILBOX_ERROR = { message: 'The mailbox refused the message.', code: 'UPSTREAM_REJECTED' }

/** A failed run with no Step to blame stopped before the first one began. */
const NO_STEPS_ERROR = { message: 'The run stopped before any step started.', code: 'NO_STEPS' }

const isLoop = (step: Step) => step.use === 'core.for_each@1' || step.use === 'core.repeat@1'

/**
 * One Step's record, and its children's when it loops.
 *
 * The failing run fails on the LAST Step that has a record, and everything after
 * it is `skipped` — which is what a runner does, and what makes the map worth
 * reading: a run where the failure is invisible in the shape of the marks is a
 * run the canvas adds nothing to.
 */
function recordFor(
  step: Step,
  shape: Shape,
  failingId: string | null,
  reached: boolean,
  depth = 0,
): WorkflowExecution['steps'][number] {
  const failed = reached && step.id === failingId
  const status = !reached
    ? 'skipped'
    : failed
      ? 'failed'
      : shape === 'running'
        ? 'running'
        : 'succeeded'

  const record: Record<string, unknown> = { id: step.id, status }

  if (status !== 'skipped' && status !== 'running') {
    record.duration_ms = jitter(step.id, 40, 2400)
  }

  if (status !== 'skipped') {
    record.resolved_input = {
      // The Templates in `with:` with their References already replaced, which
      // is the one thing the definition itself cannot show.
      ...Object.fromEntries(
        Object.entries((step.with ?? {}) as Record<string, unknown>).map(([key, value]) => [
          key,
          typeof value === 'string' && value.includes('{{')
            ? `(resolved) ${value.replace(/\{\{|\}\}/g, '').trim()}`
            : value,
        ]),
      ),
    }
  }

  if (status === 'succeeded') {
    record.output = { ok: true, id: `${step.id}_${jitter(step.id, 1000, 9999)}` }
  }

  if (failed) {
    record.error = MAILBOX_ERROR
  }

  // Only where the catalogue declares metadata keys, because the pane renders
  // the values against the manifest's labels and units and has nothing to call
  // a key nobody declared.
  if (step.use === AGENT && status !== 'skipped') {
    record.metadata = {
      tokens: jitter(`${step.id}t`, 300, 2400),
      model: jitter(step.id, 0, 1) === 0 ? 'claude-haiku-4-5' : 'claude-sonnet-5',
    }
  }

  if (isLoop(step) && status !== 'skipped') {
    /*
     * A skipped loop never ran, so it has no passes. A loop's children get one record per pass, which is the whole reason
     * `iterations` exists: a flat `stepId -> status` list cannot say "succeeded
     * three times and failed once". Three passes, with the last one carrying the
     * failure on a failed run, so the card shows the count beside the worst.
     *
     * Only the outermost loops expand to three passes. Each pass rebuilds every
     * child, so expanding at every depth makes N nested loops yield 3^N records
     * and a deeply nested document would freeze the tab that builds them; one
     * pass below the top keeps the count linear in the nesting.
     */
    const passes = depth === 0 ? 3 : 1
    record.iterations = Array.from({ length: passes }, (_, index) => {
      const lastPass = index === passes - 1
      // A pass's outcome comes from the loop's own status: the run-wide shape says
      // nothing about a loop that finished before the failing or in-flight Step.
      const passFailed = status === 'failed' && lastPass
      const passStatus = passFailed
        ? 'failed'
        : status === 'running' && lastPass
          ? 'running'
          : 'succeeded'
      const children = step.steps ?? []
      const passRecords: WorkflowExecution['steps'] = []
      for (const child of children) {
        recordsInto(
          passRecords,
          child,
          passStatus,
          passFailed && child === children[children.length - 1] ? child.id : null,
          true,
          depth + 1,
        )
      }
      return {
        index,
        status: passStatus,
        duration_ms: jitter(`${step.id}${index}`, 60, 900),
        steps: passRecords,
      }
    })
  }

  return record as WorkflowExecution['steps'][number]
}

/** The Steps a reached Fork takes: its first branch, reported in the Fork's own frame. */
const takenSteps = (step: Step): Step[] =>
  step.use === 'core.fork@1' ? (step.branches?.[0]?.steps ?? []) : []

/**
 * Pushes a Step's record, then the records of the Steps its Fork takes, all into
 * the enclosing frame; a loop's body records live inside its `iterations`, never
 * in `out`. A failing Fork hands its failure to its last taken Step, so the Fork
 * and that Step fail together and the Steps before it succeed.
 */
function recordsInto(
  out: WorkflowExecution['steps'],
  step: Step,
  shape: Shape,
  failingId: string | null,
  reached: boolean,
  depth = 0,
): void {
  out.push(recordFor(step, shape, failingId, reached, depth))
  const taken = takenSteps(step)
  const forkFailed = reached && step.id === failingId
  const innerFailingId = forkFailed ? (taken[taken.length - 1]?.id ?? null) : failingId
  for (const inner of taken) recordsInto(out, inner, shape, innerFailingId, reached, depth)
}

/** Pushes a Step the run has not got to, and the taken Steps behind it. */
function pendingInto(out: WorkflowExecution['steps'], step: Step): void {
  out.push({ id: step.id, status: 'pending' } as WorkflowExecution['steps'][number])
  for (const inner of takenSteps(step)) pendingInto(out, inner)
}

/** The Steps on the root Board, flat — the level an execution reports at. */
const rootSteps = (definition: WorkflowDefinition): Step[] => definition.steps ?? []

function build(plan: Plan, version: number, definition: WorkflowDefinition): WorkflowExecution {
  const steps = rootSteps(definition)

  /*
   * Which Step a failed run failed on: the second, or the last when the workflow
   * is shorter than that. Not the first, because a run that fails immediately
   * leaves every card `skipped` and the map has nothing to say.
   */
  const failingId =
    plan.shape === 'failed' ? (steps[1]?.id ?? steps[steps.length - 1]?.id ?? null) : null

  /*
   * A run still going has reached part-way and no further, which is what makes
   * `pending` a status worth having: the Steps after the one in flight have not
   * been skipped, they have not happened yet. Every Step before the frontier has
   * finished, the one at it is in flight, and the clamp keeps a one-Step workflow
   * running.
   */
  const frontier = Math.min(Math.max(1, Math.floor(steps.length / 2)), steps.length - 1)

  const records: WorkflowExecution['steps'] = []
  for (const [index, step] of steps.entries()) {
    if (plan.shape === 'running') {
      if (index > frontier) pendingInto(records, step)
      else if (index < frontier) recordsInto(records, step, 'succeeded', null, true)
      else recordsInto(records, step, 'running', null, true)
      continue
    }
    const reached = failingId === null || index <= steps.findIndex((one) => one.id === failingId)
    recordsInto(records, step, plan.shape, failingId, reached)
  }

  const started = startedAt(plan)

  return {
    run_id: plan.runId,
    status: plan.shape,
    workflow: { id: definition.id, version },
    trigger: {
      id: definition.triggers?.[0]?.id ?? 'overnight',
      payload: { received_at: started, from: 'accounts@example.com', attachments: 3 },
    },
    started_at: started,
    ...(plan.durationMs === undefined ? {} : { duration_ms: plan.durationMs }),
    ...(plan.shape === 'failed'
      ? { error: failingId === null ? NO_STEPS_ERROR : MAILBOX_ERROR }
      : {}),
    steps: records,
    log: [
      { at: started, message: 'Run started' },
      ...records
        .filter((record) => record.status !== 'pending')
        .map((record) => ({
          at: started,
          step: record.id,
          channel: record.status === 'failed' ? 'error' : 'runner',
          message:
            record.status === 'failed'
              ? MAILBOX_ERROR.message
              : `Step ${record.id} ${record.status}`,
        })),
      ...(plan.shape === 'running' ? [] : [{ at: started, message: `Run ${plan.shape}` }]),
    ],
  } as WorkflowExecution
}

/**
 * Reads the definition through the Host's own storage, which is what makes the
 * marks land on the Steps that are actually there.
 *
 * The live **Published Version** when there is one, and the **Draft**'s number
 * otherwise: a playground that has never published still has a document, and a
 * run history that refused to answer until somebody pressed Publish would hide
 * the whole view behind a step nobody would think to take.
 */
export function createLocalExecutionSource(
  workflows: WorkflowStore,
  options: { delayMs?: number; failLoad?: boolean } = {},
): ExecutionSource {
  const wait = () =>
    options.delayMs ? new Promise<void>((done) => setTimeout(done, options.delayMs)) : undefined

  const versionToDrawAgainst = async (workflowId: string): Promise<number> => {
    const page = await workflows.listVersions(workflowId)
    const published = page.items.find((one) => one.status === 'published')
    // Newest first, so the first row is the fallback when nothing is published.
    return published?.version ?? page.items[0]?.version ?? 1
  }

  return {
    async listExecutions(workflowId, cursor): Promise<Cursor<ExecutionSummary>> {
      await wait()
      const version = await versionToDrawAgainst(workflowId)
      // Held so the row and the record cannot disagree about which version a run
      // ran against — the reader would see a map of one and a caption of the
      // other.
      lastVersion.set(workflowId, version)

      const from = cursor ? Number(cursor) : 0
      if (!Number.isInteger(from) || from < 0 || from >= PLANS.length) {
        throw new Error('That page of runs is no longer there. Try again.')
      }
      const slice = PLANS.slice(from, from + PER_PAGE)
      const next = from + PER_PAGE

      return {
        items: slice.map((plan) => ({
          runId: plan.runId,
          status: plan.shape,
          startedAt: startedAt(plan),
          ...(plan.durationMs === undefined ? {} : { durationMs: plan.durationMs }),
        })),
        ...(next < PLANS.length ? { next: String(next) } : {}),
        total: PLANS.length,
      }
    },

    async loadExecution(runId): Promise<WorkflowExecution> {
      await wait()
      if (options.failLoad) {
        throw new Error('That run is no longer available.')
      }
      const plan = PLANS.find((one) => one.runId === runId)
      if (!plan) throw new Error('No such run.')

      const workflowId = [...lastVersion.keys()][0] ?? 'wf_morning'
      const version = lastVersion.get(workflowId) ?? (await versionToDrawAgainst(workflowId))
      const yaml = await workflows.loadVersion(workflowId, version)
      const definition = parse(yaml) as WorkflowDefinition

      return build(plan, version, definition)
    },
  }
}

/**
 * Which version each workflow's runs are drawn against, remembered from the
 * list.
 *
 * `loadExecution` takes a run id and nothing else — the port's shape, because a
 * run id is globally unique to a Host — so this is where a fake gets back to the
 * workflow it belongs to.
 */
const lastVersion = new Map<string, number>()

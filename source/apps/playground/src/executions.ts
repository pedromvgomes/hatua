import { alwaysEnds, RUN_TERMINATORS } from '@hatua/model'
import type { Cursor, ExecutionSource, ExecutionSummary, WorkflowStore } from '@hatua/react'
import type { Step, WorkflowDefinition, WorkflowExecution } from '@hatua/schema'
import { workflowDefinition } from '@hatua/schema'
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
 * failed part-way, one still running, one parked at the workflow's first root
 * `core.wait` or `core.signal` Step, and two that succeeded. A workflow with no
 * such Step is offered no parked run, because a runner parks a run only on a
 * Step that waits. A history where
 * every run looks the same shows none of what the view is for — which is the
 * same argument the workflow and catalogue switchers on `/host.html` make.
 */

/** How a run went, which decides what its records say. */
type Shape = 'succeeded' | 'failed' | 'running' | 'waiting'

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
  { runId: 'run_7e2a9', shape: 'waiting', agoMinutes: 30 },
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

const isWaiting = (step: Step) => step.use === 'core.wait@1' || step.use === 'core.signal@1'

const isLoop = (step: Step) => step.use === 'core.for_each@1' || step.use === 'core.repeat@1'

/**
 * The Templates in `with:` with their References already replaced, which is the
 * one thing the definition itself cannot show.
 */
const resolvedInput = (step: Step): Record<string, unknown> =>
  Object.fromEntries(
    Object.entries((step.with ?? {}) as Record<string, unknown>).map(([key, value]) => [
      key,
      typeof value === 'string' && value.includes('{{')
        ? `(resolved) ${value.replace(/\{\{|\}\}/g, '').trim()}`
        : value,
    ]),
  )

/**
 * Pushes one child's records within a pass. A child after the one that ends the
 * run never happens: pending while the pass is live, skipped once it has
 * finished. A body stops at its first unhandled failure, so a failed pass fails
 * on one child: the last reachable, with every child before it succeeded.
 */
function childInto(
  out: WorkflowExecution['steps'],
  child: Step,
  position: number,
  reachable: number,
  passShape: Shape,
  passFailed: boolean,
  depth: number,
): void {
  if (position >= reachable) {
    if (passShape === 'running' || passShape === 'waiting') pendingInto(out, child)
    else recordsInto(out, child, passShape, null, false, depth)
    return
  }
  if (!passFailed) recordsInto(out, child, passShape, null, true, depth)
  else if (position === reachable - 1) recordsInto(out, child, 'failed', child.id, true, depth)
  else recordsInto(out, child, 'succeeded', null, true, depth)
}

/**
 * A loop's children get one record per pass, which is the whole reason
 * `iterations` exists: a flat `stepId -> status` list cannot say "succeeded
 * three times and failed once". Three passes, with the last one carrying the
 * failure on a failed run, so the card shows the count beside the worst. Each
 * pass is driven by the loop's own status: a loop that succeeded in a failed run
 * has no failed pass.
 *
 * Only the outermost loop gets three passes; a nested one gets one, so the
 * records grow linearly with nesting depth rather than as 3^depth. A body that
 * always ends the run is passed through once: a second pass never starts. A
 * `core.for_each` that succeeded with a body that always fails ran over an empty
 * list, because a pass would have failed the run; it has no passes.
 */
function iterationsFor(step: Step, status: string, depth: number) {
  const children = step.steps ?? []
  const bodyEnds = alwaysEnds(children, RUN_TERMINATORS)
  const emptyList =
    status === 'succeeded' && step.use === 'core.for_each@1' && alwaysEnds(children, FAILS_RUN)
  const passes = emptyList ? 0 : bodyEnds || depth > 0 ? 1 : 3
  const end = children.findIndex((child) => alwaysEnds([child], RUN_TERMINATORS))
  const reachable = end < 0 ? children.length : end + 1
  return Array.from({ length: passes }, (_, index) => {
    const lastPass = index === passes - 1
    const passFailed = status === 'failed' && lastPass
    // Only the last pass is the active one: a pass before it has finished, so its
    // children are `succeeded` whatever the run is doing now.
    const passShape = (lastPass ? status : 'succeeded') as Shape
    const passRecords: WorkflowExecution['steps'] = []
    for (const [position, child] of children.entries()) {
      childInto(passRecords, child, position, reachable, passShape, passFailed, depth + 1)
    }
    return {
      index,
      status: passFailed ? 'failed' : passShape,
      duration_ms: jitter(`${step.id}${index}`, 60, 900),
      steps: passRecords,
    }
  })
}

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
      : shape === 'running' || shape === 'waiting'
        ? shape
        : 'succeeded'

  const record: Record<string, unknown> = { id: step.id, status }

  if (status !== 'skipped' && status !== 'running' && status !== 'waiting') {
    record.duration_ms = jitter(step.id, 40, 2400)
  }

  if (status !== 'skipped') {
    record.resolved_input = resolvedInput(step)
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
    record.iterations = iterationsFor(step, status, depth)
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

/**
 * The root Steps a run can reach: up to and including the first one that always
 * ends the run, by the same rule the model uses to report a Step after an end.
 */
const reachableSteps = (definition: WorkflowDefinition): Step[] => {
  const steps = rootSteps(definition)
  const end = steps.findIndex((step) => alwaysEnds([step], RUN_TERMINATORS))
  return end < 0 ? steps : steps.slice(0, end + 1)
}

/** The root Step a parked run waits at, or -1 when the workflow has none before the run ends. */
const waitingIndex = (definition: WorkflowDefinition): number =>
  reachableSteps(definition).findIndex(isWaiting)

/** The verbs that end a run as failed rather than succeeded. */
const FAILS_RUN = new Set(['core.fail@1', 'core.stop@1'])

/**
 * Whether the run's reachable end is an uncaught `core.fail` or `core.stop`. The
 * check reads a fork's unconditional branches without their order, so a sequential
 * fork whose earlier branch ends the run successfully still counts a later branch
 * that fails, and the fixture then offers no succeeded run for that workflow.
 */
const failsRun = (definition: WorkflowDefinition): boolean => {
  const last = reachableSteps(definition).at(-1)
  return last !== undefined && alwaysEnds([last], FAILS_RUN)
}

/**
 * The runs this workflow can show: a parked run needs a Step to be parked at,
 * and a run that always ends in a failure never succeeds.
 */
const plansFor = (definition: WorkflowDefinition): Plan[] =>
  PLANS.filter(
    (plan) =>
      (plan.shape !== 'waiting' || waitingIndex(definition) >= 0) &&
      (plan.shape !== 'succeeded' || !failsRun(definition)),
  )

/** Reads a stored document as a definition; a document that is not one cannot be walked. */
const definitionOf = (yaml: string): WorkflowDefinition => {
  try {
    return workflowDefinition.parse(parse(yaml, { schema: 'core' }))
  } catch {
    throw new Error('This workflow cannot be read right now, so its runs cannot be shown.')
  }
}

function build(plan: Plan, version: number, definition: WorkflowDefinition): WorkflowExecution {
  const steps = rootSteps(definition)
  const reachable = reachableSteps(definition)

  /*
   * Which Step a failed run failed on: the second, or the last when the workflow
   * is shorter than that. Not the first, because a run that fails immediately
   * leaves every card `skipped` and the map has nothing to say.
   */
  const failingId =
    plan.shape === 'failed'
      ? (reachable[1]?.id ?? reachable[reachable.length - 1]?.id ?? null)
      : null

  /*
   * A run still going has reached part-way and no further, which is what makes
   * `pending` a status worth having: the Steps after the one in flight have not
   * been skipped, they have not happened yet. Every Step before the frontier has
   * finished and the one at it is in flight: a parked run's frontier is its
   * waiting Step, and a running run's is part-way, clamped so a one-Step
   * workflow is still running.
   */
  const inFlight = plan.shape === 'running' || plan.shape === 'waiting'
  const frontier =
    plan.shape === 'waiting'
      ? waitingIndex(definition)
      : Math.min(Math.max(1, Math.floor(reachable.length / 2)), reachable.length - 1)
  const failingIndex = steps.findIndex((one) => one.id === failingId)

  const records: WorkflowExecution['steps'] = []
  for (const [index, step] of steps.entries()) {
    // A Step after the one that ends the run never happens: pending while the
    // run is live, skipped once it has finished.
    if (index >= reachable.length) {
      if (inFlight) pendingInto(records, step)
      else recordsInto(records, step, plan.shape, null, false)
      continue
    }
    if (inFlight) {
      if (index > frontier) pendingInto(records, step)
      else if (index < frontier) recordsInto(records, step, 'succeeded', null, true)
      else recordsInto(records, step, plan.shape, null, true)
      continue
    }
    const reached = failingId === null || index <= failingIndex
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
      ...(inFlight ? [] : [{ at: started, message: `Run ${plan.shape}` }]),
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
      const plans = plansFor(definitionOf(await workflows.loadVersion(workflowId, version)))
      /*
       * A cursor carries the version and the run ids its list was drawn from. The
       * plans depend on the definition, which an edit to the Draft changes without
       * moving the version, so an index into a different list can skip rows; it is
       * refused before `lastVersion` moves, so rows already on screen keep
       * resolving against the version they were listed from.
       */
      const drawn = plans.map((plan) => plan.runId).join(',')
      const [cursorVersion, cursorFrom, cursorPlans, ...extra] = cursor
        ? cursor.split(':')
        : [String(version), '0', drawn]
      const from = Number(cursorFrom)
      if (
        Number(cursorVersion) !== version ||
        cursorPlans !== drawn ||
        extra.length > 0 ||
        !Number.isInteger(from) ||
        from < 0 ||
        from >= plans.length
      ) {
        throw new Error('That page of runs is no longer there. Try again.')
      }
      // Held so the row and the record cannot disagree about which version a run
      // ran against — the reader would see a map of one and a caption of the
      // other.
      lastVersion.set(workflowId, version)
      const slice = plans.slice(from, from + PER_PAGE)
      const next = from + PER_PAGE

      return {
        items: slice.map((plan) => ({
          runId: plan.runId,
          status: plan.shape,
          startedAt: startedAt(plan),
          ...(plan.durationMs === undefined ? {} : { durationMs: plan.durationMs }),
        })),
        ...(next < plans.length ? { next: `${version}:${next}:${drawn}` } : {}),
        total: plans.length,
      }
    },

    async loadExecution(runId): Promise<WorkflowExecution> {
      await wait()
      if (options.failLoad) {
        throw new Error('That run is no longer available.')
      }
      const workflowId = [...lastVersion.keys()][0] ?? 'wf_morning'
      const version = lastVersion.get(workflowId) ?? (await versionToDrawAgainst(workflowId))
      const yaml = await workflows.loadVersion(workflowId, version)
      const definition = definitionOf(yaml)
      const plan = plansFor(definition).find((one) => one.runId === runId)
      if (!plan) throw new Error('No such run.')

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

import { type StepExecution, workflowExecution } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { parse, stringify } from 'yaml'
import { createLocalExecutionSource } from './executions'
import { createMemoryWorkflowStore, SEED } from './workflow-store'

/**
 * The playground's run history, held to two things a fake can quietly stop
 * doing.
 *
 * **It has to satisfy the schema.** Nothing in the app validates a
 * `WorkflowExecution` — Hatua renders what the Host hands over — so a fixture
 * that drifts from the contract is a screen that renders wrongly with nothing
 * saying why. This is the only thing checking it.
 *
 * **It has to name Steps the document actually holds.** The records are derived
 * from the version rather than written down precisely so the marks survive an
 * edit to the seed; a fixture that stopped doing that would leave every card
 * unmarked, which looks exactly like a broken Runs view.
 */

type Doc = { id: string; use?: string; branches?: { steps?: Doc[] }[] }

/** Root Steps, each followed by the Steps its Fork takes (the first branch). */
const stepIds = (yaml: string): string[] => {
  const ids = (steps: Doc[]): string[] =>
    steps.flatMap((step) => [
      step.id,
      ...(step.use === 'core.fork@1' ? ids(step.branches?.[0]?.steps ?? []) : []),
    ])
  return ids((parse(yaml) as { steps?: Doc[] }).steps ?? [])
}

const LOOP_VERBS = new Set(['core.for_each@1', 'core.repeat@1'])

/** The ids of every Step in the document, at any depth, whose verb is a loop. */
const loopStepIds = (yaml: string): string[] => {
  const found: string[] = []
  const walk = (node: unknown) => {
    if (Array.isArray(node)) return node.forEach(walk)
    if (node === null || typeof node !== 'object') return
    const record = node as Record<string, unknown>
    if (typeof record.id === 'string' && LOOP_VERBS.has(String(record.use))) found.push(record.id)
    Object.values(record).forEach(walk)
  }
  walk(parse(yaml))
  return found
}

/** What every document here needs besides its Steps, for the schema to accept it. */
const DOCUMENT = { id: 'wf_morning', name: 'Morning', version: 1, status: 'draft' }

const source = () => createLocalExecutionSource(createMemoryWorkflowStore())

/** The list has to be read first: it is what says which version to draw against. */
const opened = async (index = 0) => {
  const runs = source()
  const page = await runs.listExecutions('wf_morning')
  const runId = page.items[index]?.runId
  if (!runId) throw new Error('The fixture served no runs.')
  return runs.loadExecution(runId)
}

describe('the fake run history', () => {
  it('serves records that satisfy the contract', async () => {
    const execution = await opened()

    const parsed = workflowExecution.safeParse(execution)
    expect(parsed.error?.issues).toBeUndefined()
    expect(parsed.success).toBe(true)
  })

  it('names the Steps the seed actually holds, so the map marks real cards', async () => {
    const execution = await opened()

    // Derived from the version rather than written down: hard-coded ids stop
    // matching the moment anybody edits the seed, and every card comes back
    // unmarked while the view is working perfectly.
    expect(execution.steps.map((one) => one.id)).toEqual(stepIds(SEED))
  })

  it('references a version rather than embedding a definition', async () => {
    const execution = await opened()

    expect(execution.workflow.version).toBeGreaterThan(0)
    expect('definition' in execution).toBe(false)
  })

  it('gives a loop one record per pass, which is what iterations is for', async () => {
    const execution = await opened(2)

    // `s4` is the seed's `core.for_each`. A flat `stepId -> status` list cannot
    // say "succeeded twice and failed once", and the card beside the map shows
    // the count because of it.
    const loop = execution.steps.find((one) => one.id === 's4')
    expect(loop?.iterations).toHaveLength(3)
    expect(loop?.iterations?.[0]?.steps?.[0]?.id).toBe('s5')
  })

  it('builds a record count linear in loop nesting, so a deep document does not stall', async () => {
    const leaf = { id: 'leaf', use: 'component.agent.act@1' }
    const nested = Array.from({ length: 15 }).reduceRight<unknown>(
      (inner, _, index) => ({ id: `loop${index}`, use: 'core.repeat@1', steps: [inner] }),
      leaf,
    )
    const definition = { ...DOCUMENT, steps: [nested] }
    const runs = createLocalExecutionSource(createMemoryWorkflowStore(stringify(definition)))
    const page = await runs.listExecutions('wf_morning')
    const succeeded = page.items.find((one) => one.status === 'succeeded')
    if (!succeeded) throw new Error('The fixture served no succeeded run.')

    const execution = await runs.loadExecution(succeeded.runId)

    let count = 0
    const visit = (records: readonly StepExecution[]) => {
      for (const record of records) {
        count++
        for (const pass of record.iterations ?? []) visit(pass.steps ?? [])
      }
    }
    visit(execution.steps)
    expect(count).toBeGreaterThan(15)
    expect(count).toBeLessThan(100)

    const root = execution.steps[0]
    expect(root?.id).toBe('loop0')
    expect(root?.iterations).toHaveLength(3)
    for (const pass of root?.iterations ?? []) {
      let record = pass.steps?.[0]
      for (let level = 1; level < 15; level++) {
        expect(record?.id).toBe(`loop${level}`)
        expect(record?.iterations).toHaveLength(1)
        record = record?.iterations?.[0]?.steps?.[0]
      }
      expect(record?.id).toBe('leaf')
    }
  })

  describe('a loop that finishes before the failing or in-flight Step', () => {
    const definition = {
      ...DOCUMENT,
      steps: [
        {
          id: 'outer',
          use: 'core.repeat@1',
          steps: [
            {
              id: 'inner',
              use: 'core.repeat@1',
              steps: [{ id: 'leaf', use: 'component.agent.act@1' }],
            },
          ],
        },
        { id: 'tail', use: 'component.agent.act@1' },
      ],
    }

    const run = async (index: number) => {
      const runs = createLocalExecutionSource(createMemoryWorkflowStore(stringify(definition)))
      const page = await runs.listExecutions('wf_morning')
      const runId = page.items[index]?.runId
      if (!runId) throw new Error('The fixture served no runs.')
      return runs.loadExecution(runId)
    }

    const statuses = (records: readonly StepExecution[]): string[] =>
      records.flatMap((record) => [
        record.status,
        ...(record.iterations ?? []).flatMap((pass) => [
          pass.status,
          ...statuses(pass.steps ?? []),
        ]),
      ])

    it('reports nothing failed inside a loop that succeeded before the failing Step', async () => {
      const execution = await run(0)

      expect(execution.steps.find((one) => one.id === 'tail')?.status).toBe('failed')
      const outer = execution.steps.find((one) => one.id === 'outer')
      expect(outer?.status).toBe('succeeded')
      expect(outer?.iterations).toHaveLength(3)
      for (const pass of outer?.iterations ?? []) {
        expect(pass.status).toBe('succeeded')
        expect(pass.steps?.map((one) => one.id)).toEqual(['inner'])
        const inner = pass.steps?.[0]
        expect(inner?.iterations?.length).toBeGreaterThan(0)
        for (const innerPass of inner?.iterations ?? []) {
          expect(innerPass.steps?.map((one) => one.id)).toEqual(['leaf'])
        }
        expect(new Set(statuses(pass.steps ?? []))).toEqual(new Set(['succeeded']))
      }
      expect(statuses(outer ? [outer] : [])).not.toContain('failed')
    })

    it('reports a loop before the frontier of a running run succeeded in every pass', async () => {
      const execution = await run(1)

      const outer = execution.steps.find((one) => one.id === 'outer')
      expect(outer?.status).toBe('succeeded')
      expect(outer?.iterations).toHaveLength(3)
      for (const pass of outer?.iterations ?? []) {
        expect(pass.status).toBe('succeeded')
        expect(new Set(statuses(pass.steps ?? []))).toEqual(new Set(['succeeded']))
      }
    })

    it('reports a loop at the frontier of a running run running, its completed passes succeeded', async () => {
      const runs = createLocalExecutionSource(
        createMemoryWorkflowStore(
          stringify({
            ...DOCUMENT,
            steps: [
              { id: 'head', use: 'component.agent.act@1' },
              definition.steps[0],
              definition.steps[1],
            ],
          }),
        ),
      )
      const page = await runs.listExecutions('wf_morning')
      const running = page.items.find((one) => one.status === 'running')
      if (!running) throw new Error('The fixture served no running run.')
      const execution = await runs.loadExecution(running.runId)

      expect(execution.steps.map((one) => `${one.id}:${one.status}`)).toEqual([
        'head:succeeded',
        'outer:running',
        'tail:pending',
      ])
      const outer = execution.steps.find((one) => one.id === 'outer')
      const completed = (outer?.iterations ?? []).slice(0, -1)
      expect(completed.length).toBeGreaterThan(0)
      for (const pass of completed) {
        expect(pass.status).toBe('succeeded')
        expect(new Set(statuses(pass.steps ?? []))).toEqual(new Set(['succeeded']))
      }
    })
  })

  it('gives a failed run with no Steps a run-level error', async () => {
    const runs = createLocalExecutionSource(
      createMemoryWorkflowStore(stringify({ ...DOCUMENT, steps: [] })),
    )
    const page = await runs.listExecutions('wf_morning')
    const failedRun = page.items.find((one) => one.status === 'failed')
    if (!failedRun) throw new Error('The fixture served no failed run.')

    const execution = await runs.loadExecution(failedRun.runId)

    expect(execution.status).toBe('failed')
    expect(execution.error).toBeDefined()
    const parsed = workflowExecution.safeParse(execution)
    expect(parsed.error?.issues).toBeUndefined()
    expect(parsed.success).toBe(true)
  })

  it("records the Steps of a Fork's first branch, loops among them with their passes", async () => {
    const definition = {
      ...DOCUMENT,
      steps: [
        {
          id: 'fork',
          use: 'core.fork@1',
          branches: [
            {
              label: 'Always',
              steps: [
                {
                  id: 'rep',
                  use: 'core.repeat@1',
                  steps: [{ id: 'inner', use: 'component.agent.act@1' }],
                },
              ],
            },
            { label: 'Otherwise', steps: [] },
          ],
        },
      ],
    }
    const runs = createLocalExecutionSource(createMemoryWorkflowStore(stringify(definition)))
    const page = await runs.listExecutions('wf_morning')
    const succeeded = page.items.find((one) => one.status === 'succeeded')
    if (!succeeded) throw new Error('The fixture served no succeeded run.')

    const execution = await runs.loadExecution(succeeded.runId)

    expect(execution.steps.map((one) => one.id)).toEqual(['fork', 'rep'])
    const loop = execution.steps.find((one) => one.id === 'rep')
    expect(loop?.iterations?.length).toBeGreaterThan(0)
    for (const pass of loop?.iterations ?? []) {
      expect(pass.steps?.map((one) => one.id)).toEqual(['inner'])
    }
  })

  it('gives a skipped loop no iterations, because it never ran', async () => {
    const execution = await opened(0)

    const loop = execution.steps.find((one) => one.id === 's4')
    expect(loop?.status).toBe('skipped')
    expect(loop?.iterations).toBeUndefined()
  })

  it('gives only loops iterations', async () => {
    const execution = await opened(2)

    // Every record is visited, including those inside a pass, so a nested
    // non-loop record that grows `iterations` is caught as well as a root one.
    const withIterations: string[] = []
    const visit = (records: readonly StepExecution[]) => {
      for (const record of records) {
        if (record.iterations !== undefined) withIterations.push(record.id)
        for (const pass of record.iterations ?? []) visit(pass.steps ?? [])
      }
    }
    visit(execution.steps)

    const loops = new Set(loopStepIds(SEED))
    expect(withIterations.length).toBeGreaterThan(0)
    expect(withIterations.every((id) => loops.has(id))).toBe(true)
  })

  it('parks the waiting run on a Step that waits, with the Steps before it done and after it pending', async () => {
    const runs = source()
    const page = await runs.listExecutions('wf_morning')
    const parked = [
      ...page.items,
      ...(await runs.listExecutions('wf_morning', page.next)).items,
    ].find((one) => one.status === 'waiting')
    const execution = await runs.loadExecution(parked?.runId ?? '')

    const ids = execution.steps.map((one) => one.id)
    const at = execution.steps.findIndex((one) => one.status === 'waiting')
    expect(execution.steps.filter((one) => one.status === 'waiting')).toHaveLength(1)
    expect(ids[at]).toBe('s7')
    expect(execution.steps.slice(0, at).every((one) => one.status === 'succeeded')).toBe(true)
    expect(execution.steps.slice(at + 1).every((one) => one.status === 'pending')).toBe(true)
  })

  it('carries the active status only on the last pass of a loop', async () => {
    for (const index of [0, 1, 2]) {
      const execution = await opened(index)
      const loop = execution.steps.find((one) => one.id === 's4')
      // A skipped loop has no passes; any other loop's last pass carries its status.
      if (loop?.status === 'skipped') {
        expect(loop.iterations).toBeUndefined()
        continue
      }
      const passes = loop?.iterations ?? []
      expect(passes).toHaveLength(3)
      for (const pass of passes) expect(pass.steps?.some((one) => one.id === 's5')).toBe(true)
      expect(passes.map((pass) => pass.status)).toEqual(['succeeded', 'succeeded', loop?.status])
      for (const pass of passes.slice(0, -1)) {
        expect(pass.steps?.every((one) => one.status === 'succeeded')).toBe(true)
      }
      expect(passes[2]?.steps?.every((one) => one.status === loop?.status)).toBe(true)
    }
  })

  it('offers no waiting run when the workflow has no Step that waits', async () => {
    const yaml = SEED.replace(/ {2}- id: s7[\s\S]*?(?= {2}- id: s6)/, '')
    const runs = createLocalExecutionSource(createMemoryWorkflowStore(yaml))
    const page = await runs.listExecutions('wf_morning')
    const all = [...page.items, ...(await runs.listExecutions('wf_morning', page.next)).items]
    expect(all.some((one) => one.status === 'waiting')).toBe(false)
  })

  it('fails part-way rather than at the first Step, so the map has something to say', async () => {
    const execution = await opened(0)

    expect(execution.status).toBe('failed')
    const failed = execution.steps.filter((one) => one.status === 'failed')
    const skipped = execution.steps.filter((one) => one.status === 'skipped')
    // The failing Fork passes its failure to its last taken Step.
    expect(failed.map((one) => one.id)).toEqual(['s2', 's3'])
    expect(failed.find((one) => one.id === 's3')?.output).toBeUndefined()
    // Something ran before it and something was skipped after it, which is the
    // shape that makes a run worth drawing on a canvas at all.
    expect(execution.steps[0]?.status).toBe('succeeded')
    expect(skipped.length).toBeGreaterThan(0)
  })

  it('fails a Fork as the last child of a loop together with its branch Step in the last pass', async () => {
    const definition = {
      ...DOCUMENT,
      steps: [
        { id: 'head', use: 'component.agent.act@1' },
        {
          id: 'rep',
          use: 'core.repeat@1',
          steps: [
            {
              id: 'fork',
              use: 'core.fork@1',
              branches: [
                { label: 'Always', steps: [{ id: 'leaf', use: 'component.agent.act@1' }] },
              ],
            },
          ],
        },
      ],
    }
    const runs = createLocalExecutionSource(createMemoryWorkflowStore(stringify(definition)))
    const page = await runs.listExecutions('wf_morning')
    const failedRun = page.items.find((one) => one.status === 'failed')
    if (!failedRun) throw new Error('The fixture served no failed run.')

    const execution = await runs.loadExecution(failedRun.runId)

    const passes = execution.steps.find((one) => one.id === 'rep')?.iterations ?? []
    const last = passes[passes.length - 1]
    expect(last?.steps?.map((one) => `${one.id}:${one.status}`)).toEqual([
      'fork:failed',
      'leaf:failed',
    ])
    for (const pass of passes.slice(0, -1)) {
      expect(new Set(pass.steps?.map((one) => one.status))).toEqual(new Set(['succeeded']))
    }
  })

  describe('a chain of nested Forks', () => {
    // The YAML parser itself overflows the stack a little past 200 levels.
    const N = 150
    const chain = Array.from({ length: N }).reduceRight<unknown>(
      (inner, _, index) => ({
        id: `f${index}`,
        use: 'core.fork@1',
        branches: [{ label: 'Always', steps: [inner] }],
      }),
      { id: 'leaf', use: 'component.agent.act@1' },
    )
    const ids = [...Array.from({ length: N }, (_, index) => `f${index}`), 'leaf']
    const load = async (status: string) => {
      const definition = {
        ...DOCUMENT,
        steps:
          status === 'running'
            ? [
                { id: 'h0', use: 'component.agent.act@1' },
                { id: 'h1', use: 'component.agent.act@1' },
                { id: 'h2', use: 'component.agent.act@1' },
                chain,
              ]
            : [chain],
      }
      const runs = createLocalExecutionSource(createMemoryWorkflowStore(JSON.stringify(definition)))
      const page = await runs.listExecutions('wf_morning')
      const run = page.items.find((one) => one.status === status)
      if (!run) throw new Error(`The fixture served no ${status} run.`)
      return runs.loadExecution(run.runId)
    }

    it('records every level once, in document order', async () => {
      const execution = await load('succeeded')

      expect(execution.steps.map((one) => one.id)).toEqual(ids)
    })

    it('marks every level pending when the chain lies after the frontier', async () => {
      const execution = await load('running')

      expect(
        execution.steps.filter((one) => one.status === 'pending').map((one) => one.id),
      ).toEqual(ids)
    })
  })

  it('reads the same run twice the same way', async () => {
    // A pane that renders different numbers each time it is opened teaches the
    // reader to distrust the screen.
    expect(await opened()).toEqual(await opened())
  })

  it('pages, because run history is the list that cannot be drained', async () => {
    const runs = source()
    const first = await runs.listExecutions('wf_morning')
    expect(first.next).toBeDefined()

    const second = await runs.listExecutions('wf_morning', first.next)
    expect(second.items.length).toBeGreaterThan(0)
    expect(second.next).toBeUndefined()

    const ids = [...first.items, ...second.items].map((one) => one.runId)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('refuses a cursor it never issued', async () => {
    const runs = source()
    await expect(runs.listExecutions('wf_morning', 'nonsense')).rejects.toThrow()
  })

  it('refuses a cursor at or past the end, and one that is negative or fractional', async () => {
    const runs = source()
    const [version, , drawn] = ((await runs.listExecutions('wf_morning')).next ?? '').split(':')
    for (const from of ['6', '7', '-1', '1.5']) {
      const cursor = `${version}:${from}:${drawn}`
      await expect(runs.listExecutions('wf_morning', cursor)).rejects.toThrow()
    }
    const last = await runs.listExecutions('wf_morning', `${version}:5:${drawn}`)
    expect(last.items).toHaveLength(1)
    expect((await runs.listExecutions('wf_morning', `${version}:0:${drawn}`)).items).toHaveLength(3)
  })

  it('refuses a cursor drawn against another version', async () => {
    const runs = source()
    const first = await runs.listExecutions('wf_morning')
    const [version, from, drawn] = (first.next ?? '').split(':')
    await expect(
      runs.listExecutions('wf_morning', `${Number(version) + 1}:${from}:${drawn}`),
    ).rejects.toThrow(/no longer there/)
    expect((await runs.listExecutions('wf_morning', first.next)).items).toHaveLength(3)
  })

  it('refuses a cursor missing its run ids, or with more parts than it issues', async () => {
    const runs = source()
    const [version, from, drawn] = ((await runs.listExecutions('wf_morning')).next ?? '').split(':')
    for (const cursor of [`${version}:${from}`, `${version}:${from}:${drawn}:x`]) {
      await expect(runs.listExecutions('wf_morning', cursor)).rejects.toThrow(/no longer there/)
    }
  })

  it('refuses a cursor drawn before the Draft changed which runs it offers', async () => {
    const store = createMemoryWorkflowStore()
    const runs = createLocalExecutionSource(store)
    const first = await runs.listExecutions('wf_morning')
    const { token, yaml } = await store.openDraft('wf_morning')
    await store.saveDraft(token, yaml.replace(/ {2}- id: s7[\s\S]*?(?= {2}- id: s6)/, ''))

    await expect(runs.listExecutions('wf_morning', first.next)).rejects.toThrow(/no longer there/)
    expect((await runs.listExecutions('wf_morning')).total).toBe(5)
  })

  it('draws against the published version rather than a newer draft', async () => {
    const store = createMemoryWorkflowStore()
    const versioned = (id: string) => workflowOf([PLAIN]).replace('id: s0', `id: ${id}`)
    const runs = createLocalExecutionSource({
      ...store,
      loadVersion: async (_id, version) =>
        versioned(version === 1 ? 'published_step' : 'draft_step'),
      listVersions: async () => ({
        items: [
          { version: 2, status: 'draft', updatedAt: new Date().toISOString() },
          { version: 1, status: 'published', updatedAt: new Date().toISOString() },
        ],
        total: 2,
      }),
    })
    const page = await runs.listExecutions('wf_morning')
    const run = await runs.loadExecution(page.items[0]?.runId ?? '')
    expect(run.workflow.version).toBe(1)
    expect(run.steps.map((one) => one.id)).toEqual(['published_step'])
  })

  it('reports the total and offers a next page only while runs remain', async () => {
    const runs = source()
    const first = await runs.listExecutions('wf_morning')
    expect(first.total).toBe(6)
    expect(first.next).toMatch(/^\d+:3:run_[\w,]+$/)
    const second = await runs.listExecutions('wf_morning', first.next)
    expect(second.items).toHaveLength(3)
    expect(second.next).toBeUndefined()
  })
})

type Run = Awaited<ReturnType<ReturnType<typeof source>['loadExecution']>>

const PLAIN = 'component.email.send@1'
const LOOP = 'core.for_each@1'

/** A workflow whose root Steps use the given verbs, in order; a loop holds one child. */
const workflowOf = (uses: string[]): string =>
  [
    'id: wf_morning',
    'name: "Shapes"',
    'version: 1',
    'status: draft',
    uses.length === 0 ? 'steps: []' : 'steps:',
    ...uses.flatMap((use, index) => [
      `  - id: s${index}`,
      `    use: ${use}`,
      ...(use === LOOP ? ['    steps:', `      - id: c${index}`, `        use: ${PLAIN}`] : []),
    ]),
  ].join('\n')

/** Every run the workflow offers, keyed by its shape. */
const runsOfYaml = async (yaml: string): Promise<Partial<Record<string, Run>>> => {
  const runs = createLocalExecutionSource(createMemoryWorkflowStore(yaml))
  const first = await runs.listExecutions('wf_morning')
  const second = first.next ? await runs.listExecutions('wf_morning', first.next) : { items: [] }
  const byShape: Partial<Record<string, Run>> = {}
  for (const item of [...first.items, ...second.items]) {
    byShape[item.status] ??= await runs.loadExecution(item.runId)
  }
  return byShape
}

const runsOf = (uses: string[]) => runsOfYaml(workflowOf(uses))

const statuses = (run: Run | undefined) => run?.steps.map((one) => one.status)

describe('the shape of each run', () => {
  it('fails on the second Step, or the last when there is only one', async () => {
    expect(statuses((await runsOf([PLAIN])).failed)).toEqual(['failed'])
    expect(statuses((await runsOf([PLAIN, PLAIN])).failed)).toEqual(['succeeded', 'failed'])
    expect(statuses((await runsOf([PLAIN, PLAIN, PLAIN])).failed)).toEqual([
      'succeeded',
      'failed',
      'skipped',
    ])
    expect(statuses((await runsOf([PLAIN, PLAIN, PLAIN, PLAIN])).failed)).toEqual([
      'succeeded',
      'failed',
      'skipped',
      'skipped',
    ])
  })

  it('has a running run in flight half-way, on the second Step at the earliest, with the Steps before it done', async () => {
    const s = 'succeeded'
    const r = 'running'
    const p = 'pending'
    expect(statuses((await runsOf([PLAIN])).running)).toEqual([r])
    expect(statuses((await runsOf([PLAIN, PLAIN])).running)).toEqual([s, r])
    expect(statuses((await runsOf([PLAIN, PLAIN, PLAIN])).running)).toEqual([s, r, p])
    expect(statuses((await runsOf([PLAIN, PLAIN, PLAIN, PLAIN])).running)).toEqual([s, s, r, p])
    expect(statuses((await runsOf(Array(5).fill(PLAIN))).running)).toEqual([s, s, r, p, p])
    expect(statuses((await runsOf(Array(6).fill(PLAIN))).running)).toEqual([s, s, s, r, p, p])
  })

  it('has a succeeded run finish every Step', async () => {
    expect(statuses((await runsOf([PLAIN, PLAIN, PLAIN])).succeeded)).toEqual([
      'succeeded',
      'succeeded',
      'succeeded',
    ])
  })

  it('parks at the first root Step that waits, wherever it sits', async () => {
    const s = 'succeeded'
    const w = 'waiting'
    const p = 'pending'
    expect(statuses((await runsOf(['core.wait@1'])).waiting)).toEqual([w])
    expect(statuses((await runsOf(['core.wait@1', PLAIN, PLAIN])).waiting)).toEqual([w, p, p])
    expect(statuses((await runsOf([PLAIN, 'core.signal@1', PLAIN])).waiting)).toEqual([s, w, p])
    expect(statuses((await runsOf([PLAIN, PLAIN, 'core.wait@1'])).waiting)).toEqual([s, s, w])
    expect(
      statuses((await runsOf([PLAIN, 'core.wait@1', PLAIN, 'core.signal@1'])).waiting),
    ).toEqual([s, w, p, p])
  })

  it('offers no waiting run when the run ends before the Step that waits', async () => {
    expect((await runsOf(['core.end@1', 'core.signal@1'])).waiting).toBeUndefined()
    expect(statuses((await runsOf([PLAIN, 'core.wait@1', 'core.end@1'])).waiting)).toEqual([
      'succeeded',
      'waiting',
      'pending',
    ])
  })

  it('offers no waiting run when no root Step waits', async () => {
    expect((await runsOf([PLAIN, PLAIN])).waiting).toBeUndefined()
    expect(Object.keys(await runsOf([PLAIN, PLAIN]))).toHaveLength(3)
  })

  it('serves no Steps for an empty workflow and offers no waiting run', async () => {
    const byShape = await runsOf([])
    expect(byShape.waiting).toBeUndefined()
    for (const run of Object.values(byShape)) expect(run?.steps).toEqual([])
  })

  it('records what each status carries', async () => {
    const byShape = await runsOf([PLAIN, PLAIN, PLAIN])
    const [done, failed, skipped] = byShape.failed?.steps ?? []
    expect(done?.duration_ms).toBeGreaterThan(0)
    expect(done?.output).toBeDefined()
    expect(done?.error).toBeUndefined()
    expect(failed?.duration_ms).toBeGreaterThan(0)
    expect(failed?.output).toBeUndefined()
    expect(failed?.error).toBeDefined()
    expect(skipped?.duration_ms).toBeUndefined()
    expect(skipped?.resolved_input).toBeUndefined()
    expect(skipped?.output).toBeUndefined()
    expect(skipped?.error).toBeUndefined()

    const running = byShape.running?.steps[1]
    expect(running?.status).toBe('running')
    expect(running?.duration_ms).toBeUndefined()
    expect(running?.resolved_input).toBeDefined()
    expect(running?.output).toBeUndefined()
    const pending = byShape.running?.steps[2]
    expect(pending).toEqual({ id: 's2', status: 'pending' })
  })

  it('logs every Step that is not pending, and closes a finished run but not a live one', async () => {
    const byShape = await runsOf([PLAIN, PLAIN, PLAIN])
    expect(byShape.running?.log?.map((one) => one.message)).toEqual([
      'Run started',
      'Step s0 succeeded',
      'Step s1 running',
    ])
    expect(byShape.succeeded?.log?.map((one) => one.message)).toEqual([
      'Run started',
      'Step s0 succeeded',
      'Step s1 succeeded',
      'Step s2 succeeded',
      'Run succeeded',
    ])
    expect(byShape.failed?.log?.at(-1)?.message).toBe('Run failed')
    expect(byShape.failed?.log?.some((one) => one.channel === 'error')).toBe(true)
  })

  describe('a run that ends part-way', () => {
    const REPEAT = 'core.repeat@1'
    const yamlOf = (steps: string[]): string =>
      ['id: wf_morning', 'name: "Ends"', 'version: 1', 'status: draft', 'steps:', ...steps].join(
        '\n',
      )
    it('skips the Steps after a root end in a finished run, with no fabricated output', async () => {
      const byShape = await runsOfYaml(
        yamlOf(['  - id: a', '    use: core.end@1', '  - id: b', `    use: ${PLAIN}`]),
      )
      expect(statuses(byShape.succeeded)).toEqual(['succeeded', 'skipped'])
      expect(byShape.succeeded?.steps[1]).toEqual({ id: 'b', status: 'skipped' })
      expect(statuses(byShape.failed)).toEqual(['failed', 'skipped'])
    })

    it('leaves the Steps after a root end pending in a live run', async () => {
      const byShape = await runsOfYaml(
        yamlOf([
          '  - id: a',
          '    use: core.end@1',
          ...['b', 'c', 'd'].flatMap((id) => [`  - id: ${id}`, `    use: ${PLAIN}`]),
        ]),
      )
      expect(statuses(byShape.running)).toEqual(['running', 'pending', 'pending', 'pending'])
    })

    it('fails on the last reachable Step when the end comes first', async () => {
      const byShape = await runsOfYaml(
        yamlOf([
          '  - id: a',
          '    use: core.end@1',
          '  - id: b',
          `    use: ${PLAIN}`,
          '  - id: c',
          `    use: ${PLAIN}`,
        ]),
      )
      expect(statuses(byShape.failed)).toEqual(['failed', 'skipped', 'skipped'])
    })

    it('offers no waiting run behind a repeat whose body always ends', async () => {
      const byShape = await runsOfYaml(
        yamlOf([
          '  - id: r',
          `    use: ${REPEAT}`,
          '    steps:',
          '      - id: e',
          '        use: core.end@1',
          '      - id: x',
          `        use: ${PLAIN}`,
          '  - id: w',
          '    use: core.wait@1',
        ]),
      )
      expect(byShape.waiting).toBeUndefined()
      expect(statuses(byShape.succeeded)).toEqual(['succeeded', 'skipped'])
    })

    it('runs a repeat whose body always ends through one pass, with nothing after the end', async () => {
      const byShape = await runsOfYaml(
        yamlOf([
          '  - id: r',
          `    use: ${REPEAT}`,
          '    steps:',
          '      - id: e',
          '        use: core.end@1',
          '      - id: x',
          `        use: ${PLAIN}`,
        ]),
      )
      const pass = (shape: string) => {
        const iterations = byShape[shape]?.steps[0]?.iterations
        expect(iterations).toHaveLength(1)
        return iterations?.[0]?.steps
      }
      expect(pass('succeeded')?.map((one) => one.status)).toEqual(['succeeded', 'skipped'])
      expect(pass('failed')?.map((one) => one.status)).toEqual(['failed', 'skipped'])
      expect(pass('running')?.map((one) => one.status)).toEqual(['running', 'pending'])
    })

    it('offers no succeeded run when the root ends in core.fail', async () => {
      const byShape = await runsOfYaml(yamlOf(['  - id: f', '    use: core.fail@1']))
      expect(byShape.succeeded).toBeUndefined()
      expect(statuses(byShape.failed)).toEqual(['failed'])
      expect(statuses(byShape.running)).toEqual(['running'])
    })

    it('offers no waiting or succeeded run when the root ends in core.stop', async () => {
      const byShape = await runsOfYaml(
        yamlOf(['  - id: a', `    use: ${PLAIN}`, '  - id: s', '    use: core.stop@1']),
      )
      expect(Object.keys(byShape).sort()).toEqual(['failed', 'running'])
      expect(statuses(byShape.failed)).toEqual(['succeeded', 'failed'])
    })

    it('still offers the succeeded run when the root ends in core.end', async () => {
      const byShape = await runsOfYaml(yamlOf(['  - id: a', '    use: core.end@1']))
      expect(statuses(byShape.succeeded)).toEqual(['succeeded'])
    })

    it('reads a document under a %YAML 1.1 directive with the core schema', async () => {
      const yaml = `%YAML 1.1\n---\n${yamlOf(['  - id: a', '    use: core.end@1']).replace('"Ends"', 'On')}`
      const byShape = await runsOfYaml(yaml)
      expect(statuses(byShape.succeeded)).toEqual(['succeeded'])
    })

    it('refuses to list runs for a document whose Steps cannot be walked', async () => {
      const yaml = yamlOf(['  - id: f', '    use: core.fork@1', '    branches: nope'])
      const runs = createLocalExecutionSource(createMemoryWorkflowStore(yaml))
      await expect(runs.listExecutions('wf_morning')).rejects.toThrow(
        'This workflow cannot be read right now, so its runs cannot be shown.',
      )
    })
  })

  describe('a loop', () => {
    const passes = (run: Run | undefined, id: string) => run?.steps.find((one) => one.id === id)

    it('has three passes, the last one carrying the failure when the loop fails', async () => {
      const loop = passes((await runsOf([LOOP])).failed, 's0')
      expect(loop?.status).toBe('failed')
      expect(loop?.iterations?.map((one) => one.index)).toEqual([0, 1, 2])
      expect(loop?.iterations?.map((one) => one.status)).toEqual([
        'succeeded',
        'succeeded',
        'failed',
      ])
      expect(loop?.iterations?.map((one) => one.steps?.[0]?.status)).toEqual([
        'succeeded',
        'succeeded',
        'failed',
      ])
      expect(loop?.iterations?.[2]?.steps?.[0]?.error).toBeDefined()
      expect(loop?.iterations?.[0]?.steps?.[0]?.error).toBeUndefined()
    })

    it('has only the last pass carry the status of a run still going', async () => {
      const loop = passes((await runsOf([PLAIN, LOOP, PLAIN])).running, 's1')
      expect(loop?.status).toBe('running')
      expect(loop?.iterations?.map((one) => one.status)).toEqual([
        'succeeded',
        'succeeded',
        'running',
      ])
      expect(loop?.iterations?.map((one) => one.steps?.[0]?.status)).toEqual([
        'succeeded',
        'succeeded',
        'running',
      ])
    })

    it('fails one child of the last pass, leaving the children before it succeeded', async () => {
      const yaml = [
        'id: wf_morning',
        'name: "Two"',
        'version: 1',
        'status: draft',
        'steps:',
        '  - id: l',
        `    use: ${LOOP}`,
        '    steps:',
        '      - id: x',
        `        use: ${PLAIN}`,
        '      - id: y',
        `        use: ${PLAIN}`,
      ].join('\n')
      const runs = createLocalExecutionSource(createMemoryWorkflowStore(yaml))
      const page = await runs.listExecutions('wf_morning')
      const failedRun = await runs.loadExecution(
        page.items.find((one) => one.status === 'failed')?.runId ?? '',
      )
      const loop = passes(failedRun, 'l')
      const children = (index: number) => loop?.iterations?.[index]?.steps?.map((one) => one.status)
      expect(children(0)).toEqual(['succeeded', 'succeeded'])
      expect(children(1)).toEqual(['succeeded', 'succeeded'])
      expect(children(2)).toEqual(['succeeded', 'failed'])
      expect(loop?.iterations?.[2]?.steps?.[0]?.error).toBeUndefined()
    })

    it('has every pass succeed when the run succeeded or the loop sits before the wait', async () => {
      const done = passes((await runsOf([PLAIN, LOOP])).succeeded, 's1')
      expect(done?.iterations?.map((one) => one.status)).toEqual([
        'succeeded',
        'succeeded',
        'succeeded',
      ])
      const before = passes((await runsOf([LOOP, 'core.wait@1'])).waiting, 's0')
      expect(before?.status).toBe('succeeded')
      expect(before?.iterations?.map((one) => one.status)).toEqual([
        'succeeded',
        'succeeded',
        'succeeded',
      ])
    })

    it('gives a succeeded for_each over a body that always fails no passes', async () => {
      const yaml = [
        'id: wf_morning',
        'name: "Empty"',
        'version: 1',
        'status: draft',
        'steps:',
        '  - id: l',
        `    use: ${LOOP}`,
        '    steps:',
        '      - id: x',
        '        use: core.fail@1',
      ].join('\n')
      const byShape = await runsOfYaml(yaml)
      const loop = passes(byShape.succeeded, 'l')
      expect(loop?.status).toBe('succeeded')
      expect(loop?.iterations).toEqual([])
    })

    it('leaves a loop after the failing Step skipped', async () => {
      const run = (await runsOf([PLAIN, PLAIN, LOOP])).failed
      expect(statuses(run)).toEqual(['succeeded', 'failed', 'skipped'])
      expect(passes(run, 's2')?.iterations).toBeUndefined()
    })

    it('has every pass succeed for a loop that ran before the failing Step', async () => {
      const loop = passes((await runsOf([LOOP, PLAIN])).failed, 's0')
      expect(loop?.status).toBe('succeeded')
      expect(loop?.iterations?.map((one) => one.status)).toEqual([
        'succeeded',
        'succeeded',
        'succeeded',
      ])
      expect(loop?.iterations?.flatMap((one) => one.steps ?? []).some((one) => one.error)).toBe(
        false,
      )
    })

    it('gives a nested loop one pass, so records grow linearly with depth', async () => {
      const yaml = [
        'id: wf_morning',
        'name: "Nested"',
        'version: 1',
        'status: draft',
        'steps:',
        '  - id: a',
        `    use: ${LOOP}`,
        '    steps:',
        '      - id: b',
        `        use: ${LOOP}`,
        '        steps:',
        '          - id: c',
        `            use: ${LOOP}`,
        '            steps:',
        '              - id: d',
        `                use: ${PLAIN}`,
      ].join('\n')
      const runs = createLocalExecutionSource(createMemoryWorkflowStore(yaml))
      const page = await runs.listExecutions('wf_morning')
      const run = await runs.loadExecution(
        page.items.find((one) => one.status === 'succeeded')?.runId ?? '',
      )
      const outer = passes(run, 'a')
      expect(outer?.iterations).toHaveLength(3)
      const middle = outer?.iterations?.[0]?.steps?.[0]
      expect(middle?.iterations).toHaveLength(1)
      expect(middle?.iterations?.[0]?.steps?.[0]?.iterations).toHaveLength(1)
    })

    it('records a plain Step with no iterations', async () => {
      expect((await runsOf([PLAIN])).succeeded?.steps[0]?.iterations).toBeUndefined()
    })
  })
})

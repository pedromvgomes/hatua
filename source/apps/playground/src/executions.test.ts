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
    const definition = { id: 'wf_morning', steps: [nested] }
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
      id: 'wf_morning',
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
            id: 'wf_morning',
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
      createMemoryWorkflowStore(stringify({ id: 'wf_morning', steps: [] })),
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
      id: 'wf_morning',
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
      id: 'wf_morning',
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
        id: 'wf_morning',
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
})

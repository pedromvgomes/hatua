import { diagnostic, type FunctionSpec, validate } from '@hatua/expressions'
import { coreManifests, type Manifest, type WorkflowDefinition } from '@hatua/schema'
import { describe, expect, it } from 'vitest'
import { indexManifests } from './connections'
import { formatDefinitionMessage } from './diagnostic'
import type { DefinitionCode } from './generated/diagnostics'
import { scopeFor } from './scope'
import {
  expressionRules,
  malformedContainers,
  malformedTriggerInputs,
  misplacedPolicies,
  missingRequiredFields,
  type NamespacedFunction,
  returnsInConcurrentBranches,
  toFunctionSpecs,
  unknownComponents,
  type Validity,
  validateDefinition,
} from './validity'

/**
 * Whether a Step is filled in enough to run.
 *
 * Every rule here is `blocks: 'publish'` unless it cannot arise from ordinary
 * building, and that is the design rather than a default: ADR-0009 says an
 * error "blocks Publish. Never blocks editing." A half-filled Step is what
 * every Step looks like a second after it is added.
 */

const manifest = (over: Partial<Manifest> & Pick<Manifest, 'use'>): Manifest => ({
  kind: 'component',
  name: over.use,
  fields: [],
  outputs: [],
  ...over,
})

const CATALOGUE = indexManifests([
  manifest({
    use: 'component.email.send@1',
    fields: [
      { k: 'to', label: 'To', kind: 'text', req: true },
      { k: 'subject', label: 'Subject', kind: 'text', req: true },
      { k: 'cc', label: 'Cc', kind: 'text' },
    ],
  }),
  manifest({
    use: 'component.notify@1',
    fields: [
      { k: 'mode', label: 'Mode', kind: 'enum', options: [{ value: 'now', label: 'Now' }] },
      // Shown only while `mode` is `later`, so it is not missing while it is
      // not on screen.
      { k: 'at', label: 'At', kind: 'text', req: true, when: ['mode', 'later'] },
    ],
  }),
  manifest({
    use: 'component.flag@1',
    fields: [{ k: 'on', label: 'On', kind: 'bool', req: true }],
  }),
  manifest({
    use: 'component.headers@1',
    fields: [{ k: 'rows', label: 'Rows', kind: 'map', req: true }],
  }),
  manifest({ use: 'core.fork@1' }),
  manifest({ use: 'core.for_each@1' }),
])

const workflow = (steps: WorkflowDefinition['steps']): WorkflowDefinition => ({
  id: 'wf',
  name: 'n',
  version: 1,
  status: 'draft',
  steps,
})

describe('missing required fields', () => {
  it('reports a required field with nothing in it', () => {
    const found = missingRequiredFields(
      workflow([{ id: 's1', use: 'component.email.send@1', with: { to: 'a@b.c' } }]),
      CATALOGUE,
    )
    expect(found.map((d) => d.fieldKey)).toEqual(['subject'])
    expect(found[0]).toMatchObject({ code: 'FIELD_REQUIRED', blocks: 'publish', stepId: 's1' })
    expect(found[0]?.message).toBe('Subject is required.')
  })

  it('says nothing about an optional field', () => {
    const found = missingRequiredFields(
      workflow([{ id: 's1', use: 'component.email.send@1', with: { to: 'a', subject: 'b' } }]),
      CATALOGUE,
    )
    expect(found).toEqual([])
  })

  it('treats whitespace as empty, because a space is not an answer', () => {
    const found = missingRequiredFields(
      workflow([{ id: 's1', use: 'component.email.send@1', with: { to: '   ', subject: 'b' } }]),
      CATALOGUE,
    )
    expect(found.map((d) => d.fieldKey)).toEqual(['to'])
  })

  it('treats `false` as filled in, because "no" is an answer', () => {
    // A bool left off is genuinely unset; a bool set to false is answered, and
    // a falsy check would make "no" impossible to say.
    expect(
      missingRequiredFields(
        workflow([{ id: 's1', use: 'component.flag@1', with: { on: false } }]),
        CATALOGUE,
      ),
    ).toEqual([])
    expect(
      missingRequiredFields(
        workflow([{ id: 's1', use: 'component.flag@1', with: {} }]),
        CATALOGUE,
      ).map((d) => d.fieldKey),
    ).toEqual(['on'])
  })

  it('ignores a required field its `when` clause is hiding', () => {
    // Marking a Step invalid for a field the user cannot see, let alone fill,
    // is a marker nobody can act on.
    expect(
      missingRequiredFields(
        workflow([{ id: 's1', use: 'component.notify@1', with: { mode: 'now' } }]),
        CATALOGUE,
      ),
    ).toEqual([])

    expect(
      missingRequiredFields(
        workflow([{ id: 's1', use: 'component.notify@1', with: { mode: 'later' } }]),
        CATALOGUE,
      ).map((d) => d.fieldKey),
    ).toEqual(['at'])
  })

  it('treats an empty list as unfilled, because a map field with no entries says nothing', () => {
    expect(
      missingRequiredFields(
        workflow([{ id: 's1', use: 'component.headers@1', with: { rows: [] } }]),
        CATALOGUE,
      ).map((d) => d.fieldKey),
    ).toEqual(['rows'])

    expect(
      missingRequiredFields(
        workflow([
          {
            id: 's1',
            use: 'component.headers@1',
            with: { rows: [{ key: 'a', value: 'b', type: 'text' }] },
          },
        ]),
        CATALOGUE,
      ),
    ).toEqual([])
  })

  it('hides a `when` field whose gating key is not set at all', () => {
    // `with: {}` means `mode` is absent rather than wrong. The field it gates
    // is not on screen, so it is not missing.
    expect(
      missingRequiredFields(workflow([{ id: 's1', use: 'component.notify@1' }]), CATALOGUE),
    ).toEqual([])
  })

  it('reaches Steps nested in Branches and loops', () => {
    const found = missingRequiredFields(
      workflow([
        {
          id: 's1',
          use: 'core.fork@1',
          branches: [
            { label: 'L', steps: [{ id: 's2', use: 'component.email.send@1' }] },
            {
              label: 'R',
              steps: [
                {
                  id: 's3',
                  use: 'core.for_each@1',
                  steps: [{ id: 's4', use: 'component.email.send@1' }],
                },
              ],
            },
          ],
        },
      ]),
      CATALOGUE,
    )
    expect([...new Set(found.map((d) => d.stepId))].sort()).toEqual(['s2', 's4'])
  })

  it('checks Triggers too, because their fields are required the same way', () => {
    const doc = workflow([])
    doc.triggers = [{ id: 't1', use: 'component.email.send@1' }]
    const found = missingRequiredFields(doc, CATALOGUE)

    // Under `triggerId`, not `stepId`: a Trigger is not a Step, and the region
    // that draws Step diagnostics looks up Step ids.
    expect(found.map((d) => d.triggerId)).toEqual(['t1', 't1'])
    expect(found.every((d) => d.stepId === undefined)).toBe(true)
  })

  it('says nothing about a Step whose Component is unknown', () => {
    // Its own rule reports that once. Guessing that every field is missing
    // would bury the one diagnostic that explains the rest.
    expect(
      missingRequiredFields(workflow([{ id: 's1', use: 'component.nope@1' }]), CATALOGUE),
    ).toEqual([])
  })
})

describe('a Step at one version of a Component', () => {
  const versions = indexManifests([
    manifest({
      use: 'component.x@1',
      fields: [{ k: 'old', label: 'Old', kind: 'text', req: true }],
    }),
    manifest({
      use: 'component.x@2',
      fields: [{ k: 'fresh', label: 'Fresh', kind: 'text', req: true }],
    }),
  ])

  it('is checked against that version’s required fields only', () => {
    const found = missingRequiredFields(
      workflow([
        { id: 's1', use: 'component.x@1' },
        { id: 's2', use: 'component.x@2' },
      ]),
      versions,
    )
    expect(found.map((d) => [d.stepId, d.fieldKey])).toEqual([
      ['s1', 'old'],
      ['s2', 'fresh'],
    ])
  })

  it('is not asked for a field only another version declares', () => {
    const found = missingRequiredFields(
      workflow([{ id: 's1', use: 'component.x@1', with: { old: 'filled' } }]),
      versions,
    )
    expect(found).toEqual([])
  })
})

describe('unknown components', () => {
  it('reports a verb no manifest declares, and blocks editing', () => {
    // Unreachable by building — the Library only offers what the catalogue
    // declares — so it means a hand-edit or a Host that dropped a component.
    const found = unknownComponents(
      workflow([{ id: 's1', use: 'component.ghost.act@1' }]),
      CATALOGUE,
    )
    expect(found[0]).toMatchObject({ code: 'COMPONENT_UNKNOWN', blocks: 'edit', stepId: 's1' })
    expect(found[0]?.message).toMatch(/ghost\.act/)
  })

  it('reports a verb outside the grammar as malformed, quoting what was written', () => {
    const found = unknownComponents(
      workflow([
        { id: 's1', use: 'component.email.send' },
        { id: 's2', use: 'component.gone@2' },
      ]),
      CATALOGUE,
    )
    expect(found[0]).toMatchObject({ code: 'COMPONENT_MALFORMED', blocks: 'edit', stepId: 's1' })
    expect(found[0]?.message).toContain('"component.email.send"')
    expect(found[1]).toMatchObject({ code: 'COMPONENT_UNKNOWN', stepId: 's2' })
    expect(found[1]?.message).toBe('This version of component.gone is not available.')
  })

  it('names the Component by the display name of another declared version', () => {
    const declared = indexManifests([
      manifest({ use: 'component.email.send@2', name: 'Send email' }),
      manifest({ use: 'component.email.send@3', name: 'Send email v3' }),
    ])
    const found = unknownComponents(
      workflow([
        { id: 's1', use: 'component.email.send@1' },
        { id: 's2', use: 'component.email.send@9' },
      ]),
      declared,
    )
    expect(found.map((one) => one.message)).toEqual([
      'This version of Send email v3 is not available.',
      'This version of Send email v3 is not available.',
    ])
  })

  it('names the Component by its highest declared version whatever order they are declared in', () => {
    const declared = indexManifests([
      manifest({ use: 'component.email.send@3', name: 'Send email v3' }),
      manifest({ use: 'component.email.send@2', name: 'Send email' }),
    ])
    const found = unknownComponents(
      workflow([{ id: 's1', use: 'component.email.send@1' }]),
      declared,
    )
    expect(found.map((one) => one.message)).toEqual([
      'This version of Send email v3 is not available.',
    ])
  })

  it('ignores a manifest name that is not a string', () => {
    const declared = indexManifests([
      manifest({ use: 'component.email.send@2', name: { en: 'Send email' } as unknown as string }),
    ])
    const found = unknownComponents(
      workflow([{ id: 's1', use: 'component.email.send@1' }]),
      declared,
    )
    expect(found[0]?.message).toBe('This version of component.email.send is not available.')
  })

  it('says nothing when every verb is declared', () => {
    expect(
      unknownComponents(workflow([{ id: 's1', use: 'component.email.send@1' }]), CATALOGUE),
    ).toEqual([])
  })
})

describe('the two structural verbs', () => {
  it('wants two Branches on a fork, because one is not a choice', () => {
    const found = malformedContainers(
      workflow([{ id: 's1', use: 'core.fork@1', branches: [{ label: 'only', steps: [] }] }]),
    )
    expect(found[0]).toMatchObject({ code: 'FORK_NEEDS_TWO_BRANCHES', blocks: 'publish' })
    expect(found[0]?.message).toMatch(/at least two branches/)
  })

  it('says something different when a fork has no Branches at all', () => {
    const found = malformedContainers(workflow([{ id: 's1', use: 'core.fork@1' }]))
    expect(found[0]).toMatchObject({ code: 'FORK_HAS_NO_BRANCHES', blocks: 'publish' })
    expect(found[0]?.message).toMatch(/no branches/)
  })

  it('accepts a fork with two Branches', () => {
    expect(
      malformedContainers(
        workflow([
          {
            id: 's1',
            use: 'core.fork@1',
            branches: [
              { label: 'A', when: '{{ x }}', steps: [] },
              { label: 'B', steps: [] },
            ],
          },
        ]),
      ),
    ).toEqual([])
  })

  it('accepts Branches with and without a condition in any order', () => {
    // A fork runs every Branch whose condition holds and every Branch with
    // none, so a Branch with no `when` hides nothing behind it.
    expect(
      malformedContainers(
        workflow([
          {
            id: 's1',
            use: 'core.fork@1',
            branches: [
              { label: 'A', when: '{{ x }}', steps: [] },
              { label: 'always', steps: [] },
              { label: 'C', when: '{{ y }}', steps: [] },
            ],
          },
        ]),
      ),
    ).toEqual([])
  })

  it('accepts `concurrent` either way on a fork', () => {
    for (const concurrent of [true, false]) {
      expect(
        malformedContainers(
          workflow([
            {
              id: 's1',
              use: 'core.fork@1',
              concurrent,
              branches: [
                { label: 'A', steps: [] },
                { label: 'B', steps: [] },
              ],
            },
          ]),
        ),
      ).toEqual([])
    }
  })

  it('reports `concurrent` on a Step that is not a fork', () => {
    const found = malformedContainers(
      workflow([
        {
          id: 's1',
          use: 'core.for_each@1',
          concurrent: false,
          steps: [{ id: 's2', use: 'component.email.send@1' }],
        },
      ]),
    )
    expect(found).toEqual([
      expect.objectContaining({ code: 'CONCURRENT_ON_NON_FORK', blocks: 'publish', stepId: 's1' }),
    ])
  })

  it('reports a loop with nothing inside it', () => {
    const found = malformedContainers(workflow([{ id: 's1', use: 'core.for_each@1', steps: [] }]))
    expect(found[0]).toMatchObject({ code: 'LOOP_HAS_NO_BODY', blocks: 'publish' })
  })

  it('accepts a loop with a body', () => {
    expect(
      malformedContainers(
        workflow([
          {
            id: 's1',
            use: 'core.for_each@1',
            steps: [{ id: 's2', use: 'component.email.send@1' }],
          },
        ]),
      ),
    ).toEqual([])
  })

  it('says nothing about an empty Branch, which is a legitimate design', () => {
    // "Do nothing on this path" is a legitimate design. Flagging it would put a
    // permanent error on a finished, correct workflow — which is how a marker
    // stops being read.
    expect(
      malformedContainers(
        workflow([
          {
            id: 's1',
            use: 'core.fork@1',
            branches: [
              { label: 'A', when: '{{ x }}', steps: [{ id: 's2', use: 'component.email.send@1' }] },
              { label: 'otherwise', steps: [] },
            ],
          },
        ]),
      ),
    ).toEqual([])
  })
})

describe('a return or an end in a concurrent branch', () => {
  const reported = (doc: WorkflowDefinition) =>
    returnsInConcurrentBranches(doc).map((d) => [d.code, d.stepId, d.blockId])

  const fork = (
    branches: WorkflowDefinition['steps'][],
    concurrent?: boolean,
  ): WorkflowDefinition['steps'][number] => ({
    id: 'f',
    use: 'core.fork@1',
    ...(concurrent === undefined ? {} : { concurrent }),
    branches: branches.map((steps, index) => ({ label: `B${index}`, steps })),
  })

  it('reports either one anywhere under a fork with no `concurrent` key', () => {
    expect(
      reported(
        workflow([
          fork([
            [{ id: 'end', use: 'core.end@1' }],
            [
              {
                id: 'each',
                use: 'core.for_each@1',
                steps: [
                  {
                    id: 'guard',
                    use: 'core.try@1',
                    steps: [],
                    handler: [{ id: 'ret', use: 'core.return@1' }],
                  },
                ],
              },
            ],
          ]),
        ]),
      ),
    ).toEqual([
      ['RETURN_IN_CONCURRENT_BRANCH', 'end', undefined],
      ['RETURN_IN_CONCURRENT_BRANCH', 'ret', undefined],
    ])
  })

  it('reports one under a nested `concurrent: false` fork, which still runs beside its siblings', () => {
    const inner = { ...fork([[{ id: 'end', use: 'core.end@1' }], []], false), id: 'inner' }
    expect(reported(workflow([fork([[inner], []])]))).toEqual([
      ['RETURN_IN_CONCURRENT_BRANCH', 'end', undefined],
    ])
  })

  it('leaves a fail and a stop alone, which cancel the siblings and fail the fork', () => {
    expect(
      reported(
        workflow([
          fork([[{ id: 'fail', use: 'core.fail@1' }], [{ id: 'stop', use: 'core.stop@1' }]]),
        ]),
      ),
    ).toEqual([])
  })

  it('leaves all four alone under `concurrent: false`', () => {
    expect(
      reported(
        workflow([
          fork(
            [
              [{ id: 'end', use: 'core.end@1' }],
              [{ id: 'ret', use: 'core.return@1' }],
              [{ id: 'fail', use: 'core.fail@1' }],
              [{ id: 'stop', use: 'core.stop@1' }],
            ],
            false,
          ),
        ]),
      ),
    ).toEqual([])
  })

  it('leaves a return in a Block a branch calls alone, and names the Board of one inside it', () => {
    const doc = workflow([fork([[{ id: 'call', use: 'block.b' }], []])])
    doc.blocks = [
      { id: 'b', steps: [{ id: 'ret', use: 'core.return@1' }] },
      { id: 'c', steps: [fork([[{ id: 'ret', use: 'core.return@1' }], []])] },
    ]
    expect(reported(doc)).toEqual([['RETURN_IN_CONCURRENT_BRANCH', 'ret', 'c']])
  })

  it('reports an end reached through Block calls on the call in the branch, once', () => {
    const doc = workflow([
      fork([[{ id: 'direct', use: 'block.ends' }], [{ id: 'chained', use: 'block.outer' }]]),
    ])
    doc.blocks = [
      {
        id: 'ends',
        steps: [
          {
            id: 'guard',
            use: 'core.try@1',
            steps: [],
            handler: [
              { id: 'end', use: 'core.end@1' },
              { id: 'again', use: 'core.end@1' },
            ],
          },
        ],
      },
      { id: 'outer', steps: [{ id: 'inner', use: 'block.ends' }] },
    ]
    expect(reported(doc)).toEqual([
      ['RETURN_IN_CONCURRENT_BRANCH', 'direct', undefined],
      ['RETURN_IN_CONCURRENT_BRANCH', 'chained', undefined],
    ])
  })

  it('leaves a call alone under `concurrent: false`, to an unknown Block, or around a cycle', () => {
    const doc = workflow([
      fork([[{ id: 'call', use: 'block.ends' }], []], false),
      fork([[{ id: 'missing', use: 'block.nope' }], [{ id: 'loop', use: 'block.a' }]]),
    ])
    doc.blocks = [
      { id: 'ends', steps: [{ id: 'end', use: 'core.end@1' }] },
      { id: 'a', steps: [{ id: 'toB', use: 'block.b' }] },
      { id: 'b', steps: [{ id: 'toA', use: 'block.a' }] },
    ]
    expect(reported(doc)).toEqual([])
  })

  it('leaves a return outside any branch alone', () => {
    expect(reported(workflow([{ id: 'end', use: 'core.end@1' }]))).toEqual([])
  })
})

describe('a Step’s policy', () => {
  it('belongs only to a Step that makes a handler call, read from the verb’s root', () => {
    const found = misplacedPolicies(
      workflow([
        { id: 's1', use: 'component.email.send@1', policy: { attempts: 3 } },
        { id: 's2', use: 'core.end@1', policy: { attempts: 2 } },
        { id: 's3', use: 'block.notify', policy: { timeout_ms: 100 } },
      ]),
    )
    expect(found.map((d) => [d.code, d.stepId])).toEqual([
      ['POLICY_NOT_ALLOWED', 's2'],
      ['POLICY_NOT_ALLOWED', 's3'],
    ])
  })
})

describe('validateDefinition', () => {
  it('indexes every rule by the Step it belongs to', () => {
    const { byStep } = validateDefinition(
      workflow([
        { id: 's1', use: 'component.email.send@1', with: { to: 'a' } },
        { id: 's2', use: 'core.fork@1', branches: [{ label: 'only', steps: [] }] },
        { id: 's3', use: 'component.ghost.act@1' },
        { id: 's4', use: 'component.email.send@1', with: { to: 'a', subject: 'b' } },
      ]),
      CATALOGUE,
    )

    expect([...byStep.keys()].sort()).toEqual(['s1', 's2', 's3'])
    expect(byStep.get('s1')?.map((d) => d.code)).toEqual(['FIELD_REQUIRED'])
    expect(byStep.get('s2')?.map((d) => d.code)).toEqual(['FORK_NEEDS_TWO_BRANCHES'])
    // A Step with nothing wrong is absent, not present with an empty list.
    expect(byStep.has('s4')).toBe(false)
  })

  it('collects several problems on one Step', () => {
    const { byStep } = validateDefinition(
      workflow([{ id: 's1', use: 'component.email.send@1' }]),
      CATALOGUE,
    )
    expect(byStep.get('s1')).toHaveLength(2)
  })

  it('is empty for a workflow with nothing wrong', () => {
    const validity = validateDefinition(
      workflow([{ id: 's1', use: 'component.email.send@1', with: { to: 'a', subject: 'b' } }]),
      CATALOGUE,
    )
    expect(validity.byStep.size).toBe(0)
    expect(validity.byTrigger.size).toBe(0)
    expect(validity.all).toEqual([])
  })

  it('raises COMPONENT_UNKNOWN for a declared core Step version nothing implements', () => {
    const catalogue = indexManifests([manifest({ use: 'core.repeat@2', name: 'Repeat' })])

    const found = unknownComponents(workflow([{ id: 's1', use: 'core.repeat@2' }]), catalogue)

    expect(found.map((d) => d.code)).toEqual(['COMPONENT_UNKNOWN'])
    expect(found[0]).toMatchObject({ stepId: 's1' })
  })

  it('raises COMPONENT_UNKNOWN for a Step whose manifest is a trigger', () => {
    const catalogue = indexManifests([
      manifest({ kind: 'trigger', use: 'component.mail.received@1', name: 'Mail received' }),
    ])

    const found = unknownComponents(
      workflow([{ id: 's1', use: 'component.mail.received@1' }]),
      catalogue,
    )

    expect(found.map((d) => d.code)).toEqual(['COMPONENT_UNKNOWN'])
    expect(found[0]).toMatchObject({ stepId: 's1' })
  })

  it('raises COMPONENT_UNKNOWN for a Trigger whose manifest is a component', () => {
    const catalogue = indexManifests([
      manifest({ use: 'component.mail.send@1', name: 'Send mail' }),
    ])
    const doc = { ...workflow([]), triggers: [{ id: 'start', use: 'component.mail.send@1' }] }

    const found = unknownComponents(doc, catalogue)

    expect(found.map((d) => d.code)).toEqual(['COMPONENT_UNKNOWN'])
    expect(found[0]).toMatchObject({ triggerId: 'start' })
  })

  it('raises COMPONENT_UNKNOWN for a declared core Trigger version nothing implements', () => {
    const catalogue = indexManifests([
      manifest({ kind: 'trigger', use: 'core.manual@2', name: 'Manual' }),
    ])
    const doc = { ...workflow([]), triggers: [{ id: 't1', use: 'core.manual@2' }] }

    const found = unknownComponents(doc, catalogue)

    expect(found.map((d) => d.code)).toEqual(['COMPONENT_UNKNOWN'])
    expect(found[0]).toMatchObject({ triggerId: 't1' })
  })

  /*
   * A Trigger is not a Step, and the two are drawn by different regions. Filed
   * together, a Trigger's diagnostic is either rendered by nobody — the Flow
   * tab looks up Step ids — or, when a hand-edited Trigger id matches a Step's,
   * painted on that Step's row.
   */
  it('keeps Trigger diagnostics out of the Step map', () => {
    const doc = {
      ...workflow([{ id: 's1', use: 'component.email.send@1', with: { to: 'a', subject: 'b' } }]),
      triggers: [
        { id: 't1', use: 'component.ghost.received@1' },
        { id: 's1', use: 'component.ghost.received@1' },
      ],
    }

    const { byStep, byTrigger, all } = validateDefinition(doc, CATALOGUE)

    expect(byStep.size).toBe(0)
    expect([...byTrigger.keys()].sort()).toEqual(['s1', 't1'])
    expect(byTrigger.get('t1')?.map((d) => d.code)).toEqual(['COMPONENT_UNKNOWN'])
    // And nothing is lost on the way: flattening `byStep` alone would drop both.
    expect(all).toHaveLength(2)
  })
})

describe('the core verbs’ manifests', () => {
  const CORE_VERBS = [
    'core.fork@1',
    'core.repeat@1',
    'core.for_each@1',
    'core.try@1',
    'core.end@1',
    'core.fail@1',
    'core.stop@1',
    'core.wait@1',
    'core.signal@1',
    'core.map@1',
    'core.set_var@1',
    'core.return@1',
    'core.manual@1',
    'core.schedule@1',
  ]

  it('declare exactly the fourteen core verbs, each once', () => {
    const uses = coreManifests.map((m) => m.use)
    expect(uses).toHaveLength(14)
    expect(new Set(uses).size).toBe(uses.length)
    expect([...uses].sort()).toEqual([...CORE_VERBS].sort())
  })

  /*
   * Every core verb, reading the outputs the core manifests declare (`item`,
   * `error`), so it validates only if the validator knows those verbs without a
   * Host declaring them.
   */
  const everyCoreVerb = (): WorkflowDefinition => ({
    id: 'wf',
    name: 'Every core verb',
    version: 1,
    status: 'draft',
    triggers: [
      { id: 'by_hand', use: 'core.manual@1' },
      { id: 'nightly', use: 'core.schedule@1', with: { cron: '0 7 * * 1-5' } },
    ],
    vars: [
      { key: 'count', t: 'number', value: 0 },
      { key: 'inbox', t: 'list', of: [{ k: 'subject', label: 'Subject', t: 'text' }], value: [] },
    ],
    blocks: [
      {
        id: 'archive',
        outputs: [{ k: 'url', label: 'URL', t: 'text' }],
        steps: [{ id: 'ret', use: 'core.return@1', with: { url: 'archive/latest' } }],
      },
    ],
    steps: [
      {
        id: 'loop',
        use: 'core.for_each@1',
        with: { list: '{{ var.inbox }}' },
        steps: [
          {
            id: 'bump',
            use: 'core.set_var@1',
            with: { key: 'count', value: '{{ var.count + 1 }}' },
          },
          {
            id: 'shape',
            use: 'core.map@1',
            with: {
              entries: [{ key: 'subject', value: '{{ steps.loop.item.subject }}', type: 'text' }],
            },
          },
        ],
      },
      {
        id: 'again',
        use: 'core.repeat@1',
        until: '{{ var.count > 3 }}',
        steps: [
          {
            id: 'attempt',
            use: 'core.try@1',
            with: { attempts: 2 },
            steps: [{ id: 'call', use: 'block.archive' }],
            handler: [
              {
                id: 'why',
                use: 'core.map@1',
                with: {
                  entries: [
                    { key: 'reason', value: '{{ steps.attempt.error.message }}', type: 'text' },
                  ],
                },
              },
            ],
          },
        ],
      },
      {
        id: 'decide',
        use: 'core.fork@1',
        concurrent: false,
        branches: [
          {
            label: 'Busy',
            when: '{{ var.count > 1 }}',
            steps: [{ id: 'stop', use: 'core.end@1' }],
          },
          {
            label: 'Broken',
            when: '{{ var.count < 0 }}',
            steps: [
              {
                id: 'broken',
                use: 'core.fail@1',
                with: {
                  message: 'The count went negative',
                  outcome: [{ key: 'count', value: '{{ var.count }}', type: 'number' }],
                },
              },
            ],
          },
          {
            label: 'Runaway',
            when: '{{ var.count > 100 }}',
            steps: [{ id: 'runaway', use: 'core.stop@1', with: { message: 'The count ran away' } }],
          },
          { label: 'Otherwise', steps: [] },
        ],
      },
    ],
  })

  it('let a definition using every core verb validate with no Host manifests', () => {
    expect(validateDefinition(everyCoreVerb(), new Map()).all).toEqual([])
  })

  it('put the core outputs in scope for the expression rules with no Host manifests', () => {
    expect(expressionRules(everyCoreVerb(), new Map())).toEqual([])
  })

  it('puts a core.signal payload in scope for later steps with no Host manifests', () => {
    const doc = workflow([
      { id: 'wait_for_it', use: 'core.signal@1', with: { name: 'approved' } },
      {
        id: 'shape',
        use: 'core.map@1',
        with: {
          entries: [{ key: 'who', value: '{{ steps.wait_for_it.payload.who }}', type: 'text' }],
        },
      },
    ])
    expect(expressionRules(doc, new Map())).toEqual([])
  })

  // A core.try's `attempts` is a number only because its core manifest says so,
  // so this reports only when the expression rules read the core set's fields
  // and not just the outputs a scope binds by verb.
  it('type-check a core verb’s fields by the core manifest with no Host manifests', () => {
    const doc: WorkflowDefinition = {
      ...workflow([
        {
          id: 'attempt',
          use: 'core.try@1',
          with: { attempts: '{{ var.label }}' },
          steps: [{ id: 'stop', use: 'core.end@1' }],
        },
      ]),
      vars: [{ key: 'label', t: 'text', value: 'three' }],
    }
    expect(
      expressionRules(doc, new Map()).map(({ code, stepId, fieldKey }) => ({
        code,
        stepId,
        fieldKey,
      })),
    ).toEqual([{ code: 'EXPR_TYPE_MISMATCH', stepId: 'attempt', fieldKey: 'attempts' }])
  })

  // `core.schedule` requires `cron`, so the core set is read for its rules and
  // not only for the names it makes known.
  it('hold a core Trigger to its required fields with no Host manifests', () => {
    const doc = everyCoreVerb()
    const schedule = doc.triggers?.[1]
    if (schedule) delete schedule.with
    const { all } = validateDefinition(doc, new Map())
    expect(all).toHaveLength(1)
    expect(all[0]).toMatchObject({ code: 'FIELD_REQUIRED', triggerId: 'nightly', fieldKey: 'cron' })
  })

  it('give way to a Host’s own manifest under a core verb', () => {
    // A Host core.for_each that names its field `over` and its output `entry`,
    // where the core set names them `list` and `item`.
    const host = indexManifests([
      manifest({
        use: 'core.for_each@1',
        name: 'For each',
        fields: [{ k: 'over', label: 'Over', kind: 'ref' }],
        outputs: [{ k: 'entry', label: 'Entry', t: 'text' }],
      }),
    ])
    const doc = workflow([
      {
        id: 'loop',
        use: 'core.for_each@1',
        steps: [
          {
            id: 'shape',
            use: 'core.map@1',
            with: { entries: [{ key: 'subject', value: '{{ steps.loop.entry }}', type: 'text' }] },
          },
        ],
      },
    ])

    // The core set's manifest reports the empty `list` and the unknown `entry`.
    expect(validateDefinition(doc, new Map()).all).not.toEqual([])
    expect(validateDefinition(doc, host).all).toEqual([])
    expect(expressionRules(doc, host)).toEqual([])
  })

  it('leave the caller’s index as the caller built it', () => {
    const host = indexManifests([manifest({ use: 'component.email.send@1' })])
    validateDefinition(everyCoreVerb(), host)
    expect([...host.keys()]).toEqual(['component.email.send@1'])
  })

  // Each verb that ends the run ends the path it sits on, so a Step after one
  // in the same list is unreachable and refuses publish.
  it.each(['core.end@1', 'core.fail@1', 'core.stop@1'])('end the path at %s', (verb) => {
    const doc = workflow([
      { id: 'last', use: verb, with: { message: 'Done' } },
      { id: 'later', use: 'core.set_var@1' },
    ])
    const after = validateDefinition(doc, new Map()).all.filter((d) => d.code === 'STEP_AFTER_END')
    expect(after).toHaveLength(1)
    expect(after[0]).toMatchObject({ stepId: 'later', blocks: 'publish' })
  })
})

describe('a core.manual trigger’s inputs', () => {
  type Input = Record<string, unknown> | string

  /**
   * A `core.manual` Trigger whose inputs a `core.map` and a `core.repeat` read,
   * so every Template is typed by an input's declaration.
   */
  const readsManualInputs = (
    entry: string,
    entryType: string,
    until: string,
    inputs: Input[] = [
      { k: 'name', label: 'Name', t: 'text' },
      { k: 'count', label: 'Count', t: 'number' },
      {
        k: 'customer',
        label: 'Customer',
        t: 'object',
        of: [{ k: 'email', label: 'Email', t: 'text' }],
      },
    ],
  ): WorkflowDefinition => ({
    id: 'wf',
    name: 'Manual inputs',
    version: 1,
    status: 'draft',
    triggers: [{ id: 'by_hand', use: 'core.manual@1', with: { inputs } }],
    steps: [
      {
        id: 'shape',
        use: 'core.map@1',
        with: { entries: [{ key: 'out', value: entry, type: entryType }] },
      },
      { id: 'again', use: 'core.repeat@1', until, steps: [{ id: 'stop', use: 'core.end@1' }] },
    ],
  })

  it('type-check downstream by their declarations', () => {
    const doc = readsManualInputs(
      '{{ triggers.by_hand.customer.email }}',
      'text',
      '{{ triggers.by_hand.count > 1 }}',
    )
    expect(validateDefinition(doc, new Map()).all).toEqual([])
  })

  it('hold every read to the type the input declares', () => {
    const doc = readsManualInputs(
      '{{ triggers.by_hand.name }}',
      'number',
      '{{ triggers.by_hand.count }}',
    )
    expect(
      validateDefinition(doc, new Map()).all.map(({ code, stepId, fieldKey }) => ({
        code,
        stepId,
        fieldKey,
      })),
    ).toEqual([
      { code: 'EXPR_TYPE_MISMATCH', stepId: 'shape', fieldKey: 'entries.out' },
      { code: 'EXPR_TYPE_MISMATCH', stepId: 'again', fieldKey: 'until' },
    ])
  })

  // An undeclared input reads exactly as an undeclared member of any Step's
  // outputs does: the checker types it unknown, which warns rather than blocks.
  // An undeclared Trigger is a reference to nothing, and blocks.
  it('read an undeclared input as any undeclared member is read', () => {
    const doc = readsManualInputs(
      '{{ triggers.by_hand.count }}',
      'number',
      '{{ triggers.by_hand.count > 1 }}',
    )
    const scope = scopeFor(doc, { board: null, id: 'again' }, coreManifests)
    const check = (template: string) => validate(template, 'text', { scope, functions: new Map() })

    const input = check('{{ triggers.by_hand.missing }}')
    const output = check('{{ steps.shape.missing }}')
    expect(input.map(({ code, severity }) => ({ code, severity }))).toEqual(
      output.map(({ code, severity }) => ({ code, severity })),
    )
    expect(input.map((d) => d.code)).toEqual(['EXPR_TYPE_UNKNOWN'])

    const unknownTrigger = readsManualInputs(
      '{{ triggers.by_post.count }}',
      'number',
      '{{ triggers.by_hand.count > 1 }}',
    )
    expect(
      validateDefinition(unknownTrigger, new Map()).all.map(({ code, stepId }) => ({
        code,
        stepId,
      })),
    ).toEqual([{ code: 'EXPR_UNKNOWN_REFERENCE', stepId: 'shape' }])
  })

  // Every level of `of` is held to the same rules, each diagnostic names its
  // input by its dotted path, and an entry with no name is reported once and
  // not checked further.
  it('report a malformed input list, level by level, in document order', () => {
    const doc: WorkflowDefinition = {
      id: 'wf',
      name: 'Malformed inputs',
      version: 1,
      status: 'draft',
      triggers: [
        {
          id: 'by_hand',
          use: 'core.manual@1',
          with: {
            inputs: [
              { k: 'a', label: 'A', t: 'text' },
              { k: 'a', label: 'A again', t: 'number' },
              { label: 'No name', t: 'bogus' },
              { k: 'b', label: 'B' },
              { k: 'c', label: 'C', t: 'item' },
              {
                k: 'd',
                label: 'D',
                t: 'object',
                of: [
                  { k: 'e', label: 'E', t: 'text' },
                  { k: 'e', label: 'E again', t: '' },
                ],
              },
              'nonsense',
            ],
          },
        },
      ],
      steps: [],
    }

    const want: [DefinitionCode, string][] = [
      ['TRIGGER_INPUT_KEY_DUPLICATE', 'a'],
      ['TRIGGER_INPUT_KEY_MISSING', ''],
      ['TRIGGER_INPUT_TYPE_INVALID', 'b'],
      ['TRIGGER_INPUT_TYPE_INVALID', 'c'],
      ['TRIGGER_INPUT_KEY_DUPLICATE', 'd.e'],
      ['TRIGGER_INPUT_TYPE_INVALID', 'd.e'],
      ['TRIGGER_INPUT_KEY_MISSING', ''],
    ]
    const found = validateDefinition(doc, new Map())
    expect(found.byTrigger.get('by_hand')).toHaveLength(want.length)
    expect(found.all).toEqual(
      want.map(([code, name]) => ({
        code,
        message: formatDefinitionMessage(code, { name }),
        blocks: 'publish',
        triggerId: 'by_hand',
        fieldKey: 'inputs',
      })),
    )
  })

  it('report nothing when the inputs are not a list', () => {
    const doc = readsManualInputs(
      '{{ triggers.by_hand.count }}',
      'number',
      '{{ true }}',
      'nonsense' as unknown as Input[],
    )
    expect(malformedTriggerInputs(doc)).toEqual([])
  })

  // An input with a bad type is reported once, by its own rule: it stays in
  // scope typed unknown, so a Step reading it is not also told it names nothing.
  it('report an input with a bad type once', () => {
    const doc = readsManualInputs(
      '{{ triggers.by_hand.raw }}',
      'number',
      '{{ triggers.by_hand.count > 1 }}',
      [
        { k: 'raw', label: 'Raw' },
        { k: 'count', label: 'Count', t: 'number' },
      ],
    )
    expect(
      validateDefinition(doc, new Map()).all.map(({ code, triggerId }) => ({ code, triggerId })),
    ).toEqual([{ code: 'TRIGGER_INPUT_TYPE_INVALID', triggerId: 'by_hand' }])
  })
})

describe('a Host’s functions', () => {
  /** A Host function: a text and a number in, a number out. */
  const crmScore: FunctionSpec = {
    namespace: 'crm',
    name: 'score',
    qualified: 'crm.score',
    summary: 'Scores a customer.',
    params: [
      { name: 'email', type: 'text', description: '', optional: false, variadic: false },
      { name: 'weight', type: 'number', description: '', optional: false, variadic: false },
    ],
    returns: 'number',
  }

  /** A `core.map` whose one entry is the Template given, held to the type given. */
  const mapsOneEntry = (value: string, type: string): WorkflowDefinition =>
    workflow([{ id: 'shape', use: 'core.map@1', with: { entries: [{ key: 'out', value, type }] } }])

  const found = (doc: WorkflowDefinition, functions?: readonly FunctionSpec[]) =>
    validateDefinition(doc, new Map(), functions ? { functions } : {}).all

  const onlyCode = (all: readonly { code: string }[], code: string) => {
    expect(all.map((one) => one.code)).toEqual([code])
    return all[0]
  }

  it('check a call clean against its declaration', () => {
    expect(found(mapsOneEntry('{{ crm.score("a@b.c", 2) }}', 'number'), [crmScore])).toEqual([])
  })

  it('hold a call to its arity', () => {
    const all = found(mapsOneEntry('{{ crm.score("a@b.c") }}', 'number'), [crmScore])
    expect(onlyCode(all, 'EXPR_ARITY_MISMATCH')).toMatchObject({
      stepId: 'shape',
      blocks: 'publish',
    })
  })

  it('hold a call to its argument types', () => {
    const all = found(mapsOneEntry('{{ crm.score("a@b.c", true) }}', 'number'), [crmScore])
    onlyCode(all, 'EXPR_ARGUMENT_TYPE')
  })

  it('hold a call’s return type to the slot it feeds', () => {
    const all = found(mapsOneEntry('{{ crm.score("a@b.c", 2) }}', 'boolean'), [crmScore])
    onlyCode(all, 'EXPR_TYPE_MISMATCH')
  })

  it('resolve a call by namespace and name, whatever qualified name the caller supplies', () => {
    const elsewhere = { ...crmScore, qualified: 'crm.elsewhere' }
    expect(found(mapsOneEntry('{{ crm.score("a@b.c", 2) }}', 'number'), [elsewhere])).toEqual([])
  })

  it('leave a call to an undeclared function in a declared namespace reported', () => {
    const all = found(mapsOneEntry('{{ crm.rank("a@b.c") }}', 'number'), [crmScore])
    expect(onlyCode(all, 'EXPR_UNKNOWN_FUNCTION')).toMatchObject({
      stepId: 'shape',
      blocks: 'publish',
    })
  })

  it('leave only the core functions callable when none are given', () => {
    expect(found(mapsOneEntry('{{ text.upper("a") }}', 'text'))).toEqual([])
    const host = mapsOneEntry('{{ crm.score("a@b.c", 2) }}', 'number')
    // With no Host function in `crm`, the namespace itself names nothing.
    const withNone = found(host)
    expect(onlyCode(withNone, 'EXPR_UNKNOWN_REFERENCE')).toMatchObject({ stepId: 'shape' })
    expect(found(host, [])).toEqual(withNone)
  })

  /** A collision belongs to no Step, Trigger, Block or Connection, so it is in `all` only. */
  const expectOneCollision = (validity: Validity, name: string) => {
    expect(validity.all).toEqual([
      {
        code: 'EXPR_FUNCTION_COLLISION',
        message: diagnostic('EXPR_FUNCTION_COLLISION', 0, { name }).message,
        blocks: 'publish',
      },
    ])
    expect(
      validity.byStep.size +
        validity.byTrigger.size +
        validity.byBlock.size +
        validity.byConnection.size,
    ).toBe(0)
  }

  it('report one named like a core function as a collision', () => {
    const upper: FunctionSpec = {
      ...crmScore,
      namespace: 'text',
      name: 'upper',
      qualified: 'text.upper',
      params: [{ name: 'n', type: 'number', description: '', optional: false, variadic: false }],
    }
    const doc = mapsOneEntry('{{ text.upper("a") }}', 'text')
    expectOneCollision(validateDefinition(doc, new Map(), { functions: [upper] }), 'text.upper')
  })

  it('report two declared under one name as a collision', () => {
    const again: FunctionSpec = { ...crmScore, returns: 'text' }
    const doc = mapsOneEntry('{{ crm.score("a@b.c", 2) }}', 'number')
    expectOneCollision(
      validateDefinition(doc, new Map(), { functions: [crmScore, again] }),
      'crm.score',
    )
  })
})

describe('toFunctionSpecs', () => {
  it('qualifies each function by its namespace and fills what the manifest leaves out', () => {
    expect(
      toFunctionSpecs([
        { namespace: 'crm', name: 'today', returns: 'datetime' },
        {
          namespace: 'crm',
          name: 'score',
          summary: 'Scores a customer.',
          params: [
            { name: 'email', type: 'text', description: 'Who to score.' },
            { name: 'weights', type: 'number', optional: true, variadic: true },
          ],
          returns: 'number',
        },
      ]),
    ).toEqual([
      {
        namespace: 'crm',
        name: 'today',
        qualified: 'crm.today',
        summary: '',
        params: [],
        returns: 'datetime',
      },
      {
        namespace: 'crm',
        name: 'score',
        qualified: 'crm.score',
        summary: 'Scores a customer.',
        params: [
          {
            name: 'email',
            type: 'text',
            description: 'Who to score.',
            optional: false,
            variadic: false,
          },
          { name: 'weights', type: 'number', description: '', optional: true, variadic: true },
        ],
        returns: 'number',
      },
    ])
  })

  it('reads params that are not a list as no parameters', () => {
    const served = { namespace: 'crm', name: 'score', params: { email: 'text' }, returns: 'number' }
    expect(toFunctionSpecs([served] as unknown as NamespacedFunction[])[0]?.params).toEqual([])
  })

  it('skips a parameter that is not an object', () => {
    const served = {
      namespace: 'crm',
      name: 'score',
      params: [null, 'email', { name: 'email', type: 'text' }],
      returns: 'number',
    }
    expect(toFunctionSpecs([served] as unknown as NamespacedFunction[])[0]?.params).toEqual([
      { name: 'email', type: 'text', description: '', optional: false, variadic: false },
    ])
  })
})

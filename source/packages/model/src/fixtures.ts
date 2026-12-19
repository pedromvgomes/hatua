import type { Manifest, WorkflowDefinition } from '@hatua/schema'
import type { ConnectionTypes } from './connections'

/** Mirrors the worked example in the plan, so tests and docs cannot drift apart. */
export const DOC: WorkflowDefinition = {
  id: 'wf_morning_inbox_triage',
  name: 'Morning inbox triage',
  version: 8,
  status: 'draft',
  connections: [
    { id: 'mailbox', ref: 'conn_9f21c' },
    { id: 'brain', ref: 'conn_44b0e' },
    { id: 'notifier', ref: null },
  ],
  triggers: [
    { id: 'nightly', use: 'core.schedule@1', name: 'Weekday mornings', with: {} },
    {
      id: 'on_mail',
      use: 'component.email.received@1',
      name: 'When mail arrives',
      with: { connection: 'mailbox' },
    },
  ],
  vars: [{ key: 'digest_to', t: 'text', value: 'me@dane.dev' }],
  steps: [
    {
      id: 's2',
      use: 'component.email.fetch@1',
      name: 'Fetch emails',
      with: { connection: 'mailbox' },
    },
    {
      id: 's3',
      use: 'core.fork@1',
      name: 'Fork on new mail',
      concurrent: false,
      branches: [
        {
          label: 'Has new mail',
          when: '{{steps.s2.count}} > 0',
          steps: [
            {
              id: 's4',
              use: 'core.for_each@1',
              name: 'For each message',
              with: { list: '{{steps.s2.messages}}' },
              steps: [
                {
                  id: 's5',
                  use: 'component.agent.act@1',
                  name: 'Triage',
                  with: { connection: 'brain' },
                },
              ],
            },
            {
              id: 's6',
              use: 'component.email.send@1',
              name: 'Send digest',
              with: { connection: 'mailbox' },
            },
          ],
        },
        {
          label: 'No new mail',
          when: '{{steps.s2.count}} == 0',
          steps: [{ id: 's7', use: 'core.end@1', name: 'End' }],
        },
      ],
    },
  ],
}

export const MANIFESTS: Manifest[] = [
  {
    kind: 'component',
    use: 'component.email.send@1',
    name: 'Send email',
    fields: [{ k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email', req: true }],
    outputs: [{ k: 'message_id', label: 'Message ID', t: 'text' }],
  },
  {
    kind: 'component',
    use: 'component.email.fetch@1',
    name: 'Fetch emails',
    fields: [{ k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email', req: true }],
    outputs: [{ k: 'count', label: 'Count', t: 'number' }],
  },
  {
    // A trigger declares connections exactly as a component does — which is why
    // connection rules must check the triggers section too, not only steps.
    kind: 'trigger',
    use: 'component.email.received@1',
    name: 'When mail arrives',
    fields: [{ k: 'connection', label: 'Mailbox', kind: 'conn', conn_type: 'email', req: true }],
    outputs: [{ k: 'subject', label: 'Subject', t: 'text' }],
  },
  {
    kind: 'component',
    use: 'core.end@1',
    name: 'End',
    fields: [{ k: 'outcome', label: 'Outcome', kind: 'map' }],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.fail@1',
    name: 'Fail',
    fields: [
      { k: 'message', label: 'Message', kind: 'text', req: true },
      { k: 'outcome', label: 'Details', kind: 'map' },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.stop@1',
    name: 'Stop',
    fields: [
      { k: 'message', label: 'Message', kind: 'text', req: true },
      { k: 'outcome', label: 'Details', kind: 'map' },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'component.agent.act@1',
    name: 'Run agent',
    fields: [{ k: 'connection', label: 'Model', kind: 'conn', conn_type: 'llm', req: true }],
    outputs: [{ k: 'result', label: 'Result', t: 'text' }],
    metadata: [
      { k: 'tokens', label: 'Tokens used', t: 'number', role: 'measure', unit: 'tokens' },
      { k: 'model', label: 'Model', t: 'text', role: 'dimension' },
    ],
  },
]

/**
 * What the Host reports each established Connection is, keyed by the opaque ref
 * a Workflow Definition stores — `ConnectionSource.listConnections` as a map.
 */
export const CONNECTION_TYPES: ConnectionTypes = new Map([
  ['conn_9f21c', 'email'],
  ['conn_44b0e', 'llm'],
])

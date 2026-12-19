// GENERATED — do not edit.
// Source: schemas/core-manifests.yaml
// Regenerate: pnpm codegen
import type { Manifest } from './component'

/**
 * The manifests for the verbs under `core.`, which no Host may declare
 * (ADR-0014). A Host serves its own manifests and the builder reads these
 * beside them; the Go SDK carries the same set from the same source.
 */
export const coreManifests: readonly Manifest[] = [
  {
    kind: 'component',
    use: 'core.fork@1',
    name: 'Branch',
    group: 'Built-in',
    blurb: 'Take one path or several, on a condition.',
    fields: [],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.repeat@1',
    name: 'Repeat',
    group: 'Built-in',
    blurb: 'Run the steps inside it, then again until a condition is met.',
    fields: [],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.for_each@1',
    name: 'For each',
    group: 'Built-in',
    blurb: 'Run the steps inside it once per item in a list.',
    fields: [
      {
        k: 'list',
        label: 'List',
        kind: 'ref',
        req: true,
        hint: 'The list to walk through.',
      },
    ],
    outputs: [
      {
        k: 'item',
        label: 'Item',
        t: 'item',
      },
    ],
  },
  {
    kind: 'component',
    use: 'core.try@1',
    name: 'Attempt',
    group: 'Built-in',
    blurb: 'Run the steps inside it, and do something else if they fail.',
    fields: [
      {
        k: 'attempts',
        label: 'Attempts',
        kind: 'number',
        ph: '1',
        hint: 'How many times to run these steps before falling back. Once, if left empty.',
      },
      {
        k: 'backoff_ms',
        label: 'Wait between attempts',
        kind: 'number',
        ph: '0',
        hint: 'Milliseconds to wait before trying again. No wait, if left empty.',
      },
    ],
    outputs: [
      {
        k: 'error',
        label: 'Error',
        t: 'object',
        of: [
          {
            k: 'message',
            label: 'Message',
            t: 'text',
          },
          {
            k: 'type',
            label: 'Type',
            t: 'text',
          },
          {
            k: 'step',
            label: 'Failed step',
            t: 'text',
          },
          {
            k: 'payload',
            label: 'Details',
            t: 'object',
          },
        ],
      },
    ],
  },
  {
    kind: 'component',
    use: 'core.end@1',
    name: 'End',
    group: 'Built-in',
    blurb: 'Finish the workflow here, as a success.',
    fields: [
      {
        k: 'outcome',
        label: 'Outcome',
        kind: 'map',
        hint: 'Values the run finishes with, under the names you give them.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.fail@1',
    name: 'Fail',
    group: 'Built-in',
    blurb: 'Finish the workflow here as failed. An Attempt around it can catch the failure.',
    fields: [
      {
        k: 'message',
        label: 'Message',
        kind: 'text',
        req: true,
        hint: "What went wrong, as it reads in the run's history.",
      },
      {
        k: 'outcome',
        label: 'Details',
        kind: 'map',
        hint: 'Values the failure carries, under the names you give them.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.stop@1',
    name: 'Stop',
    group: 'Built-in',
    blurb: 'Finish the workflow here as failed, with nothing able to catch it.',
    fields: [
      {
        k: 'message',
        label: 'Message',
        kind: 'text',
        req: true,
        hint: "What went wrong, as it reads in the run's history.",
      },
      {
        k: 'outcome',
        label: 'Details',
        kind: 'map',
        hint: 'Values the failure carries, under the names you give them.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.map@1',
    name: 'Map values',
    group: 'Built-in',
    blurb: 'Name and shape values for the steps that follow.',
    fields: [
      {
        k: 'entries',
        label: 'Values',
        kind: 'map',
        hint: 'Each one is read by the steps that follow under the name you give it.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.set_var@1',
    name: 'Set variable',
    group: 'Built-in',
    blurb: 'Change the value of a variable.',
    fields: [],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.return@1',
    name: 'Return',
    group: 'Built-in',
    blurb: "Hand back this block's results and stop it.",
    fields: [],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.wait@1',
    name: 'Wait',
    group: 'Built-in',
    blurb: 'Pause the workflow for a while, or until a set time.',
    fields: [
      {
        k: 'for',
        label: 'Wait for',
        kind: 'number',
        ph: '60000',
        hint: 'How many milliseconds to pause. Fill in this or "Wait until", not both.',
      },
      {
        k: 'until',
        label: 'Wait until',
        kind: 'text',
        ph: '2030-01-31T09:00:00Z',
        hint: 'The date and time to resume at, such as 2030-01-31T09:00:00Z. Fill in this or "Wait for", not both.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'component',
    use: 'core.signal@1',
    name: 'Wait for a signal',
    group: 'Built-in',
    blurb: 'Pause the workflow until something outside sends it a signal.',
    fields: [
      {
        k: 'name',
        label: 'Signal name',
        kind: 'text',
        req: true,
        hint: 'The name the signal arrives under.',
      },
      {
        k: 'timeout',
        label: 'Give up after',
        kind: 'number',
        ph: '3600000',
        hint: 'How many milliseconds to wait before the step fails. Wait without limit, if left empty.',
      },
    ],
    outputs: [
      {
        k: 'payload',
        label: 'Signal data',
        t: 'object',
      },
    ],
  },
  {
    kind: 'trigger',
    use: 'core.manual@1',
    name: 'Run manually',
    group: 'Built-in',
    blurb: 'Start the workflow by hand, with the values you fill in.',
    fields: [
      {
        k: 'inputs',
        label: 'Inputs',
        kind: 'map',
        entry_types: ['text', 'number', 'boolean', 'datetime', 'list', 'object'],
        hint: 'What to ask for each time the workflow is started.',
      },
    ],
    outputs: [],
  },
  {
    kind: 'trigger',
    use: 'core.schedule@1',
    name: 'On a schedule',
    group: 'Built-in',
    blurb: 'Start the workflow at set times.',
    fields: [
      {
        k: 'cron',
        label: 'Schedule',
        kind: 'mono',
        req: true,
        ph: '0 7 * * 1-5',
        hint: 'Minute, hour, day of month, month and day of week — for example, 0 7 * * 1-5 runs at 7:00 on weekdays.',
      },
      {
        k: 'timezone',
        label: 'Time zone',
        kind: 'text',
        ph: 'UTC',
        hint: 'The time zone the schedule is read in, such as Europe/Lisbon. UTC, if left empty.',
      },
    ],
    outputs: [
      {
        k: 'at',
        label: 'Scheduled time',
        t: 'datetime',
      },
    ],
  },
]

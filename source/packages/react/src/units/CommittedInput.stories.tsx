import type { Meta, StoryObj } from '@storybook/react-vite'
import { CommittedInput } from './CommittedInput'

/**
 * A text box that holds what is being typed and commits it on blur or `Enter`.
 * `Escape` puts back the last committed value.
 */
const meta = {
  title: 'Units/CommittedInput',
  component: CommittedInput,
  args: { label: 'Name of order_id', value: 'Order number', onCommit: () => {} },
  decorators: [
    (Story) => (
      <div style={{ inlineSize: 256 }}>
        <Story />
      </div>
    ),
  ],
} satisfies Meta<typeof CommittedInput>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

/** A key is read back as source rather than as prose. */
export const Mono: Story = { args: { label: 'Key of order_id', value: 'order_id', mono: true } }

export const Empty: Story = { args: { value: '', placeholder: 'What should this be called?' } }

export const Disabled: Story = { args: { disabled: true } }

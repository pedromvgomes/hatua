import type { Meta, StoryObj } from '@storybook/react-vite'
import { DeclarationRow } from './DeclarationRow'

/** One declaration as a card: a contract's row, and a manual Trigger's input. */
const meta = {
  title: 'Units/DeclarationRow',
  component: DeclarationRow,
  args: {
    declaration: { k: 'order_id', label: 'Order number', t: 'text' },
    refuseKey: () => null,
    onRemove: () => {},
    onRename: () => {},
    onLabel: () => {},
    onType: () => {},
  },
  decorators: [
    (Story) => (
      <ul style={{ inlineSize: 256, listStyle: 'none', padding: 0 }}>
        <Story />
      </ul>
    ),
  ],
} satisfies Meta<typeof DeclarationRow>

export default meta
type Story = StoryObj<typeof meta>

/** A Block's parameter or output: named by its key, the friendly name first. */
export const InAContract: Story = {}

/** A manual Trigger's input: numbered, the key first, the type in plain words. */
export const AsAnInput: Story = {
  args: { position: 1, declaration: { k: 'notify', label: 'Notify the customer', t: 'boolean' } },
}

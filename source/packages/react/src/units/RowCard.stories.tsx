import type { Meta, StoryObj } from '@storybook/react-vite'
import { CommittedInput } from './CommittedInput'
import { NameInput, RowCard, RowField, RowSummary } from './RowCard'
import styles from './RowCard.module.css'

/**
 * One row of a panel as a card that folds. The chevron swaps the fields for a
 * one-line summary.
 */
const meta = {
  title: 'Units/RowCard',
  component: RowCard,
  args: {
    title: 'order_id',
    caption: 'Name',
    summary: <RowSummary name="Order number" meta="order_id · text" />,
    name: <CommittedInput label="Name of order_id" value="Order number" onCommit={() => {}} />,
    children: (
      <RowField caption="Key">
        <NameInput
          label="Key of order_id"
          value="order_id"
          mono
          refuse={(next) => (next === 'customer' ? 'Another row already uses that key.' : null)}
          onCommit={() => {}}
        />
      </RowField>
    ),
    removeLabel: 'Remove order_id',
    onRemove: () => {},
  },
  decorators: [
    (Story) => (
      <ul style={{ inlineSize: 256, listStyle: 'none', padding: 0 }}>
        <Story />
      </ul>
    ),
  ],
} satisfies Meta<typeof RowCard>

export default meta
type Story = StoryObj<typeof meta>

/** Open, as every row starts. Typing `customer` as the key is refused. */
export const Default: Story = {}

/** What is wrong with the row stays on screen whether it is open or folded. */
export const WithProblem: Story = {
  args: { note: <p className={styles.problems}>Choose a type for this value.</p> },
}

/**
 * A long name, so the folded line has something to cut short: the name gives way
 * and the key and type stay whole.
 */
export const LongName: Story = {
  args: {
    summary: (
      <RowSummary
        name="The order number printed at the top of the customer's receipt"
        meta="order_id · text"
      />
    ),
  },
}

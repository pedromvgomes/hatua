import { describe, expect, it } from 'vitest'
import { renameTriggerOutput } from './trigger-references'

const rename = (source: string) => renameTriggerOutput(source, 't1', 'old', 'new')

describe('renameTriggerOutput', () => {
  it.each([
    ['{{ triggers.t1.old }}', '{{ triggers.t1.new }}'],
    ['{{ triggers.t1["old"] }}', '{{ triggers.t1["new"] }}'],
    ["{{ triggers.t1['old'] }}", "{{ triggers.t1['new'] }}"],
    ['{{ triggers["t1"].old }}', '{{ triggers["t1"].new }}'],
    ['{{ triggers[ "t1" ][ ("old") ] }}', '{{ triggers[ "t1" ][ ("new") ] }}'],
    ['{{ triggers[ ("t1") ].old }}', '{{ triggers[ ("t1") ].new }}'],
    ['{{ (triggers.t1).old }}', '{{ (triggers.t1).new }}'],
    ['{{ (( triggers ).t1 ).old }}', '{{ (( triggers ).t1 ).new }}'],
    ['{{ (triggers.t1.old).sku }}', '{{ (triggers.t1.new).sku }}'],
  ])('rewrites %s', (source, expected) => {
    expect(rename(source)).toBe(expected)
  })

  it('rewrites inside a computed hole, an argument, an index and mixed text', () => {
    expect(rename('Hi {{ text.upper(triggers.t1.old) }}, {{ triggers.t1["old"] + 1 }}')).toBe(
      'Hi {{ text.upper(triggers.t1.new) }}, {{ triggers.t1["new"] + 1 }}',
    )
    expect(rename('{{ steps.s1.rows[triggers.t1.old].k }}')).toBe(
      '{{ steps.s1.rows[triggers.t1.new].k }}',
    )
  })

  it('rewrites every Reference in a Template when the new key differs in length', () => {
    const source = '{{ triggers.t1.old }} {{ triggers.t1["old"] }} {{ triggers["t1"].old }}'
    expect(renameTriggerOutput(source, 't1', 'old', 'renamed')).toBe(
      '{{ triggers.t1.renamed }} {{ triggers.t1["renamed"] }} {{ triggers["t1"].renamed }}',
    )
  })

  it('keeps what is read below the input', () => {
    expect(rename('{{ triggers.t1.old[0].old }} {{ triggers.t1.old[].old }}')).toBe(
      '{{ triggers.t1.new[0].old }} {{ triggers.t1.new[].old }}',
    )
  })

  it('reaches a key only brackets can spell', () => {
    expect(renameTriggerOutput('{{ triggers.t1["it\\"s old"] }}', 't1', 'it"s old', 'new')).toBe(
      '{{ triggers.t1["new"] }}',
    )
  })

  it.each([
    '{{ triggers.t1.older }}',
    '{{ triggers.t2.old }}',
    '{{ steps.t1.old }}',
    '{{ triggers.t1.other.old }}',
    "{{ 'triggers.t1.old' }}",
    'triggers.t1.old',
    '{{ triggers.t1[var.old] }}',
    '{{ triggers.t1.old',
  ])('leaves %s alone', (source) => {
    expect(rename(source)).toBe(source)
  })
})

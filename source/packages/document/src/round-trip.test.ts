import { describe, expect, it } from 'vitest'
import { CST, Parser } from 'yaml'
import { parseWorkflow } from './index'

// The property ADR-0001 exists to guarantee: Hatua does not own the file, so
// anything the user wrote must survive being read and written back.
const SOURCE = `name: "Morning inbox triage"
id: wf_morning_inbox_triage
version: 7
status: published

# The host runs this on a schedule; we only ever edit it.
steps:
  - id: s1
    use: core.start@1
    name: "Start workflow"
    with:
      trigger: schedule
      cron: "0 7 * * 1-5"   # weekdays only
`

describe('workflow document round trip', () => {
  it('reproduces an untouched document byte for byte', () => {
    expect(parseWorkflow(SOURCE).toString()).toBe(SOURCE)
  })

  it('projects to the typed Workflow Definition', () => {
    const doc = parseWorkflow(SOURCE).toJSON()
    expect(doc.id).toBe('wf_morning_inbox_triage')
    expect(doc.steps[0]?.use).toBe('core.start@1')
  })
})

/*
 * A block is a whole second Board in one file, and the deepest structure a
 * Workflow Definition holds: a mapping of lists of mappings, with a nested `of:`
 * inside a declaration. If anything is going to be reformatted on the way
 * through, it is this.
 */
const WITH_BLOCKS = `id: wf_morning
name: "Morning inbox triage"
version: 9
status: draft

blocks:
  # Called from two places, which is the whole point of declaring it once.
  - id: archive_entry
    name: Archive an entry
    params:
      - k: entry
        label: Entry
        t: object
        of:
          - { k: headline, label: Headline, t: text }   # nested a level down
    outputs:
      - { k: url, label: "Archive URL", t: text }
    vars:
      - key: attempt_note
        t: text
        value: ""
    steps:
      - id: put
        use: component.s3.upload@1
      - id: ret
        use: core.return@1
        with:
          url: "{{ steps.put.location }}"

steps:
  - id: audit_1
    use: block.archive_entry
    with:
      entry: "{{ steps.s8 }}"
`

describe('a document with blocks', () => {
  it('reproduces it byte for byte, flow entries and comments included', () => {
    expect(parseWorkflow(WITH_BLOCKS).toString()).toBe(WITH_BLOCKS)
  })

  it('projects both boards, with ids scoped to the one they are on', () => {
    const doc = parseWorkflow(WITH_BLOCKS).toJSON()
    const block = doc.blocks?.[0]

    expect(block?.id).toBe('archive_entry')
    expect(block?.steps.map((step) => step.id)).toEqual(['put', 'ret'])
    expect(doc.steps.map((step) => step.id)).toEqual(['audit_1'])
  })

  it('keeps a declaration’s nested shape, which is what types a member', () => {
    const doc = parseWorkflow(WITH_BLOCKS).toJSON()
    expect(doc.blocks?.[0]?.params?.[0]?.of).toEqual([
      { k: 'headline', label: 'Headline', t: 'text' },
    ])
  })
})

/*
 * A repeat and a set_var: the two keys neither a manifest nor `with:` holds. An
 * `until:` sits beside `steps:` and a var carries a declared `t:`, so both are
 * structure the CST has to carry through untouched — a key silently dropped
 * here is a condition or a type marking that vanishes the first time anything
 * edits the file.
 */
const WITH_A_LOOP = `id: wf_review
name: "Revision loop"
version: 2
status: draft

vars:
  # Reset by the loop body, which is the cost ADR-0013 documents.
  - key: approved
    t: boolean
    value: false

steps:
  - id: revise
    use: core.repeat@1
    until: "{{ var.approved }}"   # tested after the body, so it always runs once
    steps:
      - id: draft
        use: component.agent.act@1
      - id: record
        use: core.set_var@1
        with: { key: approved, value: "{{ steps.draft.approved }}" }
`

describe('a document with a repeat and a set_var', () => {
  it('reproduces it byte for byte, the condition and its comment included', () => {
    expect(parseWorkflow(WITH_A_LOOP).toString()).toBe(WITH_A_LOOP)
  })

  it('projects the condition beside the body rather than into `with:`', () => {
    const doc = parseWorkflow(WITH_A_LOOP).toJSON()
    const repeat = doc.steps[0]

    expect(repeat?.until).toBe('{{ var.approved }}')
    expect(repeat?.with).toBeUndefined()
    expect(repeat?.steps?.map((step) => step.id)).toEqual(['draft', 'record'])
  })

  it('projects a variable’s declared type, which nothing infers', () => {
    expect(parseWorkflow(WITH_A_LOOP).toJSON().vars?.[0]).toEqual({
      key: 'approved',
      t: 'boolean',
      value: false,
    })
  })
})

const WITH_A_TRY = `id: wf_publish
name: "Publish the digest"
version: 3
status: draft

steps:
  - id: fetch
    use: component.inbox.fetch@1
    with:
      folder: inbox
  - id: each
    use: core.for_each@1
    # \`item\` is one element of whatever THIS field points at.
    with: { list: "{{ steps.fetch.messages }}" }
    steps:
      - id: guard
        use: core.try@1
        with:
          attempts: 3        # an ordinary number field, not a structural key
          backoff_ms: 500
        steps:
          - id: send
            use: component.email.send@1
            with: { to: "{{ steps.each.item.sender }}" }
        handler:
          # Reads the failure the body produced; the body cannot read it back.
          - id: warn
            use: component.email.send@1
            with: { to: "{{ steps.guard.error.message }}" }
`

describe('a document with a try and a loop', () => {
  it('reproduces it byte for byte, both regions and their comments included', () => {
    expect(parseWorkflow(WITH_A_TRY).toString()).toBe(WITH_A_TRY)
  })

  /*
   * The two regions are two keys, not two Branches. A Branch's identity is its
   * `label` — free text a user renames — so a region spelled as one would have
   * its meaning decided by a display name.
   */
  it('projects the handler beside the body rather than as a branch', () => {
    const doc = parseWorkflow(WITH_A_TRY).toJSON()
    const guard = doc.steps[1]?.steps?.[0]

    expect(guard?.use).toBe('core.try@1')
    expect(guard?.steps?.map((step) => step.id)).toEqual(['send'])
    expect(guard?.handler?.map((step) => step.id)).toEqual(['warn'])
    expect(guard?.branches).toBeUndefined()
  })

  it('projects the retry policy as ordinary field values, which a manifest types', () => {
    const guard = parseWorkflow(WITH_A_TRY).toJSON().steps[1]?.steps?.[0]
    expect(guard?.with).toEqual({ attempts: 3, backoff_ms: 500 })
  })
})

/*
 * A `%YAML 1.1` directive selects the YAML 1.1 schema in the yaml library,
 * which reads `010` as octal 8. The builder reads every document by the YAML 1.2
 * core schema, and the Go SDK refuses the integer spellings the two schemas read
 * differently, so no value reaches the runner as anything other than what the
 * builder showed.
 */
const UNDER_A_YAML_1_1_DIRECTIVE = `%YAML 1.1
---
id: wf_policy
name: Policy
version: 1
status: published
steps:
  - id: lookup
    use: component.crm.lookup@1
    policy: { attempts: 010 }
`

describe('the schema a document is read by', () => {
  it('reads by the YAML 1.2 core schema whatever the %YAML directive says', () => {
    const doc = parseWorkflow(UNDER_A_YAML_1_1_DIRECTIVE)
    expect(doc.toJSON().steps[0]?.policy).toEqual({ attempts: 10 })
  })

  it('still reproduces the directive byte for byte', () => {
    expect(parseWorkflow(UNDER_A_YAML_1_1_DIRECTIVE).toString()).toBe(UNDER_A_YAML_1_1_DIRECTIVE)
  })
})

describe('yaml layer fidelity', () => {
  // Pins the reason @hatua/document keeps the CST rather than the Document API
  // alone. If a future yaml release makes the AST byte-exact, this test fails
  // and the extra layer can go.
  it('the AST layer normalises whitespace before an inline comment', () => {
    const cst = [...new Parser().parse(SOURCE)]
    expect(cst.map((t) => CST.stringify(t)).join('')).toBe(SOURCE)

    const { ast } = parseWorkflow(SOURCE)
    expect(String(ast)).toContain('# weekdays only') // comment survives
    expect(String(ast)).not.toContain('"0 7 * * 1-5"   #') // its spacing does not
  })
})

describe('edits', () => {
  // toString() detects edits by comparing serialisations, not by a `dirty`
  // flag a caller has to remember to set. A flag nobody sets means the CST is
  // replayed and every AST edit is silently discarded — and since this text is
  // what gets saved, the edits are reported written and lost.
  it('reflects an AST edit in the serialised output', () => {
    const doc = parseWorkflow(SOURCE)
    doc.ast.setIn(['steps', 0, 'name'], 'Kick off')

    expect(doc.toString()).toContain('Kick off')
    expect(doc.toString()).not.toContain('"Start workflow"')
  })

  it('still keeps comments after an edit', () => {
    const doc = parseWorkflow(SOURCE)
    doc.ast.setIn(['steps', 0, 'name'], 'Kick off')
    expect(doc.toString()).toContain('# weekdays only')
  })

  it('leaves an untouched document byte-identical even after reading it', () => {
    const doc = parseWorkflow(SOURCE)
    doc.toJSON()
    doc.toString()
    expect(doc.toString()).toBe(SOURCE)
  })
})

describe('validation', () => {
  it('rejects YAML that parses but is not a workflow', () => {
    const doc = parseWorkflow('just: a mapping\n')
    expect(doc.validate().success).toBe(false)
    // Previously this cast straight through, and the first consumer blew up
    // inside walkSteps with "steps is not iterable".
    expect(() => doc.toJSON()).toThrow(/not a valid workflow definition/i)
  })

  it('still exposes the text of an invalid document, so Text Mode can fix it', () => {
    const broken = 'name: half written\n'
    expect(parseWorkflow(broken).toString()).toBe(broken)
  })
})

describe('multi-document sources', () => {
  /*
   * Rejected at parse rather than kept and re-serialised: a Workflow Definition
   * is one mapping, the Host stores one blob per version, and there is nothing
   * for a second document to be.
   *
   * Composing only the first document while stringifying the whole CST is the
   * trap this avoids — such a file round-trips byte for byte untouched, and
   * then the first mutation drops everything after document one. Failing where
   * the caller still holds the text beats losing half of it at the first edit.
   */
  const TWO = `id: wf_a\nname: A\nversion: 1\nstatus: draft\nsteps: []\n---\nid: wf_b\nname: B\nversion: 1\nstatus: draft\nsteps: []\n`

  it('refuses a source holding more than one YAML document', () => {
    expect(() => parseWorkflow(TWO)).toThrow(/single YAML document; this source holds 2/)
  })

  it('says how to proceed, because the caller still has the text', () => {
    expect(() => parseWorkflow(TWO)).toThrow(/Split the file/)
  })

  it('still accepts a lone document that opens with an explicit `---`', () => {
    // The marker is not what makes a file multi-document, and a Host whose
    // exporter always writes one would otherwise have been locked out.
    const source = `---\nid: wf_a\nname: A\nversion: 1\nstatus: draft\nsteps: []\n`
    expect(parseWorkflow(source).toString()).toBe(source)
  })

  it('still accepts a trailing document-end marker', () => {
    const source = `id: wf_a\nname: A\nversion: 1\nstatus: draft\nsteps: []\n...\n`
    expect(parseWorkflow(source).toString()).toBe(source)
  })
})

describe('a merge key under `with`', () => {
  const source = `id: wf_a
name: A
version: 1
status: draft
triggers:
  - { id: nightly, use: core.schedule@1, with: { cron: "0 7 * * *", <<: { timezone: Local } } }
steps:
  - { id: call, use: acme.call@1, with: { cron: "0 7 * * *", <<: { timezone: Local } } }
`

  it('is a field named `<<`, and survives a round trip', () => {
    const parsed = parseWorkflow(source)
    const want = { cron: '0 7 * * *', '<<': { timezone: 'Local' } }
    expect(parsed.toJSON().triggers?.[0]?.with).toEqual(want)
    expect(parsed.toJSON().steps[0]?.with).toEqual(want)
    expect(parsed.toString()).toBe(source)
  })
})

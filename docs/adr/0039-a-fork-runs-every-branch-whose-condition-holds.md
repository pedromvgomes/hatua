# A fork runs every branch whose condition holds, concurrently unless it says otherwise

A `core.fork` runs every Branch whose `when` holds, and a Branch with no `when` always runs. A
structural `concurrent: false` on the Step makes the selected Branches run one after another in
declaration order; absent, they run at the same time. This replaces ADR-0013's first-match-wins
fork: selection (`when`) and timing (`concurrent`) are two separate things, each with one setting.

## Decisions

- **`concurrent` is a structural boolean beside `branches`, default true.** `with:` belongs to the
  Component Manifest and `FIELD_KIND_TYPES` maps no boolean, so the key is structural as `until` and
  `policy` are. The validators read it statically, and Go and TypeScript read it the same way.
- **There is no else.** A fallback is an explicit `when` that negates the others. First-match-wins
  is gone, so the diagnostic for an unconditional branch that is not last is gone with it.
- **The concurrency cap is not authored.** How many Branches run at once is the Host runner's
  configuration. A number an author could raise is a way to exhaust the service.
- **A Step after the join reads no Branch output.** Only `var.*` crosses the join. A Branch may not
  have run, so its outputs were never in scope after the fork, in either timing.
- **Sibling `core.set_var` writes merge in declaration order, last wins.** A Branch's writes land
  on the Board at the join, not in completion order, so the result does not depend on timing and
  mutually exclusive Branches that set one variable stay legal. A Branch does not see a sibling's
  writes before the join.
- **Where the terminators may appear.** `core.fail` and `core.stop` are legal in every Branch: the
  first failure cancels the siblings and fails the Fork. `core.return` and `core.end` carry a
  value out, so they are refused anywhere in a Branch of a concurrent Fork, nested forks included,
  by a publish-blocking diagnostic: which one won would depend on timing. A `core.return` inside a
  `core.block` body within that Branch returns from the block and stays legal. All four are legal in
  a Fork with `concurrent: false`.
- **A Fork ends a path only when a Branch with no `when` always ends.** A Branch with a `when` may
  not run, so it never counts.

## Considered Options

- A `mode: condition | parallel` key: one setting that decides both which Branches run and whether
  they overlap.
- Keeping first-match-wins for the non-concurrent fork: the one setting would then change what is
  selected as well as when it runs.
- A diagnostic for two Branches writing one variable: it also refuses mutually exclusive Branches.
- Last writer in completion order: nondeterministic.
- A cap on concurrent Branches in the definition.

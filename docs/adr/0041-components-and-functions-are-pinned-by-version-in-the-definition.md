# Components and Functions are pinned by version in the definition

A **Workflow Execution** can stop part-way and be resumed later, on another worker, after the **Host**
has deployed new code. A pinned **Workflow Definition** version is not enough to make that resume
run what the run started with: a **Step**'s behaviour comes from the **Component** it names and the
handler behind it, and an **Expression**'s from the **Functions** it calls, and all of those can
change between the moment a run stops and the moment it carries on. So the definition pins them
too.

## The decisions

**A Component's version is part of its `use`.** Every `core.*` and `component.*` verb, Steps and
**Triggers** alike, is written `verb@N` — `core.try@1`, `component.email.send@2`. `block.*` is
never versioned: a **Block** lives in the definition, whose own version already pins it. Because the
version sits in the string a Published Version already freezes, a resume reads the same `@N` the run
started with, and the **Run State** gains nothing. The **Component Manifest**'s `use`, the runner's
handler registry and every lookup key on the whole `verb@N`.

**The version is required.** A bare `core.try` is invalid everywhere: schema, both SDKs' validators,
the runner. A bare verb read as "latest" is exactly the drift this decision removes, and read as
`@1` it is a second spelling of one identity. Every document, fixture and manifest is rewritten at
once, the same way ADR-0014 renamed `email.send` with no fallback spelling.

**A malformed `use` is one problem.** A bare verb, a verb under no root (ADR-0014's closed roots,
enforced here for the first time) and a versioned `block.` all raise `COMPONENT_MALFORMED` in both
validators, ahead of any block or manifest lookup, and the manifest schema, Go's manifest loader and
the runner's handler registry refuse the same shapes. It is a diagnostic rather than a schema
pattern on the definition, so the document still projects and the canvas marks the Step. Its
message quotes the `use` exactly as written, suffix and all — the one problem message that does:
a malformed `use` is not a versioned verb, and what was typed is the only thing that finds it.

**A version is an immutable positive integer of at most nine digits** — a bound every
language holds exactly, which the grammar states as a pattern rather than a range check each
parser has to agree on. Any change to a Component's **Contract** or to
behaviour a run could observe is a new `@N+1`, declared beside the old one; the old one stays
declared and handled for as long as a run or a **Published Version** uses it. A change nothing can
observe is not a version.

**One Component Manifest entry per version.** A Host declares every version it still supports, each
with its own Contract. The Library offers each Component once, at its highest version. A version is
shown only where the file is — **Text Mode** — and nowhere a verb otherwise reaches the screen: not
on a card, in the Library, the Inspector, a **Trigger**'s settings, a placeholder, a problem message
or **Runs**. A problem about a version nobody declares names the Component by its display name from
another declared version, or by its verb without the suffix when none is declared, and says that
version is not available.

**The runner implements every `core` version it supports.** `core.*` verbs are engine built-ins, so
a runner dispatches on `verb@N`, and a definition naming a version the runner or the Host's
registry does not have is refused before a run starts or resumes, as a missing handler is.

**Functions are pinned in a lock table, not in each call.** A definition carries a top-level
`functions:` mapping from each **Function** it calls — core and **Host** alike — to a version:
`functions: { text.upper: 1, crm.lookup: 2 }`. A version is per function, declared in the function
manifest. The table must name every Function the definition calls, at a version the manifest set
declares; anything else is a validation problem that Publish refuses and the runner refuses before
a run starts or resumes, finding every call in the definition before any Step runs. The table is
omitted when nothing is called. Signature checks and the function picker use the locked version.
The designer maintains it: a new call adds its entry at the latest version, and an entry nothing
calls is dropped.

**A call is one the runner would evaluate.** The lock covers the calls in the **Templates** that are
evaluated: the fields a **Component Manifest** makes mappable, a **Branch**'s `when`, a **Repeat**'s
`until`, what a **Block** call passes and returns, and every **Variable**'s initial value, which both
validators check like any other Template. Text that merely looks like an **Expression** in a literal
field is the handler's, and is not locked.

**A name has one owner.** Uniqueness is by name and version, but a **Host** declares no version of a
core Function's name, so a later core version has nothing to collide with.

**The designer drops an entry only when it can see every call.** While a Template does not parse, a
Step's Component is not declared, or the manifest set is not loaded, reconciliation adds what it can
and removes nothing: an entry dropped then comes back at the latest version, which changes what
runs.

**The runner checks what it runs.** On Run and Resume it refuses a Step whose `verb@N` has no
handler or built-in, a `core` **Trigger** version it does not implement, and any Function Lock
violation. A Host `component.*` Trigger starts runs from the Host's side, so honouring its version
is the Host's.

**A Draft is held at the latest versions.** This is an invariant, not a list of triggers: after
every change to an open, claimed **Draft**'s document — opening or loading it, an edit, a Restore, a
**Text Mode** commit, an undo or a redo — and whenever the manifest set changes, the designer
reconciles it, provided the document parses and projects. Every Step, Trigger and Function Lock
entry is moved to the highest version the manifest set declares, a call the Function Lock lacks
gains an entry, and an entry nothing calls is dropped. The reconciliation is folded into the change
that caused it and is never a history entry of its own, so it cannot be undone, and an undo past it
is reconciled again; the notice that counts what moved informs and offers nothing. A bare `use` is
left as the problem it is: reconciliation never invents a version. Opening a workflow whose
**Published Version** trails therefore makes a **Draft** that differs from it, shown as any Draft
with unpublished changes is. The upgrade removes nothing: a value for
a field the new Contract no longer has, or a **Reference** to an output it no longer publishes,
stays in the file as an ordinary validation problem, and Publish refuses until it is fixed. A
**Published Version**, a **Preview** and the **Runs** view are never touched.

**What a core version may change.** Code that interprets a `core` verb structurally — the schema,
both validators, layout and the runner — matches the exact `verb@N` versions it implements, so a
later `core` version may change shape, and a version nothing implements is an unknown Component.

**Hosts migrate their stored definitions.** A stored definition with a bare verb is invalid, and
the designer's reconciliation does not invent a version for one. As with ADR-0014, there is no
fallback spelling.

## Considered options

- **A `version:` key beside `use:`, or a version table in the Run State.** Splits one identity into
  two halves every lookup needs, and a Run State table is invisible in the definition a person
  reads.
- **Pinning `core.*` by the runner module's version only.** A runner deployed while a run is parked
  changes `core.try`'s behaviour exactly as a new handler changes a Host Component's.
- **Semver versions.** A run can only be pinned to exact behaviour, so a minor version that may
  change behaviour pins nothing.
- **Upgrading on the user's first edit, or at Publish.** The first folds a behaviour change into an
  unrelated edit; the second publishes versions nobody looked at in the Draft.
- **Upgrading once, when the Draft is created, with Undo.** Undo, a Restore or a Text Mode edit
  could then put old versions back into a Draft, and what the next Publish runs would depend on the
  route the document took.
- **Skipping a Step whose upgrade breaks its Contract.** One stale Step would hold the whole Draft
  back, and a Draft would ship a mix of versions.
- **`@N` inside each Function call.** Every call a user types by hand would be invalid until written
  with a version, or the designer would rewrite text the user wrote, and both generated parsers
  (ADR-0008) would change grammar.

## Consequences

- A Host that changes a handler's observable behaviour registers a new version beside the old one
  and keeps the old one until nothing uses it. Deciding when nothing does is the Host's.
- The runner carries one implementation per supported `core` version.
- Opening a Draft can leave it with problems it did not have; the notice and the problem markers
  are how the user finds them.

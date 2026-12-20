# Hatua

An embeddable workflow designer. Hatua edits and renders workflow YAML inside a **Host**
application; it has no runtime, no storage and no server of its own.

It is not, however, front-end only: Hatua also ships SDKs so a **Host**'s runner can read the same
contract and evaluate the same **References** the builder wrote. The designer and the SDKs never execute a
workflow; a **Runner** is a separate library a **Host** adds when it wants to.

## Language

**Workflow Definition**:
The declarative description of a workflow — its steps, the mapping between one step's typed outputs
and the next step's inputs, branches and loops. Read *and* written by Hatua.
_Avoid_: workflow, spec, pipeline, DAG

**Workflow Execution**:
The record of one past or in-flight run of a **Workflow Definition**, rendered as run history. The
**Runner** produces one for each run, and a **Host** may also hand one in from its own runner. Hatua
only reads it.
_Avoid_: run, history, trace, instance

**Host**:
The application embedding Hatua. Owns the **Workflow Definition** file, its storage, the
**Component Manifest** set, and the runner that executes workflows. Hatua is a guest in it.
_Avoid_: consumer, client, parent app

**Runner**:
The program that executes a **Workflow Definition**, calling for each **Step** the handler a **Host**
registered for its **Component**. Hatua ships one, separate from the SDKs, so that reading and
validating a definition never carries execution with it — the SDKs themselves never execute. A Runner
produces a **Workflow Execution** for each run. A **Host** builds one, starts it, and submits
definitions to it; the Runner schedules the runs, wakes the ones that wait, and supplies the walk and
the record of it. The code behind a **Component** or a **Function** is the **Host**'s.
_Avoid_: engine, executor, interpreter

**Wait**:
A **Step** that parks its run until a time (`core.wait`) or until a **Signal** arrives
(`core.signal`). The run is `waiting` while it is parked: no worker holds it, no **Execution
Session** is open, and any worker that serves the same **Store** can carry it on when the **Wait**
ends. A **Signal** that no **Wait** has asked for yet is kept, never applied early.
_Avoid_: sleep, pause, suspend, hold

**Signal**:
A named message with a payload a **Host** sends to one run, from whatever mechanism it has. The
oldest **Signal** of a name satisfies the next `core.signal` **Step** that waits on that name, and its
payload becomes that **Step**'s output.
_Avoid_: event, webhook, message, trigger

**Run State**:
What a **Runner** persists of one run so a worker that did not start it can carry it on: step
outputs, the variables of the root **Board** and of each **Block** call in progress, the decisions
the run took (the instant it runs at, the **Branch** a **Fork** chose, the list a **Loop** resolved,
what a **Try** caught), the **Trigger**'s payload and the **Run Context**. The **Runner** owns it and
a **Store** keeps it whole, opaque beyond its version. It is how a resume skips what already
succeeded; it is not a **Workflow Execution**, which is the derived record a person reads.
_Avoid_: checkpoint, snapshot, cursor, session state

**Checkpoint**:
What one **Step**'s handler persists to continue that **Step** after an interruption — the index of
the last item whose API call succeeded. The handler owns it and the **Runner** never looks inside:
it is deleted when the **Step**'s success is committed and kept when the **Step** fails or is
interrupted. One per **Step** position, so each loop pass and **Block** call has its own. It is not
the **Run State**, which is the engine's and holds every **Step**; the word names only a node's own
progress.
_Avoid_: run state, snapshot, savepoint, progress

**Execution Session**:
One worker's exclusive hold on one run's execution, taken from the **Store** for a time to live and
kept by renewal. It is how a stale worker is stopped early; what keeps it from corrupting the run is
the version every commit is checked against. Losing it ends the run, and the run can then be resumed
by a worker that takes the session. It is not a **Draft**'s editing claim, which belongs to the
designer.
_Avoid_: lock, lease, run lock, ownership

**Store**:
The port a **Host** implements so a **Runner** can keep **Run States**, the journal,
**Checkpoints** and the **Signals** sent to a run in whatever backend the **Host** already runs, and
can find the runs that are ready to continue. A run is reached only through an
**Execution Session**, and the **Store** itself encrypts nothing. Hatua ships an in-memory one and no other: the
**Host** owns storage.
_Avoid_: database, repository, persistence layer, backend

**Sealer**:
The port a **Host** supplies so a **Runner** can persist a **Secret** field's value without its plaintext: the
**Runner** seals the value before it saves and opens it after it loads, bound to the run and to the field it sits in, so
it opens in no other run and no other field. Hatua ships a default
that needs keys; a run with a **Secret** and no **Sealer** is not persisted. It is not the **Store**, which keeps what it is given and encrypts nothing.
_Avoid_: encrypter, vault, key store

**Secret**:
A field a component declares as `secret`: a literal the author types and no run may persist in plaintext, such as a
token or a password. It is a kind of field, not a kind of value, so the **Runner** seals it where a manifest
declares it and nowhere else.
_Avoid_: credential, password field

**Observer**:
What a **Host** registers with a **Runner** to be told, as a run proceeds, that the run, a **Step**, an
attempt of a **Step** or a **Checkpoint** started, ended or was saved. It is told identity, status,
timing and error, never the data a run handled, and it cannot change a run's outcome. It reports
live; it is not a **Workflow Execution**, which is the record a person reads afterwards, nor a
**Store**, which keeps what a run needs to resume.
_Avoid_: listener, hook, subscriber, tracer

**Execution context**:
The node of the vipengele platform's hierarchy of units of work that a **Runner** starts for each
run and for each **Step** under it, carried in the `context.Context` its code is handed and written
into every log record. It names one unit of work and joins its records to those of the services it
calls. It is not the **Run Context**, which is the **Host**'s data a **Step** reads as `run.<k>`, and
not a **Workflow Execution**.
_Avoid_: trace, correlation, request context

**ResourceGuard**:
What a **Host** registers a resource behind, so a **Component**'s handler reaches it only through a
**Lease**. A guard mediates access; limiting how many hold the resource at once is one policy it may
apply, and a guard that applies none is still a guard. The resource is named by a typed key the
**Host** declares once, never by a string.
_Avoid_: limiter, semaphore, pool, rate limit

**Lease**:
One holder's admission to a resource, given by its **ResourceGuard**, for exactly one handler call:
it is renewed while the handler runs and released when it returns, and never spans two **Steps**.
It can be lost mid-call, which cancels the handler's context. It is not an **Execution Session**,
which belongs to a run rather than to a resource.
_Avoid_: lock, token, permit, handle

**Component Manifest**:
The declaration of a step or trigger type available to a **Workflow Definition** — its identity and
its typed input and output contract. The SDKs ship the manifests for every `core.` verb; a **Host**
declares the rest, under `component.`. Hatua never invents a **Host**'s. One entry declares one
**Component Version**, so a Component a run may still use has an entry per version.
_Avoid_: node type, block, plugin, component spec

**Canvas Mode**:
Editing a **Workflow Definition** graphically — adding, moving and configuring **Steps** on the flow
map, and mapping outputs to inputs. There is nothing to *connect*: reachability is nesting, so the
canvas has no connect affordance, no exit handles and no endpoint a user can attach anything to. It
does draw a line between one **Step** and the next, which is a different claim — the line is chrome
that says "then", carries no data, and is derived from the tree like every other position on the map.
One **Board** is drawn at a time; a **Block** call is a doorway into another, never its body expanded
in place.
_Avoid_: visual mode, graph editor, builder, drawing connections

**Text Mode**:
Editing the same **Workflow Definition** as raw YAML text inside Hatua's own UI. It takes the whole
screen, because the state it exists for is the one where every other surface is empty: a **Draft**
that is not a **Workflow Definition** yet is still open and still editable here, and this is the only
surface it can be repaired on. What is typed is the file, so a text edit may leave the document
unreadable everywhere else; what it may not change is which version the **Draft** is, which Hatua
owns.
The control that opens it reads **YAML**, and the landmark answers to the same word: *Text* is
ambiguous on a canvas, where it reads as "add a text box" first. The concept keeps its name here —
a rendered label and a domain term are allowed to differ, the way the **Data** panel announces
itself as **References**.
_Avoid_: code mode, source view, raw editor

**Runs**:
The view that lists a workflow's **Workflow Executions** and draws one on the flow map against the
version it references, resolved from the **Host**. Chrome — a peer of **Canvas Mode** and **Text
Mode**, and a way of looking rather than anything a **Workflow Definition** holds. Nothing in it is
editable: an execution is history, and the definition under it is a version Hatua may not change.
The view is not the records it lists, and the word names only the view — one record is a **Workflow
Execution**.
_Avoid_: history, traces, executions, the run viewer

**Step**:
One node of a **Workflow Definition** — an instance of a **Component**, carrying an `id` that is
stable and unique within its **Board**, a display name, and its field values under `with:`. Steps
form a *tree*, nesting through branches and loops; they are never an arbitrary graph.
_Avoid_: node, task, action, block

**Board**:
One drawable **Step** tree together with the root that gives it its parameters — the *root Board*,
whose root is the **Triggers**, or a **Block**'s, whose root is its declared contract. A
**Workflow Definition** holds one root Board plus one per **Block**. A Board is the unit scope is
computed against: a **Step** sees only what its own Board offers, plus the **Run Context**, which is
the one thing every Board shares. **Canvas Mode** draws one at a time.
_Avoid_: canvas, graph, sheet, scope

**Segment**:
A contiguous stretch of sibling **Steps** in one region of one **Board** — what the canvas selects
when more than one **Step** is picked, and what extraction turns into a **Block** (ADR-0018).
Contiguity and one region are not a check applied afterwards: a Segment is the only shape the
gesture can build, so there is no selection an action taking one has to refuse. A Segment of one is
a Segment, because a single container together with its whole body is the flattening case a
**Block** exists for.
It is a *structural* noun and not a piece of chrome: a Segment is a fact about where Steps sit, so
the same three Steps are the same Segment whether or not anyone has highlighted them. What is
highlighted is a **Selection**, which holds one.
**Not a *run*.** `run.` is a namespace root, the **Run Context** is the scope every **Board**
shares, and a `run` **Link** on the flow map is the gap *between* two Steps — the near-opposite of a
Segment, drawn on the same surface. A **Workflow Execution** refuses the word for the same reason.
_Avoid_: run, span, slice, range, stretch, sequence

**Selection**:
Which **Steps** on the **Board** on screen are picked out, always a **Segment** and never a loose
set. Chrome, like the viewport and which **Board** is open (ADR-0016, ADR-0017): it names Steps, it
is held per **Board**, and it never reaches the **Workflow Definition**.
_Avoid_: highlight, focus, active steps, marked

**Component**:
A step *type*, addressed by a verb whose root says who declares it — `core.fork` is Hatua's,
`component.email.send` is a **Host**'s, `block.archive_entry` is this document's. A **Step** is an
instance of one. Adding a Host component is adding a **Component Manifest** entry; no screen-level
code follows. A `core.` or `component.` verb is always written with its **Component Version** —
`core.fork@1` — and a person building a workflow never sees the suffix outside **Text Mode**.
_Avoid_: block, plugin, node type, activity

**Component Version**:
The `@N` a `core.` or `component.` verb is written with, a positive integer that names one frozen
behaviour and **Contract** of that **Component**. A change a run could observe is a new version
declared beside the old one, never an edit to it, so a **Workflow Execution** that stops and resumes
runs what it started with. A **Block** has none: the definition's own version pins it. A **Draft**
is always held at the highest version the **Component Manifest** set declares, however an older one
reached it; a **Published Version** keeps the versions it was published with (ADR-0041).
_Avoid_: revision, release, semver, component release

**Function Lock**:
The `functions:` table of a **Workflow Definition**, pinning every **Function** it calls to a
version — what a **Component Version** is to a **Step**, kept beside the calls rather than in them so
an **Expression** stays as typed. The designer maintains it; it is never edited on the canvas.
_Avoid_: lockfile, function versions, imports

**Template**:
The whole value of a mappable field — literal text with **Expression** holes in `{{ … }}`. What the
evaluator is handed, always together with the type the field expects it to produce.
_Avoid_: interpolation, string template, format string

**Expression**:
The code inside one `{{ … }}`, evaluated to a single typed value. A **Reference** is its simplest
form; the rest of the language exists so a **Template** can choose, compare and reshape without the
**Host** writing code.
_Avoid_: formula, script, code, binding

**Reference**:
An **Expression** that is exactly one path, reading an earlier **Step**'s output, a **Trigger**'s
payload, or a variable — `{{steps.s2.messages[].subject}}`, `{{triggers.nightly.triggered_at}}`,
`{{var.digest_to}}`. Every path begins with one of six roots — `run.`, `triggers.`, `params.`,
`steps.`, `var.` and the built-in `TRIGGER` — so a name a user chooses always sits below a root and
can never collide with one. Stored verbatim in the YAML, so a **Step** can be renamed without
breaking one.
It is a *shape*, not a syntax: no marker distinguishes one, so what makes a **Reference** special is
that it names a value and nothing more — which is exactly what lets the builder draw it as a pill
the user can retarget. There is no "workflow input": a **Trigger**'s declared outputs are the
parameter contract.
_Avoid_: binding, interpolation, variable

**Function**:
A named operation an **Expression** may call, always as `namespace.name(…)` — `dt.now()`,
`text.upper(s1.subject)`. Hatua ships a core set and a **Host** declares its own in a function
manifest; the format is identical and the only difference is who wrote the file. Hatua never
implements a **Host**'s function: it reads the signature so the builder can offer and check it, and
the **Host**'s runner supplies the code. The `(` is what distinguishes a call from a path, which is
why a namespace needs no reserved word and a step may still be called `crm`. A call is written
without a version; the definition's **Function Lock** says which version runs.
_Avoid_: helper, macro, formula, built-in

**Slot**:
A named **Template** together with the type it must produce — `{name: "to", template: "{{
var.digest_to }}", expectedType: text}`. It names the *place* something is resolved into, which is
what distinguishes it from the **Template** it holds. **The type is never inferred from the
expression**, and it comes from one of three places: the **Component Manifest**'s field, a
declaration in the document (a **Block**'s `params`/`outputs`, a **Variable**'s `t`), or the
language — a **Branch**'s `when` and a **Repeat**'s `until` are boolean because a condition is.
_Avoid_: binding, target, assignment, field value

**Contract**:
What something declares it takes and what it publishes — each side a list of declarations, and each
declaration a key, a friendly label and a declared type. A **Block**'s is its `params` and
`outputs`; a **Component**'s is declared by its **Component Manifest**; the root **Board**'s is its
**Triggers**, whose declared outputs are the workflow's parameters. A **Board**'s root *is* its
contract, which is why one screen edits the **Triggers** at the root and a **Block**'s `params` and
`outputs` inside one — they are the same slot.
It is what lets a **Block** be reached from many call sites while scope stays an exact walk: a Block
reads only what it declares and publishes only what it declares, so there is nothing to work out
from the paths that arrive.
_Avoid_: signature, interface, schema, API

**Variable**:
Named mutable state declared under a **Board**'s `vars:` and read anywhere on it as `{{var.<key>}}`,
regardless of where it was written — which is what lets a **Repeat**'s body carry something back to
a **Step** that runs before it. **Its type is declared, in `t`, never read off its value**: `value`
is only the *initial* value, because `core.set_var` writes the same variable from a **Step**. A
Board's variables are its own — the workflow's at the root, a **Block**'s inside one, rebuilt on
every invocation — so a `core.set_var` can never reach out of the Board it is on.
_Avoid_: state, global, parameter, field

**Mapping**:
A **Step** (`core.map`) whose outputs are the entries the user wrote into it rather than anything
its **Component Manifest** declares. It is the one verb Hatua interprets structurally by reading a
field's *value* rather than a position in the tree — `core.fork`, `core.for_each`, `core.repeat` and
`core.try` are all read from where their children sit. Each entry is a key, a **Template** and a declared type, so a downstream
**Step** addresses `{{steps.s8.headline}}` and type-checks against it like any other output.
_Avoid_: transform, set variables, assign, formula step

**Block**:
A named, reusable sequence of **Steps** declared once in a **Workflow Definition** under `blocks:`
and invoked as `use: block.<slug>`, taking declared parameters and publishing declared outputs via
`core.return`. It is what serves reuse and what keeps a deep workflow readable — extracting one
flattens the tree exactly as extracting a function does. A **Block** is reachable from many call
sites without making the model a graph, because it reads only what it declares: its own **Board**
and the **Run Context**, never the workflow's **Triggers** or variables. A Block may call a Block;
recursion is refused.
_Avoid_: subflow, subroutine, group, macro, function

**Fork**:
A container **Step** (`core.fork`) holding two or more **Branches**. Every Branch whose `when` holds
runs, and a Branch with no `when` always runs. A Fork runs them at the same time unless it is set
not to, in which case it runs them one after another in declaration order.
_Avoid_: conditional, switch, if-node, gateway

**Branch**:
One labelled child path of a **Fork**, with an optional `when` condition and its own nested steps.
Order decides the sequence of a Fork that is not concurrent, and which Branch's write to a variable
wins at the join.
_Avoid_: path, case, leg

**Repeat**:
A container **Step** (`core.repeat`) that runs its children, then evaluates its `until` condition,
and runs them again while that is false. **The body always runs at least once**, which is what
distinguishes it from `core.for_each` — a list may be empty — and what lets one discharge a
**Block**'s obligation to reach a `core.return`. `until` sits beside `steps:` rather than under
`with:`, because a **Component Manifest** field carries a rendering kind and cannot say "a
**Template** that must produce a boolean". It binds nothing: a counter is a **Variable**, written
by `core.set_var`. Nothing in the document bounds the iterations — a runner imposes its own ceiling.
_Avoid_: while, do-while, until-loop, retry

**Try**:
A container **Step** (`core.try`) with **two** child regions where every other container has one: a
protected body under `steps:`, and a fallback under `handler:` that runs if the body fails.
**Wrapping a region is retry of that region and fallback**, so one verb serves both; retrying a single **Step** is that **Step**'s **Policy**. The two
regions are *siblings* — the body cannot see the handler, and the handler cannot read the body's
**Steps**, because which of them completed before the failure is not a fact the document holds. Its
retry policy lives under `with:` as ordinary **Component Manifest** fields, because a count and a
delay are numbers and `number` is a mappable field kind — the argument that put a **Repeat**'s
`until` beside `steps:` was about booleans and does not reach here. It discharges a **Block**'s
obligation to reach a `core.return` only when *both* regions return. Error-type matching needs no
matcher: a **Fork** inside the handler branches on the failure's `type`.
_Avoid_: catch, rescue, error handler, on-error branch

**Policy**:
The retry and timeout a **Host** **Component** **Step** declares beside `with:`, under `policy:`:
how many attempts its handler gets, the delay between them and a deadline on each. It is a
structural key and not a **Component Manifest** field, because `with:` belongs to the Component and
a Policy belongs to every Component alike. A `core.*` or `block.*` **Step** carries none: control flow is not
retried in place. A handler ends the retrying early by marking an error non-retryable; a **Try**
around the **Step** sees the failure only once the **Policy** is spent.
_Avoid_: retry config, retry options, resilience

**Outcome**:
The payload a **Workflow Execution** ends with, set by one of three terminal **Steps**: `core.end`
ends it succeeded and carries an *outcome*, `core.fail` ends it failed and carries a message and a
payload that an enclosing **Try** can catch, and `core.stop` ends it failed the same way but that
nothing can catch. All three end a path: no **Step** after one of them can run, and a **Block**
path that reaches one needs no `core.return`. A payload is a mapping of typed entries, written the
way a **Mapping** writes its own. A failed **Workflow Execution** carries the same payload in its
error, so a **Host** reads how a run ended from the record and not from its **Steps**.
_Avoid_: result, return value, exit code, abort, terminate

**Binding**:
A name a container puts into the scope of the children it owns — a **Loop**'s `item`, a **Try**'s
`error`. **A binding is an output of the container Step itself**, read as
`{{steps.<container id>.<k>}}`, which is one mechanism rather than two and costs no namespace root
and no bare token: ADR-0014 closed the roots precisely so a structural idea could not take a word
away from users, and a **Step** id already sits one segment below `steps.`. Nesting needs no
shadowing rule, because two containers are two Step ids.
_Avoid_: variable, loop variable, context, implicit

**Item**:
A **Loop**'s **Binding**: one element of the list its `list` field names, read as
`{{steps.<loop id>.item}}`. Declared `t: item` in the **Component Manifest**, which is the one type
whose meaning depends on the **Step** declaring it — the shape is not in the manifest at all, but is
resolved by following `list` to its source output's `of:`. Where it cannot resolve, `item` stays
`item` and matches anything, and the wrongness is reported against the *list* rather than guessed
into a shape.
_Avoid_: element, current, each, loop var

**Derived Layout**:
The rule that a **Step**'s position on the flow map is computed from the tree on every render and
never persisted. This is what guarantees a hand-edited **Workflow Definition** and the map can never
disagree.

A **Placement** is one Step's box on the map, named by the **Board** it is on and its id together —
never by a bare id, which two **Blocks** may share. The map is laid out one **Board** at a time
(ADR-0013), and what it takes besides the Board is which containers are drawn collapsed: chrome, the
one input that is not a function of the document, and the reason the totals describe the map that is
actually on screen rather than one with folded regions counted into it.

Cards are not all of it. A **Link** is one gap — where the flow leaves one thing and arrives at the
next, and where a Step goes if one is added there; a **Band** is one child region's extent; a **Nest**
is one container **Step**'s regions taken together; a **Join** is where a **Step**'s sibling regions
come back together. All four are computed here, because the canvas draws what it is handed and works
nothing out for itself. That is what makes the rule checkable rather than merely stated: a region with
nothing in it has no card to infer a box from, so a canvas without a Band would have had to invent
one.

A **Band** and a **Nest** are two extents and not one. A `core.try` owns two regions, so it has two
Bands — the protected body and the handler — and one Nest around both. Only the body is protected, so
a single extent would have to claim either too much or too little. A container with one region still
has both: the same shape at every arity is what makes a **Fork** stop being a special case, and a
Step's **Join** falls inside its Nest because where its regions converge is that Step's business.
_Avoid_: Nest as a verb for what ADR-0013 calls nesting — the extent is the noun; container frame;
group; scope, which is what a **Step** can read

**Sibling regions** are drawn as columns and converge on a **Join** — a **Fork**'s **Branches**, and a
**Try**'s body and handler alike. They are siblings in the same sense the scope rule already uses:
neither can read the other, and the flow leaves the **Step** through one of them. What differs between
a **Fork** and a **Try** is *what decides which region runs* — a **Branch**'s `when`, evaluated before
anything ran, against a failure, which is only knowable part-way through — and that is a difference in
what the regions are called, not in what shape they are.

There is **one Link per gap in every step list**, which is one more than the list is long — the same
count `<StepList>` draws between its rows. That is what makes the canvas a surface a workflow can be
built on rather than a picture of one.

Positions are the builder's and nobody else's. A **Host** runner never lays anything out, so this is
the one cross-cutting rule in the repo implemented once rather than in both languages.
_Avoid_: auto-layout as a mere feature name — it is a constraint, not a convenience; node position
as something a document could carry

**Published Version**:
An immutable, numbered snapshot of a **Workflow Definition**, carrying `status: published`. Exactly
one is live at a time; earlier ones become `archived` on the next **Publish** and are retained
because a **Workflow Execution** references the version it ran against.
_Avoid_: revision, release, snapshot

**Draft**:
The single mutable working copy of a **Workflow Definition** — a real version file numbered
`base + 1` and carrying `status: draft`. At most one exists per workflow: two would guarantee the
second **Publish** fails, forcing either a merge or the loss of someone's work. Discarding one frees
its number, because a number only becomes permanent at **Publish**.
_Avoid_: working copy, unpublished version, WIP

**Publish**:
Promoting the **Draft** to a new **Published Version**. The moment a version number becomes
permanent, the outgoing version is archived, and the **Host** rejects the whole operation if the
version the draft branched from is no longer the live one. Conflict is detected here and nowhere
else, because only publish can collide.
_Avoid_: commit, release, deploy, save

**Release**:
Ending an editing session and leaving the **Draft** where it is, for whoever picks it up next. The
claim is given up; nothing about the workflow's versions changes.
_Avoid_: publish, unlock, close, save and exit

**Discard**:
Ending an editing session by throwing the **Draft** away. What the workflow holds is then its live
**Published Version** again, and the draft's number is freed, because a number only becomes
permanent at **Publish**.
_Avoid_: delete, revert, cancel, roll back

**Restore**:
Replacing the **Draft**'s content with an earlier version's. It is an *edit*, not a version
decision: it autosaves like any other change, and it leaves the **Draft**'s own `version` and
`status` alone, so a draft restored from version 3 is still the draft it was. With no **Draft**
open, restoring opens one at `base + 1` first.
_Avoid_: promote (that is **Publish**), revert, roll back, reset

**Preview**:
Reading a version other than the **Draft** on the whole screen, without editing it. Every region
shows the previewed version and nothing accepts a change, because only the **Draft** is mutable. The
session's claim is untouched — a preview is a way of looking, not a way of stopping.
_Avoid_: view mode, read-only mode as a thing the user turns on, checkout

**Trigger**:
What starts a workflow. A **Trigger** is *not* a **Step** — it lives in its own section of the
**Workflow Definition**, and its declared outputs are the workflow's parameter contract. A workflow
may declare several, addressed by name. The two kinds, `core.manual` and `core.schedule`, are
declared by the SDKs like every `core.` verb; a manual **Trigger**'s outputs are the inputs the
workflow declares for it (ADR-0031).
_Avoid_: start node, entry point, event, hook

**Connection**:
A workflow-local name bound to an opaque handle for something the **Host** already connected — a
mailbox, a model. Hatua never establishes one: it has no server, so it can hold no client secret and
receive no redirect. Everything shown about a **Connection** comes from asking the **Host** to
describe its handle.
_Avoid_: credential, integration, account, connector

## Flagged ambiguities

**"Expression" vs "Reference"** — these were one term with the other on its avoid list, which
stopped working the moment `{{ … }}` held more than a path. Resolution: they are now distinct and
nested. An **Expression** is the code inside one `{{ … }}`; a **Reference** is an **Expression**
that is exactly one path and nothing more. The distinction is structural, not syntactic — no marker
tells them apart, and `isReference()` answers by looking at the parsed shape. That is also why the
`REFERENCE_PATTERN` regex was retired: it was a second definition of the same term, and it already
disagreed, matching `{{ a + b }}` and calling the whole thing a path.

**"Reads and writes YAML"** — the root README's phrasing hides that the two payloads flow in
opposite directions. Resolution: a **Workflow Definition** is read and written; a **Workflow
Execution** is only ever read. Never say "the YAML" without naming which.

**"We don't own the file"** — means Hatua does not own its *formatting or lifecycle*, not that it
never writes. Hatua does write **Workflow Definitions**; it must return them with the **Host**'s and
the user's comments, key order and style intact.

**"Drawing connections"** — the **Canvas Mode** entry described a graph editor, contradicting **Step**
and **Derived Layout** in this same file. Resolution: there are no connections to draw. Control flow
is expressed by containers — `core.fork`, `core.for_each`, `core.repeat`, `core.try` — and a **Step**
runs because of where it nests. Reuse is a **Block**, not an edge into a shared node.

That refuses a connection as a *thing in the model*, and ADR-0013 refuses an edge a user can attach
anything to. Neither refuses a plain **line** between two cards, and the canvas draws one: at
`LAYOUT.verticalGap` of 96px, two cards that follow each other read as two unrelated things, and the
line is what says "then". It is chrome the geometry places, it holds nothing, and there is no endpoint
on it for a pointer to grab. Where the flow does something a column cannot say — a **Fork**'s
alternatives, and where they converge — a **Band** and a **Join** say it.

**"Block" the domain term vs the React presentational layer** — a layer of presentational units
(NodeCard, Connectors, RegionBand) shared the word with **Block**, which is the *Flow tab* / `FlowMap`
collision again: one word, two meanings, in one repo. Resolution: the domain term wins. That layer is
`packages/react/src/units/`, and a presentational unit is never called a block.
See [ADR-0013](docs/adr/0013-control-flow-nests.md), which also corrects ADR-0001's reason for the
constraint: cross-links break exact static scope, not derived layout.

**"Release" and "Publish" — the domain's, or the registry's** — this repository also tags versions,
pushes packages to npm and cuts GitHub Releases, and both words mean something there too. The
glossary already owns them: **Publish** promotes a **Draft**, a **Published Version** is what that
produces, and **Release** gives up an editing claim — all about a **Workflow Definition** inside a
**Host**. Resolution: unqualified, both words are the domain terms, always. Repository and build
vocabulary qualifies itself — "GitHub Release", "package release", "published to npm" — and a bare
"release" is never written where a registry sense is meant.

**"Tumika" vs "Hatua"** — the design handoff names the product *Tumika workflow builder* and its
design system *Tumika*. Tumika is a self-hostable personal assistant that runs scheduled routines;
Hatua is this repo, the embeddable builder. Their tokens are byte-identical (ink `#232d47`, accent
`oklch(0.63 0.115 195)`, Space Grotesk), so Hatua's brand is cut from Tumika's system.
Resolution: Tumika is **one possible Host**, nothing more — Hatua ships its own primitives and
depends on no Tumika code (see [ADR-0002](docs/adr/0002-hatua-ships-its-own-primitives.md)). Say
**Host** when meaning "the app embedding Hatua"; name *Tumika* only when meaning that specific
product. The design handoff's instruction to build from "the Tumika component library" does not
apply here.

## Example dialogue

> **Dev:** If someone drags a step on the canvas, do we regenerate the YAML file?
> **Domain expert:** We rewrite it, but we don't get to reformat it. That file might be hand-written
> and sitting in their git repo with comments all over it.
> **Dev:** So a canvas edit has to land as a surgical change to their text, not a fresh serialisation?
> **Domain expert:** Right. And remember they can be editing that same text in our own Text Mode, so
> both directions have to agree.
> **Dev:** And a Workflow Execution — could someone edit one of those?
> **Domain expert:** No. That's history. We render what the Host hands us and that's it.

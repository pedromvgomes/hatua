# The store refuses to publish; the button only says why

[ADR-0009](0009-strict-expression-semantics.md) says errors block **Publish** and warnings block
nothing. Everything needed to enforce that was already in place except the one line that joins it up.
`schemas/definition-diagnostics.yaml` declares `blocks:` per code and its header calls that part of
the cross-language contract, because "a code that blocks Publish in TypeScript and merely informs in
Go would let a workflow publish from one builder and not another". `validity.ts` drops expression
warnings before they can become a `Diagnostic`, saying in as many words that its pass "exists to mark
cards and gate Publish". `ValidationStore` computes `all` and its docstring notes that "the toolbar
counts them".

And then `EditingStore.publish()` took the current text and called the port.

> **`publish()` refuses.** A document that does not project is never published, and neither is one
> carrying a blocking diagnostic. The toolbar's job is to say why, not to decide.

## Why not the button

Disabling the control is the cheap answer and it is an **affordance**, which is a different kind of
thing from a **guarantee**. They fail differently, and that is the whole argument: an affordance can
be absent — a Host composes its own toolbar, or writes its own Publish control, or mounts
`<TopBar>` nowhere at all — and the document must still be safe. `@hatua/services` is a published
entry point, so `createEditingStore` is one import away from any Host that wants it.

The maintenance shape is worse than the immediate hole. A rule that lives in a button is
re-implemented by the next surface that grows a Publish control, and forgotten by the third.

Both ship. The store refuses, and the toolbar disables nothing.

## Why the button is not disabled either

It stays live and **answers**. Pressing Publish on a workflow with problems opens the list of them,
each row navigating to the thing it is about where there is something to navigate to.

`units/SegmentBar` already makes this argument for extraction over a **Return**: a control that
disappears, or that greys out without saying why, "would leave the reader with no way to learn what
they did", and `aria-disabled` is used there rather than `disabled` precisely so the explanation is
reachable by the readers who most need it. A gate the user cannot interrogate is a gate they route
around by guessing.

The count is shown before anything is pressed, so the answer is available without the click too.

## The two layers, and why the split is real

**A document that does not project is refused unconditionally.** The editing store already computes
`definition` and `invalid` in `commit()`, so this costs no dependency, no injection and no wiring. It
holds for every Host in every configuration, including one that builds the store by hand. Publishing
something that is not a **Workflow Definition** is indefensible under any reading.

**So is a schedule a runner would refuse.** A missing cron, a cron that cannot be read and an unknown
time zone are decided by the document alone, so they belong to the floor too, raised by the same
`@hatua/model` rules and carrying the same diagnostics the gate would. They run after the gate, whose
answer already includes them, so a Host with a catalogue sees every blocker together and each one
once.

**The diagnostic gate is injected**, because it genuinely needs the catalogue, which the editing store
does not hold, and a Host that builds the store by hand may supply no gate. Confining "can be absent"
to the half that unavoidably depends on the catalogue is what stops the floor from being unwirable.

## What happens when validation cannot answer

| State | Publish |
| --- | --- |
| `definition` is null | **refused** |
| a schedule has no cron, an unreadable one or an unknown time zone | **refused** |
| catalogue still arriving | **waits**, then refuses if it never arrives |
| catalogue **failed** | **refused** |
| `connections: 'pending'` | **waits**, then proceeds with two codes unchecked |
| `connections: 'undescribed'` | **proceeds**, two codes unchecked |
| no gate, or no `ValidationStore` at all | **proceeds**, floor only |

The two `waits` follow `validation.ts`, which already says of `pending` that "it will, so a Publish
gate may wait" — so the gate is `async` and the waiting is its business rather than `publish()`'s.

**The wait is bounded, and only this half of it is.** "It will reply" is true of a Host that replies;
one whose manifest fetch hangs leaves the catalogue loading for the life of the page, and a gate
waiting on that never answers — so the press is never heard back from and every control that a press
disables stays disabled. Giving up costs nothing: no claim is spent and the port is never called while
the gate waits. Waiting on `port.publish` is different in kind — the write is in the Host's hands, and
no local timer can un-make it — so that wait stays unbounded.

**Whether the rules RAN is the question, and `ready` is what answers it.** A catalogue that arrived
leaves a real list, and one still missing a Connection's type leaves exactly the two codes
`undescribed` leaves — so that narrows. A catalogue that never arrived, whether because the wait ran
out or because the fetch failed outright, leaves a list that ran nothing, and an empty list is
indistinguishable from a clean workflow at the only call site there is. Both refuse, and for one
reason rather than two: a slow Host and a broken one leave the same silence, and neither is the
silence ADR-0022 is about.

**That silence is different from a Host that wires no `ManifestSource`.** That Host is correctly
configured: its catalogue is ready from the start and holds the core manifests, so the rules run and
the gate applies. A `component.*` **Step** or **Trigger** is declared by nothing there, is reported as
not available, and blocks **Publish**. A Host which wires a source and cannot serve it has a failed
catalogue, and reading that as an empty list of diagnostics would let a manifest endpoint returning
500 publish a workflow against which nothing had been checked. `undescribed` is a question nobody
can ever answer, so proceeding is the only alternative to never publishing at all. A wait that ran out
is a question that has not been answered *yet* — and an unchecked workflow's diagnostic list is empty,
which is indistinguishable from a clean one at the only call site there is. So the gate rejects, the
press is answered, and asking again is the way through. A Host that is merely slow is the reachable
case rather than the exotic one: the catalogue fetch starts when the bar mounts, so a cold endpoint
and a user who presses **Publish** inside the window is all it takes.

The two `proceeds` follow [ADR-0022](0022-validation-may-be-told-what-only-the-host-knows.md): an
absent answer **narrows** the check and never withholds it. The alternative is that a Host which
wired no `ConnectionSource` — a correct configuration, not a broken one — can never publish
anything, which is a worse failure than an unchecked code. The last row is the same rule at its
limit: an editing store built without a gate, or a gate with no `ValidationStore` behind it, publishes
against the floor alone — a document that projects, and schedules a runner can read.

## Why the gate is late-bound

`ValidationStore` is built **from** `EditingStore` — it subscribes to it — so `publish()` cannot
simply read it.

The knot unties on a distinction: validation needs the editing store *continuously*, while publish
needs validation *once, at click time*. Late-binding the half that is only needed later is enough,
and a stable object reading a ref is the ordinary React expression of it.

The ref is not decoration. `HatuaProvider` keys the editing store on `[workflowSource, workflowId]`
and nothing else, deliberately: rebuilding it disposes the lease and re-claims the **Draft**. Any
wiring that puts the validation store in that dependency list makes *swapping the connection
describer reopen the document*.

That single constraint rules out the three obvious alternatives:

- **A `createWorkspace(ports, workflowId)` factory** owning the wiring internally. It reads well and
  collapses four independent memo boundaries into one — the lease hazard, arrived at from the other
  side.
- **Injecting the manifest and connection stores and re-running `validateDefinition` at publish
  time.** This one really does avoid the cycle, since neither store depends on editing. It still hits
  the lease hazard, and it writes the `indexManifests` / `manifestsIn` / `contextKeysIn` composition a
  second time — two answers to a question `createValidationStore` exists to answer once.
- **`publish(blockers)` taking them as an argument.** Caller-supplied is caller-omittable, which is
  the guarantee this ADR exists to establish.

Reading the memoised store also buys something the recomputation would not: publish and the canvas
markers can never disagree about what is wrong, because there is one answer.

## Consequences

- **`publish()` rejects rather than returning a result.** `PublishBlocked extends Error` carries the
  diagnostics, modelled on `ExpressionError` and for its stated reason — it reports every failure
  together, because "a user fixing one field at a time is a user running the workflow five times to
  find five mistakes". A `Result` return would make every `await store.publish()` wrong, and
  rejection is already how `requireToken()` refuses.
- **The gate is an affordance-free guarantee.** Nothing about it requires a toolbar, and a Host that
  never mounts one still cannot publish a broken workflow.
- **A user-initiated resume is not the retry ADR-0005 forbids.** `halt()` refuses to retry
  automatically, correctly: a Host that has said no "will not become true again by asking harder".
  But `reopen()` — the only exit that existed — calls `openDraft()`, which discards the in-memory
  document that [ADR-0005](0005-hatua-owns-versioning-hosts-own-storage.md) promises to keep. So
  `resumeSaving()` asks the Host to renew the claim, and clears the halt only once it says yes. One
  press, chosen by the person whose work it is, is a different act from a timer.

  **It renews rather than simply writing again**, because the halt it answers is most often a refused
  RENEWAL — which fires on a timer, and therefore while nobody is typing. A resume that went straight
  back to the write queue would find the document already level with the Host, report `saved`, and take
  the control off screen having verified nothing at all; the lease would then lapse a few seconds
  later. The renewal is what re-checks the claim, and anything outstanding is written once it holds.
- **The conflict a Host reports is rendered, not diagnosed.** `WorkflowStore.publish` rejects with a
  plain `Error` and carries no code, so Hatua cannot tell "someone else published" from "your claim
  was taken". Both surface as the Host's own message with a way to try again. A typed conflict on the
  port would change a contract the Go SDK shares and is not decided here.

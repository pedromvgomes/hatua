# A concurrent fork is bounded per fork and fails on its first outcome

A `core.fork` without `concurrent: false` runs its selected Branches at the same time
([ADR-0039](0039-a-fork-runs-every-branch-whose-condition-holds.md)). The runner
([ADR-0030](0030-the-runner-is-its-own-module.md)) runs each Branch on a goroutine, and this
records what bounds them, how they end, what they merge and how a run stopped inside one resumes
([ADR-0035](0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)).

## Decisions

**The bound is per fork.** `WithMaxConcurrentBranches` is how many Branches of one fork run at
once. A Branch that holds a slot never needs one for a fork nested inside it, since that fork has
slots of its own, so nested forks cannot deadlock on each other. The default is 8,
`DefaultMaxConcurrentBranches`, not `GOMAXPROCS`: a Branch spends its time waiting on a Handler's
I/O, and a default that follows the machine makes the same run behave differently between hosts. A
bound below 1 is refused by `NewEngine` with `ErrMaxConcurrentBranches`.

**The run has a Branch budget that nothing waits for.** A per-fork bound does not bound the run:
the validator refuses only cycles of Block calls, so Blocks b1..b10 each holding a concurrent fork
of 8 Branches that call the next Block would start 8^10 goroutines and Handler calls at once.
`WithMaxRunBranches` is how many Branch goroutines one run keeps alive at once, across every fork
it reaches; the default is 64, `DefaultMaxRunBranches`, and a budget below 1 is refused by
`NewEngine` with `ErrMaxRunBranches`. A Branch takes a token after its fork's slot, without
waiting: when none is free it runs on the goroutine walking its fork, holding its slot, and that
fork starts its next Branch once it returns. So a nested fork under a spent budget runs its
Branches itself, one after another, and always progresses. The goroutines running Steps are the
run's own walk and at most the budget's Branch goroutines, so at most budget + 1 Handlers of one
run are in flight at once. A Branch run on the walking goroutine is one more Branch of its fork: it
holds a slot, merges in declaration order and fails the fork as any Branch does, and a Branch after
it that waits for a slot never starts once a sibling has failed. The Branches of a concurrent
fork may overlap in time but are never guaranteed to: Branches beyond the per-fork bound wait for a
slot, and a Branch that finds the run's budget spent runs on the goroutine walking the fork before
its later siblings start. So a Branch must not wait on a sibling's progress (a Handler polling for
an effect a sibling's Handler produces, or a rendezvous between siblings); one that does blocks
until the run's context ends.
A Branch run on the walking goroutine delays the Branches declared after it until it returns,
even when a token frees up elsewhere in the run meanwhile, so a long one makes the fork take about
the sum of its Branches' durations rather than the longest.

**The first outcome by time wins.** The first Branch to fail, or to panic, fails the fork and
cancels its siblings with the fork's own cause; a later error, a sibling's cancellation included, is
discarded. The one exception is an uncatchable error a Branch raised itself: a breached repeat
ceiling, a `core.try` above the most attempts, the run's own `core.stop` or its own lost Session. A
Branch past its last cancellation check can raise one after a sibling's catchable failure, and the
fork then fails with it in place of that failure. Of two uncatchable errors the first stays, and a
panic wins over every error. Holding strictly to the first outcome would let a `core.try` around the
fork retry or handle the catchable failure, and carry on a run that
[ADR-0013](0013-control-flow-nests.md) says nothing carries on. A sibling's
cancellation is excluded although nothing in its Branch catches it: preferring it would make every
failed concurrent fork uncatchable.

**Cancelling siblings is not cancelling the run.** A sibling's interrupted Step is recorded failed
with a message naming the sibling's failure, a `core.try` around the fork continues, and a Branch
still waiting for a slot never starts and is recorded skipped. A Handler cancelled this way sees
its context end, as for any cancellation.

**A failed fork merges nothing.** A concurrent fork that fails leaves the Board's variables as they
were before it, the Branches that finished included, so a `core.try` around it continues from a
state that does not depend on which Branch got furthest. A failed sequential fork keeps the writes
of the Branches before the one that failed, because they ran in a fixed order and finished first.

**The join merges in declaration order, last wins.** Each Branch works on its own copy of the
variables as they stood when the fork started, and on success the copies merge into the Board in
declaration order, whichever finished first. Each Branch's trace joins the fork's in declaration
order.

**Each Branch walks on its own state.** The walk state is per Branch. The persister and the record
are shared behind locks, and one commit lock is held across `Session.Commit`, so one
slow commit stalls the other Branches' commits. That is accepted: a commit is bounded by the session
TTL. The record's lock is held while its emit runs, so an emit that blocks holds up every Branch of
a concurrent fork in the run at its next record change. A Host doing slow work in emit hands the
copy off, through a channel or a queue.

**A Branch's panic is raised again.** It cancels the siblings as a failure does, and once every
Branch has returned it is re-raised on the goroutine walking the fork. The engine recovers
nothing.

**`core.end` and `core.return` are refused in a concurrent Branch.** The SDK's validation refuses
them ([ADR-0039](0039-a-fork-runs-every-branch-whose-condition-holds.md)), so which one ended the
run never depends on timing.

## Persistence and resume

A concurrent fork's `ForkState` records the Branches it selected, the Base (the Board's variables as
the fork started) and a concurrent marker, and no `Next` cursor: Branches finish in no order, so
there is no position to continue from. It stores no variables of any Branch. A commit is made under
one lock for the whole run, so a sibling's commit can snapshot a Branch between a `core.set_var`'s
write and the commit of its success: a stored snapshot can be ahead of the committed outputs, and
no resume could read one safely.

Resume runs every selected Branch again from the Base, evaluating no `when`. Within a Branch it
replays a Host Step from the journal and executes every `core.set_var` again, in declaration order.
A `core.set_var` records no output, so the Base and the replayed outputs are the only record of a
Branch's writes. The Branch's variables come out as an uninterrupted run's whenever each `core.set_var` expression is a function of
the Base and the outputs replayed before it.

Resume refuses with `UnresumableBranchError`, before any Step runs, a Branch that holds a
`core.repeat`, `core.for_each`, `core.try`, nested `core.fork` or Block call in progress whose
progress contains a `core.set_var` that cannot be re-derived: the passes already run are not run
again, a failed attempt's writes stay while its outputs are dropped, a finished nested Branch's
writes are merged nowhere a re-walk replays, and a Block's stored variables are a snapshot a
sibling's commit can take between a write and the commit of its success. `Engine.Resume` documents the exact audit.

## Considered Options

- A pool of slots shared by every fork of a run that a Branch waits for: a Branch holding a slot
  while its nested fork waits for one deadlocks as soon as the bound is reached. The run's budget is
  shared too but is never waited for, running a Branch beyond it on the goroutine walking its fork,
  so it cannot deadlock.
- Guaranteeing that the Branches of a fork overlap, even past the budget: honouring it means
  exceeding the cap the budget exists to keep. Starting only the last Branch inline, or retrying the
  budget for the later siblings, neither gives overlap while other forks hold every token.
- A cap on how deeply concurrent forks nest through Block calls: it limits depth, not width, so a
  shallow nesting of wide forks still multiplies, and it refuses definitions that run correctly.
- `GOMAXPROCS` as the default bound: a Branch waits on I/O rather than the CPU, and the default would
  differ between hosts.
- Merging in completion order: the result would depend on timing.
- Merging the Branches that finished when the fork fails: the state a `core.try` continues from would
  depend on how far each sibling got before it was cancelled.
- Refusing to resume a run stopped inside a concurrent fork: a long fork is the run most worth
  resuming, and a re-walk from the Base re-derives what the audit above allows.
- Storing each Branch's variables at every commit and resuming from them: a snapshot can be ahead of
  the committed outputs, so a replayed Step would read a value its output never produced, and a
  snapshot no resume can read is only a copy of every Branch's variables made on each commit.

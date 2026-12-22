// Package runner executes a Hatua Workflow Definition.
//
// A Host registers a handler for each Component it offers, and the runner walks
// a Workflow Definition Step by Step, calling the handler registered for each
// Step's Component. Loading, validation, Reference resolution and expression
// evaluation all come from the Go SDK (hatua.dev/go), so a Workflow runs with
// exactly the semantics the builder shows: the runner adds execution, not a
// second reading of the contract.
//
// Control flow runs in the runner itself. The engine takes the Host's manifests
// only and resolves the core verbs through hatua.CoreManifests, so a Host
// registers handlers for its own Components and nothing else. core.fork,
// core.set_var, core.map, core.repeat, core.for_each, core.try, block calls and
// core.return execute by walking Boards recursively. Three terminators end a
// run wherever they sit and carry its outcome: core.end ends it succeeded,
// core.fail ends it failed with an error a core.try catches, and core.stop
// ends it failed with an error nothing catches. A core.try retries the
// region it wraps; a Host Step's Policy retries its one Handler call and bounds
// each attempt by a deadline, and spends its attempts before a core.try around
// the Step sees the failure. A core.repeat stops with
// an uncatchable error once a single entry into the loop runs its body past the
// engine's repeat ceiling (DefaultRepeatCeiling unless WithRepeatCeiling says
// otherwise).
//
// A core.fork runs every Branch whose `when` holds, one after another in
// declaration order when it says `concurrent: false` and otherwise on
// goroutines of their own. At most WithMaxConcurrentBranches Branches of one
// fork run at once (DefaultMaxConcurrentBranches, 8, unless it says otherwise);
// the bound is per fork, so a nested fork never waits on a slot its parent's
// Branch holds. The run as a whole keeps at most WithMaxRunBranches Branch
// goroutines alive (DefaultMaxRunBranches, 64, unless it says otherwise),
// however many forks it nests through Block calls; a Branch that finds that
// budget spent waits for nothing and runs on the goroutine walking its fork,
// after the Branches started before it. The Branches of a concurrent fork may
// overlap in time but are never guaranteed to: those beyond the per-fork bound
// wait for a slot, and a Branch that finds the budget spent runs before its
// later siblings start. So a Branch must not wait on a sibling's progress (a
// Handler polling for an effect a sibling's Handler produces, or a rendezvous
// between siblings); one that does blocks until the run's context ends. Each Branch works on its own copy of the variables and the
// copies merge into the Board in declaration order, last write wins, once every
// Branch has finished. The first Branch to fail fails the fork and cancels its
// siblings, and a failed fork merges nothing. A Handler of a concurrent fork's
// Branch may run beside the Handlers of its siblings, and the Host expression
// functions a Branch's Templates call may run beside each other too, so none of
// them shares anything unguarded.
//
// Every run produces its record, a Workflow Execution (hatua.Execution), built
// while the run proceeds rather than reconstructed after it: each Step's
// status, resolved inputs, output, duration and failure, and each pass of a
// loop on its own. Await returns it as Result.Execution, and WithRecorder
// hands the Host a copy at every change, so a run can be watched as it goes.
//
// # Persistence and resume
//
// A Store (store.go) is what a Host implements to keep a run beyond its
// worker: each run takes an Execution Session on it, and
// commit a RunState (runstate.go) and the journal entries each succeeded
// Step adds, atomically, through Session.Commit. NewMemoryStore
// (memorystore.go) is the in-memory implementation, for tests and short-lived
// single-process Hosts: it keeps every run until MemoryStore.Forget removes
// it. A Commit is checked
// against the version it expects, so a stale worker cannot overwrite a newer
// one, and a lost session or a failed Commit ends the run failed with code
// session_lost, which no `core.try` catches.
//
// A Runner (runner.go) carries on a run that did not finish. It walks
// the definition again from the root by Path, replaying the recorded output
// of every Step that succeeded and running the rest, so each Step runs at
// least once. A Handler passes an external system IdempotencyKey, stable
// across retries and resumes, and Attempt (attempt.go), and a long Step
// continues from its own Checkpoint (checkpoint.go) with LoadCheckpoint and
// SaveCheckpoint. A Checkpoint is the Handler's; the engine never reads it.
// Nothing in a Store encrypts what it is given. A Sealer (seal.go) is the
// port a Host supplies, through WithSealer, for the values of `kind: secret`
// fields; NewAESGCMSealer (aesgcm.go) is the default, AES-256-GCM over a
// keyring the Host holds. Only those fields are sealed: the Payload and the
// Run Context are persisted as given, in plaintext.
//
// # Queueing runs
//
// A Runner (runner.go) queues runs on a Store instead of executing them in
// the caller. Submit validates a definition, commits the run's Run State with the Schedule ScheduleQueued and
// returns its id; a RunInput.RunID is an idempotency key, and an id that
// exists returns that run. Resume puts a failed run back on the queue and
// refuses a succeeded one with ErrRunFinished, and Await returns the Result of
// a run the Runner ended, for the WithAwaitRetention most recent.
//
// # Observing a run
//
// WithObserver registers an Observer (observer.go), which is told seven events
// as a run proceeds: RunStarted and RunFinished, StepStarted and StepFinished,
// AttemptStarted and AttemptFinished, and Checkpointed. An event names the run,
// the Step or the attempt and carries its status, timing and, for a failure, a
// Failure; a Started method returns the context its work runs under, so an
// Observer can open a span around it. Observers are called off the runner's
// locks, and a panic in one is recovered. The module hatua.dev/runner-otel
// (source/runner/otel) is an Observer that reports runs as OpenTelemetry traces.
//
// A run executes under an execution context (go.vipengele.org/commons/execctx)
// carrying run_id, workflow, workflow_version and trigger, and each Step runs
// under a child of it carrying step and attempt, so a log record written under
// either context names where it came from. The engine writes Info records,
// through the logger WithLogger sets, when a run starts and ends, when a Step
// ends and when a failed attempt is retried, and an error record for a run that
// failed; it does so whether or not an Observer is registered.
//
// Neither a log record nor an event carries what the run handled: not the
// trigger payload, a Step's input or output, or a Checkpoint's value. A log
// record names a failure by its code and error type and never quotes an error.
// An event's Failure names a failure by its code and error type too, and
// carries a message only where the runner fixes its text: a lost Session, a
// cancellation and a panic. It never quotes an error or a `core.fail`'s
// message.
//
// # Resources
//
// A Host registers the resources its Handlers reach (resources.go), each
// behind a ResourceGuard, and a Handler reaches one only through Use, which
// holds a Lease for the length of one call. A Host declares a ResourceKey once,
// as a package-level variable, and registers and uses that variable, so a
// wrong type does not compile:
//
//	var Claude = runner.NewResourceKey[*ClaudeClient]("claude")
//
//	resources := runner.NewResources()
//	err := runner.Register(resources, Claude, runner.SemaphoreGuard(4, time.Minute, client))
//	rn, err := runner.NewRunner(reg, manifests, store,
//		runner.WithResources(resources))
//
//	// inside a Handler:
//	err := runner.Use(ctx, Claude, func(ctx context.Context, c *ClaudeClient) error {
//		return c.Complete(ctx, prompt)
//	})
//
// SemaphoreGuard (guards.go) admits a bounded number of holders and expires a
// Lease that is not renewed; PassThroughGuard admits every caller.
//
// The dependency runs one way. The runner imports the SDK; the SDK never
// imports the runner, so a program that only reads or validates Workflow
// Definitions carries none of the execution machinery.
//
// # Where this code lives
//
// The source of truth is github.com/pedromvgomes/hatua, under source/runner/.
// It is its own Go module, hatua.dev/runner. In that repository it builds
// against the hatua.dev/go sources beside it; each tagged release requires a
// released hatua.dev/go, and is built and tested against exactly that version
// before it is tagged.
package runner

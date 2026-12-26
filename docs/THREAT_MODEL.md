# Threat model

Read this before writing, reviewing or triaging code that touches access, secrets, personal data,
logging, untrusted input or network exposure. To report a vulnerability, see
[SECURITY.md](../SECURITY.md). Capitalised terms are defined in [CONTEXT.md](../CONTEXT.md).

## What this is and where it runs

Hatua is a set of libraries, not a service. The designer (`@hatua/react`) runs in the page of the
**Host** that embeds it. The SDKs (`@hatua/sdk`, `hatua.dev/go`), the **Runner**
(`hatua.dev/runner`) and its OpenTelemetry adapter (`hatua.dev/runner-otel`) run inside a Host's own
process. None of them listens on a network, authenticates a user or stores anything itself: storage,
identity and permissions belong to the Host, which supplies them through ports
([ADR-0005](adr/0005-hatua-owns-versioning-hosts-own-storage.md),
[ADR-0007](adr/0007-connections-are-established-outside-hatua.md)).

## What we protect

- The values of `kind: secret` fields in a **Workflow Definition**, and any credential a Host holds
  behind a **Connection**.
- The npm packages and Go modules people install, which run inside every Host.
- The Host's process and page, which Hatua's code shares.
- The data a **Workflow Execution** carries: payloads, inputs, outputs and **Checkpoints**.

## Who is trusted

- **Maintainers** of this repository, and **the operator** who configures and runs a Host.
- **The author of a Workflow Definition**, as fully as the operator. A definition that crashes or
  hangs the designer, an SDK or the Runner is an ordinary bug, not a vulnerability.
- **The code a Host supplies to the Runner**: Handlers, Observers, functions and ports run in the
  Host's process with its full access (`source/runner/observer.go`, `source/runner/registry.go`).
- **The Store, for integrity.** Whoever can write it can change a stored run
  ([ADR-0043](adr/0043-a-secret-field-is-sealed-before-the-runner-persists-it.md)).

Trust in a party does not extend to the content of a change under review. That is untrusted whoever
wrote it.

## Untrusted input

| Input | Enters at | Before it is used |
|---|---|---|
| A payload, a Step's output or a Signal, which can carry anything a remote system sent | The Runner's inputs and Handlers (`source/runner/`) | Held as data. An expression reads it by path; it is never parsed as an expression or run. |
| The same data in a run shown on screen | `ExecutionSource` in `source/packages/services/src/ports.ts` | Rendered as React text. Do not add `dangerouslySetInnerHTML`. |
| Pull requests, forks, titles and comments | `.github/workflows/` | Its text is never written into a shell command by an expression. The rule on secrets in CI, below, applies to its code. |
| Dependencies, actions and tools fetched in CI | Lockfiles, `.github/workflows/`, `.github/actions/toleo/action.yml` | Third-party ones are pinned: packages by lockfile, actions by commit, downloads by checksum. |

## Logs, errors and telemetry

Opaque internal ids may be logged. A request or user object may be logged only when redacted.
Credentials, session and reset tokens, and contact details, email addresses included, never are.

Every API method that takes an id assumes the id is opaque, and so safe to log. Passing an email
address, a name or another contact detail as a run id, a workflow id or any other id is the caller's
error.

The Runner is stricter. Its log lines and Observer events carry identity, status, timing, codes and
error types. They never carry a payload, an input, an output, a Checkpoint, a secret, or the text of a
Host's error
([ADR-0042](adr/0042-a-run-reports-to-observers-and-runs-under-an-execution-context.md),
`source/runner/runlog.go`). Two rules for errors:

- An error a **Store** returns reaches the error chain of the run as it was given, so a Store keeps
  hostnames, users, credentials and queries out of its errors (`source/runner/store.go`).
- An error about a definition or a secret names a position, never the value found there.

The record of a run replaces every `kind: secret` field with a placeholder
(`source/runner/record.go`).

## Mechanisms to reuse

- **Loading a definition in Go**: `LoadDefinition` in `source/sdk/go/load.go`, which is strict about
  fields, bounds YAML alias expansion and validates. Decoding one with a YAML library skips all three.
- **Keeping a secret at rest**: declare the field `kind: secret`. The Runner seals it through the
  Host's **Sealer** and refuses to persist it when there is none (`source/runner/secrets.go`). The
  default is AES-256-GCM, with each value bound to its run, position, field and `use`
  (`source/runner/aesgcm.go`).
- **Refusing a stale worker**: a **Session** fences it and the version compare-and-set on Commit
  refuses its write (`source/runner/store.go`).
- **Naming a credential**: a definition holds an opaque Connection `ref` and the Host resolves it
  ([ADR-0007](adr/0007-connections-are-established-outside-hatua.md)). Do not add a field, a cache or
  a log line that holds what the `ref` points to.
- **Using a secret in CI**: a stored secret is allowed only through a GitHub environment that is
  protected to the `main` branch. The `GITHUB_TOKEN` GitHub gives each job is not a stored secret.
- **Publishing an npm package**: the publish job in `.github/workflows/toleo-ship.yml` uses OIDC and
  no stored npm token, runs no repository or dependency code while it can mint one, and compares each
  package with the tagged commit first. `make npm-ship` tests that step.
- **Installing toleo in CI**: `.github/actions/toleo/action.yml` checks the minisign signature and the
  SHA-256 before it installs.

## Accepted risks

| Risk | Why it is accepted | Holds as long as |
|---|---|---|
| A `kind: secret` field is a literal in the Workflow Definition, readable by whoever can read the definition, Text Mode included. | A secret that could be an expression would have to be closed off everywhere a resolved value lands ([ADR-0043](adr/0043-a-secret-field-is-sealed-before-the-runner-persists-it.md)). | The Runner seals it before persisting a run. |
| A secret that leaves its field is stored in plaintext: a Handler that copies it into an output, a definition that copies it into a variable, or an error that quotes it. | The Runner cannot tell a secret from any other string once it has left the field ([ADR-0043](adr/0043-a-secret-field-is-sealed-before-the-runner-persists-it.md)). | It was the Handler or the definition that copied it, and the Runner puts it in no log line or Observer event. |
| Checkpoints, payloads and outputs reach the Store unencrypted. | No port but the Sealer encrypts; a Host that needs it encrypts in its Store ([ADR-0035](adr/0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)). | The value is not in a `kind: secret` field. |
| Whoever can write the Store can change the fields beside a sealed value, and a resume opens it into the changed Step. | The Store is trusted for integrity ([ADR-0043](adr/0043-a-secret-field-is-sealed-before-the-runner-persists-it.md)). | A sealed value still does not open in another run or another field. |
| A Step's effect can happen more than once after a crash. | Delivery is at least once, and a Handler gets an idempotency key ([ADR-0035](adr/0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)). | The key is the same across retries and resumes. |
| The owner's own tools, gt, lydite and toleo, run in CI at a moving version. | Whoever controls them controls this repository too. | They have the same owner, and every third-party action or download is pinned. |
| Minor and patch updates from Dependabot merge with nobody reading them. | A waiting period gives a bad release time to be found (`.github/dependabot.yml`). | The waiting period and the passing checks stay, and a major update needs a person. |
| Once added, a dependency is trusted in every job, its install scripts included, even where a job publishes or signs. | Adding a dependency means vetting it. | It was vetted when it was added. |

## Out of scope

- Authentication, authorisation and tenant isolation, which a Host implements around its ports.
- Obtaining, refreshing and storing the credentials behind a Connection.
- What a Component's Handler does with the values it is given.

## Judging a finding

1. Does the attacker it needs already hold a trusted position above, without going through a change
   under review? Then it is a correctness bug at most, not a vulnerability.
2. Does untrusted input reach something it can harm, without the handling stated above? Then it is a
   vulnerability.
3. Is its whole harm an accepted risk, under the stated condition? Then it is settled.
4. Is it not covered here? Say so, and judge it on its own.

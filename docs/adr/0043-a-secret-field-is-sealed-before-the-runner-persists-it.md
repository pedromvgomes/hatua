# A secret field is sealed before the runner persists it

A component field of `kind: secret` holds a literal the author typed: an API token, a password. The runner persists the
definition a run started with ([ADR-0041](0041-the-runner-schedules-its-runs-and-replaces-the-engine.md)), so without a
decision that literal sits in plaintext in the **Run State**, in whatever backend the **Host** keeps it in.
[ADR-0035](0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md) said no port encrypts anything; that
holds for the **Store** and for **Checkpoints**, and this decision adds a separate port for secrets.

## The decision

**A secret field stays a literal.** The kind is unchanged in the SDK, the TypeScript model and the designer. Making it
accept an expression was rejected: a secret would then have to enter through the **Run Context**, and every place a
resolved value lands (variables, **Block** parameters, outputs) would have to be closed against it. A rule that needs
that much machinery to stay true is a rule nobody can state in one sentence.

**The runner seals before it saves and opens after it loads.** Through a **Sealer** the **Host** supplies, the runner
replaces the value of every `kind: secret` field in the definition it persists with its sealed form, and puts the plaintext
back when it loads. It works on a copy of the SDK's `Definition`, so a run's live state is always plaintext, and the
runner serialises the sealed copy. That amends [ADR-0041](0041-the-runner-schedules-its-runs-and-replaces-the-engine.md)'s
stored source "as authored": the stored text is the authored definition with its secret values sealed. The runner finds the
fields through the manifests it already holds, in every step and trigger, including those inside forks, loops, try handlers
and blocks.

**The port.** `Seal(ctx, scope SecretScope, plaintext []byte) ([]byte, error)` and
`Open(ctx, scope SecretScope, sealed []byte) ([]byte, error)`. The scope names the field a value belongs to: the run id, the
position of its step or trigger in the definition (the position an error names), the field's key, and the `use` whose
manifest declares it secret. A **Sealer** binds a value to its whole scope, so a value opens only in the field it was sealed
for: one copied into another run, or into another secret field of the same run whose step the copier controls, does not
open. The context is there because a **Host** may seal through a key service. The runner base64url-encodes the bytes, so the
sealed form is a string that survives the YAML round-trip. Every resume executes the snapshot the run persisted, so a value
is opened at the position it was sealed at for the life of the run.

**What is sealed.** A string is sealed as its UTF-8 bytes. Any other value the field holds (a map, a list, a number, a
boolean) is sealed as its YAML encoding, written by the encoder that writes the rest of the definition into the Run State,
and its sealed form is prefixed with `yaml:`, which is outside the base64url alphabet, so a sealed string never starts with
it. Opening a `yaml:` value decodes the YAML with the decoder the SDK reloads the definition with, so the field holds the
value every other field reloads as: a whole number stays an integer and a whole number written as a float stays a float.
JSON is not used: `encoding/json` writes a whole float without its exponent, which the YAML decoder reads back as an
integer, so a secret field would reach its **Handler** with types no other field has. A value with no YAML encoding, such
as one whose `MarshalYAML` fails, is refused rather than persisted. A blank or absent value holds no secret and is left as it is.
The prefix itself is not sealed; it says how to decode the plaintext and tells nothing of it, and the **Store** is trusted
for integrity (below).

**No Sealer, no persisted secret.** A run whose definition has a non-blank secret field and whose engine has no **Sealer**
refuses to persist it, rather than store the value in plaintext.

**The default sealer** is AES-256-GCM, standard library only. Each value gets a random 96-bit nonce. A version byte and a
key id prefix the ciphertext. The associated data is that header — version byte, key id length and key id — followed by the
run id, position, field key and `use`, each after its length, so the whole envelope is authenticated and no two scopes share
an encoding. The key id lets a **Host** rotate keys: the sealer takes a keyring of 32-byte keys and an active key id, seals
under the active one and opens under whichever the prefix names. A value that cannot be opened fails with an error that
names the field's position and never the value or a key. A field that is secret in the manifest but holds a value that was
never sealed fails the same way and is never handed to a **Handler**.

## What it does not cover

The runner seals what a manifest declares secret. A **Handler** that copies a secret into its output, or a definition that
copies one into a variable, stores it in plaintext, because the runner cannot tell a secret from any other string once it
leaves the field. A **Host** that needs those closed encrypts in its **Store**.

A core verb's control fields cannot be secret: `core.signal`'s `name` and `timeout`, `core.wait`'s `until` and `for`, and
`core.try`'s `attempts` and `backoff_ms`. The runner keeps them in plaintext as routing and scheduling state, so it
refuses a **Host** manifest that declares one `kind: secret` with `ErrSecretControlField`. Any other secret field on
those verbs is sealed as usual.

A step's recorded error, message and payload alike, is persisted as the **Handler** returned it, so an error that quotes a
secret it received is stored in plaintext.

The **Store** is trusted for integrity. The scope binds a sealed value to its run, position, field and `use`, not to the
rest of the stored definition, so whoever can write the **Store** can change a step's other fields and keep its sealed
value, which a resume then opens into the changed step.

## Considered options

- **Encrypting inside the Store.** The runner's guarantee would depend on a backend it does not see, and a **Store**
  cannot tell which values are secrets.
- **Tracking secrets through expressions.** See above: it cannot be completed for what a **Handler** returns, and it
  promises more than it keeps.

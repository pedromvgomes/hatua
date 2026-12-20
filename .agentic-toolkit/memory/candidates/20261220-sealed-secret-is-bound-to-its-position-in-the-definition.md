---
about: "A sealed secret value is authenticated against its run id, its position in the definition, its field key and its use, so an edit that inserts, removes or reorders steps makes unopenable the sealed values whose position it changes"
saw:
  - source/runner/secrets.go
  - source/runner/aesgcm.go
  - source/runner/seal.go
  - docs/adr/0043-a-secret-field-is-sealed-before-the-runner-persists-it.md
---
- `turnSecrets` (secrets.go) builds a `SecretScope` whose `Position` is the same index-path text a
  `*SecretFieldError` reports (`steps[2].branches[0].steps[1]`, `triggers[0]`). `aesgcmAAD`
  (aesgcm.go) length-prefixes the envelope header and every scope component into the GCM associated
  data, so a value opens only at the position it was sealed at.
- The scope binds position, field and use as well as the run id. Bound to the run id alone, a
  sealed value could be moved by anyone with write access to the stored definition into another
  secret field of the same run, one whose step they control, and that Handler would receive the
  plaintext. ADR-0043 states the binding.
- The cost of the binding: a value opens only under the run id, position, field key and `use` it
  was sealed with. An edit that inserts, removes or reorders steps changes positions and so
  invalidates the values whose position it changes; an edit that leaves a value's scope intact does
  not. The definition a run resumes
  must be the snapshot it sealed, which ADR-0041's stored source provides. Re-sealing a stored
  definition must open with the old positions and seal with the new ones.

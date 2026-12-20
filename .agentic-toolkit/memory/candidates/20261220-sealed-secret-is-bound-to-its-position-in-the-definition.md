---
about: "A sealed secret value is authenticated against its run id, its position in the definition, its field key and its use, so reordering steps of a stored definition makes every sealed value after the change unopenable"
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
- A run-id-only binding let anyone with write access to the stored definition move a sealed value
  into another secret field of the same run, whose step they controlled, and have its Handler
  receive the plaintext. Binding position, field and use closes that; ADR-0043 states it.
- The cost: an edit that inserts, removes or reorders steps changes positions, so a definition
  sealed before the edit cannot be opened after it. The definition a run resumes must be the
  snapshot it sealed, which ADR-0041's stored source provides; anything that re-seals a stored
  definition must open with the old positions and seal with the new ones.

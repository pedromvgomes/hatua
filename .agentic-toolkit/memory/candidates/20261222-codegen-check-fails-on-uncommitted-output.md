---
about: "make codegen-check fails on correct but uncommitted generated files"
saw:
  - Makefile
---

`codegen-check` in `Makefile` runs `pnpm codegen` and then fails on any `git status --porcelain`
entry under `GENERATED`. Freshly regenerated, uncommitted output is reported as stale, so the check
only answers after the commit.

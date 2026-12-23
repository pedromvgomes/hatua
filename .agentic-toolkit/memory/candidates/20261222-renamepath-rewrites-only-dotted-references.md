---
about: "renamePath rewrites only the dotted spelling of a Reference, so a bracketed one survives a variable or Block param rename unreported"
saw:
  - source/packages/expressions/src/reference.ts
  - source/packages/services/src/trigger-references.ts
---
- `renamePath` (expressions/src/reference.ts:131) compares a Reference with one dotted path; `var["x"]` or `(steps.s1).x` is left as it was.
- services/src/trigger-references.ts compares the parsed segments instead and rewrites every literal spelling, for Trigger input renames only.
- The checker types an index into an object as unknown, so a bracketed Reference left behind is not diagnosed (read from `walkIndex` in validate.ts; not reproduced by a test).

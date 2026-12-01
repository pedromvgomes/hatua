---
about: "No conformance loader globs source/conformance as a whole, so a new runner/ subdirectory breaks neither the TS nor the Go suites"
saw:
  - source/tools/conformance/src/conformance.test.ts
  - source/sdk/go/conformance_test.go
  - source/sdk/go/expressions/conformance_test.go
  - source/packages/expressions/src/conformance.test.ts
  - source/packages/model/src/rules.conformance.test.ts
  - source/apps/playground/vite.config.ts
  - source/conformance/README.md
---
Every loader names its directory: tools/conformance/src/conformance.test.ts:23-27 (`read('definition/valid')`, `definition/invalid`, `execution`, `manifest`, non-recursive readdirSync filtered to .yaml), sdk/go/conformance_test.go:21 (`filepath.Glob(.../conformance/<dir>/*.yaml)`), expression loaders pin `conformance/expression`, model/rules.conformance.test.ts:25 pins `definition/rules`, playground vite.config.ts:27 reads `manifest/<name>.yaml`. Nothing walks the root, so `source/conformance/runner/` is invisible to them, and nothing makes the TS side read it. README.md says the corpus is for "both TypeScript and Go" implementations, so a Go-only runner corpus is a deliberate scope extension, not a requirement of ADR-0013/0030.
Caveat (inferred, not verified): ADR-0030 / issue #142 mirror only source/runner as `hatua-runner`; a runner test reading `../conformance/runner` works in-repo (workspace and GOWORK=off CI passes, ci-test.yml:95,118) but not from the mirror.

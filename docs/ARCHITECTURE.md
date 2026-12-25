# Architecture

Read this before changing a module boundary, adding a dependency between modules or adding a
component. [CONTEXT.md](../CONTEXT.md) defines the capitalised terms, and [`adr/`](adr/) holds the
reasons and the rejected alternatives.

## Overview

A **Host** embeds the designer, a React library, to let its users build a **Workflow Definition**: a
YAML document that is the only source of truth. The Host stores it, and runs it with the **Runner**, a
Go library, or a runner of its own built on the TypeScript or Go SDK. Schemas and one expression
grammar are written once and generated into both languages, and a shared corpus holds the two to the
same answers. The designer reaches the Host only through the ports the Host supplies.

## Code map

Paths are under `source/`.

| Path | Purpose | May depend on |
|---|---|---|
| `schemas/` | Hand-written JSON Schemas: definition, component, function, context, execution | nothing |
| `tools/codegen/`, `tools/expression/` | Generate the schema code and the expression parsers of both languages | `schemas/`, their own grammar |
| `conformance/` | Scenarios both languages run | nothing |
| `packages/schema/` | Generated zod schemas and types | zod |
| `packages/expressions/` | Expression parser, checker, evaluator and core functions | `schema` |
| `packages/document/` | Holds and edits the YAML document without losing its text | `schema` |
| `packages/model/` | Domain rules: the tree, scope, validation | `expressions`, `schema`, `document` |
| `packages/layout/` | Turns a definition into canvas geometry | `model`, `schema` |
| `packages/services/` | Editing, validation, version and execution stores, and the Host's port types | every package above |
| `packages/react/` | The designer, published as `@hatua/react` | every package above |
| `sdk/js/` | `@hatua/sdk`, what a TypeScript runner builds on | `expressions`, `model`, `schema` |
| `sdk/go/` | `hatua.dev/go`, what a Go runner builds on | no other Go module of this repository |
| `runner/` | `hatua.dev/runner`: runs definitions, with state in a Host's Store | `sdk/go` |
| `runner/otel/` | `hatua.dev/runner-otel`: reports runs as OpenTelemetry | `runner`, `sdk/go` |
| `apps/playground/` | Example Hosts, never published | any package above |

Inside `packages/react/src/`, components sit in tiers: `primitives/`, then `compounds/` and `units/`,
then `layouts/`, then `views/`. `theme/HatuaProvider.tsx` is the composition root, where ports become
stores. Each tier's `README.md` says what belongs in it.

[`brand/`](../brand/README.md) is a separate project. The product depends on it, never the reverse.

## Invariants

- **Invariant:** the YAML document is the only source of truth; positions, zoom, folding and selection
  are never written into it
  ([ADR-0001](adr/0001-yaml-document-is-the-source-of-truth.md),
  [ADR-0016](adr/0016-the-canvas-pans-and-zooms-and-the-viewport-is-chrome.md)).
- **Invariant:** a document nobody edited comes back byte for byte, and an edit keeps the comments
  around it. `source/packages/document/src/round-trip.test.ts` holds it.
- **Invariant:** a command never turns a document that projects into one that does not
  ([ADR-0019](adr/0019-a-command-may-not-break-the-projection.md)). Text Mode is the one exception
  ([ADR-0026](adr/0026-text-mode-writes-the-whole-document-and-the-backstop-does-not-apply.md)).
- **Invariant:** generated code is never edited by hand; change the schema or the grammar and
  regenerate ([ADR-0006](adr/0006-schemas-are-the-source-of-truth.md),
  [ADR-0008](adr/0008-one-peg-grammar-two-runtime-free-generators.md)). `make codegen-check` and
  `make expression-drift` hold it.
- **Invariant:** TypeScript and Go give the same answer to every scenario in `source/conformance/`,
  and the grammar stays in the subset both generators accept (`make expression-lint`).
- **Invariant:** `primitives/` imports no `@hatua/*` package and no higher tier; `compounds/` and
  `units/` never import `@hatua/services`, `layouts/` or `views/`. `source/biome.json` holds it.
- **Invariant:** every region of the designer mounts alone and takes no required data prop
  ([ADR-0003](adr/0003-css-ships-per-component-via-react-19.md)).
  `source/packages/react/src/layouts/regions.test.tsx` holds it.
- **Invariant:** a Host never imports a stylesheet, and every rule sits in `@layer hatua`
  ([ADR-0003](adr/0003-css-ships-per-component-via-react-19.md)). `make check-stylesheet` holds it.
- **Invariant:** geometry is computed in `packages/layout/` and nowhere else; the canvas draws what it
  is given (`source/packages/react/src/units/README.md`).
- **Invariant:** the SDKs never execute a workflow and never import the Runner
  ([ADR-0030](adr/0030-the-runner-is-its-own-module.md)), and the Runner does not depend on
  OpenTelemetry ([ADR-0041](adr/0041-the-opentelemetry-adapter-is-a-third-go-module.md)).
- **Invariant:** a `go.mod` requires a released version of a sibling module and has no `replace`
  ([ADR-0034](adr/0034-go-modules-are-released-by-toleo.md)). `make go-siblings` holds it.
- **Invariant:** the Store's version compare-and-set decides which worker's write counts, even
  when the Session that should have fenced a stale worker ends late ([ADR-0035](adr/0035-the-runner-persists-a-run-state-and-journal-through-a-host-store.md)).
- **Invariant:** an Observer cannot change a run
  ([ADR-0042](adr/0042-a-run-reports-to-observers-and-runs-under-an-execution-context.md)).
- **Invariant:** control flow nests, so a definition is a tree and never a graph
  ([ADR-0013](adr/0013-control-flow-nests.md)), and the roots `core.`, `component.` and `block.` are the
  only ones ([ADR-0014](adr/0014-namespace-roots-are-closed.md)).
- **Invariant:** a Go library has no mirror repository. Its source repository serves it, through
  `vipengele/go-vanity`.

## Boundaries

- **Designer and Host**: the port types in `source/packages/services/src/ports.ts`, passed to
  `HatuaProvider`. A missing port is a state a region renders, not an error.
- **Runner and Host**: the Store, Sealer, Observer and Handler types in `source/runner/`.
- **Published surface**: `@hatua/react` and `@hatua/sdk` are the npm packages meant to be imported. The
  others are published because these two depend on them.

What crosses these boundaries and who is trusted on each side is in the
[threat model](THREAT_MODEL.md).

## Cross-cutting concerns

- **Versions**: Hatua owns the numbering and states of a workflow's versions, and the Host stores them
  ([ADR-0005](adr/0005-hatua-owns-versioning-hosts-own-storage.md)). The editing store refuses an
  invalid Publish; the button only says why
  ([ADR-0023](adr/0023-the-store-refuses-to-publish-the-button-only-says-why.md)).
- **Read-only**: every editing surface asks `useReadOnly()`, so a Preview, a run and an ended session
  need no handling of their own
  ([ADR-0024](adr/0024-the-editing-snapshot-describes-whichever-version-is-on-screen.md)).
- **Styling**: components use the semantic `--hatua-*` aliases only, as [DESIGN.md](../DESIGN.md)
  describes.
- **Logging**: TypeScript packages log through `@vipengele/ts-core-observability` and never configure
  where it goes. The Runner writes to the logger a Host gives it, and to none by default.
- **Builds**: there are no TypeScript project references; turbo orders the builds
  ([ADR-0004](adr/0004-no-typescript-project-references.md)).
- **Package releases**: merging the release pull request toleo opens publishes the Go modules and the
  npm packages ([ADR-0034](adr/0034-go-modules-are-released-by-toleo.md),
  [ADR-0036](adr/0036-the-npm-packages-are-released-by-toleo.md)). Nobody pushes a tag.

## What this is not

- Not a service: Hatua has no server and no storage.
- Not a credential manager: a Host establishes every Connection
  ([ADR-0007](adr/0007-connections-are-established-outside-hatua.md)).
- Not a component library: the primitives exist for the designer
  ([ADR-0002](adr/0002-hatua-ships-its-own-primitives.md)).

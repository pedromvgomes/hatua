---
about: "latestVersions collapses by root.name and ignores kind, so a catalogue must be filtered to one kind first or a component hides a trigger sharing its verb"
saw:
  - source/packages/model/src/blocks.ts
  - source/packages/react/src/layouts/Components.tsx
  - source/packages/react/src/layouts/Workflow.tsx
---
- `latestVersions` (model/src/blocks.ts:101) keeps one entry per versioned `root.name`, the
  highest version. Its key carries no kind, so a component and a trigger that share a verb are one
  key and the higher version wins whichever kind it is.
- The two call sites stay correct only because each filters by kind before collapsing:
  react/src/layouts/Components.tsx:221 (components) and react/src/layouts/Workflow.tsx:820
  (triggers). A call on an unfiltered catalogue would let a component hide a trigger.
- `versionsOf(manifests, use, kind)` in the same file takes the kind as an argument and is the
  helper the validators use to name a missing version.

---
version: alpha
name: Hatua
description: The visual system of the Hatua workflow designer, resolved from its default theme.
colors:
  primary: "oklch(0.63 0.115 195)"
  ink: "#232d47"
  light:
    accent: "oklch(0.63 0.115 195)"
    accent-hover: "oklch(0.54 0.115 195)"
    accent-press: "oklch(0.45 0.115 195)"
    accent-wash: "oklch(0.965 0.0184 195)"
    text-primary: "#232d47"
    text-secondary: "#60697e"
    text-muted: "#888fa1"
    text-on-accent: "#ffffff"
    surface-page: "#f7f8fb"
    surface-card: "#ffffff"
    surface-sunken: "#edeef1"
    surface-raised: "#ffffff"
    border-subtle: "#e0e5f1"
    border-strong: "#bfc4d2"
    code-key: "oklch(0.45 0.14 265)"
    code-string: "oklch(0.5 0.115 150)"
    code-number: "oklch(0.52 0.145 45)"
    code-comment: "#9fa5b2"
    status-error-wash: "oklch(0.96 0.025 25)"
  dark:
    accent: "oklch(0.68 0.1104 195)"
    accent-hover: "oklch(0.74 0.1047 195)"
    accent-press: "oklch(0.79 0.0897 195)"
    accent-wash: "oklch(0.3 0.0552 195)"
    text-primary: "#e9ecf5"
    text-secondary: "#a7b0c8"
    text-muted: "#7c86a3"
    text-accent: "oklch(0.72 0.1047 195)"
    text-on-accent: "#ffffff"
    surface-page: "#101526"
    surface-card: "#181f33"
    surface-sunken: "#141a2b"
    surface-raised: "#1e263c"
    border-subtle: "#28314b"
    border-strong: "#3a4568"
    code-key: "oklch(0.79 0.11 265)"
    code-string: "oklch(0.79 0.1 150)"
    code-number: "oklch(0.82 0.11 65)"
    code-comment: "#6f7a97"
    status-error-wash: "oklch(0.28 0.06 25)"
  status-ok: "oklch(0.58 0.12 150)"
  status-warn: "oklch(0.75 0.135 75)"
  status-error: "oklch(0.56 0.17 25)"
typography:
  text-11:
    fontFamily: Space Grotesk
    fontSize: 0.6875rem
  text-12:
    fontFamily: Space Grotesk
    fontSize: 0.75rem
  text-13:
    fontFamily: Space Grotesk
    fontSize: 0.8125rem
  text-14:
    fontFamily: Space Grotesk
    fontSize: 0.875rem
  title-15:
    fontFamily: Space Grotesk
    fontSize: 0.9375rem
  title-16:
    fontFamily: Space Grotesk
    fontSize: 1rem
  button-sm:
    fontFamily: Space Grotesk
    fontSize: 0.8125rem
    fontWeight: 500
    lineHeight: 1
  button-md:
    fontFamily: Space Grotesk
    fontSize: 0.875rem
    fontWeight: 500
    lineHeight: 1
rounded:
  sm: 6px
  md: 10px
  lg: 14px
  full: 999px
motion:
  control:
    duration: 120ms
    timingFunction: ease
  geometry:
    duration: 140ms
    timingFunction: ease
components:
  button-primary:
    backgroundColor: "{colors.light.accent}"
    textColor: "{colors.light.text-on-accent}"
    typography: "{typography.button-md}"
    rounded: "{rounded.md}"
    height: 34px
  button-primary-hover:
    backgroundColor: "{colors.light.accent-hover}"
  button-secondary:
    backgroundColor: "{colors.light.surface-card}"
    textColor: "{colors.light.text-primary}"
    typography: "{typography.button-md}"
    rounded: "{rounded.md}"
    height: 34px
  button-danger:
    backgroundColor: "{colors.status-error}"
    textColor: "{colors.light.text-on-accent}"
    rounded: "{rounded.md}"
    height: 34px
  field:
    backgroundColor: "{colors.light.surface-card}"
    textColor: "{colors.light.text-primary}"
    height: 40px
---

# Hatua

## Overview

Hatua is a workflow designer embedded in a Host's own product. It is an application screen, not a
page: it fills the box the Host gives it, its columns scroll and it does not. It takes its look from
the Host's theme, so nothing in it assumes Hatua's own colours or typeface.

The values above are the default theme, resolved. The source is
`source/packages/react/src/theme/createTheme.ts`, which holds the seeds a Host can replace, and
`source/packages/react/src/styles/base.css`, which derives everything else from them. Change them
there first. [docs/handoff.md](docs/handoff.md) is the detailed design of each screen, and
[brand/README.md](brand/README.md) owns the logo.

## Colors

Components read the semantic `--hatua-*` aliases only, never a seed and never a colour literal;
`source/packages/react/src/styles/tokens.test.ts` holds it
([ADR-0002](docs/adr/0002-hatua-ships-its-own-primitives.md)). A value a component needs and no alias
gives is derived from an alias.

- **Accent** marks what is interactive, selected or focused, and a Reference, which names something
  live. Nothing else wears it.
- **Interaction** darkens the accent on light and lifts it on dark.
- **Status** colours say what happened. A diagnostic is `status-error`, and a status is always also
  said in words or a shape.
- **Code** has its own small palette. Punctuation and plain values use the text colours, because a
  highlighter that colours everything says nothing.
- **Waiting** uses the accent, not a warning: a parked run is not a fault.

Theme and colour mode are separate. The mode follows the Host's `data-theme`, then the system, unless
the Host pins one. Anything new works in both.

**WCAG AA is the rule**, in both modes: 4.5:1 for text, 3:1 for icons and marks. Some colours of the
default theme are below it, white on the accent and `text-muted` among them. That is a defect, tracked
in [issue 285](https://github.com/pedromvgomes/hatua/issues/285), and no reason to add another pair
that fails.

## Typography

Text uses the Host's typeface, `Space Grotesk` by default. `Fragment Mono` is for what a machine
reads: ids, paths, expressions, code and payloads. Read it from `--hatua-font-mono`.

The scale is 11, 12, 13 and 14px, and 15 and 16px for titles only. Write sizes in `rem`, so they
follow the reader's browser setting:

| Size | Write | For |
|---|---|---|
| 11px | `0.6875rem` | text |
| 12px | `0.75rem` | text |
| 13px | `0.8125rem` | text |
| 14px | `0.875rem` | text |
| 15px | `0.9375rem` | titles |
| 16px | `1rem` | titles |

Any other size, or one in `px`, is drift. The sizes that do not follow this are tracked in
[issue 286](https://github.com/pedromvgomes/hatua/issues/286).

## Layout

The Build and Runs screens are columns under a top bar: a 304px side panel, a canvas that takes what
is left, and a 404px editor. A 304px Data column opens beside the editor and has no width until it is
asked for. Below 1240px the screen scrolls sideways; columns never shrink to nothing.

- A region draws no outer edge. The view that places it draws the dividers, because a Host may place it
  anywhere.
- The canvas map uses physical coordinates. Everything else uses logical properties.
- The map's geometry comes from `@hatua/layout` and is not repeated in CSS.
- Text Mode takes the whole screen: every panel beside it edits the same document.

## Elevation & Depth

Surfaces separate by colour and border first: sunken, page, card, raised. Shadows are for what floats:
a card on the canvas, a popover or a toast, and a dialog, each deeper than the last. They all use
`--hatua-shadow-color`, which stays dark in both modes. An overlay renders in the provider's portal, so
it keeps the theme.

## Shapes

`md` is the seed; `sm` and `lg` are derived from it. Controls use `md`, floating panels `lg`, and pills
`full`.

On the canvas the line style has a meaning. Solid is a Step or path that is settled and always runs.
Dashed is a placeholder, or something that may not run. A connector means "then" and nothing else;
containment is shown by one shape sitting in another, never by a line.

## Motion & Micro-interaction

Controls change state in 120ms, and folding or moving geometry takes 140ms, both `ease`. Under
`prefers-reduced-motion` decoration stops; a toast's countdown does not, because it is information.

## Voice & Content Strategy

The reader is a user of the Host's product, who may never have heard of Hatua.

- Copy a user can meet never names Hatua, the Host, a port or a manifest. Copy that only a wrongly
  configured Host can show names Hatua and the prop to fix.
- Use the words of [CONTEXT.md](CONTEXT.md), and plain words over internal ones.
- Say what is wrong and where. A control that cannot act stays and gives its reason instead of
  vanishing.

## Components

- **Button** is primary, secondary, ghost or danger, 28px or 34px high.
- **Fields** that hold a value share `--hatua-control-height`, 40px. A button inline with a field
  matches the field.
- **Publish** is never disabled. Pressing it says what blocks it
  ([ADR-0023](docs/adr/0023-the-store-refuses-to-publish-the-button-only-says-why.md)).
- **Step card**: its height depends on the manifest alone. A diagnostic or a run marks it and never
  resizes it.
- **Overlays**, dialogs and tooltips are Hatua's own, with no third-party UI library
  ([ADR-0002](docs/adr/0002-hatua-ships-its-own-primitives.md)).

## Do's and Don'ts

- Do show the focus ring on every control with `:focus-visible`.
- Do use one label for a toggle and let `aria-pressed` say its state.
- Don't trap Tab: Hatua is a guest in someone else's page.
- Don't use colour as the only sign of a status.
- Don't add a way to draw connections by hand; order comes from the document
  ([ADR-0013](docs/adr/0013-control-flow-nests.md)).

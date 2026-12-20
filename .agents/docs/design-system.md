# The web UI's design system

Deduced from the code in `web/src/` and kept in step with it (last revised 2026-12-25): where this guide and the code differ, the
code wins and this file is out of date. Who it is for: people and agents who change the web UI. The agent skill
[`web-ui-design`](../skills/web-ui-design/SKILL.md) turns it into a workflow. The native Windows client follows the web
UI, see [`incus-winui-design`](../skills/incus-winui-design/SKILL.md). Selectors, not line numbers, say where a rule is: search `styles.css` for them.

All the styling is one file, `web/src/styles.css`. Tailwind 4 is imported on its first line, and only four of its utilities are
used in the markup: `mb-4`, `ml-auto`, `text-sm` and `items-start`. Everything else is our own
classes, in `@layer components`. Do not add a fifth utility, and no `m-0` (Tailwind's preflight zeroes margins already; a class of ours that must not have its margin gets it from a context rule): a layout need is a product class, such as `row`, `stack tight`, `plain-list`,
`hint`. Components are SolidJS; menus, dialogs and tooltips are Kobalte. Format with `make fmt-js` (oxfmt; never prettier) and lint with `make lint-js`.

`rem` is 15 px here (`html { font-size: 15px }`). Sizes below say `rem` and, where it matters, px.
A `rem` in a media query is the browser's 16 px, not 15 (so `44rem` is 704 px).

## Component index

Use these; a second hand-written copy of any of them is a defect. Classes that have no component are in Other patterns and in the
sections of this guide named in the last column.

| Component | File | When to use it |
|---|---|---|
| `Badge`, `Tone` | `components/ui.tsx` | any status pill (`ok`, `warn`, `bad`, `info`); never a hand-written `<span class="badge">` (Chips, badges, states) |
| `StatusBadge`, `StateBadge`, `OnOff`, `KeyBadges` | `components/ui.tsx` | an operation or provisioner result; a machine's state; "On"/"Off" of a feature; the kept tailnet key |
| `Notice`, `ErrorNotice` | `components/ui.tsx`, `components/Modal.tsx` | something to act on; a failed call inside a dialog (Notices and toasts) |
| `Empty`, `EmptyLine`, `Loading` | `components/ui.tsx` | a page or card with nothing; a list with nothing ("No X yet."); "Loading X..." (Other patterns) |
| `CancelOp`, `OpLink` | `components/ui.tsx` | Cancel (always red) and the link to an operation's log |
| `Time`, `Mono` | `components/ui.tsx` | a time (relative, absolute in the title); a name, address or command |
| `ReasonButton`, `ReasonItem`, `ActionLink` | `components/Reason.tsx` | a button, menu item or link that is off for a reason (Buttons) |
| `IconButton`, `CopyButton` | `components/IconButton.tsx`, `CopyButton.tsx` | an icon-only button with a tooltip; copy to the clipboard |
| `Modal`, `ConfirmDialog`, `DialogFoot`, `ModalButton` | `components/Modal.tsx` | every dialog, its Cancel-and-do foot, and the button that opens a dialog around a form (Dialogs) |
| `FeatureSwitch`, `FeatureExplain`, `SettingsAccordion` | `components/FeatureSwitch.tsx` | the card of a feature that is on or off for a machine (Switches) |
| `Accordion` | `components/Accordion.tsx` | a button that shows and hides a body in place (Choices, lists and disclosures) |
| `PageTabs` | `components/PageTabs.tsx` | the tabs of the environment page and the machine page |
| `SettingsRow` | `pages/machine/LiveSummary.tsx` | `dt`/`dd` that says on or off and links to the Settings section |
| `ActionBar`, `MachineActions`, `MachineStatePulldown`, `ProvisionButton`, `OtherActions` | `components/ActionBar.tsx` | the lifecycle actions of an environment (head) and of a machine (Overview panes) |
| `ChangeTable` | `components/ChangeTable.tsx` | the change log (Activity page and tab) |
| `RestartBanner`, `RestartDialog`, `RestartPendingBadge` | `components/Lifecycle.tsx` | the application of a machine waits for a restart (banner under the machine header on every tab; the confirmation is the only way to restart; the badge in the header and on the environment's row). A `Notice` with `class="banner"` and a `testid`. Never restart without the dialog |
| `ParametersCard` | `pages/machine/Parameters.tsx` | the read view of a box's parameters on the machine Overview (`table.t` with `td.param-name`, `.param-value` folded by default) |
| Icons | `components/icons.tsx` | `svg()` on a 16 px grid (Icons) |
| Classes: `.table-wrap` + `table.t`, `.note`, `.well`, `.disclosure`, `.check`, `.seg`, `.kv`, `.meter`, `.tag`, `.row`, `.stack`, `.plain-list`, `.card-foot`, `.hint`, `.group-title`, `.section-title` | `styles.css` | each has a paragraph below; the one rule for choosing is in "Which one?" |

### Which one?

- **A heading**: `.group-title` for a group of cards or a whole tab's section; `.section-title` for one card or a sub-group inside a section. Never a third look.
- **Something hidden until asked**: a body that a button shows in place and the page remembers (Settings, How to connect, Table) is an `Accordion`; static, native, a few lines of
  detail under a summary is a `.disclosure` (`<details>`); a list of actions or choices is a menu (`DropdownMenu`); something that floats over the page and is dismissed (network access,
  machine requests, notices) is a tray or popover, never an accordion.
- **A list of records**: `table.t` in a `.table-wrap`, with a caption and `scope="col"`; a thing with a state and actions is a pane (`.mrow`).
- **Nothing to show**: `EmptyLine` inside a card, `Empty` for a page; **a state line** is `.note`; **a box to act on** is `Notice`.
- **A control that cannot act now**: `ReasonButton`, `ReasonItem` or `ActionLink` (focusable, with the reason), never native `disabled`, except in a dialog's submit button.
- **A dialog's foot**: `DialogFoot`; a destructive one is `ConfirmDialog`.

## Tokens

Every colour is a custom property on `:root`. There are three blocks, and **they must stay in step**:

| Block | When it applies |
|---|---|
| `:root` | light, the default |
| `@media (prefers-color-scheme: dark) { :root:not([data-theme="light"]) }` | the system says dark and the person has not chosen light |
| `:root[data-theme="dark"]` | the person chose dark in the sidebar's Theme switcher |

The explicit dark values are written out in both dark blocks and not folded into one `light-dark()` list (the owner's decision, 2026-12-25): the
tokens script compares the two, and `xtermTheme.ts` repeats the palette as hex anyway. The scales below (type, radius, gap) are not
colours and do not change with the theme, so they live once, on `html`, and are not in the three blocks.

A token in one dark block and not the other is a bug the browser never reports: it shows up only under the other way of
getting to dark. A past bug was `--intensify` missing from the explicit block (found in use; the close button of the Desktop strip depends on it). Run
`python3 -I .agents/skills/web-ui-design/scripts/tokens.py` from the repository root: it prints the three columns and
exits 1 when the blocks differ. No test in the repository computes the token pairs' contrast (`web/tests/colors.test.ts` is about terminal colours); the rendered contrast is checked by axe in `e2e/a11y.spec.ts`.

### Colour by role

| Role | Token | Light | Dark | Used for |
|---|---|---|---|---|
| Page | `--bg` | #f4f3ef | #111514 | the page behind everything (`html`) |
| Surface | `--surface` | #ffffff | #1a1f1e | cards, sidebar, dialogs, menus, buttons |
| Surface, sunk | `--surface-2` | #ecebe5 | #232928 | hover rows, chart boxes, code, table heads |
| Border | `--border` | #d6d3c9 | #333b39 | hairlines inside a surface |
| Border, strong | `--border-strong` | #b4b0a3 | #4a5452 | the edge of a control or an overlay |
| Text | `--text` | #1b2220 | #e5eae8 | body text |
| Muted | `--muted` | #565e5b | #a3adaa | secondary text, labels, icons at rest |
| Accent | `--accent` | #0d5f59 | #55c7bb | the product's teal: primary button, selection, links, "on" |
| On accent | `--accent-text` | #ffffff | #06211e | text on `--accent` |
| Accent, soft | `--accent-soft` | #dcefec | #17332f | selected row or nav item, an "on" switch, a highlighted menu item |
| Focus | `--focus` | #0b57d0 | #8ab4f8 | the focus ring only (blue, deliberately not the accent) |
| Ok / Warn / Bad / Info | `--ok` `--warn` `--bad` `--info` | #176a35 #835400 #b0241c #1a559e | #62d08a #e6b94d #ff8f86 #84b4f0 | text and icons of a status |
| Their grounds | `--ok-soft` `--warn-soft` `--bad-soft` `--info-soft` | #e0f1e5 #f9ecc9 #fbe3e0 #e0ecf9 | #173424 #3a2e12 #3d1c1a #16293f | badge, notice and toast grounds: always `-soft` ground with the matching colour as text |
| Log ground | `--log-bg` | #fbfaf7 | #0c0f0f | logs, the licence text, xterm (`components/xtermTheme.ts` repeats these as hex) |
| Intensify | `--intensify` | rgba(0,0,0,.1) | rgba(255,255,255,.125) | a hover wash on a small round control (`.win-close`) |
| Series | `--u1` `--u2` | #257de0 #f47230 | #338ced #e76624 | the two lines of a usage chart (slots 1 and 2 of a validated palette) |
| Telemetry series | `--m1` to `--m8` | see the `:root` block | see the dark blocks | telemetry charts and the waterfall |
| Shadow | `--shadow` | 0 1px 2px / 0 4px 16px, .06 | same, .4 and .35 | menus, dialogs, toasts, popovers; nothing else casts one |
| Fonts | `--font`, `--mono` | in `:root` | (same) | see Type |

The comment at the top of `:root` says the text pairs were checked to WCAG AA (4.5:1) in both themes when the palette was chosen; keep it true when you change a value. Status is never
colour alone: the icon (`stateIcon`, `IconError`...) or a word goes with it. Charts use thin marks, a hairline grid, and
text in `--text`/`--muted`, never in a series colour (`.usage-chart` rules); in print and forced-colours the lines differ by dash,
not hue (the `@media print, (forced-colors: active)` block).

The scales that are not colours are custom properties on `html`, one registry each: the gap scale, the type scale and the radii (below). z-index has none (a table, below).

### Radii

Tokens `--radius-*`, taken by the nearest sibling:

| Token | Value | For |
|---|---|---|
| `--radius-mark` | `0.25rem` | marks and bars (a chart mark, a waterfall bar, the flag on a log line) |
| `--radius-ctl` | `0.45rem` | controls and panels: buttons, inputs, selects, `.seg`, nav items, menu items, code, notices, toasts, the stage, logs, `.win-panel` |
| `--radius-card` | `0.6rem` | cards, `.menu`, `.drop` |
| `--radius-dialog` | `0.75rem` | dialogs and the two status-row pills |
| `--radius-pill` | `999px` | badges, pills, the switch |

`50%` (dots) and the one to three pixel radii of a focus ring or a hairline bar stay literals. (The old `0.4`, `0.45` and `0.5rem`
are one value now, and `0.2` and `0.3rem` joined `0.25`: each moved by less than a pixel.) A new surface takes the token of its
nearest sibling; a new token needs a reason, not a taste.

### Spacing rhythm

Gaps are on the scale below, except for a few sizes that belong to one shape. The structural ones:

- Between panels: `1rem` (`.content > .card + .card`; `.stack:has(> .card, > .grid-2)`; `.grid-2`). `layout.spec.ts` ("gaps between panels are even") enforces it at 1440 and 390 px. Two more rules are between-panel gaps of their own and not in the test: `#tailnet > .card + .card` (`1rem`, the Tailnet page: a `.stack` of cards written as siblings) and `.env-tabs .tabs-panel > section + section` (`1.75rem`: a section with its main heading, such as the Network tab's Tailnet and Network access, follows a section; the rows of sub-groups with an action inside a section, such as Certificates' "Client certificates", get the same `1.75rem` (`.env-tabs .tabs-panel > section > .section-head:not(:first-child)`), because the test treats every heading row with actions as one kind).
- **The gap scale** is four custom properties on `html`: `--gap-1` `0.25rem`, `--gap-2` `0.4rem`, `--gap-3` `0.6rem`, `--gap-4` `1rem`. Every `gap` in the
  file uses one of them, except: the hairlines of a tight chart or a tab bar (`0.05`, `0.1`, `0.15rem`, `1px`), and the larger gaps that are the shape of one thing (`0.7` to `0.9rem`:
  a dialog's and a pane's body, the login card, a key-value list's columns, the usage head, the trace grid, `1.2` and `1.5rem` between a group's columns). A gap of `0.5rem` is
  `--gap-2` (`0.4`) and not a fifth step. Three classes use the scale, each with the same two modifiers:
  - `.row` (and `.row-inline`, the inline box of it): a wrapping line, centred; `0.4rem 0.6rem`; `.tight` `0.25rem 0.4rem` (chips, small
    facts, a name and its badge); `.loose` `0.4rem 1rem` (groups that should read as groups). `.row-end`, `.row-start`, `.row-baseline`
    and `.row-between` set the alignment. The per-feature rows that remain (`.page-head`, `.card-head`, `.crumbs`, `.mrow-name`,
    `.screen-toolbar`, `.web-term`, `.dialog-foot`, `.egress-meta`...) are rows that also say something else (a margin, a rule, a
    fixed height, a baseline); they are not copies.
  - `.stack` (a grid): `0.6rem`; `.tight` `0.25rem`; `.loose` `1rem`. `.stack:has(> .card, > .grid-2)` is `1rem` too.
  - `.plain-list` (a list with no bullets, a grid): `0.25rem`; `.mid` `0.4rem`; `.loose` `0.6rem`; `.divided` draws a rule under each
    item but the last (the items are its children: `li`, whatever they are; give them `.stack.tight` or `.row` for their own layout).
  - `.card-foot` is the foot of a card or a section: its controls spread over a row, a lone one at the end; `.ruled` adds the card's
    padding and a rule above (a card whose body has no padding of its own), `.on-top` turns that into a bar above the content.
- Card: head `0.75rem 1rem`, body `0.9rem 1rem`. Page: `1.25rem 1.5rem 3rem` (phone `1rem 0.9rem 3rem`), max width `76rem`.
- Machine pane (`.mrow`): `0.7rem 1rem`, grid gap `0.15rem 1rem`.
- Dialog: `1.1rem 1.25rem`, gap `0.8rem`, wide `34rem`.
- Controls: `.btn` is `2.1rem` high (31.5 px), `.btn.small` `1.75rem`, inputs `2.2rem`, an icon button is a square of the same two heights (`2.1rem`, `1.75rem` with `.small`).

### z-index layers

| z | What |
|---|---|
| 0 | the stretched link's `::after` (`.mrow a.name::after`) |
| 1 | every other control of a pane, raised above the stretched link |
| 3 | the pane control whose menu is open (`.mrow .state-menu:has([data-popper-positioner])`): each raised control is its own stacking context, so without this the menu is drawn under the next pane's controls |
| 5, 6, 8 | in-stage popovers: chart tooltip, notes and Performance panels, clipboard pop |
| 20 | the phone top bar |
| 40, 50 | drawer overlay and drawer |
| 60, 61 | dialog overlay and dialog |
| 70 | `.menu` (above the dialog it may open from) |
| 85 | the egress tray (`.egress-tray`): above the page and the drawer's overlay, under toasts and tooltips; its own menu is 95 inside the tray's context |
| 90 | toasts and tooltips (`.tip`) |
| 100 | the skip link |

### Breakpoints

`max-width: 1023px` (sidebar becomes a drawer, with a top bar; `min-width: 1024px` for the "hide sidebar" feature), `1100px`
(the machine pane's grid goes to two columns and the charts to a row), `640px` (phone: `.hide-sm`, tighter tables, larger
`.takeover-hint` on its own row), `520px` (`.kv` stacks), `400px` (tables tighter; added when Krub made them 10-16 px wider),
`44rem` (logs and the waterfall), `64rem` and `70rem` (the Telemetry grids). Mixed px and rem, see Known inconsistencies.

## Type

- **Krub** is the UI font (`--font`: Krub, then `ui-sans-serif, system-ui, ...`). Five bundled WOFF2 faces in
  `web/public/fonts/krub/` (Regular, Italic, Medium, SemiBold, Bold; licence `OFL.txt`; subset to Latin, Latin-1,
  Latin Extended-A, punctuation and arrows, 64 KB). Declared by the `@font-face` rules at the top of `styles.css`, named by absolute URL because `og` does not rewrite
  `url()` in CSS, served from our own origin (`default-src 'self'`). Weights 550, 650 and 800 in the CSS map to the nearest face.
  Journal: "2026-12-20: Krub bundled as the web UI's text font". Krub is wider than the system fonts: leave room.
- **Monospace** (`--mono`: `ui-monospace, "Cascadia Mono", "SF Mono", Menlo, Consolas, ...`) is for things a person might copy or
  compare character by character: machine and environment names, box names, IPs and ports, instance names, tailnet device names
  and DNS names, commands (`code.cmd`, `pre.cmd`), the logs and the terminal. Use `<Mono>` or `class="mono"` (`0.93em`). Never
  for a sentence. Note: `.mono` is outside the layers, so it beats a `font-size` set on the same element: do not put `.mono` on an
  element that sets its own size (Journal 2026-12-20, "the machine pane as a grid").
- **The type scale** (tokens on `html`; 1rem = 15 px; body is `1rem`, inherited, line-height 1.45):

  | Token | Value | For |
  |---|---|---|
  | `--fs-xs` | `0.72rem` | small print: addresses in a pane (mono), tags, table heads, nav labels, a chart's labels, the waterfall's ticks and durations |
  | `--fs-sm` | `0.8rem` | badges, the screen toolbar and its status row, menu-item reasons (`.why`), log chrome, tooltips, legends |
  | `--fs-md` | `0.84rem` | `.hint` (the one size of small muted text), field errors, the `.why` of a choice, `.btn.small`, `.seg`, `.inline-field`, a pane's figures, `.env-meta`, log text, the phone's table text |
  | `--fs-lg` | `0.9rem` | controls (`.btn`), notices, menu items, toasts, `.hint.lead` and `.hint.sub`, disclosure summaries, `.kv.dense`, table text |
  | body | `1rem` | everything else |
  | `--fs-xl` | `1.1rem` | the main heading (`.group-title`), dialog and empty-state titles, a machine's name in its card |
  | `--fs-2xl` | `1.35rem` | the page title (650, tight tracking) |

  The uppercase card heading (`.section-title`) is `--fs-sm` (650, `letter-spacing` `0.07em`, `--muted`). Em sizes (`.mono` is `0.93em`, `.log-mark` `0.9em`) follow their parent
  and stay. Numbers that change use `font-variant-numeric: tabular-nums`. A new size is not a new literal: take the nearest step. (When the scale was made, `0.7` and `0.74`
  went to `0.72`; `0.78` and `0.82` to `0.8`; `0.85`, `0.86` to `0.84`; `0.88` and `0.92` to `0.9`; `1.05` to `1.1`: no size moved by more than `0.05rem`, under a pixel.)
- Links are `--accent` and underlined in running text (`.toast-body a`, `.hint a`); in a dense list a link is the name itself.

## Icons

`web/src/components/icons.tsx`. One helper, `svg(path, props, fill?)`, draws a **16 x 16 viewBox**, `stroke="currentColor"`,
`stroke-width="1.6"`, round caps and joins, `fill="none"` (or `currentColor` when `fill` is set, for solid glyphs such as `IconStop`),
and **`aria-hidden="true"`**: an icon never carries the name, the control does. Size is a prop (default 16; 12 inside pills and
chevrons, 14 in notes and `env-meta`). Colour is the text colour, so an icon follows `.muted`, `.state.running` and so on.

To add one: draw it on the 16 px grid with 1.6 strokes and 1.5-2 px margins; export `const IconX = (p: P) => svg(<path d="..." />, p);`
with a one-line doc comment saying what it means; pass `true` as the third argument only for a solid shape; name it for the
thing, not the look (`IconKeyboard`, not `IconRectangle`). Reuse before adding (`IconWarn` is `IconError`). `IconSpinner` carries `.spin`
(0.9 s; reduced motion shortens it to nothing). The brand mark is the logo (`Logo.tsx`, see Logo).

## Components and patterns

### Buttons

`.btn`: inline-flex, `0.4rem` gap, `2.1rem` high, `--surface` ground, `--border-strong` border, `0.45rem` radius, never wraps.
Modifiers: `.primary` (accent ground; one per view or dialog), `.danger` (red text and border), `.danger.solid` (the confirming button of a
destructive dialog), `.ghost` (no border or ground), `.small` (`1.75rem`), `.icon` (a square, icon only: `2.1rem`, `1.75rem` with `.small`; there is no third size),
`.attn` (a button that asks to be seen: the soft accent ground; the screen's notices). A quiet icon (copy, hide the sidebar) is
`.btn.small.icon.ghost`: muted until pointed at. Disabled is `opacity .62`
and `not-allowed`; a button that is off for a reason **stays focusable** (`aria-disabled`) and says why (tooltip and `aria-describedby`), because a
`disabled` one can be neither focused nor read (`IconButton`, and the three below). `aria-pressed="true"` gives the soft accent ground.
Navigation is a link, not a button (see Links).

- **A control that is off for a reason** (`components/Reason.tsx`; use these, do not write the pattern again): `ReasonButton` (`aria-disabled`, a click that does nothing, the reason as `aria-describedby` and as the title, or as a `.hint` before the button with `visible`, or an element of the caller's with `describedBy`), `ReasonItem` (a menu item: `aria-disabled`, `.is-off`, the reason as `.why`, and the menu stays open on select; every menu of actions uses it) and `ActionLink` (the "Open terminal" and "Open screen" links: a real link while it can open, the same element without an address while it can't, the reason beside it). Native `disabled` stays for a button that is off only while it works or is not filled in (a dialog's submit button), where nothing is to be read.
- **Cancel of an operation** is `CancelOp` (`ui.tsx`): `btn danger` (`small` in a table or a head), always red, and it runs `cancelWithToast`. A menu item that cancels stays a menu item.
- `IconButton` (`components/IconButton.tsx`): a `.btn.icon` with `aria-label` and a Kobalte tooltip (hover and keyboard focus, `.tip`); `reason` is read out when disabled; `danger` for destructive.
- **Icon-only toolbar buttons**: `.btn.small.icon` with `aria-label` **and** `title` (Full screen, Screenshot, "Type in the screen"). The keyboard button sits before the clipboard switch.
- `CopyButton` (`components/CopyButton.tsx`): `icon` for icon-only (`IconCopy`, then `IconCheck` for 2 s); otherwise the words "Copy", "Copied", "Failed" stacked in one grid cell (`.copy-words`) with the inactive ones `visibility: hidden`, so the button never changes width. The visible words are `aria-hidden`; a `role="status"` span says "Copied to clipboard" or "Copy failed"; `label` is the accessible name and says what is copied (`Copy 10.0.0.4:8080`).

### Switches

`role="switch"` with `aria-checked`, never a checkbox styled as one. Two looks:

- **The clipboard toggle**: a `.btn.small.clip-btn` that reads "icon on/off" (`<IconClipboard /> on`), `.clip-state` has a fixed `min-width: 1.7em` so on/off do not move the toolbar; "on" gets the soft accent ground (`.clip-toggle button[aria-checked="true"]`, 544). `aria-label="Clipboard"`, the state word is `aria-hidden` because `aria-checked` says it. Its explanation (`.clip-pop`) lies over the stage's corner, on hover or focus, always in the DOM for screen readers. The sound toggle is the same pattern as an icon-only switch (`aria-label` "Sound on/off/none").
- **The pill switch** `.switch` (with `.switch-knob`, `.switch-state`): knob, track and "on/off" text. It is written once, in `FeatureSwitch` (`components/FeatureSwitch.tsx`), the card of a feature that is on or off for a machine: Logs, Telemetry, Tailnet, SSH agent, Introspection. The component gives the section, the head (`.card-head.pane-head`: `.group-title` heading, the switch, `.pane-origin` for where the setting came from, and `actions` for a state badge, a Settings accordion (`SettingsAccordion`, below) or "Use the Vagrantfile's") and the body (`.card-body.pane-body.stack`); in the body the page lays out `FeatureExplain` (the `p.hint.lead` that says what switching on does and describes the switch), `.note` for a state line, `.well` for a box of settings (a form or a `div`; `[hidden]` hides it) and `.disclosure` for details. When the heading already says what the switch is for, the visible label is omitted (the default) and a visually hidden one names it (`TailnetSection`: `sr-only` "Put this machine on the tailnet"); `showLabel` writes it out (Logs and Telemetry, whose heading is a single word). While `ready` is false the head shows `fallback` ("Loading the tailnet...") in place of the switch. The state word is `aria-hidden`. After `grep "log-"` only the log list's own classes remain.

### Choices, lists and disclosures

- **One choice** `.check` (`<label class="check"><input type="checkbox|radio" /><span>words<span class="why">why</span></span></label>`): the box is 20 px for a checkbox and a radio alike, top-aligned to the first line, `0.5rem` gap. `.why` is the muted line under the words; `.is-off` is a choice that cannot be made now (muted; its input is `disabled`, which also dims it). Wrap the words in one `<span>` when they hold an element (`<code>`, a link): the label is a flex row and every child element would become a column. `.inline-field` is for a label with a small input or select beside it, never for a checkbox.
- **Segmented control** `.seg` (joined buttons, `aria-pressed`, the pressed one on the accent ground; the focus ring is drawn inside). Used for the theme (`.seg.fill`), the screen kind, the output filter of an operation log, the time range of Usage and Metrics, Telemetry's "What to look at" and the connection log's filter. `.seg-end` pushes it to the end of its row (to the start again on a phone).
- **Key and value** `.kv` (a grid of `dt` and `dd`, `max-content 1fr`, stacked under `520px`; `dd` breaks anywhere and isolates its text direction). `.kv.dense` is the close one (`0.88rem`, a tighter gap) for a details dialog (a log line, a span), the screen's Performance panel and the sign-in diagnostics. `.host-fact` (the Overview host strip) is not a list: it is a row of inline pairs and stays.
- **Accordion** (`Accordion`, `components/Accordion.tsx`): anything a button only shows and hides in place has one look, the one of a `<details>` summary: a header row, a triangle that points right and turns 90 degrees down when open (`.accordion-mark`, decorative, `aria-hidden`; the reduced-motion rule removes the turn's time), then the label, and the body under it. The header is a `<button class="accordion-head">` with `aria-expanded` and `aria-controls`, and its name is the label **in both states** (never "Show"/"Hide"). The page owns the state (a remembered fold, "open while the feature is off"), which is why it is not a `<details>`. `bare` has no box (the body is a card or a table of its own); otherwise one bordered box holds header and body. `keepMounted` keeps a folded body in the page, `hidden`, where other text describes it by id; `note` is a line under the header while folded. Used for: **Settings** of a feature (`SettingsAccordion` in `FeatureSwitch.tsx`, Logs and Telemetry: boxed, the body is the `.well`), **How to connect** (the AI clients page, bare, the body is the card; the fold is remembered), and **Table** under a chart (Usage and Metrics, bare). Not accordions, on purpose: the **Filters** button of the log list (a control in a toolbar beside the search box, with a count badge), the trays and popovers that float over the page (network access, machine requests, the screen's notices and Performance), the sidebar toggle, the Waterfall's span folds (a tree), and the native `<details>` (`.disclosure`).
- **Disclosure** `.disclosure` for every `<details>`: the summary is a pointer, 600, `0.9rem`, and gets `0.5rem` below it when open. No summary is bare.
- **Meter** `.meter` (the track, `0.5rem`, 1 px border) with `.meter-fill` (the part used: accent, or the series colour `--c` of an `.m1` to `.m6` ancestor; `.err` is red). `role="meter"` on the track when it is a measure (`HostInfo`); a duration bar in a table is the same two classes with `aria-hidden`. The native `progress.bar` (`ProgressBar`) has the same height.

### Chips, badges, states

- `.badge` (pill, `0.78rem`, 600) with `.ok`, `.warn`, `.bad`, `.info`: a `-soft` ground, the matching text colour, an icon where it helps. Written with `Badge` (`ui.tsx`: `tone`, `class`, and `title`, `role`, `data-testid` pass through); never a hand-written `<span class="badge ...">`. The one `Tone` type (`ok`, `warn`, `bad`, `info`; `BadgeTone` adds no tone) is in `api/types.ts` and re-exported by `ui.tsx`. `StatusBadge` is the state of an operation ("Succeeded") or, with `raw`, of a provisioner run (as the daemon wrote it); `OnOff` is "On" or "Off" for a feature, or "..." and "Unknown" until it is known; `KeyBadges` says an auth key that is kept ("Kept", "ephemeral", "not held by the host program"). A state that has a tone and a word in two tables (`STATE_TONE`, `STATE_WORDS`) is shown as `<Badge tone={STATE_TONE[s]}>{STATE_WORDS[s]}</Badge>`. The AI badge and the nav count are `.badge.info` with `ml-auto`. `.badge.count` is a number in a pill (minimum `1.2rem` wide, tabular figures); `.badge.solid` fills it (accent; with `.warn`, the warning colour): the count of active log filters, and the count on the shield and the key of the tray (`.egress-count` only places it at the corner of its button). `.tag` is the small outline pill beside a badge (`0.72rem`): a flag on a log line ("cut", "clock differs"), the screen's state ("Watching": `.tag.info`) and a waterfall row's service (`.tag.wf-svc`, its rim in the series colour `--c`). The sidebar's `.nav-count` ("2/3 running") is a plain muted fraction, not a pill.
- `.state` plus `.running/.error/.saved/.poweroff/.not_created`: icon and word in the state's colour (`STATE_LABEL`, `stateIcon` in `ui.tsx`: Running, Stopped, Suspended, Error, Not created). The word is the state, not a verb.
- `AgentChip` (`components/AgentUpdate.tsx`, `.agent-chip[data-kind]`): ok and busy muted, warn and off in warn, bad in bad. Quiet when fine.
- `.state-pill` is the state turned into the trigger of a menu (below). `.busy-pill` is a `.badge.info` that is a button: "Up running", with a spinner, a chevron and a menu (View log, Cancel). A long name is cut with an ellipsis here only, and its whole is the `title`.

### Notices and toasts

`<Notice tone="warn|bad|info|ok" role?>` (`ui.tsx`): `.notice`, soft ground, matching text, an icon (`IconError` for warn and bad, `IconInfo` for info and ok). Use `role="alert"` for something that just went wrong (`ErrorNotice`), `role="status"` with a `label` when it changes and the page has more than one live region. Inline: `.note-warn/.note-bad/.note-info` for a line in a pane (`MachineNotes`), `.hint` for explanation (`--muted`, `0.84rem`), `.field-error` under a field.
Toasts (`Toaster.tsx`, `lib/toasts`): bottom right, `.toast.success|info` in a polite `role="status"` region, errors in a separate `role="alert"` region at the top; a 4 px left edge in the kind's colour; an optional link ("View the operation in the way"); a Dismiss button (accessible name "Dismiss"). A toast says what started or failed, in a sentence, and links to the operation.

### The approval tray (a request that waits for a person)

`EgressPrompts.tsx` (mounted in `Shell` beside `Toaster`), `EgressShield` (top bar, and the sidebar foot beside the link state), state in `lib/egress.ts` and the
`egress` event (`api/state.ts`). Use it as the pattern for anything a **machine** asks and a **person** answers while they work:
a toast vanishes before they can answer and a modal blocks the work that raised the question.

- **A tray**, not a toast and not a modal: `section.egress-tray`, `role="region" aria-label="Network access requests"`, fixed bottom right
  (`z-index: 85`), one `article.egress-card` per request. It opens when a request arrives, collapses with its button, with **Esc** (only
  where the key is not closing a menu; the focus goes to the shield), or by itself when the last is answered. The toasts move up by its
  height (`--egress-tray-h`, set with a `ResizeObserver`).
- **The shield** (`.egress-shield`, an `IconShield` button with a count badge `aria-hidden`; the name carries the count: "Network access
  requests: 2 waiting"), `aria-expanded` and `aria-controls` on the tray. It is there while something waits and while the tray is open.
  There are two instances (top bar, sidebar foot; the sidebar's is `small`, `1.75rem` with a 14 px icon); CSS shows one. The top bar wraps (`flex-wrap`), so the shield stays inside the window at 200% text in 360 px.
- **The page title** starts with the count, `(2) Overview - wei`. `PageTitle` sets the title on every route, so a `MutationObserver` on
  `<title>` puts the count back; `titleWithCount` and `stripCount` are idempotent.
- **No focus is taken.** A visually hidden `role="status" aria-live="polite" aria-atomic` element (not the tray) says one line per new
  request, and one line for an answer that was taken ("Allowed once: ...") or lost ("Already decided in another window: ..."). The tray itself is not
  live: its countdown (`waits 1:48 more`, text, `tabular-nums`) would be read every second. Nothing here is colour alone: the card's edge is `--warn`, the wait is words.
- **Several windows.** The state is the daemon's list (the event goes to every `/events` stream); a card is removed by the event or
  by this window's own answer (`markAnswered`), and a late answer (`409 already_decided`) leaves the card for a moment with a note
  (`lingerWithNote`) so that it is read, then removes it.
- **Text from a machine** (destination, names, program) goes through `plain()` (control, zero-width and direction-changing characters
  become U+FFFD), is cut in the middle with `middleTruncate` (this is the one place where the "names wrap on a phone" rule gives way:
  the middle of a long name is what a person has to read, and the card is small), the whole in `title`, and sits in `unicode-bidi:
  isolate`. It is never a link and never HTML. A program is labelled "as the machine reports it".
- **Menus and tooltips open inside the tray** (`mount` of the portal, `.egress-menus` as `display: contents`): the tray is a landmark
  (the `region` rule of axe), and a menu that opened in `body` would be content outside every landmark; the tray's list scrolls, the
  tray does not, so the menu is not clipped.
- **Allow always** is a split button: the default (this name and port, for the environment), and a menu of the daemon's `suggestions`
  with their words, and "Only web" for the one machine (off, with the reason, when several asked).
- **Tested by** `e2e/egress.spec.ts` (two tabs, the 409, Esc, focus, the live line, the title, hostile text, widths 360 to 1280, axe in both themes) and `tests/egress.test.ts`.

- **A second tray for requests from machines** (`section.req-tray`, region "Requests from machines", `components/MachineRequests.tsx`): the SSH agent's signatures and the proposals of a Vagrantfile
  for the AI agent in a machine. It follows every rule above (no focus taken, its own polite live line `requests-announcer`, Esc collapses, menus and tooltips inside, text of machines through `plain()` and
  `middleTruncate`) and sits above the network tray (`html:has(.egress-tray) .req-tray` uses `--egress-tray-h`; the toasts clear both: `--req-tray-h`). Its shield (`.req-shield`) is there only while something waits.
  The page's title adds the waiting **signatures** (they have a clock) and not the proposals (they wait as long as a person likes). State of the window (open, answered, lingering notes, the live line) is in `lib/requests.ts`.
  Tested by `e2e/sshagent.spec.ts`, `e2e/introspection.spec.ts`, `tests/sshagent.test.ts`, `tests/introspection.test.ts`.

### Dialogs

`Modal` (`components/Modal.tsx`, Kobalte Dialog): overlay 60, `.dialog` 61, title as `h2`, description under it. Opened by state, so
**focus is handed back by hand**: the opener is remembered and refocused on close; when the opener was a menu item, which goes away with its
menu, focus goes to the menu's button. `restoreFocus` lets a dialog put it somewhere better. `ConfirmDialog` states **exactly what is affected** in the body (names in
`<span class="mono">`, a `.affected` list), the confirming button names the act ("Destroy", "Cut the power", not "OK"), `danger` makes it `danger solid`,
`requireText` makes the person type the environment's name for the large destructive cases, and the button says a word for the act while it
runs (`busyWord`: "Destroying...", "Deleting..."). Errors from the call appear inside the dialog (`ErrorNotice`).

The foot of a dialog is `DialogFoot` (Cancel, and the button that does it; `busy` shows `busyWord`, one per action: "Adding...", "Saving...", "Starting...", never one "Working..." for all, and the spinner is not used; `disabled`; `onSubmit` for a button outside a form; `danger` for the confirming button of a destructive dialog; `cancel` renames Cancel to Close where nothing is undone). `ConfirmDialog` uses it. A foot that is not a Cancel and a do (Close alone, the progress of an operation: `CancelOp`, the log link, "Continue in background") is written by hand as `.dialog-foot`. `ModalButton` is the button that opens a dialog around a form (`testid`, `primary`, `title`, `description`, and the form as a function of `done`): the volumes' Add a volume and Add a member, and the network's Add a rule.

### Menus

Kobalte `DropdownMenu` (`.menu`, `.menu-item`, `.menu-sep`, `.why`). Three rules, each a past bug:

1. **The portal is mounted in place**: `<DropdownMenu.Portal mount={ref}>` into a wrapper next to the trigger (`.state-menu`, `.busy-line`, `.add-box-menu`, the action `.row`), not `document.body`. Solid wraps the portal in a `div`; in a flex row with a gap that div would be one more item and the row would move when a menu opens, so the wrapper is `display: contents` (`.state-menu`, `.busy-line` and the like).
2. **Raised while open**: the pane control that has an open menu goes to `z-index: 3`.
3. **An unavailable item is `aria-disabled`, not Kobalte `disabled`**, so the keyboard can reach it and the reason (`.why`) can be read; selecting it keeps the menu open (`closeOnSelect={false}`).

Menu text is the verb alone ("Up", "Halt", "Reload"); items that open a dialog end in `...` ("Up with options...", "Package as a box...", "Destroy...");
destructive items are `.danger`, below a separator.

### ActionBar and the state menu

`ActionBar` (`components/ActionBar.tsx`) in the environment head (`EnvironmentCard.tsx`): **the state label is the dropdown** (`.state-pill`, "Running v"). Its menu holds Up, Resume, Halt, Reload and, behind a separator, "Up with options...", "Reload with options...", Suspend, "Force stop...". **Provision and Destroy are under a "... More" button** beside it. While an operation runs the pill shows it instead ("Up running", spinner) and the menu gains View log and Cancel. The pill sums up the environment ("2 of 3 running", "Mixed") and the same menu acts on all machines ("Up all", "Halt all (2)"). Only steps that make sense in the current state are enabled; the rest stay in the menu with the reason. One line (`role="status"`) says when something holds every action back. The aria-label says both the state and what the menu is for: "Running: actions for web" (a machine), "Running: environment actions for shop".

**The machine page has no action bar in its header** (the owner's change of 2026-12-23): the same pieces are exported from `ActionBar.tsx` as `MachineActions` (one set of rules and one host for the dialogs, wrapping the Overview), `MachineStatePulldown` (the **State** row of the Status pane, with the `holdUp` line under it), `ProvisionButton` (**Run all...**, `.btn.small` in `.card-actions` at the end of the Provisioners pane's head; not shown when the machine has no provisioners; its reason, when off, is the `.hint` before it (`visible`) and its accessible description) and `OtherActions` (a pane, "Other actions", below SSH: **Package as a box...** and a `.btn.danger` **Destroy...**, each with a `.hint` that is the reason when it is off and what it does when it is not). The off buttons are `ReasonButton`s like the rest (`aria-disabled`, the reason as their description, which the `.hint` beside them is). Consequence: the Logs, Terminal, Screen and other tabs show no lifecycle actions or state; they are in the Overview. In the Status pane the links to the Settings tab (Tailnet, SSH agent, Introspection) are `class="hint"`: `0.84rem`, `--muted`, underlined by the browser, so axe's `link-in-text-block` passes.

### EnvironmentCard and MachineRow (the pane)

`EnvironmentCard`: a `section.card` whose head is one row: `EnvKind` icon (document: a Vagrantfile project; box: launched from a box), the name (mono, link), small `EnvMeta` icons (the words are `sr-only`), then the `ActionBar` at the right. `MachineRow` (`li.mrow`) is a grid (`.mrow`): name and state, kind and figures, addresses, charts on the right across those rows, ports and notes as rows of their own. Under 1100 px: two columns, the charts a row under (also on a phone).

**The whole pane opens the machine** (Journal 2026-12-19, "the cards" entry): the name `a.name` is the only link and its `::after` stretches over the pane (`position: absolute; inset: 0; z-index: 0`); every other control (`a:not(.name)`, `button`, `.state-menu`, `.busy-line`, the charts) is `position: relative; z-index: 1`. There is **no "Open" button**. Focus shows as a ring around the pane (`.mrow:has(a.name:focus-visible)`), hover underlines the name and washes the pane. The left border is the state (running ok, error bad, saved warn, not created dashed). Cost, accepted: text in a pane cannot be selected by dragging over the stretched link; addresses opt back in with `user-select: text`. New controls in a pane must be raised, or they are dead.

Addresses are smaller text (`0.72rem` mono, `--muted`), the tailnet DNS name on its own line below them.

### The environment page's tabs, and the change list

`pages/Environments.tsx`: below `EnvironmentCard`, `PageTabs` (`.tabs-root.env-tabs`, labelled "Environment sections", the same `.tabs` as the machine page, which wrap on a narrow screen): Network, Volumes, Snapshots, Activity, one URL segment each (`/environments/:env/:tab?`). The Network tab holds two sections, each with a visible `h2` (`.group-title`, in a `.section-head` row where it has an action) and an id of its own: **Tailnet** (`#tailnet`, `EnvTailnetKey`, only while the Tailscale feature is on) and **Network access** (`#egress`, `EnvEgress`, only while egress is on or a machine is isolated); **Certificates** (`#certs`, `EnvCerts`, after Network access: the certs plugin's state with a link to the Plugins tab when it is off, the authority, the requests to trust a server's authority as `UpstreamCard`s (the same card as in the egress tray, `CertRequests.tsx`), the trust tables with their add forms, and the issuance log; trust and log only while the plugin runs); the tab is there while either is, and an address with one of the ids scrolls to the section once it is drawn. Anything of the old address space leads to its place: `/tailnet` (the Tailnet tab that was) and `#tailnet` to `network#tailnet`, `#egress`/`#network` to the Network tab, `#volumes` and the others to theirs (`OLD_SECTIONS`). The first tab that is there is the page's own address, and the tabs are not drawn until the daemon has said which there are, so the first one does not change under the pointer. An address of a tab that isn't there is replaced by the first. A tab whose panel has one heading says it with an `sr-only` `h2` (the tab's name says it for the eyes); the headings inside a panel ("Rules", "Recent connections", `.section-title`) are `h3`.

**Headings and their action rows (`.group-title`, `.section-title`, `.section-head`, `.card-head`).** Two levels, no third. `.group-title` is the **main heading**: `1.1rem`, 650, sentence case, the text colour (not muted). It heads a group of cards on the page background, or a whole tab's section: the Overview's Host and Environments, the Network tab's Tailnet and Network access, the AI clients page's Connect a client, Terminals, Screens and Access tokens, a machine's Spec, "Sessions on this machine" of the Terminal tab, and the card that is a tab's whole section with its own switch or table (a machine's Telemetry, Logs, Usage, Tailnet, Introspection, SSH agent, Operations). `.section-title` is the heading of one card, or of a sub-group inside a section (`0.8rem`, 650, uppercase, `0.07em`, `--muted`; the text is sentence case): the cards of the Overview, the machine's Overview and Tailnet page, "Rules", "Recent connections" and "HTTPS inspection" under Network access, "Files" of a volume, "Check that it works", the chart titles of Usage. A heading that names something a guest wrote (a metric, a trace, a span) is a `.group-title`, because uppercase would change its text. Heading levels (`h2`, `h3`) follow the page's outline and do not decide the class; the class follows the rule above. Each has two places, and both use the same classes. (A) A card's own heading, inside the card: `h2.card-head.section-title` (or `.group-title`) when the heading is the whole head, or `header.card-head > h2` followed by the actions (a switch, `.card-actions`, buttons). (B) The heading of a group of cards, on the page: a bare `.group-title`, which brings its own room (`1.25rem` above, `0.6rem` below; a `.stack` child drops the room below, the gap of the stack does it, and the first thing of a tab's panel drops the room above; inside a `.card` there is no room at all, the card's `.stack` spaces it). When the heading has an action beside it, the pair is a `.section-head` row: heading left (`margin-right: auto`), actions right, wrapping so that at 360 px or 200% text the action drops to a row of its own, still at the right (`Add a rule...` in Network access, `How to connect`). `.card-head` is the same flex row with the card's padding and rule, and a `.section-head` inside a card has no margin. The left side of a `.section-head` need not be a heading: a volume's name and badges (`.vol-head`) with `Add a member...`, and the lone `Add a volume...` row, which is the row with no left side. The two places are told apart by the card's edge, the head's rule and the room around, not by a second look; do not add one. Do not use either class for a title that is not a heading (a name, a label of a field). `.win-head` (the Windows strip of the Screen and Terminal tabs) keeps `.section-title`. The main action is a `btn small primary`; an action that needs data of its own beside it (the Snapshots tab's `Save snapshot` is the submit button of the form that names it) stays with that data, and the Tailnet section's buttons belong to the key and the members they act on. A list of rows with a verb for each is a `table.t.act-end` in a `.table-wrap` (the members of a volume: Machine, Path, Access, Mounted, Remove), not a stack of lines. (The classes `.section-label`, `.env-section-title`, `.tab-toolbar` and `.vol-sub` were folded into these, and `.metric-title`, `.trace-title`, `.span-title`, `.usage-title`, `.tailnet-sub` and the bare `h3.label` / `h3.font-semibold` sub-headings after them; Journal 2026-12-24.)

`components/ChangeTable.tsx` is the list of the change log (Activity page, the Activity tab, filtered by `?env=&kind=&by=`): What (with the kind as a hint), Where, By, Result badge, When, and the operation's Log link and Cancel; what a guest wrote goes through `plain()`.

### Mini charts (sparklines)

`UsageCharts` in the pane: four fixed boxes (`.uchart`, `5.6rem x 3.7rem`; a row of four on narrow windows) in the order **CPU, Memory, Network, Disk**, the same order as the machine page's Usage section (`CHARTS` in `lib/usage.ts`, drawn by `sparksOf`). The big charts have a fifth, **Disk space** (`space`, last in `CHARTS`): it is not in the row, which stays the fixed four (a level that moves slowly would be a flat line in a box of 5.6rem, and the row is the place for what changes). One chart per metric; a box is label, figure and a `1.5` px line on its big chart's scale; the drawing is `aria-hidden` because the label and figure carry the words; boxes keep their size while figures come and when the machine is not running (the pane never changes height); a daemon that keeps no figures shows none. A click on a box does what a click on the pane does. Do not reuse the class `.usage-charts` (it belongs to the big charts; a second rule silently changed them, Journal 2026-12-20).

### The Overview layout

`pages/Overview.tsx`: h1 Overview; **Host first**, one consolidated section (`HostWarning` when Incus is not ready, then the host summary line, then the details: System, Resources, Guest agents), then an h2 "Environments" (`.group-title`) and the cards or the empty state. The host and the environments read independent queries and neither waits for the other; a host error shows in the host section only. `/#host` and the old `/host` scroll to the host section. (The Journal entry of 2026-12-19, "the Overview replaces ...", described environments first; the page has since moved Host to the top, follow the code.)

### The screen toolbar and the Desktop strip

`.screen-toolbar` (`LiveScreen.tsx`): **one row at 1280 x 800** (`fit.spec.ts` fails the stage otherwise: the stage must start at or above 250 px). Compact `.btn.small` at `0.8rem` (Krub is wider than the system font). Buttons are icon-only with `aria-label` **and** `title` wherever the icon is self-evident (Full screen, Screenshot, "Type in the screen", Sound); words stay for commands (Take over, Ctrl+Alt+Del, Apps, Run a command, Stop desktop). The keyboard-layout button is **fixed width** (`.layout-btn`, `15rem`, name cut with an ellipsis, full name in the title) because the name arrives after the screen asked the machine for its size, and a button that grew then could wrap the toolbar and shrink the stage (Journal 2026-12-17, fit). What taking over does is said before the press (`.takeover-hint`, also `aria-describedby`). Anything that comes and goes goes in the status row (`.screen-status-row`, fixed `1.5rem` high, a long text is cut and its whole is the `title`) or lies over the stage's corner (`.screen-notes`, `.screen-perf`, `.clip-pop`), never in the flow above the stage (Journal, "paint scheduling, and video streams" 2026-12-19: the Picture select wrapped the toolbar).

The Desktop window strip (`.win-panel`, `2.6rem` high, scrolls sideways): one box per window, `.win-row`, with the title button `.win-main` and the close button `.win-close` **inside** the box at its right. The focused window's box has the accent border and soft ground.

### Other patterns

- **Add box** (`pages/Boxes.tsx`): a `.btn.primary` menu trigger "+ Add box v" (the label is the object; ends with a chevron because it opens a menu) whose items open dialogs and end in `...`.
- **"Buy a license"** (`WindowsLicense.tsx`): a real link styled as `.btn`, to Microsoft in a new tab, with `IconExternal`, an accessible name that says where it goes ("Buy a Windows license (opens microsoft.com)"), `rel="noopener noreferrer"`, and a title saying nothing is sent. Links that leave the product always say so.
- **Plain links for navigation**: moving to another page is an `<A>` (the Activity "Log" link `OpLink`, "View log", crumbs, "Tailnet" in a notice), not a button. A button is for an action. `.link-btn` is a button that looks like a link, for an action inside running text.
- **Empty states** (`Empty` in `ui.tsx`): a card with an h2 saying what is missing and one line of what to do or a button; centred. `page` makes it the h1 for a dead end. A list that is empty inside a pane or a card says so with `EmptyLine` (`ui.tsx`, `.empty-line`): one plain muted line in the form "No snapshots yet." (the form is "No X yet."; where a line also says what to do, the sentence "No X yet." comes first), `card` when it is the card's whole body (`.card-body`), `role`, `aria-label` and `data-testid` pass through. It has no box and no icon: the boxed grey look (`.trace-empty`) is gone, and `.usage-empty`, `.egress-empty`, `.vol-none` and the bare `p.card-body.muted` copies are the same component now. A running search or a log with no lines (`.log-empty` in `LogList`) is not an empty list: it is a centred state with buttons over the log frame, and keeps its own class.
- **Quiet notes** (`.note`): the grey ground with a 3 px left rule that says what state something is in and why ("Logging is off", "Waiting for the first request"). `.note.ok|warn|info` colour the rule, `.note.compact` is for a panel (the screen's Performance verdict). It is not `.notice` (a tone-coloured box with an icon and the `Notice` component, for something to act on) and not `.note-warn`/`.note-bad`/`.note-info` (the small words in the machine head). `.win-note` (the last request in a window's panel) is a bordered box of its own and stays.
- **Loading and busy words**: `<Loading what="machines" />` ("Loading machines...", `role="status"`); a button that is working says so with a word for the act ("Adding...", "Saving..."; `DialogFoot`); `useBusyText` (`MachineParts.tsx`) turns an operation id into "Up running" ("Busy" until the operation is known), shared by the pane's pill and the Status pane's. Three ASCII dots for progress, never the single `…` character; that character is only for text that was cut short (`Start 1a2b3c4d…`) and a "From … to …" placeholder.
- **Tables** (`table.t`) are for records with several columns (Activity, Boxes, AI clients); a pane (`.mrow`) is for a thing with state and actions. One pattern for all 23:
  - The wrapper is `.table-wrap` (`overflow-x: auto`); inside a card it is bare, as the whole card it is `.card.table-wrap`, and `.table-wrap.boxed` is the same with its own border and radius (a table inside a pane: the volumes' members and uploads, Metrics, Traces, a chart's data). `.capped` is a boxed one of at most `13rem` that scrolls inside (the chart's table).
  - Every table is named by a `<caption class="sr-only">` (never `aria-label`, so one way to name it), and every head cell is `<th scope="col">` (a row head, `scope="row"`, in the chart tables). The last head cell of a column of buttons is `<th scope="col"><span class="sr-only">Actions</span></th>`.
  - Head: uppercase `0.74rem` muted. `.act-end` on the table: the last column is the actions, right-aligned, ends at the card's padding and is `white-space: nowrap` on every width (the table scrolls inside its wrapper on a phone before a button wraps); two or more controls in that cell are one `.row-inline` (they wrap between each other on a phone, never inside a label; words that may wrap there are `.wrap`). There is no class on the cell itself. `.nowrap` stays for a time column that must not break.
  - On a phone less important columns go (`.hide-sm`).
  - A table of the machine's own operations (`Operations.tsx`) is not `ChangeTable` because `/changes` has no machine filter.
- **The Catalog section and the USB section** (2026-12-25; no new component or class, only the ones above). *Catalog* (`components/CatalogSection.tsx`, below the boxes table of the Boxes page): `section.anchor-section#catalog` with a `.group-title` h2, one `table.t.act-end` in a `.table-wrap` (the Build button is a `ReasonButton`, off with the reason for an entry that is not for this computer), badges for the source, a service, a preview, `.disclosure` for an entry's facts, and a second table under an h3 `.section-title` for what the daemon left out. The build is a `Modal` whose progress view is the `.stages` list that the Windows box dialog uses (one list, two dialogs: change the class for both), with `CancelOp`, "View log" as an `<A>` and a foot that says "Continue in background" while it runs. *USB* (`pages/machine/UsbSection.tsx`, in the machine's Settings tab after Volumes): `section.card.anchor-section#usb` with a `header.card-head` (`.group-title` + `ReasonButton`), a `table.t.act-end`, an `EmptyLine`, a `ConfirmDialog` to detach and a `Modal` with a `fieldset` of `.check` radios (`.is-off`, `.why` for the reason a device can't be chosen). Both say what is refused before the press where the page knows it (`.note.warn` as the button's description) and show the daemon's own sentence for the rest in an `ErrorNotice`. A list that is asked for again on a timer (the attach window) is reconciled by key (`createStore` + `reconcile`), or the keyboard focus falls to the body at every answer.
- **Tabs** (`PageTabs`, `components/PageTabs.tsx`: the one component for the environment page and the machine page; it takes `label`, `tabs` as `[id, words]`, `value`, `onChange` and a `class` for the page's own hook, and puts its children in the one `forceMount` panel; `.tabs`, `.tab[aria-selected]`): a 3 px accent underline; on the machine page the paddings are the tight ones on every tab so the bar never moves (Journal 2026-12-19, "One header on every tab").
- **Small shared helpers** (so the markup needs no utility): `.item-name` (the name of a client, a token, a box or a machine in a list: semibold, breaks anywhere), `.bullets` (a bulleted list under a disclosure's summary), `.field-mid` and `.field-short` (`24rem` and `14rem`, a field that should not run the width of the card), `.measure` (`36rem`, a paragraph of prose), `.btn.multiline` (a button with a sentence on it that wraps), `.main-notice` (a notice above the page content), `.truncate-1` (a one-line ellipsis: put it on the element, never restate `overflow`, `text-overflow` and `white-space`; `.log-row > span` is the one exception, since its spans are the log's own).
- **A status row of settings** (`SettingsRow` in `pages/machine/LiveSummary.tsx`): `dt`, then `dd` with `OnOff`, what else is to be said, and the `Settings` link to the section; three of them are the Overview's tailnet, SSH agent and introspection lines.
- **Theme switcher**: `.seg.fill` with icons (System, Light, Dark), `aria-pressed`; it sets `data-theme` on `html`. `System` removes it.

## Layout and responsive rules

- **Shell**: a grid of `15.5rem` sidebar and `minmax(0, 1fr)` main. The sidebar is sticky, scrolls on its own, holds the brand, the nav (Overview, Boxes, Activity, AI clients, Tailnet, then "Environments" with counts, shown once there is one) and, at the foot, the daemon link state ("Live"/"Reconnecting..." as `role="status"`), the Theme switcher and Log out. Under 1024 px it is a drawer opened from a top bar; at 1024 px and over it can be put away (`html[data-sidebar="hidden"]`) and the top bar appears. A skip link is the first tab stop.
- **Page**: `.page-head` (the h1, then actions, wrapping), content `max-width: 76rem`; `.content.wide` (Terminal and Screen tabs) fills the window's height: the stage or terminal takes the room that is left (minimum `18rem` and `16rem`), the page scrolls only under that.
- **The machine page header** is one row on every tab (`.machine-top`): breadcrumbs, title and badges, the licence button, notes full width in a row of their own (Journal 2026-12-19; the state and the action bar moved to the Overview 2026-12-23).
- **Names and long text**: a grid column of automatic width is never narrower than its content: any list whose items may be long uses `grid-template-columns: minmax(0, 1fr)` (Journal 2026-12-16, "Long names broke the layout"). `overflow-wrap: anywhere` on `.content`, `.dialog`, `.toast-body`, `.drawer`. **On a phone, names are not cut with an ellipsis** (the person said ellipses in their drawings were not meant): a machine or environment name wraps. Ellipsis is for fixed-height one-line places (the status row, the keyboard-layout button, `.win-title`, a busy pill, a chart figure) and always has the full text in `title`. What the guest or a machine wrote is text, never markup, with `unicode-bidi: isolate`.
- **Phone**: no horizontal scroll at 360, 390 and 768 px (`layout.spec.ts`, which also checks that nothing is clipped, `checks.ts: clippedContent`). A button is `2.1rem` (`1.75rem` small) on every width. The pane's charts are asked for at every width.
- **Tables vs rows**: see Other patterns.

## Logo

Decided and built 2026-12-20 with the rename to wei: `components/Logo.tsx` (the sidebar and the login page), `public/favicon.svg` with `favicon-32.png` and `favicon-48.png`, and the pictures outside the web UI, all made by `scripts/logo/render.sh` from `assets/logo.svg` (headless browser in the Playwright container; it also writes `assets/logo-badge.svg`, the MSIX logos and the WSL `wei.ico`). Tested in `web/e2e/logo.spec.ts`. Source: `assets/logo.svg`, the 维 mark: the dark edge is `.cls-1` (#231815), the letter's face is `.cls-2` (white). `assets/logo.ai` and `logo.webp` do not ship.

- **In the web UI** (inline SVG, colours by CSS variables, no second file): *light theme*, a circle in the main content's colour `--bg` (#f4f3ef), also where it sits on the white sidebar (the person's choice, 2026-12-20); *dark theme*, a **white circle** and the letter's face (`.cls-2`) in `--accent` (#55c7bb), the dark edge unchanged.
- **The docs site** follows the web UI: `docs/public/logo-light.svg` (circle #f4f3ef) and `logo-dark.svg` (white circle, face #55c7bb).
- **Outside the web UI and the docs site** (WSL icon, MSIX, README, the tab icon): the white circle with the mark as drawn, **14 % padding**. No special 16 px mark (judged not feasible: clean from 32 px, readable at 24, mush at 16): the favicon is the SVG, PNG and ICO sizes start at 24 px (the .ico has 24, 32, 48, 64 and 256).

## Writing in the UI

- **Sentence case** for everything: buttons, headings, menu items, dialog titles ("Add box", "Package as a box...", not "Package As A Box"). Only the uppercase section labels use CSS `text-transform`; the text is still sentence case.
- **Plain words, said once.** "Halt", "Up", "Reload" are the product's verbs and match the CLI; otherwise "Stop", "Start", "Delete" are fine. No jargon for its own sake; no "wsl" in product names.
- **Say what an action affects before it is pressed**: the dialog body names the machines and their instances, what is deleted (snapshots, logs kept by the daemon, networks), what stays (synced folders on the host), and what cannot be undone. The confirming button names the act. A Take-over hint says who is told.
- **Numbers with units**: "1 MiB", "30 s", "2 of 3 running", `toLocaleString("en-US")` for counts, "N lines". Time is relative with the absolute time in the title (`<Time>`); a clock time is in the browser's locale.
- **Errors name the field**: a field error sits under its input (`.field-error`, `aria-describedby`, `aria-invalid`), and a 400 says `pointer: reason` (`describeError`). A product refusal names what is not supported rather than ignoring it (AGENTS.md). A conflict says "Another operation is running on it." and links to it.
- Three ASCII dots for "in progress" (`Saving...`) and for an item that opens a dialog; never the single `…` character, which is for text cut short. A busy word names the act, one per action ("Adding...", "Saving...", "Starting...", not "Working..." for all). No emoji, no exclamation marks, no em dashes.
- `document.title` is "Page - product" (set by `PageTitle`), so a screen reader hears where it landed.

## Accessibility

- **Names**: an icon-only control has `aria-label` (and `title` or the tooltip). A switch that reads "on/off" keeps the object as its name; the on/off word is `aria-hidden` because `aria-checked` says it. A menu trigger's name says state and purpose.
- **Live words**: text that changes by itself is a `role="status"` region with an `aria-label` where there are several (`Screen state`, `Message from the screen`, `Keyboard`). `role="alert"` only for a failure that just happened. The state line keeps saying the state while a short message comes and goes (its own element).
- **Focus**: one visible ring everywhere (`:focus-visible`, 2 px `--focus`, 2 px offset); a pane's ring goes round the pane. Dialogs trap and **return** focus (see Dialogs). The page title is focusable (`tabindex="-1"`, `PageTitle`) so a route change can move focus to it.
- **Target size**: WCAG 2.2 SC 2.5.8 wants 24 x 24 CSS px, or enough spacing. `.btn` and `.btn.small` pass; an icon button is `2.1rem` or `1.75rem` (26 px); `.tap-link` exists to give links in table cells 24 px. **Open question for the person**: `.win-close` is `1rem` = 15 px, with a `0.15rem` margin; it passes only by the spacing exception and is tight to the title button. The screen's status row buttons (Performance, the notices) are ordinary `.btn.small` now (`1.75rem`).
- **Contrast**: AA text pairs in both themes (the token table); a status is never colour alone; `forced-colors` has rules for charts and the waterfall.
- **Motion**: `prefers-reduced-motion` reduces every animation and transition to nothing (a rule at the top of `styles.css`), and `e2e/a11y.spec.ts` runs with it.
- **Keyboard**: everything reachable; a disabled-with-a-reason control stays in the tab order; menus are Kobalte (arrow keys, Escape, typeahead); `Escape` closes the clipboard pop.

## How it is tested

| Layer | Where | What it guards |
|---|---|---|
| Types | `npm run typecheck` | code and tests |
| vitest | `web/tests/` (`actionbar`, `overview`, `usage-charts`, `busyline`, `confirm`, `screenlive`...) | components and logic in jsdom, with the mock API |
| Playwright | `web/e2e/` | real layout: `fit.spec.ts` (screen and terminal fit at nine window sizes, toolbar in one row), `layout.spec.ts` (no overflow or clipping at 360/390/768/1280, even gaps), `a11y.spec.ts` (axe: wcag2a/aa, 2.1, **2.2 aa**, best-practice, both themes, reduced motion, menus and dialogs open), `overview.spec.ts`, `usability.spec.ts`, `machine-header.spec.ts`, `machine-top-spacing.spec.ts`, `usage.spec.ts`, `screen-*.spec.ts` (both painters: `screen-painter.spec.ts`; the 2D and the WebGL path) |
| Docs screenshots | `make docs-screenshots` (`web/e2e-docs`, a fixed window, zone and theme) into `docs/images/web-ui/` | the manual's pictures; remake them when visible UI changes |

Run the browser suites with `sh scripts/pw.sh` (a container when no browser is installed), after `npm run build:og` in `web/`.
`.agents/docs/testing.md` has the rest.

## Journal and TODO entries behind these decisions

- 2026-12-25, "The Catalog and USB sections of the web UI": where each went and why (USB in Settings beside Volumes, an Overview row only when a device is attached), the focus lost on a re-keyed list, and a dialog reset by a refetched entry.
- 2026-12-25, "Web UI cleanup": the audit, what each batch changed, and what is left (this guide's Component index is its result).
- 2026-12-15, "Web UI decisions a future reader might 'fix'": Vite + SolidJS, no cookies (a cookie would go to a guest app on a forwarded port), fragment token.
- 2026-12-16, "Long names broke the layout, and the layout test looked away": `minmax(0, 1fr)`; the test looks outside `<main>`.
- 2026-12-17, "a short message is shown beside the state, never in its place": the status line and its message are two elements.
- 2026-12-17, "'Resize the machine's screen' did nothing in an ordinary laptop window", and TODO "Screen and Terminal tabs fit the window": the stage is the room that is left; compact controls; one toolbar row.
- 2026-12-17, "charts of what a machine uses": hairline marks, series colours never in text; 2026-12-19, "the Overview replaces ..." (small charts per machine, aria-hidden, a reserved height); 2026-12-20, "the machine pane as a grid with four small charts" (order, `.mrow-charts`, `.mono` specificity).
- 2026-12-19, "One header on every tab of the machine page, and the busy pill as a menu": the header does not move between tabs; tight tab paddings; the pill is a menu.
- 2026-12-19, "a machine's Tailnet pane as a switch": the `.log-switch` look, the heading names it, disabled with a reason.
- 2026-12-19, "the Overview replaces 'All environments' and 'Host'" and its "Same day, the cards" paragraph: the stretched link, no "Open" button, the state-pill menu.
- 2026-12-19, "paint scheduling ...": the Picture select moved from the toolbar to the status row to keep one row.
- 2026-12-20, "Krub bundled as the web UI's text font": fonts in `public/`, 400 px table rules.
- JOURNAL.md, "logo decisions (were only in TODO.md)" (2026-12-21): the logo decisions above.

## Known inconsistencies

Open items only; each is a candidate for a small change. When you fix one, delete it from here (and say so in the Journal), and add what you meet.

1. **`.win-close` is 15 px** (`1rem`): under the 24 px target of WCAG 2.2 2.5.8, tight against `.win-main`. Open question for the person.
2. **Hand-made buttons that are not `.btn`**: `.app` (`AppLauncher`), `.win-main`, `.wf-name`, `.tab`, `.seg button` each restate font, border and cursor; none share hover or disabled rules.
3. **Hard-coded colours outside the tokens**: `#000` for the stage (intentional: a picture's letterbox), `#fff` on `--bad` in `.wf-errmark` (in dark `--bad` is #ff8f86, white on it is about 2:1; use an `--accent-text`-style token or a dark one), `#000` inside the `color-mix` of the waterfall's hatching, `rgb(0 0 0 / .45)` and `.5` for the two overlays (the drawer's and the dialog's: the same idea at two opacities), and `xtermTheme.ts` (necessary, but a third copy of the palette).
4. **Breakpoints mix px and rem** (`1023px`, `1100px`, `640px`/`641px`, `520px`, `400px`, `44rem`, `64rem`, `70rem`), and a rem in a media query is 16 px, not the page's 15: `44rem` is 704 px but looks like 660. The nav switch is at 1024 and the pane at 1100 with no stated reason.
5. **Phone ellipses**: `truncate-1` is used on environment names in the sidebar (`Shell.tsx`) and on the source and project path (`EnvSource.tsx`), and `.uchart-value`, `.win-title`, the busy pill cut text; the person said names must not be cut with an ellipsis on a phone. The sidebar and drawer lists are the places to check.
6. **z-index is a bare number everywhere** (0, 1, 3, 5, 6, 8, 20, 40, 50, 60, 61, 70, 90, 90, 100): the toast and the tooltip share 90, and the clipboard pop (8) and the notes (6) are numbers that only mean something in the stage. A short scale at the top of the file would help.
7. **`.mono` is outside `@layer`** so it beats layered rules that set `font-size` on the same element; a documented trap (Journal 2026-12-20) with no guard.
8. **The toast's Dismiss button is the letter "x"** (`Toaster.tsx`), a text glyph in `.btn.small.ghost`; the product has `IconCross` for it.
9. **Gaps off the scale**: the hairlines and the larger shape-of-one-thing gaps listed under Spacing rhythm are literals, and the padding of cards, wells and panes (`0.6rem 0.8rem`, `0.7rem 1rem`, `0.9rem 1rem`) is not on a scale at all.

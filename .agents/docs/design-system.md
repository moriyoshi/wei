# The web UI's design system

Deduced from the code in `web/src/` (2026-12-20), not invented: where this guide and the code differ, the
code wins and this file is out of date. Who it is for: people and agents who change the web UI. The agent skill
[`web-ui-design`](../skills/web-ui-design/SKILL.md) turns it into a workflow. The native Windows client follows the web
UI, see [`incus-winui-design`](../skills/incus-winui-design/SKILL.md).

All the styling is one file, `web/src/styles.css` (Tailwind 4 is imported on line 1, and a few utilities such as `m-0`,
`mb-4`, `ml-auto`, `text-sm` and `items-start` are used in the markup; everything else is our own classes, in
`@layer components`). Components are SolidJS; menus, dialogs and tooltips are Kobalte.

`rem` is 15 px here (`html { font-size: 15px }`, styles.css:125-133). Sizes below say `rem` and, where it matters, px.
A `rem` in a media query is the browser's 16 px, not 15 (so `44rem` is 704 px).

## Tokens

Every colour is a custom property on `:root`. There are three blocks, and **they must stay in step**:

| Block | Lines | When it applies |
|---|---|---|
| `:root` | 12-49 | light, the default |
| `@media (prefers-color-scheme: dark) { :root:not([data-theme="light"]) }` | 51-87 | the system says dark and the person has not chosen light |
| `:root[data-theme="dark"]` | 89-123 | the person chose dark in the sidebar's Theme switcher |

A token in one dark block and not the other is a bug the browser never reports: it shows up only under the other way of
getting to dark. A past bug was `--intensify` missing from the explicit block (not in the Journal; it was found in use, and the close button of the Desktop strip depends on it). Run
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
| Telemetry series | `--m1` to `--m8` | see styles.css:30-37 | styles.css:73-80 | telemetry charts and the waterfall |
| Shadow | `--shadow` | 0 1px 2px / 0 4px 16px, .06 | same, .4 and .35 | menus, dialogs, toasts, popovers; nothing else casts one |
| Fonts | `--font`, `--mono` | styles.css:46-47 | (same) | see Type |

The comment at styles.css:11 says the text pairs were checked to WCAG AA (4.5:1) in both themes when the palette was chosen; keep it true when you change a value. Status is never
colour alone: the icon (`stateIcon`, `IconError`...) or a word goes with it. Charts use thin marks, a hairline grid, and
text in `--text`/`--muted`, never in a series colour (styles.css:359); in print and forced-colours the lines differ by dash,
not hue (styles.css:423-428).

There are no tokens for radii, spacing, type size or z-index: they are literals, and this section is their only
registry.

### Radii

Literals in use: `0.2` and `0.25rem` (marks, bars), `0.3rem`, `0.4rem` (nav items, code, chart boxes, small inputs,
`.menu-item`), `0.45rem` (buttons, inputs, selects, `.seg`, the window box), `0.5rem` (notices-ish panels, toasts, stage, logs,
`.win-panel`), `0.6rem` (cards, `.menu`, `.drop`), `0.75rem` (dialogs and the two status-row pills), `999px` (badges, pills, the
switch), `50%` (dots). When you add a surface, take the one of the nearest existing sibling: control `0.45rem`, panel
`0.5rem`, card `0.6rem`, dialog `0.75rem`.

### Spacing rhythm actually used

Gaps are mostly `0.15 / 0.2 / 0.3 / 0.4 / 0.5 / 0.6 / 0.75 / 0.8 / 1 rem`. The structural ones:

- Between panels: `1rem` (`.content > .card + .card`, 199; `.stack:has(> .card, > .grid-2)`; `.grid-2`). `layout.spec.ts` ("gaps between panels are even") enforces it at 1440 and 390 px.
- Between related items in a `.stack`: `0.6rem`; in a button row (`.row`): `0.4rem 0.6rem`.
- Card: head `0.75rem 1rem`, body `0.9rem 1rem`. Page: `1.25rem 1.5rem 3rem` (phone `1rem 0.9rem 3rem`), max width `76rem`.
- Machine pane (`.mrow`): `0.7rem 1rem`, grid gap `0.15rem 1rem`.
- Dialog: `1.1rem 1.25rem`, gap `0.8rem`, wide `34rem`.
- Controls: `.btn` is `2.1rem` high (31.5 px), `.btn.small` `1.75rem`, inputs `2.2rem`, the icon-only link `1.6rem` (24 px).

### z-index layers

| z | What |
|---|---|
| 0 | the stretched link's `::after` (`.mrow a.name::after`, 231) |
| 1 | every other control of a pane, raised above the stretched link (234) |
| 3 | the pane control whose menu is open (`.mrow .state-menu:has([data-popper-positioner])`, 246): each raised control is its own stacking context, so without this the menu is drawn under the next pane's controls |
| 5, 6, 8 | in-stage popovers: chart tooltip (399), notes and Performance panels (567), clipboard pop (585) |
| 20 | the phone top bar (165) |
| 40, 50 | drawer overlay and drawer |
| 60, 61 | dialog overlay and dialog |
| 70 | `.menu` (above the dialog it may open from) |
| 90 | toasts (486) and tooltips (`.tip`, 668) |
| 100 | the skip link |

### Breakpoints

`max-width: 1023px` (sidebar becomes a drawer, with a top bar; `min-width: 1024px` for the "hide sidebar" feature), `1100px`
(the machine pane's grid goes to two columns and the charts to a row), `640px` (phone: `.hide-sm`, tighter tables, larger
`.btn.sq`, `.takeover-hint` on its own row), `520px` (`.kv` stacks), `400px` (tables tighter; added when Krub made them 10-16 px wider),
`44rem` (logs and the waterfall), `64rem` and `70rem` (the Telemetry grids). Mixed px and rem, see Known inconsistencies.

## Type

- **Krub** is the UI font (`--font`: Krub, then `ui-sans-serif, system-ui, ...`). Five bundled WOFF2 faces in
  `web/public/fonts/krub/` (Regular, Italic, Medium, SemiBold, Bold; licence `OFL.txt`; subset to Latin, Latin-1,
  Latin Extended-A, punctuation and arrows, 64 KB). Declared in styles.css:3-9, named by absolute URL because `og` does not rewrite
  `url()` in CSS, served from our own origin (`default-src 'self'`). Weights 550, 650 and 800 in the CSS map to the nearest face.
  Journal: "2026-12-20: Krub bundled as the web UI's text font". Krub is wider than the system fonts: leave room.
- **Monospace** (`--mono`: `ui-monospace, "Cascadia Mono", "SF Mono", Menlo, Consolas, ...`) is for things a person might copy or
  compare character by character: machine and environment names, box names, IPs and ports, instance names, tailnet device names
  and DNS names, commands (`code.cmd`, `pre.cmd`), the logs and the terminal. Use `<Mono>` or `class="mono"` (`0.93em`). Never
  for a sentence. Note: `.mono` is outside the layers, so it beats a `font-size` set on the same element: do not put `.mono` on an
  element that sets its own size (Journal 2026-12-20, "the machine pane as a grid").
- **Sizes in use** (rem, 1rem = 15 px): page title `1.35` (650, tight tracking); card/dialog titles `1.05`-`1.1`; body `1` (15 px,
  line-height 1.45); controls `0.9` (`.btn`), small `0.84` (`0.8` in the screen toolbar); notices and menu items `0.9`;
  hints, field labels, table text `0.84`-`0.92`; badges `0.78`; addresses in a pane `0.72` mono; uppercase section labels `0.74`-`0.8`
  (650, `letter-spacing` `0.06`-`0.08em`, `--muted`); chart ticks `11px`. Numbers that change use `font-variant-numeric: tabular-nums`.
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

`.btn` (styles.css:266): inline-flex, `0.4rem` gap, `2.1rem` high, `--surface` ground, `--border-strong` border, `0.45rem` radius, never wraps.
Modifiers: `.primary` (accent ground; one per view or dialog), `.danger` (red text and border), `.danger.solid` (the confirming button of a
destructive dialog), `.ghost` (no border or ground), `.small` (`1.75rem`), `.icon` and `.small.icon` (square, icon only), `.icon-only` (the
quiet 24 px one for copying a value beside it), `.sq` (a `2.1rem` square pair in a table cell, `2.4rem` on a phone). Disabled is `opacity .62`
and `not-allowed`; a button that is off for a reason **stays focusable** (`aria-disabled`) and says why (tooltip and `aria-describedby`), because a
`disabled` one can be neither focused nor read (`IconButton`, `ActionBar`'s `item`). `aria-pressed="true"` gives the soft accent ground.
Navigation is a link, not a button (see Links).

- `IconButton` (`components/IconButton.tsx`): a `.btn.sq` with `aria-label` and a Kobalte tooltip (hover and keyboard focus, `.tip`); `reason` is read out when disabled; `danger` for destructive.
- **Icon-only toolbar buttons**: `.btn.small.icon` with `aria-label` **and** `title` (Full screen, Screenshot, "Type in the screen"). The keyboard button sits before the clipboard switch.
- `CopyButton` (`components/CopyButton.tsx`): `icon` for icon-only (`IconCopy`, then `IconCheck` for 2 s); otherwise the words "Copy", "Copied", "Failed" stacked in one grid cell (`.copy-words`) with the inactive ones `visibility: hidden`, so the button never changes width. The visible words are `aria-hidden`; a `role="status"` span says "Copied to clipboard" or "Copy failed"; `label` is the accessible name and says what is copied (`Copy 10.0.0.4:8080`).

### Switches

`role="switch"` with `aria-checked`, never a checkbox styled as one. Two looks:

- **The clipboard toggle**: a `.btn.small.clip-btn` that reads "icon on/off" (`<IconClipboard /> on`), `.clip-state` has a fixed `min-width: 1.7em` so on/off do not move the toolbar; "on" gets the soft accent ground (`.clip-toggle button[aria-checked="true"]`, 544). `aria-label="Clipboard"`, the state word is `aria-hidden` because `aria-checked` says it. Its explanation (`.clip-pop`) lies over the stage's corner, on hover or focus, always in the DOM for screen readers. The sound toggle is the same pattern as an icon-only switch (`aria-label` "Sound on/off/none").
- **The pill switch** `.log-switch` (733): knob, track and "on/off" text. When the heading already says what it is for, the visible label is omitted and a visually hidden one names it (`TailnetSection`: `sr-only` "Put this machine on the tailnet"). The state word is `aria-hidden`. The class is called `log-` for a historical reason; it is the one switch of the product (Logs, Telemetry, Tailnet).

### Chips, badges, states

- `.badge` (pill, `0.78rem`, 600) with `.ok`, `.warn`, `.bad`, `.info`: a `-soft` ground, the matching text colour, an icon where it helps. `OpStatus`, `ProvisionerStatus`, the AI badge, the nav count.
- `.state` plus `.running/.error/.saved/.poweroff/.not_created`: icon and word in the state's colour (`STATE_LABEL`, `stateIcon` in `ui.tsx`: Running, Stopped, Suspended, Error, Not created). The word is the state, not a verb.
- `AgentChip` (`components/AgentUpdate.tsx`, `.agent-chip[data-kind]`): ok and busy muted, warn and off in warn, bad in bad. Quiet when fine.
- `.state-pill` is the state turned into the trigger of a menu (below). `.busy-pill` is a `.badge.info` that is a button: "Up running", with a spinner, a chevron and a menu (View log, Cancel). A long name is cut with an ellipsis here only, and its whole is the `title`.

### Notices and toasts

`<Notice tone="warn|bad|info|ok" role?>` (`ui.tsx`): `.notice`, soft ground, matching text, an icon (`IconError` for warn and bad, `IconInfo` for info and ok). Use `role="alert"` for something that just went wrong (`ErrorNotice`), `role="status"` with a `label` when it changes and the page has more than one live region. Inline: `.note-warn/.note-bad/.note-info` for a line in a pane (`MachineNotes`), `.hint` for explanation (`--muted`, `0.84rem`), `.field-error` under a field.
Toasts (`Toaster.tsx`, `lib/toasts`): bottom right, `.toast.success|info` in a polite `role="status"` region, errors in a separate `role="alert"` region at the top; a 4 px left edge in the kind's colour; an optional link ("View the operation in the way"); a Dismiss button (accessible name "Dismiss"). A toast says what started or failed, in a sentence, and links to the operation.

### Dialogs

`Modal` (`components/Modal.tsx`, Kobalte Dialog): overlay 60, `.dialog` 61, title as `h2`, description under it. Opened by state, so
**focus is handed back by hand**: the opener is remembered and refocused on close; when the opener was a menu item, which goes away with its
menu, focus goes to the menu's button. `restoreFocus` lets a dialog put it somewhere better. `ConfirmDialog` states **exactly what is affected** in the body (names in
`<span class="mono">`, a `.affected` list), the confirming button names the act ("Destroy", "Cut the power", not "OK"), `danger` makes it `danger solid`,
`requireText` makes the person type the environment's name for the large destructive cases, and the button says "Working..." while it
runs. Errors from the call appear inside the dialog (`ErrorNotice`).

### Menus

Kobalte `DropdownMenu` (`.menu`, `.menu-item`, `.menu-sep`, `.why`). Three rules, each a past bug:

1. **The portal is mounted in place**: `<DropdownMenu.Portal mount={ref}>` into a wrapper next to the trigger (`.state-menu`, `.busy-line`, `.add-box-menu`, the action `.row`), not `document.body`. Solid wraps the portal in a `div`; in a flex row with a gap that div would be one more item and the row would move when a menu opens, so the wrapper is `display: contents` (CSS 351 and 247).
2. **Raised while open**: the pane control that has an open menu goes to `z-index: 3` (246).
3. **An unavailable item is `aria-disabled`, not Kobalte `disabled`**, so the keyboard can reach it and the reason (`.why`) can be read; selecting it keeps the menu open (`closeOnSelect={false}`).

Menu text is the verb alone ("Up", "Halt", "Reload"); items that open a dialog end in `...` ("Up with options...", "Package as a box...", "Destroy...");
destructive items are `.danger`, below a separator.

### ActionBar and the state menu

`ActionBar` (`components/ActionBar.tsx`) with `stateMenu` (the environment head, `EnvironmentCard.tsx:218`, and the machine page, `Machine.tsx:100`): **the machine's state label is the dropdown** (`.state-pill`, "Running v"). Its menu holds Up, Resume, Halt, Reload and, behind a separator, "Up with options...", "Reload with options...", Suspend, "Force stop...". **Provision, Package as a box and Destroy are under a "... More" button** beside it. While an operation runs the pill shows it instead ("Up running", spinner) and the menu gains View log and Cancel. For an environment, the pill sums up ("2 of 3 running", "Mixed") and the same menu acts on all machines ("Up all", "Halt all (2)"). Only steps that make sense in the current state are enabled; the rest stay in the menu with the reason. One line (`role="status"`) says when something holds every action back. The aria-label says both the state and what the menu is for: "Running: actions for web".

### EnvironmentCard and MachineRow (the pane)

`EnvironmentCard`: a `section.card` whose head is one row: `EnvKind` icon (document: a Vagrantfile project; box: launched from a box), the name (mono, link), small `EnvMeta` icons (the words are `sr-only`), then the `ActionBar` at the right. `MachineRow` (`li.mrow`) is a grid (styles.css:209-222): name and state, kind and figures, addresses, charts on the right across those rows, ports and notes as rows of their own. Under 1100 px: two columns, the charts a row under (also on a phone).

**The whole pane opens the machine** (Journal 2026-12-19, "the cards" entry): the name `a.name` is the only link and its `::after` stretches over the pane (`position: absolute; inset: 0; z-index: 0`); every other control (`a:not(.name)`, `button`, `.state-menu`, `.busy-line`, the charts) is `position: relative; z-index: 1`. There is **no "Open" button**. Focus shows as a ring around the pane (`.mrow:has(a.name:focus-visible)`), hover underlines the name and washes the pane. The left border is the state (running ok, error bad, saved warn, not created dashed). Cost, accepted: text in a pane cannot be selected by dragging over the stretched link; addresses opt back in with `user-select: text`. New controls in a pane must be raised, or they are dead.

Addresses are smaller text (`0.72rem` mono, `--muted`), the tailnet DNS name on its own line below them.

### Mini charts (sparklines)

`UsageCharts` in the pane: four fixed boxes (`.uchart`, `5.6rem x 3.7rem`; a row of four on narrow windows) in the order **CPU, Memory, Network, Disk**, the same order as the machine page's Usage section (`CHARTS` in `lib/usage.ts:220`, drawn by `sparksOf`, 557). One chart per metric; a box is label, figure and a `1.5` px line on its big chart's scale; the drawing is `aria-hidden` because the label and figure carry the words; boxes keep their size while figures come and when the machine is not running (the pane never changes height); a daemon that keeps no figures shows none. A click on a box does what a click on the pane does. Do not reuse the class `.usage-charts` (it belongs to the big charts; a second rule silently changed them, Journal 2026-12-20).

### The Overview layout

`pages/Overview.tsx`: h1 Overview; **Host first**, one consolidated section (`HostWarning` when Incus is not ready, then the host summary line, then the details: System, Resources, Guest agents), then an h2 "Environments" (`.section-label.env-heading`) and the cards or the empty state. The host and the environments read independent queries and neither waits for the other; a host error shows in the host section only. `/#host` and the old `/host` scroll to the host section. (The Journal entry of 2026-12-19, "the Overview replaces ...", described environments first; the page has since moved Host to the top, follow the code.)

### The screen toolbar and the Desktop strip

`.screen-toolbar` (`LiveScreen.tsx:395`): **one row at 1280 x 800** (`fit.spec.ts` fails the stage otherwise: the stage must start at or above 250 px). Compact `.btn.small` at `0.8rem` (Krub is wider than the system font). Buttons are icon-only with `aria-label` **and** `title` wherever the icon is self-evident (Full screen, Screenshot, "Type in the screen", Sound); words stay for commands (Take over, Ctrl+Alt+Del, Apps, Run a command, Stop desktop). The keyboard-layout button is **fixed width** (`.layout-btn`, `15rem`, name cut with an ellipsis, full name in the title) because the name arrives after the screen asked the machine for its size, and a button that grew then could wrap the toolbar and shrink the stage (Journal 2026-12-17, fit). What taking over does is said before the press (`.takeover-hint`, also `aria-describedby`). Anything that comes and goes goes in the status row (`.screen-status-row`, fixed `1.5rem` high, a long text is cut and its whole is the `title`) or lies over the stage's corner (`.screen-notes`, `.screen-perf`, `.clip-pop`), never in the flow above the stage (Journal, "paint scheduling, and video streams" 2026-12-19: the Picture select wrapped the toolbar).

The Desktop window strip (`.win-panel`, `2.6rem` high, scrolls sideways): one box per window, `.win-row`, with the title button `.win-main` and the close button `.win-close` **inside** the box at its right. The focused window's box has the accent border and soft ground.

### Other patterns

- **Add box** (`pages/Boxes.tsx:125`): a `.btn.primary` menu trigger "+ Add box v" (the label is the object; ends with a chevron because it opens a menu) whose items open dialogs and end in `...`.
- **"Buy a license"** (`WindowsLicense.tsx:46`): a real link styled as `.btn`, to Microsoft in a new tab, with `IconExternal`, an accessible name that says where it goes ("Buy a Windows license (opens microsoft.com)"), `rel="noopener noreferrer"`, and a title saying nothing is sent. Links that leave the product always say so.
- **Plain links for navigation**: moving to another page is an `<A>` (the Activity "Log" link `OpLink`, "View log", crumbs, "Tailnet" in a notice), not a button. A button is for an action. `.link-btn`/`.linklike` is a button that looks like a link, for an action inside running text.
- **Empty states** (`Empty` in `ui.tsx`): a card with an h2 saying what is missing and one line of what to do or a button; centred. `page` makes it the h1 for a dead end. A list that is empty inside a pane says so in `.muted` ("No forwarded ports").
- **Loading and busy words**: `<Loading what="machines" />` ("Loading machines...", `role="status"`); a button that is working says so ("Working...", "Adding..."); `useBusyText` (`MachineParts.tsx`) turns an operation id into "Up running" ("Busy" until the operation is known), shared by the pane's pill and the machine header. Three ASCII dots, never the single `…` character.
- **Tables** (`table.t`) are for records with several columns (Activity, Boxes, AI clients); a pane (`.mrow`) is for a thing with state and actions. Table head: uppercase `0.74rem` muted; the last column of buttons ends at the card's padding (`.act-end`); on a phone less important columns go (`.hide-sm`), the table does not scroll sideways.
- **Tabs** (`.tabs`, `.tab[aria-selected]`): a 3 px accent underline; on the machine page the paddings are the tight ones on every tab so the bar never moves (Journal 2026-12-19, "One header on every tab").
- **Theme switcher**: `.seg.fill` with icons (System, Light, Dark), `aria-pressed`; it sets `data-theme` on `html`. `System` removes it.

## Layout and responsive rules

- **Shell**: a grid of `15.5rem` sidebar and `minmax(0, 1fr)` main. The sidebar is sticky, scrolls on its own, holds the brand, the nav (Overview, environments with counts, Boxes, Activity, AI clients, Tailnet) and, at the foot, the daemon link state ("Live"/"Reconnecting..." as `role="status"`), the Theme switcher and Log out. Under 1024 px it is a drawer opened from a top bar; at 1024 px and over it can be put away (`html[data-sidebar="hidden"]`) and the top bar appears. A skip link is the first tab stop.
- **Page**: `.page-head` (the h1, then actions, wrapping), content `max-width: 76rem`; `.content.wide` (Terminal and Screen tabs) fills the window's height: the stage or terminal takes the room that is left (minimum `18rem` and `16rem`), the page scrolls only under that.
- **The machine page header** is one row on every tab (`.machine-top`): title, state and badges at the left, the action bar at the right (wrapping below on a narrow window), notes full width in a row of their own (Journal 2026-12-19).
- **Names and long text**: a grid column of automatic width is never narrower than its content: any list whose items may be long uses `grid-template-columns: minmax(0, 1fr)` (Journal 2026-12-16, "Long names broke the layout"). `overflow-wrap: anywhere` on `.content`, `.dialog`, `.toast-body`, `.drawer`. **On a phone, names are not cut with an ellipsis** (the person said ellipses in their drawings were not meant): a machine or environment name wraps. Ellipsis is for fixed-height one-line places (the status row, the keyboard-layout button, `.win-title`, a busy pill, a chart figure) and always has the full text in `title`. What the guest or a machine wrote is text, never markup, with `unicode-bidi: isolate`.
- **Phone**: no horizontal scroll at 360, 390 and 768 px (`layout.spec.ts`, which also checks that nothing is clipped, `checks.ts: clippedContent`). Touch targets grow (`.btn.sq` to `2.4rem`). The pane's charts are asked for at every width.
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
- **Numbers with units**: "1 MiB", "30 s", "2 of 3 running", `toLocaleString("en-US")` for counts, "N lines". Time is relative with the absolute time in the title (`<Time>`).
- **Errors name the field**: a field error sits under its input (`.field-error`, `aria-describedby`, `aria-invalid`), and a 400 says `pointer: reason` (`describeError`). A product refusal names what is not supported rather than ignoring it (AGENTS.md). A conflict says "Another operation is running on it." and links to it.
- Three ASCII dots for "in progress" (`Working...`) and for an item that opens a dialog. No emoji, no exclamation marks, no em dashes.
- `document.title` is "Page - product" (set by `PageTitle`), so a screen reader hears where it landed.

## Accessibility

- **Names**: an icon-only control has `aria-label` (and `title` or the tooltip). A switch that reads "on/off" keeps the object as its name; the on/off word is `aria-hidden` because `aria-checked` says it. A menu trigger's name says state and purpose.
- **Live words**: text that changes by itself is a `role="status"` region with an `aria-label` where there are several (`Screen state`, `Message from the screen`, `Keyboard`). `role="alert"` only for a failure that just happened. The state line keeps saying the state while a short message comes and goes (its own element).
- **Focus**: one visible ring everywhere (`:focus-visible`, 2 px `--focus`, 2 px offset, styles.css:135); a pane's ring goes round the pane. Dialogs trap and **return** focus (see Dialogs). The page title is focusable (`tabindex="-1"`, `PageTitle`) so a route change can move focus to it.
- **Target size**: WCAG 2.2 SC 2.5.8 wants 24 x 24 CSS px, or enough spacing. `.btn` and `.btn.small` pass; `.btn.icon-only` is `1.6rem` = 24 px exactly; `.tap-link` exists to give links in table cells 24 px. **Open question for the person**: `.win-close` is `1rem` = 15 px, with a `0.15rem` margin; it passes only by the spacing exception and is tight to the title button. Also `.screen-notes-btn` and `.screen-perf-btn` are `1.5rem` = 22.5 px.
- **Contrast**: AA text pairs in both themes (the token table); a status is never colour alone; `forced-colors` has rules for charts and the waterfall.
- **Motion**: `prefers-reduced-motion` reduces every animation and transition to nothing (styles.css:137), and `e2e/a11y.spec.ts` runs with it.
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
- TODO.md, "Logo for wei": the logo decision above.

## Known inconsistencies

Not fixed here; each is a candidate for a small change. File:line is `web/src/` and is as of 2026-12-20.

1. **`.win-close` is 15 px** (styles.css:622, `1rem`): under the 24 px target of WCAG 2.2 2.5.8, tight against `.win-main`. Open question for the person (also `.screen-notes-btn` 569/564 and `.screen-perf-btn`, `1.5rem` = 22.5 px).
2. **Four icon-button systems**: `.btn.icon` (281), `.btn.small.icon` (276), `.btn.icon-only` (279) and `.btn.sq` (665) overlap, with `.btn.ghost` (274) beside them; the sizes differ (`2.1`, `2rem`, `1.6rem`, `2.4rem` on a phone). Pick one square size per density.
3. **Two link-looking buttons**: `.link-btn` (282) and `.linklike` (745) are the same rule with two names (only `.linklike` has a disabled style).
4. **Hand-made buttons that are not `.btn`**: `.screen-notes-btn` (564), `.screen-perf-btn` (569), `.app` (`AppLauncher`), `.win-main`, `.wf-name`, `.tab`, `.seg button` each restate font, border and cursor; none share hover or disabled rules.
5. **Hard-coded colours outside the tokens**: `#000` for the stage (550, intentional: a picture's letterbox), `#fff` on `--bad` in `.wf-errmark` (873: in dark `--bad` is #ff8f86, white on it is about 2:1, use `--accent-text`-style token or a dark one), `#000` inside `color-mix` (877), `rgb(0 0 0 / .45)` and `.5` for the two overlays (174, 327; the same idea at two opacities), and `xtermTheme.ts:5-12` (necessary, but a third copy of the palette).
6. **`.log-switch*` is the product's only switch but is named for logs** (733-743) and used by Tailnet and Telemetry; rename to `.switch` in the rename pass.
7. **`var(--muted, inherit)` and `var(--bg, transparent)` fallbacks** (`.login-card dt` 506, `.screen-perf` dt and verdict, 579 and 581) hide a missing token; the tokens always exist.
8. **Breakpoints mix px and rem** (`1023px`, `1100px`, `640px`/`641px`, `520px`, `400px`, `40rem`, `44rem`, `64rem`, `70rem`), and a rem in a media query is 16 px, not the page's 15: `44rem` is 704 px but looks like 660. There is also an empty `@media (max-width: 40rem) { }` (634-635). The nav switch is at 1024 and the pane at 1100 with no stated reason.
9. **Radii and gaps are a dozen literals** (`0.2` to `0.75rem`, no tokens), and `.menu-item` (0.4) sits inside `.menu` (0.6) with `0.3rem` padding while `.seg` and `.btn` use `0.45`. A `--radius-*` and `--gap-*` scale would end guessing.
10. **Phone ellipses**: `truncate-1` is used on environment names in the sidebar (`Shell.tsx:35`) and on the source and project path (`EnvSource.tsx:36`, `:41`), and `.uchart-value`, `.win-title`, the busy pill cut text; the person said names must not be cut with an ellipsis on a phone. The sidebar and drawer lists are the places to check.
11. **z-index is a bare number everywhere** (0, 1, 3, 5, 6, 8, 20, 40, 50, 60, 61, 70, 90, 90, 100): the toast and the tooltip share 90, and the clipboard pop (8) and the notes (6) are numbers that only mean something in the stage. A short scale in the file's header would help.
12. **`.mono` is outside `@layer`** (146) so it beats layered rules that set `font-size` on the same element; a documented trap (Journal 2026-12-20) with no guard.
13. ~~**Product name in the UI**~~ done with the rename: `PageTitle` sets "... - wei", `index.html` has `<title>wei</title>`, the brand is the logo and "wei".
14. **The toast's Dismiss button is the letter "x"** (`Toaster.tsx:32`), a text glyph in `.btn.small.ghost`; the product has `IconCross` for it.
15. **The three blocks list tokens in different orders**: the explicit dark block lists `--intensify` between `--bad-soft` and `--info` (styles.css:103) while the other two blocks keep it after `--log-bg`; harmless today, but it is how the earlier omission went unnoticed. The tokens script catches a missing value, not an order.

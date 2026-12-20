---
name: web-ui-design
description: Design, implement or review the web UI's screens, components and styles in web/ (SolidJS, Kobalte, web/src/styles.css). Use for new pages, panes, menus, dialogs, toolbars, icons, colours and theme work, responsive and accessibility fixes, and for reviewing a change that touches visible UI.
---

# Web UI design

The web UI is one small system: tokens in `web/src/styles.css`, a few components, and patterns that each
came from a decision or a bug. A new screen should look as if it had always been there, in both themes, at 360 px and at
1280 x 800, and be usable with the keyboard and a screen reader. Reuse first; add last.

## Workflow

1. **Read the guide**: `.agents/docs/design-system.md` (tokens, type, icons, components, layout, writing, accessibility,
   known inconsistencies). Then `AGENTS.md`, and search `JOURNAL.md` for the feature before "fixing" something that looks odd.
   Native client parity: the sibling skill `incus-winui-design` follows this UI, so tell it what changed.
2. **Find the closest existing thing** and use it (the guide's "Component index" lists them, and "Which one?" picks between them):
   - a status pill: `Badge` (`StatusBadge`, `OnOff`, `KeyBadges`), never a hand-written `<span class="badge">`;
   - Cancel of an operation: `CancelOp` (always red); a dialog: `Modal` or `ConfirmDialog`, its foot `DialogFoot` (a busy word per act, "Saving..."), and `ModalButton` for the button that opens a form in a dialog;
   - a button, menu item or link that is off for a reason: `ReasonButton`, `ReasonItem`, `ActionLink` (`Reason.tsx`: stays focusable, says why; native `disabled` only for a dialog's submit);
   - an icon-only button: `IconButton` (`.btn.icon`, `2.1rem`, or `1.75rem` with `small`), `CopyButton` to copy;
   - a feature that is on or off for a machine: `FeatureSwitch` (the pill `.switch`) in a card with `.pane-head`/`.pane-body`, `.note` for its state line and `.well` for its settings; the clipboard toggle is the other switch look;
   - something a button shows and hides in place: `Accordion` (a header with a turning triangle and the label in both states); a native `<details>` is `.disclosure`; a list of actions is a menu; a floating box is a tray or popover;
   - the tabs of a page: `PageTabs`; a `dt`/`dd` that says on or off and links to Settings: `SettingsRow`;
   - a list of records: `table.t` in a `.table-wrap`, a `<caption class="sr-only">`, `scope="col"` heads, `.act-end` when the last column is actions; nothing to list: `EmptyLine` ("No X yet."), a page with nothing: `Empty`;
   - a machine or environment pane (`EnvironmentCard.tsx`), a state or action menu (`ActionBar.tsx`), a notice (`Notice` in `ui.tsx`), a toolbar button (`LiveScreen.tsx`).

   A second implementation of a button, chip, switch or menu is a defect.
   **Headings have two levels and no third**: `.group-title` for a group of cards or a whole tab's section (sentence case, `1.1rem`), `.section-title` for a card or a sub-group (small uppercase look); `h2`/`h3` follow the outline, the class follows that rule.
3. **Use tokens, never raw colours.** `var(--surface)`, `--text`, `--muted`, `--accent`, `--ok/--warn/--bad/--info` with their
   `-soft` grounds. A new token goes in all three blocks (`:root`, the `prefers-color-scheme: dark` one, `:root[data-theme="dark"]`),
   then run `python3 -I .agents/skills/web-ui-design/scripts/tokens.py` (exit 1 means the blocks differ). Type size, radius and gap are scales,
   not literals: `--fs-xs/sm/md/lg/xl/2xl`, `--radius-mark/ctl/card/dialog/pill`, `--gap-1..4` (on `html`, theme-independent; take the nearest sibling's step, do not add
   a new size). z-indexes are literals (guide: Tokens). Tailwind is limited to its four utilities (`mb-4`, `ml-auto`, `text-sm`, `items-start`); a layout need is a product class (`row`, `stack`, `plain-list`, `hint`). Status is never colour alone: add an icon or a word.
4. **Build it**: Krub for text, `.mono` for names, IDs and addresses. Icons come from `components/icons.tsx` (16 px grid, 1.6 stroke,
   `currentColor`, `aria-hidden`); the control carries the name. Navigation is a link (`<A>`), an action is a button. Say what an
   action affects before it is pressed; sentence case; three ASCII dots (never the single `…` character); no emoji and no em dashes. Format with `make fmt-js` (oxfmt, never prettier) and lint with `make lint-js`.
5. **Check both themes and the sizes the specs use**: light and dark (explicit and system), 360, 390, 768, 1280 x 800 (the screen toolbar
   must stay one row; the stage starts at or above 250 px), 1440. Long names wrap (no ellipsis for names on a phone), and a list
   column is `minmax(0, 1fr)`. Nothing that comes and goes may resize the stage or move a toolbar.
6. **Accessibility checklist** (full list in `references/checklist.md`): accessible names on icon buttons; `role="status"` for
   changing text; visible focus and focus returned after a dialog or menu; target at least 24 x 24 px (WCAG 2.2 SC 2.5.8; `.btn` is `2.1rem`, `.btn.small` and an icon button `1.75rem`); contrast in
   both themes; reduced motion; keyboard-reachable disabled controls with the reason; no new axe violations.
7. **Test** (see below), update `TODO.md`, and append a `JOURNAL.md` entry when you learned something (a decision, a trap).
8. **Docs screenshots**: when visible UI changed, remake the manual's pictures (`make docs-screenshots`, needs podman and a fresh
   `npm run build:og`) and check `docs/` text still matches. Do not hand-edit the PNGs.

## Tests to run and add

From `web/`:

```sh
npm run -s typecheck
npm test                                  # vitest: tests/*.test.ts(x), add one per new component or rule
npm run build:og                          # the Playwright specs run against this build
sh scripts/pw.sh e2e/<spec>.spec.ts       # the relevant ones, see below
```

Pick specs by what you touched: `fit.spec.ts` (screen or terminal tabs, toolbar), `layout.spec.ts` (anything that can overflow:
phone widths, long names, even panel gaps), `a11y.spec.ts` (axe in both themes; add your page or open state to it), `overview.spec.ts`,
`machine-header.spec.ts`, `usage.spec.ts`, `screen-*.spec.ts` (both painters, 2D and WebGL), `usability.spec.ts`. Add a spec for a
layout rule with a number in it ("stays one row at 1280 x 800"). Do not run the browser suites while another harness holds
`build/heavy.lock`. API changes: edit `api/openapi.yaml` first, then `npm run gen`.

## Reporting

For a review, lead with findings: the screen and state, what is wrong, who it affects (theme, size, keyboard, screen reader),
the file and line, the token or component that should be used, and how to verify. For an implementation, say what you reused, what
is new, which themes and sizes you looked at, the tests you ran and the ones you could not, and any open question for the person
(for example the 15 px `.win-close`). Add inconsistencies you meet to the guide's "Known inconsistencies" instead of fixing them
in passing.

## Example requests

- "Add a Restart button to the machine page." The lifecycle actions are in the Overview, not in the header: the state pull-down (`MachineStatePulldown`) is in the Status pane and holds Up, Halt, Reload and the rest; Provision ("Run all...", `ProvisionButton`) is in the Provisioners pane; Package as a box and Destroy are in the "Other actions" pane (`OtherActions`). A new action goes in the pull-down (a menu item made with `ReasonItem`, the availability rule in `createActions`), or, for something done once rather than to keep the machine going, a `ReasonButton` row in "Other actions"; there is no More menu on the machine page (the environment card's `ActionBar` has one: Provision and Destroy), and the machine list's panes have no buttons of their own.
- "Make the screen toolbar show a new option." An icon-only `.btn.small.icon` with `aria-label` and `title`, placed so the row stays one line at 1280 x 800; if it is not, it goes in the status row or a popover over the stage.
- "Dark mode looks wrong on the new panel." Replace the raw colour by a token, then run the tokens script.

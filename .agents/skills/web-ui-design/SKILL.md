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
2. **Find the closest existing thing** and copy its structure: a machine or environment pane (`EnvironmentCard.tsx`), a state or
   action menu (`ActionBar.tsx`), a confirm dialog (`Modal.tsx`), a switch (`log-switch`, clipboard toggle), a notice (`ui.tsx`),
   a toolbar button (`LiveScreen.tsx`). A second implementation of a button, chip or menu is a defect.
3. **Use tokens, never raw colours.** `var(--surface)`, `--text`, `--muted`, `--accent`, `--ok/--warn/--bad/--info` with their
   `-soft` grounds. A new token goes in all three blocks (`:root`, the `prefers-color-scheme: dark` one, `:root[data-theme="dark"]`),
   then run `python3 -I .agents/skills/web-ui-design/scripts/tokens.py` (exit 1 means the blocks differ). Radii, gaps and z-indexes are
   literals: take the nearest sibling's (guide: Tokens). Status is never colour alone: add an icon or a word.
4. **Build it**: Krub for text, `.mono` for names, IDs and addresses. Icons come from `components/icons.tsx` (16 px grid, 1.6 stroke,
   `currentColor`, `aria-hidden`); the control carries the name. Navigation is a link (`<A>`), an action is a button. Say what an
   action affects before it is pressed; sentence case; three ASCII dots; no emoji and no em dashes.
5. **Check both themes and the sizes the specs use**: light and dark (explicit and system), 360, 390, 768, 1280 x 800 (the screen toolbar
   must stay one row; the stage starts at or above 250 px), 1440. Long names wrap (no ellipsis for names on a phone), and a list
   column is `minmax(0, 1fr)`. Nothing that comes and goes may resize the stage or move a toolbar.
6. **Accessibility checklist** (full list in `references/checklist.md`): accessible names on icon buttons; `role="status"` for
   changing text; visible focus and focus returned after a dialog or menu; target at least 24 x 24 px (WCAG 2.2 SC 2.5.8); contrast in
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

- "Add a Restart button to the machine pane." It goes in the state menu (`ActionBar`, `machineActions`), not as a new pane button; panes have no buttons of their own.
- "Make the screen toolbar show a new option." An icon-only `.btn.small.icon` with `aria-label` and `title`, placed so the row stays one line at 1280 x 800; if it is not, it goes in the status row or a popover over the stage.
- "Dark mode looks wrong on the new panel." Replace the raw colour by a token, then run the tokens script.

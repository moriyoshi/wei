# Web UI review checklist

Tick each one for the screen and for every state it can be in (empty, loading, busy, error, disabled, long names).

## Look
- [ ] Only tokens for colour; the same screen in light, dark (explicit) and dark (system). Tokens script exits 0.
- [ ] Status shown by icon or word as well as colour. Soft ground with the matching text colour.
- [ ] Font size, radius and gap from the scales (`--fs-*`, `--radius-*`, `--gap-*`), not new literals; only overlays cast a shadow.
- [ ] Headings: `.group-title` (group or tab section) or `.section-title` (card or sub-group); no third look.
- [ ] Krub for text; mono for names, IDs, addresses; numbers that change use tabular figures.
- [ ] A nearby existing component was reused (`Badge`, `CancelOp`, `DialogFoot`, `ReasonButton`, `FeatureSwitch`, `Accordion`, `PageTabs`, `EmptyLine`, the table pattern); no second button, chip, switch or menu style. Shown-and-hidden-in-place is an `Accordion`, a native `<details>` is `.disclosure`.

## Layout
- [ ] 360, 390, 768, 1280 x 800, 1440: no sideways scroll, nothing clipped (`layout.spec.ts`).
- [ ] Names wrap on a phone; ellipsis only in fixed one-line places, with the whole text in `title`.
- [ ] Grid columns that hold long text are `minmax(0, 1fr)`.
- [ ] Screen toolbar still one row at 1280 x 800; no fixed-height row changes height when text arrives (`fit.spec.ts`).
- [ ] Controls inside a machine pane are raised (z-index 1) above the stretched name link.
- [ ] A menu is mounted in place with a `display: contents` wrapper, and its trigger is raised while open.

## Words
- [ ] Sentence case, plain words, three ASCII dots (never `…`), a busy word per action, units on numbers.
- [ ] A destructive or far-reaching action says what it affects before it is pressed; the confirm button names the act.
- [ ] Errors name the field (`aria-invalid`, `aria-describedby`); a refusal says what is not supported.

## Accessibility
- [ ] Icon-only control: `aria-label` and `title` or tooltip; icon `aria-hidden`.
- [ ] Switch: `role="switch"` and `aria-checked`; the on/off word is `aria-hidden`; a hidden label when the heading names it.
- [ ] Changing text is `role="status"` (named when there are several); `role="alert"` only for a fresh failure.
- [ ] Focus ring visible; focus returns to the opener after a dialog or menu; route change lands on the page title.
- [ ] Target at least 24 x 24 px or enough spacing (WCAG 2.2 2.5.8; `.btn.small` and icon buttons are `1.75rem`). Known exceptions are listed in the guide.
- [ ] A table has a `<caption class="sr-only">`, `scope="col"` heads and `.act-end` for a last column of actions; an empty list is an `EmptyLine`.
- [ ] A control that is off for a reason stays focusable (`aria-disabled`) and gives the reason.
- [ ] `prefers-reduced-motion` honoured; no information only in an animation.
- [ ] `e2e/a11y.spec.ts` covers the page or the open state, in both themes.

## Done
- [ ] typecheck, vitest, `make lint-js fmt-js-check` (oxfmt; `make fmt-js` formats), the relevant Playwright specs; docs screenshots remade if the UI changed; TODO and JOURNAL updated.

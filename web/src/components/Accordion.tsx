import { type JSX, Show } from "solid-js";

/**
 * Something that is shown and hidden in place, by a button: a header row (a triangle that points right and turns down when it is open,
 * then the label) and the body under it. The header is a button with `aria-expanded` and `aria-controls`; the triangle is decoration.
 * The page owns whether it is open. It looks like the marker of a `<details>` summary (`.disclosure`), and is a button only because
 * the state is the page's (a remembered fold, a switch that opens it).
 *
 * - `bare`: no box (a chart's table, the Connect section's body, which have their own); otherwise one bordered box holds both.
 * - `keepMounted`: the body stays in the page, hidden, when it is folded (the settings of a feature, whose text other elements
 *   describe by id); otherwise it is not rendered while folded.
 * - `note`: a line under the header while it is folded (what is inside).
 */
export function Accordion(p: {
  label: string;
  /** The id of the body, which the button controls. */
  id: string;
  open: boolean;
  onToggle: () => void;
  bare?: boolean;
  keepMounted?: boolean;
  note?: JSX.Element;
  /** Class of the body. */
  bodyClass?: string;
  children: JSX.Element;
}) {
  return (
    <div class="accordion" classList={{ bare: p.bare }}>
      <button
        type="button"
        class="accordion-head"
        aria-expanded={p.open}
        aria-controls={p.id}
        onClick={() => p.onToggle()}
      >
        <span class="accordion-mark" aria-hidden="true" />
        {p.label}
      </button>
      <Show when={!p.open && p.note}>
        <p class="hint accordion-note">{p.note}</p>
      </Show>
      <Show when={p.keepMounted || p.open}>
        <div id={p.id} class={p.bodyClass} hidden={p.keepMounted ? !p.open : undefined}>
          {p.children}
        </div>
      </Show>
    </div>
  );
}

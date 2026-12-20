import { createMemo, createSignal, For, Show } from "solid-js";
import type { Span } from "../../api/types";
import { pieces, pieceText } from "../../lib/logs";
import {
  durationText,
  durationTicks,
  layoutTrace,
  MAX_NAME,
  probablyCut,
  type WaterfallRow,
} from "../../lib/telemetry";
import { MessageText } from "../logs/LogList";

const pct = (x: number) => `${Math.round(x * 1000) / 1000}%`;
/** The widest the names column indents: deeper spans are still in order, marked by their depth number. */
const MAX_INDENT = 10;

/**
 * A trace as a tree of spans on a time axis: each row is a span, its bar is where it began and how long it lasted, in the colour
 * of its service (or the mark of an error). Rows are buttons: one opens the span's details beside the waterfall. The names are
 * text from the machine.
 */
export function Waterfall(p: { spans: Span[]; selected: string | undefined; onSelect: (id: string) => void }) {
  const wf = createMemo(() => layoutTrace(p.spans));
  const [folded, setFolded] = createSignal<Set<string>>(new Set());
  const services = createMemo(() => [...new Set(p.spans.map((s) => s.service ?? ""))].sort());
  const slot = (s: Span) => (services().indexOf(s.service ?? "") % 6) + 1;
  /** The rows that are shown: those under a folded span are not. */
  const shown = createMemo(() => {
    const out: WaterfallRow[] = [];
    const rows = wf().rows;
    for (let i = 0; i < rows.length; i++) {
      out.push(rows[i]!);
      if (folded().has(rows[i]!.span.span_id)) i += rows[i]!.below;
    }
    return out;
  });
  const total = () => Math.max(1, wf().total);
  const ticks = createMemo(() => durationTicks(wf().total));
  const toggle = (id: string) =>
    setFolded((s) => {
      const n = new Set(s);
      if (!n.delete(id)) n.add(id);
      return n;
    });

  let list!: HTMLDivElement;
  function key(e: KeyboardEvent) {
    const btns = [...list.querySelectorAll<HTMLButtonElement>("button.wf-name")];
    const at = btns.indexOf(document.activeElement as HTMLButtonElement);
    let to: number | undefined;
    if (e.key === "ArrowDown") to = Math.min(btns.length - 1, at + 1);
    else if (e.key === "ArrowUp") to = Math.max(0, at - 1);
    else if (e.key === "Home") to = 0;
    else if (e.key === "End") to = btns.length - 1;
    else if ((e.key === "ArrowLeft" || e.key === "ArrowRight") && at >= 0) {
      const id = btns[at]!.dataset.span!;
      const row = wf().rows.find((r) => r.span.span_id === id);
      if (row && row.below > 0 && folded().has(id) === (e.key === "ArrowRight")) toggle(id);
      e.preventDefault();
      return;
    }
    if (to === undefined) return;
    e.preventDefault();
    btns[to < 0 ? 0 : to]?.focus();
  }

  return (
    <div class="wf" ref={list} onKeyDown={key} data-testid="waterfall">
      <Show when={wf().cyclic}>
        <p class="hint">Some spans name each other as parents (the application's doing). They are shown as roots.</p>
      </Show>
      <div class="wf-axis" aria-hidden="true">
        <span>Span</span>
        <span class="wf-axis-bar">
          <For each={ticks()}>
            {(t) => (
              <span class="wf-tick" style={{ left: pct((t / total()) * 100) }}>
                {durationText(t)}
              </span>
            )}
          </For>
        </span>
      </div>
      <ul class="wf-rows" aria-label={`Spans of the trace, ${wf().rows.length} in all, in the order of the tree`}>
        <For each={shown()}>
          {(r) => {
            const s = () => r.span;
            const left = () => (r.offset / total()) * 100;
            const width = () => (Math.max(0, s().duration_ns) / total()) * 100;
            const name = () => pieceText(pieces(s().name, { newline: "mark", max: MAX_NAME }));
            const label = () =>
              `${name() || "(no name)"}${s().service ? `, ${pieceText(pieces(s().service!, { newline: "mark", max: 60 }))}` : ""}, ${durationText(s().duration_ns)}${r.error ? ", error" : ""}${r.below ? `, ${r.below} below` : ""}${folded().has(s().span_id) ? ", folded" : ""}`;
            return (
              <li
                class="wf-row"
                classList={{
                  selected: p.selected === s().span_id,
                  error: r.error,
                }}
                data-error={r.error ? "" : undefined}
                data-depth={r.depth}
              >
                <span
                  class="wf-name-cell"
                  style={{
                    "padding-left": `${Math.min(r.depth, MAX_INDENT) * 14}px`,
                  }}
                >
                  <Show when={r.below > 0} fallback={<span class="wf-fold-gap" aria-hidden="true" />}>
                    <button
                      type="button"
                      class="wf-fold"
                      aria-label={folded().has(s().span_id) ? `Unfold ${name()}` : `Fold ${name()}`}
                      aria-expanded={!folded().has(s().span_id)}
                      tabindex="-1"
                      onClick={() => toggle(s().span_id)}
                    >
                      {folded().has(s().span_id) ? "▸" : "▾"}
                    </button>
                  </Show>
                  <button
                    type="button"
                    class="wf-name"
                    data-span={s().span_id}
                    aria-pressed={p.selected === s().span_id}
                    aria-label={label()}
                    onClick={() => p.onSelect(s().span_id)}
                  >
                    <Show when={r.error}>
                      <span class="wf-errmark" title="This span's status is error">
                        !
                      </span>
                    </Show>
                    <span class="truncate-1 wf-text">
                      <MessageText
                        pieces={pieces(s().name, {
                          newline: "mark",
                          max: MAX_NAME,
                        })}
                      />
                    </span>
                    <Show when={probablyCut(s().name, MAX_NAME)}>
                      <span class="tag" title="The daemon keeps at most 256 bytes of a name: it was probably cut.">
                        cut
                      </span>
                    </Show>
                    <Show when={r.depth > MAX_INDENT}>
                      <span class="wf-depth" title={`${r.depth} levels deep`}>
                        L{r.depth}
                      </span>
                    </Show>
                    <Show when={r.orphan}>
                      <span
                        class="tag"
                        title="Its parent is not in this trace: the parent never ended, or was not kept."
                      >
                        parent missing
                      </span>
                    </Show>
                  </button>
                  <Show when={s().service}>
                    <span class={`truncate-1 tag wf-svc m${slot(s())}`}>
                      {pieces(s().service!, { newline: "mark", max: 40 })
                        .map((x) => x.text)
                        .join("")}
                    </span>
                  </Show>
                </span>
                <span class="wf-bar-cell" aria-hidden="true">
                  <For each={ticks()}>{(t) => <span class="wf-grid" style={{ left: pct((t / total()) * 100) }} />}</For>
                  <span
                    class={`wf-bar m${slot(s())}`}
                    classList={{ err: r.error }}
                    style={{ left: pct(left()), width: pct(width()) }}
                  />
                  <span
                    class="wf-dur"
                    classList={{ late: left() > 70 }}
                    style={{
                      left: pct(left() > 70 ? left() : Math.min(left() + width(), 100)),
                    }}
                  >
                    {durationText(s().duration_ns)}
                  </span>
                </span>
              </li>
            );
          }}
        </For>
      </ul>
    </div>
  );
}

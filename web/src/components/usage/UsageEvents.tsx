import { createMemo, createSignal, For, Show } from "solid-js";
import type { Range, UsageModel } from "../../lib/usage";
import { operationName, timeDayHM, timeHMS } from "../../lib/usage";
import { duration } from "../../lib/format";
import { GUTTER_L, GUTTER_R, px, type Shared } from "./shared";

export interface Mark {
  id: string;
  kind: "restart" | "operation";
  t: number;
  /** the end of an operation that has one */
  to?: number;
  failed?: boolean;
  /** "Provision, finished" */
  name: string;
  /** "14:05:12, took 40s" */
  detail: string;
}

/** The restarts and the operations of the window as marks, in time order. All of the words are made here, from enums and numbers. */
export function marksOf(m: UsageModel, range: Range): Mark[] {
  const when = (t: number) => (range === "24h" ? timeDayHM(t) : timeHMS(t));
  const out: Mark[] = [];
  m.restarts.forEach((t) =>
    out.push({
      id: `r${t}`,
      kind: "restart",
      t,
      name: "The machine restarted",
      detail: when(t),
    }),
  );
  for (const o of m.operations) {
    const t = Date.parse(o.created_at) / 1000;
    if (!Number.isFinite(t)) continue;
    const to = o.finished_at ? Date.parse(o.finished_at) / 1000 : undefined;
    out.push({
      id: `o${o.id}`,
      kind: "operation",
      t,
      ...(to !== undefined && Number.isFinite(to) ? { to } : {}),
      ...(o.status === "failed" ? { failed: true } : {}),
      name: operationName(o),
      detail: `${when(t)}${o.finished_at ? `, took ${duration(o.created_at, o.finished_at)}` : ", still running"}`,
    });
  }
  return out.sort((a, b) => a.t - b.t);
}

/**
 * A row above the charts, on their time axis: a thin mark for each restart of the machine and each operation done to it (up,
 * provision, snapshot...). The name comes on hover and on focus. The row is one place in the order of the keyboard; the arrow
 * keys go from mark to mark.
 */
export function UsageEvents(p: { model: UsageModel; range: Range; t0: number; t1: number; w: number; shared: Shared }) {
  const plotW = () => Math.max(80, p.w - GUTTER_L - GUTTER_R);
  const xOf = (t: number) => ((Math.min(Math.max(t, p.t0), p.t1) - p.t0) / (p.t1 - p.t0)) * plotW();
  const marks = createMemo(() => marksOf(p.model, p.range).filter((m) => m.t >= p.t0 && m.t <= p.t1));
  const [focus, setFocus] = createSignal(0);
  const [shown, setShown] = createSignal<number | undefined>();
  const buttons: HTMLButtonElement[] = [];
  const go = (i: number) => {
    const n = marks().length;
    if (n === 0) return;
    const j = Math.max(0, Math.min(n - 1, i));
    setFocus(j);
    buttons[j]?.focus();
  };
  const at = () => (shown() !== undefined ? marks()[shown()!] : undefined);

  return (
    <div class="usage-events" data-testid="usage-events">
      <span class="usage-events-label" id="usage-events-label">
        Events
      </span>
      <Show
        when={marks().length > 0}
        fallback={<span class="usage-events-none">No restarts or operations in this time.</span>}
      >
        <div
          class="usage-events-row"
          role="group"
          aria-labelledby="usage-events-label"
          aria-describedby="usage-events-hint"
          style={{ width: px(plotW()), "margin-left": px(GUTTER_L) }}
          onKeyDown={(e) => {
            if (e.key === "ArrowRight") go(focus() + 1);
            else if (e.key === "ArrowLeft") go(focus() - 1);
            else if (e.key === "Home") go(0);
            else if (e.key === "End") go(marks().length - 1);
            else if (e.key === "Escape") setShown(undefined);
            else return;
            e.preventDefault();
          }}
        >
          <For each={marks()}>
            {(m, i) => (
              <button
                type="button"
                ref={(el) => (buttons[i()] = el)}
                class={`usage-mark ${m.kind}${m.failed ? " failed" : ""}`}
                style={{ left: px(xOf(m.t)) }}
                tabindex={focus() === i() ? 0 : -1}
                aria-label={`${m.name}, ${m.detail}`}
                data-kind={m.kind}
                onPointerEnter={() => setShown(i())}
                onPointerLeave={() => setShown(undefined)}
                onFocus={() => {
                  setFocus(i());
                  setShown(i());
                }}
                onBlur={() => setShown(undefined)}
              >
                <Show when={m.to !== undefined && xOf(m.to!) - xOf(m.t) > 3}>
                  <span class="usage-mark-span" style={{ width: px(xOf(m.to!) - xOf(m.t)) }} />
                </Show>
                <span class="usage-mark-shape" aria-hidden="true">
                  {m.kind === "restart" ? "" : m.failed ? "×" : ""}
                </span>
              </button>
            )}
          </For>
          <Show when={at()}>
            {(m) => (
              <div
                class="usage-tip usage-mark-tip"
                role="presentation"
                style={{
                  left: px(Math.max(0, Math.min(xOf(m().t), plotW() - 190))),
                }}
                data-testid="usage-mark-tip"
              >
                <strong>{m().name}</strong>
                <span>{m().detail}</span>
              </div>
            )}
          </Show>
        </div>
        <span id="usage-events-hint" class="sr-only">
          The left and right arrow keys go from one event to the next.
        </span>
      </Show>
    </div>
  );
}

import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import type { AppMetricRange } from "../../api/types";
import { timeOf, fullTimeOf, pieces, pieceText } from "../../lib/logs";
import { chartOf, nearestPoint, niceTicks, timeAxis, valueText, unitWords } from "../../lib/telemetry";
import { px } from "../usage/shared";
import { MessageText } from "../logs/LogList";

const GL = 58;
const GR = 12;
const PT = 10;
const PB = 24;
const H = 230;
const lineText = (s: string) => pieceText(pieces(s, { newline: "mark", max: 200 }));

/**
 * One metric over a time: a line for each series, drawn in runs so that a stretch with no figures is a gap and not a line across
 * it. A gauge and a sum are drawn as the application sent them; a histogram is its mean at each step (the daemon gives the mean and
 * the number of observations, not the buckets), and the number of observations is in the readout and the table.
 */
export function MetricChart(p: { range: AppMetricRange; onOnly?: (labels: Record<string, string>) => void }) {
  const c = createMemo(() => chartOf(p.range));
  const [w, setW] = createSignal(640);
  const [cursor, setCursor] = createSignal<number | undefined>();
  const [table, setTable] = createSignal(false);
  let box!: HTMLDivElement;
  onMount(() => {
    const measure = () => setW(Math.max(280, Math.floor(box.clientWidth)));
    measure();
    const ro = typeof ResizeObserver === "function" ? new ResizeObserver(measure) : undefined;
    ro?.observe(box);
    onCleanup(() => ro?.disconnect());
  });
  const plotW = () => Math.max(80, w() - GL - GR);
  const plotH = () => H - PT - PB;
  const xOf = (t: number) => GL + ((t - c().t0) / Math.max(1, c().t1 - c().t0)) * plotW();
  const yOf = (v: number) => PT + (1 - (v - c().lo) / Math.max(1e-12, c().hi - c().lo)) * plotH();
  const yTicks = createMemo(() => niceTicks(c().lo, c().hi));
  const xTicks = createMemo(() => timeAxis(c().t0, c().t1));
  const unit = () => c().unit;
  const slot = (i: number) => (i % 8) + 1;
  const dash = (i: number) => (i >= 8 ? (i >= 16 ? "2 3" : "6 3") : undefined);
  const path = (pts: { time: string; value: number }[]) =>
    pts.map((q, i) => `${i ? "L" : "M"}${xOf(Date.parse(q.time)).toFixed(1)} ${yOf(q.value).toFixed(1)}`).join("");

  function fromPointer(e: PointerEvent) {
    const r = (e.currentTarget as Element).getBoundingClientRect();
    const t = c().t0 + ((e.clientX - r.left - GL) / plotW()) * (c().t1 - c().t0);
    setCursor(Math.max(c().t0, Math.min(c().t1, t)));
  }
  function key(e: KeyboardEvent) {
    const step = Math.max(1, c().stepMs);
    const at = cursor() ?? c().t1;
    const big = e.shiftKey ? 10 : 1;
    if (e.key === "ArrowLeft") setCursor(Math.max(c().t0, at - step * big));
    else if (e.key === "ArrowRight") setCursor(Math.min(c().t1, at + step * big));
    else if (e.key === "Home") setCursor(c().t0);
    else if (e.key === "End") setCursor(c().t1);
    else if (e.key === "Escape") setCursor(undefined);
    else return;
    e.preventDefault();
  }
  const when = (t: number) =>
    c().t1 - c().t0 > 20 * 3600e3
      ? new Date(t).toLocaleString("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })
      : timeOf(new Date(t).toISOString());
  const rows = createMemo(() => {
    const t = cursor();
    if (t === undefined) return [];
    return c()
      .lines.map((l, i) => ({ l, i, pt: nearestPoint(l.points, t, c().stepMs) }))
      .filter((r) => r.pt);
  });
  const readout = () => {
    const t = cursor();
    if (t === undefined)
      return `${c().lines.length} series${unitWords(unit()) ? `, in ${unitWords(unit())}` : ""}. Point at the chart, or use the arrow keys, to read the figures.`;
    const r = rows();
    if (r.length === 0) return `At ${when(t)}: no figure.`;
    return `At ${when(t)}: ${r
      .slice(0, 4)
      .map((x) => `${lineText(x.l.name)} ${valueText(x.pt!.value, unit())}`)
      .join(", ")}${r.length > 4 ? `, and ${r.length - 4} more` : ""}.`;
  };
  const last = (l: { points: { time: string; value: number; count?: number }[] }) => l.points.at(-1);
  const hasCount = () => c().kind === "histogram";

  return (
    <div class="metric-chart" ref={box} data-testid="metric-chart">
      <p class="usage-readout metric-readout" data-testid="metric-readout" aria-live="off">
        {readout()}
      </p>
      <div
        class="usage-plot"
        style={{ height: px(H) }}
        role="group"
        aria-roledescription="chart"
        aria-label={`${lineText(p.range.name)}. ${c().lines.length} series.`}
        tabindex="0"
        onKeyDown={key}
        onBlur={() => setCursor(undefined)}
      >
        <svg width={w()} height={H} viewBox={`0 0 ${w()} ${H}`} class="usage-svg" aria-hidden="true">
          <For each={yTicks()}>
            {(v) => (
              <>
                <line class="usage-grid" x1={GL} x2={GL + plotW()} y1={yOf(v)} y2={yOf(v)} />
                <text class="usage-tick" x={GL - 7} y={yOf(v)} text-anchor="end" dominant-baseline="central">
                  {valueText(v, unit())}
                </text>
              </>
            )}
          </For>
          <For each={xTicks()}>
            {(t) => (
              <>
                <line class="usage-grid v" x1={xOf(t.at)} x2={xOf(t.at)} y1={PT} y2={PT + plotH()} />
                <text class="usage-tick" x={xOf(t.at)} y={H - 7} text-anchor="middle">
                  {t.label}
                </text>
              </>
            )}
          </For>
          <For each={c().lines}>
            {(l, i) => (
              <g class={`m${slot(i())}`} data-series={l.name}>
                <For each={l.runs}>
                  {(r) => (
                    <Show
                      when={r.length > 1}
                      fallback={
                        <circle
                          class="usage-dot mc-dot"
                          cx={xOf(Date.parse(r[0]!.time))}
                          cy={yOf(r[0]!.value)}
                          r="3.5"
                        />
                      }
                    >
                      <path class="usage-line mc-line" d={path(r)} stroke-dasharray={dash(i())} />
                    </Show>
                  )}
                </For>
              </g>
            )}
          </For>
          <Show when={cursor() !== undefined}>
            <line class="usage-cursor" x1={xOf(cursor()!)} x2={xOf(cursor()!)} y1={PT} y2={PT + plotH()} />
            <For each={rows()}>
              {(r) => (
                <circle
                  class={`usage-hover mc-hover m${slot(r.i)}`}
                  cx={xOf(Date.parse(r.pt!.time))}
                  cy={yOf(r.pt!.value)}
                  r="4"
                />
              )}
            </For>
          </Show>
          <rect
            class="usage-hit"
            x={GL}
            y="0"
            width={plotW()}
            height={H}
            onPointerDown={fromPointer}
            onPointerMove={fromPointer}
            onPointerLeave={() => setCursor(undefined)}
          />
        </svg>
        <Show when={cursor() !== undefined && rows().length > 0}>
          <div
            class="usage-tip"
            style={{ left: px(Math.max(0, Math.min(xOf(cursor()!) + 12, w() - 250))) }}
            data-testid="metric-tip"
          >
            <div class="usage-tip-time">{when(cursor()!)}</div>
            <For each={rows().slice(0, 8)}>
              {(r) => (
                <div class="usage-tip-row">
                  <svg width="14" height="8" aria-hidden="true">
                    <line x1="1" x2="13" y1="4" y2="4" class={`usage-line mc-line m${slot(r.i)}`} />
                  </svg>
                  <strong>{valueText(r.pt!.value, unit())}</strong>
                  <span>
                    <MessageText pieces={pieces(r.l.name, { newline: "mark", max: 80 })} />
                  </span>
                  <Show when={hasCount() && r.pt!.count !== undefined}>
                    <span class="usage-tip-max">{r.pt!.count!.toLocaleString("en-US")} obs.</span>
                  </Show>
                </div>
              )}
            </For>
            <Show when={rows().length > 8}>
              <div class="usage-tip-time">and {rows().length - 8} more</div>
            </Show>
          </div>
        </Show>
      </div>
      <Show when={c().lines.length > 1}>
        <ul class="usage-legend metric-legend" aria-label="Series">
          <For each={c().lines.slice(0, 16)}>
            {(l, i) => (
              <li>
                <svg width="18" height="8" aria-hidden="true">
                  <line
                    x1="1"
                    x2="17"
                    y1="4"
                    y2="4"
                    class={`usage-line mc-line m${slot(i())}`}
                    stroke-dasharray={dash(i())}
                  />
                </svg>{" "}
                <MessageText pieces={pieces(l.name, { newline: "mark", max: 80 })} />
                <Show when={p.onOnly && Object.keys(l.labels).length > 0}>
                  {" "}
                  <button
                    type="button"
                    class="linklike"
                    aria-label={`Only ${lineText(l.name)}`}
                    onClick={() => p.onOnly!(l.labels)}
                  >
                    only
                  </button>
                </Show>
              </li>
            )}
          </For>
          <Show when={c().lines.length > 16}>
            <li>and {c().lines.length - 16} more: see the table</li>
          </Show>
        </ul>
      </Show>
      <div class="row">
        <button
          type="button"
          class="btn small ghost"
          aria-expanded={table()}
          aria-controls="metric-table"
          onClick={() => setTable((v) => !v)}
        >
          {table() ? "Hide table" : "Table"}
        </button>
      </div>
      <Show when={table()}>
        <div
          class="usage-table-wrap"
          id="metric-table"
          tabindex="0"
          role="region"
          aria-label={`${lineText(p.range.name)}, as a table`}
        >
          <table class="t usage-table">
            <caption class="sr-only">The last figure of each series of {lineText(p.range.name)}.</caption>
            <thead>
              <tr>
                <th scope="col">Series</th>
                <th scope="col">Last</th>
                <th scope="col">At</th>
                <Show when={hasCount()}>
                  <th scope="col">Observations</th>
                </Show>
              </tr>
            </thead>
            <tbody>
              <For each={c().lines}>
                {(l) => (
                  <tr>
                    <th scope="row">
                      <MessageText pieces={pieces(l.name, { newline: "mark", max: 200 })} />
                    </th>
                    <td>{last(l) ? valueText(last(l)!.value, unit()) : "no figure"}</td>
                    <td>{last(l) ? fullTimeOf(last(l)!.time) : ""}</td>
                    <Show when={hasCount()}>
                      <td>{last(l)?.count !== undefined ? last(l)!.count!.toLocaleString("en-US") : ""}</td>
                    </Show>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </Show>
      <Show when={hasCount()}>
        <p class="hint m-0">
          A histogram is drawn as its mean at each step; the daemon keeps the mean and the number of observations, not
          the buckets, so no percentiles are drawn.
        </p>
      </Show>
    </div>
  );
}

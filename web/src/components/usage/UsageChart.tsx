import { createMemo, createSignal, For, Show } from "solid-js";
import { EmptyLine } from "../ui";
import type { ChartData, Line, Num, Range, UsageModel } from "../../lib/usage";
import {
  chartScale,
  lastHas,
  limitOutOfScale,
  nearest,
  percentOf,
  runs,
  summarize,
  tickLabel,
  timeDayHM,
  timeHMS,
  timeTicks,
  valueText,
} from "../../lib/usage";
import { GUTTER_L, GUTTER_R, PAD_B, PAD_T, px, type Shared } from "./shared";
import { Accordion } from "../Accordion";

/**
 * One chart of those on the page: a plot of lines on a time axis that all of them share, with the crosshair that all share. One unit
 * and one axis; the lines of a chart are of one kind (for instance bytes in and bytes out).
 */
export function UsageChart(p: {
  model: UsageModel;
  data: ChartData;
  range: Range;
  t0: number;
  t1: number;
  /** the width of the whole row and the height of the plot */
  w: number;
  h: number;
  shared: Shared;
}) {
  const d = () => p.data;
  const kind = () => d().def.kind;
  const id = () => d().def.id;
  const plotW = () => Math.max(80, p.w - GUTTER_L - GUTTER_R);
  const plotH = () => p.h - PAD_T - PAD_B;
  const scale = createMemo(() => chartScale(d()));
  const xOf = (t: number) => GUTTER_L + ((t - p.t0) / (p.t1 - p.t0)) * plotW();
  const yOf = (v: number) => PAD_T + (1 - Math.min(v, scale().max) / scale().max) * plotH();
  const summary = createMemo(() => summarize(p.model, d(), p.range));
  const limitWord = () => d().def.limit?.label ?? "limit";
  const capital = (w: string) => w.charAt(0).toUpperCase() + w.slice(1);
  /** "65% of 63 GiB" beside a figure of a level; empty for the others */
  const ofSize = (v: number) => {
    const pct = d().def.level ? percentOf(v, d().limit) : undefined;
    return pct ? `${pct} of ${valueText(kind(), d().limit!)}` : "";
  };
  const when = (t: number) => (p.range === "24h" ? timeDayHM(t) : timeHMS(t));
  const [table, setTable] = createSignal(false);

  const xTicks = createMemo(() => timeTicks(p.t0, p.t1, p.range));
  const oneLine = () => d().lines.length === 1;
  const hasBand = () => d().lines.some((l) => l.max);

  /** A line is a run of points joined: never over a gap and never over the restart of a machine. */
  const segs = (l: Line) => runs(p.model.times, l.values, d().def.level ? [] : p.model.restarts);
  const path = (l: Line, [a, b]: [number, number]) => {
    let s = "";
    for (let i = a; i <= b; i++)
      s += `${i === a ? "M" : "L"}${xOf(p.model.times[i]!).toFixed(1)} ${yOf(l.values[i]!).toFixed(1)}`;
    return s;
  };
  const wash = (l: Line, [a, b]: [number, number]) =>
    `${path(l, [a, b])}L${xOf(p.model.times[b]!).toFixed(1)} ${yOf(0).toFixed(1)}L${xOf(p.model.times[a]!).toFixed(1)} ${yOf(0).toFixed(1)}Z`;
  /** The highest value of each step, as a band over the mean. */
  const band = (l: Line, [a, b]: [number, number]) => {
    const hi = l.max!;
    let up = "";
    let down = "";
    for (let i = a; i <= b; i++) {
      const x = xOf(p.model.times[i]!).toFixed(1);
      up += `${i === a ? "M" : "L"}${x} ${yOf(Math.max(hi[i] ?? l.values[i]!, l.values[i]!)).toFixed(1)}`;
      down = `L${x} ${yOf(l.values[i]!).toFixed(1)}${down}`;
    }
    return `${up}${down}Z`;
  };

  /** The step that the crosshair is at, as an index of this moment's figures; none when it has moved out of the window. */
  const cursor = createMemo(() => {
    const t = p.shared.cursor();
    if (t === undefined) return undefined;
    const i = nearest(p.model.times, t);
    return i < 0 || Math.abs(p.model.times[i]! - t) > p.model.step ? undefined : i;
  });
  const cursorX = () => (cursor() === undefined ? undefined : xOf(p.model.times[cursor()!]!));
  const here = () => (p.shared.active() === id() && cursor() !== undefined ? cursor() : undefined);

  /** What the chart says at the crosshair, in words. */
  const atCursor = createMemo(() => {
    const i = cursor();
    if (i === undefined) return undefined;
    const t = p.model.times[i]!;
    const rows = d().lines.map((l) => ({
      line: l,
      v: l.values[i] ?? null,
      hi: l.max ? (l.max[i] ?? null) : null,
    }));
    return { t, rows };
  });
  const rowText = (r: { line: Line; v: Num; hi: Num }) =>
    r.v === null
      ? "no figure"
      : `${valueText(kind(), r.v)}${ofSize(r.v) ? ` (${ofSize(r.v)})` : ""}${r.hi !== null && r.hi > r.v ? ` (highest ${valueText(kind(), r.hi)})` : ""}`;
  const readout = () => {
    const c = atCursor();
    if (!c) return summary().text;
    const parts = c.rows.map((r) => `${d().lines.length > 1 ? `${r.line.def.label.toLowerCase()} ` : ""}${rowText(r)}`);
    return `At ${when(c.t)}: ${parts.join(", ")}.`;
  };

  function fromPointer(e: PointerEvent) {
    const r = (e.currentTarget as Element).getBoundingClientRect();
    const x = e.clientX - r.left - GUTTER_L;
    const t = p.t0 + (x / plotW()) * (p.t1 - p.t0);
    const i = nearest(p.model.times, t);
    p.shared.setKeys(false);
    p.shared.setActive(id());
    p.shared.setCursor(i < 0 ? undefined : p.model.times[i]);
  }
  function key(e: KeyboardEvent) {
    const n = p.model.times.length;
    if (n === 0) return;
    const at = cursor() ?? n - 1;
    const big = e.shiftKey || e.key === "PageUp" || e.key === "PageDown" ? 10 : 1;
    let next: number | undefined;
    switch (e.key) {
      case "ArrowLeft":
      case "PageDown":
        next = at - big;
        break;
      case "ArrowRight":
      case "PageUp":
        next = at + big;
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = n - 1;
        break;
      case "Escape":
        p.shared.setCursor(undefined);
        p.shared.setKeys(false);
        return;
      default:
        return;
    }
    e.preventDefault();
    p.shared.setKeys(true);
    p.shared.setActive(id());
    p.shared.setCursor(p.model.times[Math.max(0, Math.min(n - 1, next))]);
  }

  /** The last figure of a line when it is recent (a machine that stopped has none), else -1. */
  const fresh = (l: Line) => {
    const i = lastHas(l.values);
    return i >= 0 && p.model.end - p.model.times[i]! <= 3 * p.model.step + p.model.sampling.interval_seconds ? i : -1;
  };
  /** Names at the ends of two lines, when the ends are far enough apart that the names don't touch. The legend is always there. */
  const ends = createMemo(() => {
    if (d().lines.length < 2) return [];
    const e = d()
      .lines.map((l) => ({ l, i: fresh(l) }))
      .filter((x) => x.i >= 0);
    if (e.length < 2) return [];
    return Math.abs(yOf(e[0]!.l.values[e[0]!.i]!) - yOf(e[1]!.l.values[e[1]!.i]!)) >= 15 ? e : [];
  });

  const historyX = () =>
    p.model.historySince !== undefined && p.model.historySince > p.t0
      ? Math.min(GUTTER_L + plotW(), xOf(p.model.historySince))
      : undefined;

  const tableRows = createMemo(() => (table() ? p.model.times.map((t, i) => ({ t, i })).reverse() : []));

  return (
    <section class="usage-chart" aria-labelledby={`uc-${id()}`} data-chart={id()}>
      <header class="usage-head">
        <h3 id={`uc-${id()}`} class="section-title">
          {d().def.title}
        </h3>
        <Show when={d().lines.length > 1 || d().limit !== undefined}>
          <ul class="usage-legend" aria-label="Key">
            <For each={d().lines}>
              {(l) => (
                <li>
                  <svg width="18" height="8" aria-hidden="true">
                    <line x1="1" x2="17" y1="4" y2="4" class={`usage-line s${l.def.slot}`} />
                  </svg>{" "}
                  {l.def.label}
                </li>
              )}
            </For>
            <Show when={d().limit !== undefined}>
              <li>
                <svg width="18" height="8" aria-hidden="true">
                  <line x1="1" x2="17" y1="4" y2="4" class="usage-limit" />
                </svg>{" "}
                {capital(limitWord())} {valueText(kind(), d().limit!)}
              </li>
            </Show>
          </ul>
        </Show>
        <Show when={d().lines.length > 0}>
          <p
            class="usage-readout"
            data-testid="usage-readout"
            aria-live={p.shared.keys() && p.shared.active() === id() ? "polite" : "off"}
            aria-atomic="true"
          >
            {readout()}
          </p>
        </Show>
      </header>
      <Show when={d().lines.length > 0} fallback={<EmptyLine data-testid="usage-empty">{d().empty}</EmptyLine>}>
        <Show when={d().missing.length > 0}>
          <p class="hint" data-testid="usage-note">
            <For each={d().missing}>
              {(m) => (
                <span>
                  {m.label}: {m.reason ? m.reason.replace(/[.]+$/, "") : "no figures"}.{" "}
                </span>
              )}
            </For>
          </p>
        </Show>
        <div
          class="usage-plot"
          style={{ height: px(p.h) }}
          role="group"
          aria-roledescription="chart"
          aria-label={`${d().def.title}. ${summary().text}`}
          aria-describedby="usage-keys"
          tabindex="0"
          onKeyDown={key}
          onFocus={() => {
            p.shared.setActive(id());
          }}
          onBlur={() => {
            if (p.shared.active() === id()) p.shared.setActive(undefined);
            p.shared.setKeys(false);
          }}
        >
          <svg width={p.w} height={p.h} viewBox={`0 0 ${p.w} ${p.h}`} aria-hidden="true" class="usage-svg">
            <Show when={historyX() !== undefined && historyX()! > GUTTER_L}>
              <rect class="usage-nohistory" x={GUTTER_L} y={PAD_T} width={historyX()! - GUTTER_L} height={plotH()} />
            </Show>
            <For each={scale().ticks}>
              {(v) => (
                <>
                  <line class="usage-grid" x1={GUTTER_L} x2={GUTTER_L + plotW()} y1={yOf(v)} y2={yOf(v)} />
                  <text class="usage-tick" x={GUTTER_L - 7} y={yOf(v)} text-anchor="end" dominant-baseline="central">
                    {tickLabel(kind(), v, scale())}
                  </text>
                </>
              )}
            </For>
            <For each={xTicks()}>
              {(t) => <line class="usage-grid v" x1={xOf(t)} x2={xOf(t)} y1={PAD_T} y2={PAD_T + plotH()} />}
            </For>
            <For each={[...p.model.restarts, ...p.model.operations.map((o) => Date.parse(o.created_at) / 1000)]}>
              {(t) => (
                <Show when={t >= p.t0 && t <= p.t1}>
                  <line class="usage-event" x1={xOf(t)} x2={xOf(t)} y1={PAD_T} y2={PAD_T + plotH()} />
                </Show>
              )}
            </For>
            <Show when={d().limit !== undefined && !limitOutOfScale(d())}>
              <line
                class="usage-limit"
                x1={GUTTER_L}
                x2={GUTTER_L + plotW()}
                y1={yOf(d().limit!)}
                y2={yOf(d().limit!)}
              />
              {/* A level's size is named by the key and by the top tick; a name in the plot would sit on a line that is nearly full. */}
              <Show when={!d().def.level}>
                <text
                  class="usage-limit-text"
                  x={GUTTER_L + plotW() - 2}
                  y={yOf(d().limit!) + (yOf(d().limit!) < PAD_T + 12 ? 11 : -4)}
                  text-anchor="end"
                >
                  {limitWord()} {valueText(kind(), d().limit!)}
                </text>
              </Show>
            </Show>
            {/* A limit far above the lines is not drawn (it would flatten them); the key and the summary say it. */}
            <For each={d().lines}>
              {(l) => (
                <g class={`s${l.def.slot}`} data-series={l.def.label}>
                  <For each={segs(l)}>
                    {(r) => (
                      <>
                        <Show when={l.max && r[1] > r[0]}>
                          <path class="usage-band" d={band(l, r)} />
                        </Show>
                        <Show when={oneLine() && !hasBand() && r[1] > r[0]}>
                          <path class="usage-wash" d={wash(l, r)} />
                        </Show>
                        <Show
                          when={r[1] > r[0]}
                          fallback={
                            <circle
                              class="usage-dot"
                              cx={xOf(p.model.times[r[0]]!)}
                              cy={yOf(l.values[r[0]]!)}
                              r="3.5"
                            />
                          }
                        >
                          <path class="usage-line" d={path(l, r)} />
                        </Show>
                      </>
                    )}
                  </For>
                </g>
              )}
            </For>
            <For each={ends()}>
              {(e) => (
                <text
                  class="usage-end"
                  x={xOf(p.model.times[e.i]!) - 6}
                  y={yOf(e.l.values[e.i]!) + (yOf(e.l.values[e.i]!) < PAD_T + 14 ? 14 : -7)}
                  text-anchor="end"
                >
                  {e.l.def.label}
                </text>
              )}
            </For>
            <Show when={cursorX() !== undefined}>
              <line class="usage-cursor" x1={cursorX()} x2={cursorX()} y1={PAD_T} y2={PAD_T + plotH()} />
              <For each={atCursor()?.rows ?? []}>
                {(r) => (
                  <Show when={r.v !== null}>
                    <circle class={`usage-hover s${r.line.def.slot}`} cx={cursorX()} cy={yOf(r.v!)} r="4" />
                  </Show>
                )}
              </For>
            </Show>
            <rect
              class="usage-hit"
              x={GUTTER_L}
              y="0"
              width={plotW()}
              height={p.h}
              onPointerDown={fromPointer}
              onPointerMove={fromPointer}
              onPointerLeave={() => {
                if (!p.shared.keys()) {
                  p.shared.setCursor(undefined);
                  p.shared.setActive(undefined);
                }
              }}
            />
          </svg>
          <Show when={here() !== undefined}>
            <div
              class="usage-tip"
              style={{
                left: px(Math.max(0, Math.min(cursorX()! + 12, p.w - 170))),
              }}
              data-testid="usage-tip"
            >
              <div class="usage-tip-time">{when(atCursor()!.t)}</div>
              <For each={atCursor()!.rows}>
                {(r) => (
                  <div class="usage-tip-row">
                    <svg width="14" height="8" aria-hidden="true">
                      <line x1="1" x2="13" y1="4" y2="4" class={`usage-line s${r.line.def.slot}`} />
                    </svg>
                    <strong>{r.v === null ? "no figure" : valueText(kind(), r.v)}</strong>
                    <span>{r.line.def.label}</span>
                    <Show when={r.v !== null && ofSize(r.v!)}>
                      <span>{ofSize(r.v!)}</span>
                    </Show>
                    <Show when={r.hi !== null && r.v !== null && r.hi! > r.v}>
                      <span>highest {valueText(kind(), r.hi!)}</span>
                    </Show>
                  </div>
                )}
              </For>
            </div>
          </Show>
        </div>
        <Accordion label="Table" id={`ut-${id()}`} open={table()} onToggle={() => setTable((v) => !v)} bare>
          <div class="table-wrap boxed capped" tabindex="0" role="region" aria-label={`${d().def.title}, as a table`}>
            <table class="t usage-table">
              <caption class="sr-only">
                {d().def.title}, newest first. A figure that is not there is shown as "no figure".
              </caption>
              <thead>
                <tr>
                  <th scope="col">Time</th>
                  <For each={d().lines}>
                    {(l) => (
                      <>
                        <th scope="col">{l.def.label}</th>
                        <Show when={l.max}>
                          <th scope="col">{l.def.label}, highest</th>
                        </Show>
                      </>
                    )}
                  </For>
                </tr>
              </thead>
              <tbody>
                <For each={tableRows()}>
                  {(r) => (
                    <tr>
                      <th scope="row">{when(r.t)}</th>
                      <For each={d().lines}>
                        {(l) => (
                          <>
                            <td class={l.values[r.i] === null ? "muted" : ""}>
                              {l.values[r.i] === null ? "no figure" : valueText(kind(), l.values[r.i]!)}
                            </td>
                            <Show when={l.max}>
                              <td class={l.max![r.i] === null ? "muted" : ""}>
                                {l.max![r.i] === null ? "no figure" : valueText(kind(), l.max![r.i]!)}
                              </td>
                            </Show>
                          </>
                        )}
                      </For>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </div>
        </Accordion>
      </Show>
    </section>
  );
}

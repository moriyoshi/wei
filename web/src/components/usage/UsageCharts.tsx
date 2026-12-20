import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import type { Range, UsageModel } from "../../lib/usage";
import { CHARTS, chartData, plotHeight, rangeOf, timeDayHM, timeHM, timeTicks } from "../../lib/usage";
import { createShared, GUTTER_L, GUTTER_R } from "./shared";
import { UsageChart } from "./UsageChart";
import { UsageEvents } from "./UsageEvents";

/** The four charts of a machine on one time axis, with one crosshair, and the events of the time above them. */
export function UsageCharts(p: { model: UsageModel; range: Range }) {
  const shared = createShared();
  const [w, setW] = createSignal(640);
  const [vh, setVh] = createSignal(typeof window === "undefined" ? 800 : window.innerHeight);
  let box!: HTMLDivElement;
  onMount(() => {
    const measure = () => setW(Math.max(260, Math.floor(box.clientWidth)));
    measure();
    const ro = typeof ResizeObserver === "function" ? new ResizeObserver(measure) : undefined;
    ro?.observe(box);
    const onResize = () => setVh(window.innerHeight);
    window.addEventListener("resize", onResize);
    onCleanup(() => {
      ro?.disconnect();
      window.removeEventListener("resize", onResize);
    });
  });
  const t1 = () => p.model.end;
  const t0 = () => p.model.end - rangeOf(p.range).seconds;
  const charts = createMemo(() => CHARTS.map((def) => chartData(p.model, def)));
  /** Every chart has the same thing to say (a stopped machine): said once. */
  const allEmpty = createMemo(
    () => charts().every((c) => c.lines.length === 0) && charts().every((c) => c.empty === charts()[0]!.empty),
  );
  const plotW = () => Math.max(80, w() - GUTTER_L - GUTTER_R);
  const ticks = createMemo(() => timeTicks(t0(), t1(), p.range));
  const xOf = (t: number) => GUTTER_L + ((t - t0()) / (t1() - t0())) * plotW();

  return (
    <div
      class="usage-charts"
      ref={box}
      onPointerLeave={() => shared.keys() || (shared.setCursor(undefined), shared.setActive(undefined))}
    >
      <span id="usage-keys" class="sr-only">
        Use the left and right arrow keys to move along the time axis, Home and End for the ends, Escape to stop.
      </span>
      <Show
        when={!allEmpty()}
        fallback={
          <p class="usage-empty" data-testid="usage-empty">
            {charts()[0]!.empty}
          </p>
        }
      >
        <UsageEvents model={p.model} range={p.range} t0={t0()} t1={t1()} w={w()} shared={shared} />
        <For each={charts()}>
          {(c) => (
            <UsageChart
              model={p.model}
              data={c}
              range={p.range}
              t0={t0()}
              t1={t1()}
              w={w()}
              h={plotHeight(vh())}
              shared={shared}
            />
          )}
        </For>
        <svg class="usage-axis" width={w()} height="22" viewBox={`0 0 ${w()} 22`} aria-hidden="true">
          <For each={ticks()}>
            {(t) => (
              <text class="usage-tick" x={xOf(t)} y="12" text-anchor="middle">
                {p.range === "24h" && new Date(t * 1000).getHours() === 0 ? timeDayHM(t).slice(0, 3) : timeHM(t)}
              </text>
            )}
          </For>
        </svg>
      </Show>
    </div>
  );
}

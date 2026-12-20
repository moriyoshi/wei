import { createMemo, createSignal, For, Show } from "solid-js";
import { useMachineUsage, notKept } from "../../api/usage";
import { describeError } from "../../api/client";
import type { Environment, Machine } from "../../api/types";
import { Loading, Notice } from "../../components/ui";
import { UsageCharts } from "../../components/usage/UsageCharts";
import { RANGES, rangeOf, samplingWords, timeDayHM, timeHM, timeHMS, type Range } from "../../lib/usage";

/**
 * What the machine used over the last hour or the last day: processors, memory, network and disk, from what the daemon
 * samples out of Incus (nothing runs in the machine for it). Asked every interval the daemon states, only for the part that
 * is new, and not while the page is hidden.
 */
export default function Usage(p: { env: Environment; m: Machine }) {
  const [range, setRange] = createSignal<Range>("1h");
  const created = () => p.m.state !== "not_created";
  const q = useMachineUsage(
    () => p.env.name,
    () => p.m.name,
    range,
    created,
  );
  const model = () => q.data;
  /** The figures on the page are for this window; while another is loading they stay, dimmed. */
  const shownRange = (): Range => (model() && model()!.window === rangeOf("24h").seconds ? "24h" : "1h");
  const stale = () => model() !== undefined && shownRange() !== range();
  const words = createMemo(() => (model() ? samplingWords(model()!.sampling) : ""));
  const since = () => {
    const m = model();
    return m?.historySince !== undefined && m.historySince > m.end - m.window ? m.historySince : undefined;
  };

  return (
    <section class="card usage" aria-labelledby="usage-h">
      <header class="card-head">
        <h2 id="usage-h" class="section-title">
          Usage
        </h2>
        <div class="usage-range" role="group" aria-label="Time range">
          <For each={RANGES}>
            {(r) => (
              <button type="button" class="btn small" aria-pressed={range() === r.id} onClick={() => setRange(r.id)}>
                {r.label}
              </button>
            )}
          </For>
        </div>
      </header>
      <div class="card-body usage-body">
        <Show
          when={created()}
          fallback={
            <p class="usage-empty m-0">This machine hasn't been created yet, so there is nothing to measure.</p>
          }
        >
          <Show
            when={model() || !q.isError}
            fallback={
              <Show
                when={notKept(q.error)}
                fallback={
                  <Notice tone="bad" role="alert">
                    Couldn't read what the machine uses. {describeError(q.error)}
                  </Notice>
                }
              >
                <Notice tone="info">This daemon doesn't keep figures of what machines use.</Notice>
              </Show>
            }
          >
            <Show when={model()} fallback={<Loading what="figures" />}>
              {(m) => (
                <>
                  <Show when={words()}>
                    <p class="usage-state" role="status" aria-label="What is measured" data-state={m().sampling.state}>
                      {words()}
                    </p>
                  </Show>
                  <p class="usage-meta m-0">
                    <Show when={since()}>
                      {(t) => (
                        <span data-testid="usage-since">
                          Figures begin at {shownRange() === "24h" ? timeDayHM(t()) : timeHM(t())}: the daemon began to
                          keep them then.{" "}
                        </span>
                      )}
                    </Show>
                    <Show when={m().sampling.state === "sampling"}>
                      <span>
                        A sample is taken every {m().sampling.interval_seconds} seconds
                        {m().sampling.last_sample_at
                          ? `; the last at ${timeHMS(Date.parse(m().sampling.last_sample_at!) / 1000)}`
                          : ""}
                        .{" "}
                      </span>
                    </Show>
                    <span>Memory is without the cache that can be given back. </span>
                    <Show when={q.isError}>
                      <span data-testid="usage-stale">
                        The figures could not be updated just now; they are the last that were read.
                      </span>
                    </Show>
                  </p>
                  <div class="usage-frame" data-stale={stale() ? "" : undefined} aria-busy={stale()}>
                    <UsageCharts model={m()} range={shownRange()} />
                  </div>
                </>
              )}
            </Show>
          </Show>
        </Show>
      </div>
    </section>
  );
}

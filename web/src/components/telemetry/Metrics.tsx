import { createMemo, createSignal, For, Show } from "solid-js";
import { ApiError, describeError } from "../../api/client";
import { fetchMetricList, fetchMetricRange, noTelemetry } from "../../api/telemetry";
import { useQuery } from "../../api/query";
import { session } from "../../api/session";
import type { AppMetricInfo, AppMetricList, AppMetricRange } from "../../api/types";
import { pieces } from "../../lib/logs";
import { isMetricRange, kindWords, METRIC_RANGES, unitWords, type MetricRange } from "../../lib/telemetry";
import { num } from "../../lib/format";
import { MessageText } from "../logs/LogList";
import { Badge, EmptyLine, Loading, Notice } from "../ui";
import { MetricChart } from "./MetricChart";

/**
 * The metrics that applications in the machine sent: the names with their kind, unit and number of series; and a chart for the
 * one chosen, over a time, refreshed while the page is shown.
 */
export function Metrics(p: {
  env: string;
  machine: string;
  metric: string | undefined;
  range: string | undefined;
  labels: string[];
  onMetric: (name: string | undefined) => void;
  onRange: (r: MetricRange) => void;
  onLabels: (l: string[]) => void;
  live: boolean;
}) {
  const [find, setFind] = createSignal("");
  const range = (): MetricRange => (p.range && isMetricRange(p.range) ? p.range : "1h");
  const list = useQuery<AppMetricList>(() => ({
    queryKey: ["telemetry-metrics", p.env, p.machine],
    queryFn: ({ signal }) => fetchMetricList(p.env, p.machine, signal),
    staleTime: 0,
    gcTime: 30_000,
    refetchInterval: () => (p.live ? 15_000 : false),
    refetchIntervalInBackground: false,
    retry: (n: number, e: unknown) =>
      !noTelemetry(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn,
    placeholderData: (prev: AppMetricList | undefined) => prev,
  }));
  const metrics = () => list.data?.metrics ?? [];
  const shown = createMemo(() => {
    const f = find().trim().toLowerCase();
    return f ? metrics().filter((m) => m.name.toLowerCase().includes(f)) : metrics();
  });
  const info = (): AppMetricInfo | undefined => metrics().find((m) => m.name === p.metric);

  const rq = useQuery<AppMetricRange>(() => ({
    queryKey: ["telemetry-range", p.env, p.machine, p.metric ?? "", range(), p.labels],
    queryFn: ({ signal }) => {
      const secs = METRIC_RANGES.find((r) => r.id === range())!.seconds;
      const now = Date.now();
      return fetchMetricRange(
        p.env,
        p.machine,
        {
          name: p.metric!,
          since: new Date(now - secs * 1000).toISOString(),
          until: new Date(now).toISOString(),
          step_ms: Math.max(1000, Math.round((secs * 1000) / 300)),
          ...(p.labels.length ? { label: p.labels } : {}),
        },
        signal,
      );
    },
    staleTime: 0,
    gcTime: 30_000,
    refetchInterval: () => (p.live ? 15_000 : false),
    refetchIntervalInBackground: false,
    retry: (n: number, e: unknown) =>
      !noTelemetry(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn && !!p.metric,
    placeholderData: (prev: AppMetricRange | undefined) => prev,
  }));
  const r = () => (rq.data && rq.data.name === p.metric ? rq.data : undefined);
  const [labelText, setLabelText] = createSignal("");
  const labelOk = () => /^[^=\s][^=]*=.+$/.test(labelText().trim());
  const addLabel = () => {
    if (!labelOk()) return;
    const l = labelText().trim();
    if (!p.labels.includes(l)) p.onLabels([...p.labels, l]);
    setLabelText("");
  };

  return (
    <div class="stack" data-testid="metrics">
      <Show
        when={!list.isError || metrics().length > 0}
        fallback={
          <Notice tone="bad" role="alert">
            Couldn't read the metrics. {describeError(list.error)}{" "}
            <button type="button" class="btn small" onClick={() => void list.refetch()}>
              Try again
            </button>
          </Notice>
        }
      >
        <Show when={list.data} fallback={<Loading what="the metrics" />}>
          <Show
            when={metrics().length > 0}
            fallback={
              <EmptyLine role="status" aria-label="Metrics">
                No metric has arrived yet. Metrics appear here as the applications in the machine send them (an SDK
                sends them every 60 seconds unless it is told otherwise).
              </EmptyLine>
            }
          >
            <div class="metrics-grid">
              <div class="stack">
                <div class="field">
                  <label for="metric-find">Find a metric</label>
                  <input
                    id="metric-find"
                    class="input"
                    type="search"
                    maxLength={256}
                    value={find()}
                    placeholder="Part of a name"
                    autocomplete="off"
                    spellcheck={false}
                    onInput={(e) => setFind(e.currentTarget.value)}
                  />
                </div>
                <div class="table-wrap boxed">
                  <table class="t metrics-table">
                    <caption class="sr-only">Metrics</caption>
                    <thead>
                      <tr>
                        <th scope="col">Name</th>
                        <th scope="col">Kind</th>
                        <th scope="col" class="hide-sm">
                          Unit
                        </th>
                        <th scope="col">Series</th>
                      </tr>
                    </thead>
                    <tbody>
                      <For
                        each={shown()}
                        fallback={
                          <tr>
                            <td colspan="4" class="muted">
                              No metric has a name like that.
                            </td>
                          </tr>
                        }
                      >
                        {(m) => (
                          <tr classList={{ "row-active": m.name === p.metric }} data-metric={m.name}>
                            <td>
                              <button
                                type="button"
                                class="link-btn metric-open"
                                aria-pressed={m.name === p.metric}
                                aria-label={`Chart ${m.name}`}
                                onClick={() => p.onMetric(m.name === p.metric ? undefined : m.name)}
                              >
                                <MessageText
                                  pieces={pieces(m.name, {
                                    newline: "mark",
                                    max: 256,
                                  })}
                                />
                              </button>
                            </td>
                            <td>
                              <Badge>{m.kind}</Badge>
                            </td>
                            <td class="hide-sm">
                              <MessageText
                                pieces={pieces(m.unit ?? "", {
                                  newline: "mark",
                                  max: 40,
                                })}
                              />
                            </td>
                            <td>{num(m.series)}</td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </div>
              </div>
              <div class="stack">
                <Show when={p.metric} fallback={<p class="hint">Choose a metric to chart it.</p>}>
                  <div class="row row-between">
                    <h3 class="group-title">
                      <MessageText
                        pieces={pieces(p.metric!, {
                          newline: "mark",
                          max: 256,
                        })}
                      />
                    </h3>
                    <div class="seg seg-end" role="group" aria-label="Time range">
                      <For each={METRIC_RANGES}>
                        {(x) => (
                          <button type="button" aria-pressed={range() === x.id} onClick={() => p.onRange(x.id)}>
                            {x.label}
                          </button>
                        )}
                      </For>
                    </div>
                  </div>
                  <p class="hint">
                    <Show when={info()}>
                      {(i) => (
                        <>
                          {i().kind}: {kindWords(i().kind)}
                          {unitWords(i().unit) ? `, in ${unitWords(i().unit)}` : ""}. {num(i().series)} series.
                        </>
                      )}
                    </Show>
                  </p>
                  <form
                    class="row metric-labels"
                    aria-label="Only series with a label"
                    onSubmit={(e) => {
                      e.preventDefault();
                      addLabel();
                    }}
                  >
                    <label class="sr-only" for="metric-label">
                      Only series with the label
                    </label>
                    <input
                      id="metric-label"
                      class="input"
                      type="text"
                      value={labelText()}
                      placeholder="Only series with key=value"
                      autocomplete="off"
                      spellcheck={false}
                      maxLength={300}
                      aria-invalid={labelText() && !labelOk() ? "true" : undefined}
                      onInput={(e) => setLabelText(e.currentTarget.value)}
                    />
                    <button type="submit" class="btn small" disabled={!labelOk()}>
                      Add
                    </button>
                    <For each={p.labels}>
                      {(l) => (
                        <button
                          type="button"
                          class="badge metric-chip"
                          aria-label={`Remove the label ${l}`}
                          onClick={() => p.onLabels(p.labels.filter((x) => x !== l))}
                        >
                          <MessageText pieces={pieces(l, { newline: "mark", max: 80 })} /> ✕
                        </button>
                      )}
                    </For>
                  </form>
                  <Show
                    when={!rq.isError || r()}
                    fallback={
                      <Notice tone="bad" role="alert">
                        Couldn't read the series. {describeError(rq.error)}{" "}
                        <button type="button" class="btn small" onClick={() => void rq.refetch()}>
                          Try again
                        </button>
                      </Notice>
                    }
                  >
                    <Show when={r()} fallback={<Loading what="the chart" />}>
                      {(rg) => (
                        <Show
                          when={rg().series.length > 0}
                          fallback={
                            <EmptyLine role="status" aria-label="The series">
                              {rg().kind === ""
                                ? "The machine has no metric of that name."
                                : p.labels.length
                                  ? "No series has these labels in this time."
                                  : "The metric has no figure in this time."}{" "}
                              Try a longer time
                              {p.labels.length ? " or fewer labels" : ""}.
                            </EmptyLine>
                          }
                        >
                          <Show when={rg().truncated}>
                            <Notice tone="info">
                              There are more series, or more points, than one chart reads (200 series; the newest
                              points). Narrow it with a label.
                            </Notice>
                          </Show>
                          <MetricChart
                            range={rg()}
                            onOnly={(ls) =>
                              p.onLabels([
                                ...new Set([...p.labels, ...Object.entries(ls).map(([k, v]) => `${k}=${v}`)]),
                              ])
                            }
                          />
                        </Show>
                      )}
                    </Show>
                  </Show>
                </Show>
              </div>
            </div>
          </Show>
        </Show>
      </Show>
    </div>
  );
}

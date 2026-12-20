import { createEffect, createMemo, createSignal, createUniqueId, For, on, onCleanup, Show } from "solid-js";
import { ApiError, describeError } from "../../api/client";
import { fetchTraces, noTelemetry } from "../../api/telemetry";
import { useQuery } from "../../api/query";
import { session } from "../../api/session";
import type { TracePage, TraceSummary } from "../../api/types";
import { pieces, pieceText, timeOf, dayTimeOf } from "../../lib/logs";
import {
  durationText,
  hasTraceFilters,
  NO_TRACE_FILTERS,
  TRACE_RANGES,
  traceFiltersToQuery,
  traceName,
  type TraceFilters,
  type TraceRange,
} from "../../lib/telemetry";
import { count } from "../../lib/words";
import { MessageText } from "../logs/LogList";
import { Badge, EmptyLine, Loading, Notice } from "../ui";

const PAGE = 50;
const local = (iso: string) => {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  return new Date(t - new Date(t).getTimezoneOffset() * 60000).toISOString().slice(0, 16);
};
const fromLocal = (v: string) => (v ? new Date(v).toISOString() : "");

/** The filters of the trace list: the text ones are committed when typing stops, so that a word is one step of the history. */
function Filters(p: { f: TraceFilters; services: string[]; onChange: (f: TraceFilters) => void }) {
  const id = createUniqueId();
  const [service, setService] = createSignal(p.f.service);
  const [name, setName] = createSignal(p.f.name);
  const [min, setMin] = createSignal(p.f.min);
  let t1: ReturnType<typeof setTimeout> | undefined;
  createEffect(
    on(
      () => p.f.service,
      (v) => v !== service() && setService(v),
    ),
  );
  createEffect(
    on(
      () => p.f.name,
      (v) => v !== name() && setName(v),
    ),
  );
  createEffect(
    on(
      () => p.f.min,
      (v) => v !== min() && setMin(v),
    ),
  );
  onCleanup(() => clearTimeout(t1));
  const set = (patch: Partial<TraceFilters>) => p.onChange({ ...p.f, ...patch });
  const later = (patch: () => Partial<TraceFilters>) => {
    clearTimeout(t1);
    t1 = setTimeout(() => set(patch()), 450);
  };
  return (
    <form
      class="log-filters trace-filters"
      role="search"
      aria-label="Filter the traces"
      onSubmit={(e) => {
        e.preventDefault();
        clearTimeout(t1);
        set({
          service: service().trim(),
          name: name().trim(),
          min: min().trim(),
        });
      }}
    >
      <div class="field">
        <label for={`${id}-svc`}>Service</label>
        <input
          id={`${id}-svc`}
          class="input"
          type="text"
          list={`${id}-svcs`}
          maxLength={256}
          value={service()}
          placeholder="Any service"
          autocomplete="off"
          spellcheck={false}
          onInput={(e) => {
            setService(e.currentTarget.value);
            later(() => ({ service: service().trim() }));
          }}
        />
        <datalist id={`${id}-svcs`}>
          <For each={p.services}>{(s) => <option value={s} />}</For>
        </datalist>
      </div>
      <div class="field">
        <label for={`${id}-name`}>Span name contains</label>
        <input
          id={`${id}-name`}
          class="input"
          type="search"
          maxLength={256}
          value={name()}
          placeholder="Any name"
          autocomplete="off"
          spellcheck={false}
          onInput={(e) => {
            setName(e.currentTarget.value);
            later(() => ({ name: name().trim() }));
          }}
        />
      </div>
      <div class="field">
        <label for={`${id}-min`}>At least (ms)</label>
        <input
          id={`${id}-min`}
          class="input"
          type="number"
          min="0"
          max="999999999"
          inputMode="numeric"
          value={min()}
          placeholder="Any duration"
          onInput={(e) => {
            setMin(e.currentTarget.value);
            later(() => ({
              min: /^\d{1,9}$/.test(min().trim()) ? String(Number(min().trim())) : "",
            }));
          }}
        />
      </div>
      <div class="field">
        <label for={`${id}-range`}>Started</label>
        <select
          id={`${id}-range`}
          class="select"
          value={p.f.range}
          onChange={(e) => {
            const r = e.currentTarget.value as TraceRange;
            if (r === "custom")
              set({
                range: "custom",
                since: p.f.since || new Date(Date.now() - 3600_000).toISOString(),
                until: p.f.until,
              });
            else set({ range: r, since: "", until: "" });
          }}
        >
          <For each={TRACE_RANGES}>
            {(c) => (
              <option value={c.value} selected={p.f.range === c.value}>
                {c.label}
              </option>
            )}
          </For>
        </select>
      </div>
      <Show when={p.f.range === "custom"}>
        <div class="field">
          <label for={`${id}-from`}>From</label>
          <input
            id={`${id}-from`}
            class="input"
            type="datetime-local"
            value={local(p.f.since)}
            onChange={(e) => set({ since: fromLocal(e.currentTarget.value) })}
          />
        </div>
        <div class="field">
          <label for={`${id}-to`}>To</label>
          <input
            id={`${id}-to`}
            class="input"
            type="datetime-local"
            value={local(p.f.until)}
            onChange={(e) => set({ until: fromLocal(e.currentTarget.value) })}
          />
        </div>
      </Show>
      <label class="check trace-errors-only">
        <input type="checkbox" checked={p.f.errors} onChange={(e) => set({ errors: e.currentTarget.checked })} />{" "}
        <span>Only traces with an error</span>
      </label>
      <Show when={hasTraceFilters(p.f)}>
        <button type="button" class="btn small" onClick={() => p.onChange({ ...NO_TRACE_FILTERS })}>
          Clear filters
        </button>
      </Show>
      <button type="submit" class="sr-only">
        Apply
      </button>
    </form>
  );
}

/** The traces of a machine, newest first, with filters in the address; older ones are asked for by the time the last one began. */
export function Traces(p: {
  env: string;
  machine: string;
  filters: TraceFilters;
  onFilters: (f: TraceFilters) => void;
  onOpen: (id: string) => void;
  /** telemetry is on and the machine can be read, so the list is refreshed by itself */
  live: boolean;
}) {
  const [older, setOlder] = createSignal<TraceSummary[]>([]);
  const [more, setMore] = createSignal<boolean | undefined>();
  const [loadingOlder, setLoadingOlder] = createSignal(false);
  const [olderError, setOlderError] = createSignal<unknown>();
  const [services, setServices] = createSignal<string[]>([]);
  const viewKey = createMemo(() => JSON.stringify(p.filters));
  const q = useQuery<TracePage>(() => ({
    queryKey: ["telemetry-traces", p.env, p.machine, viewKey()],
    queryFn: ({ signal }) =>
      fetchTraces(p.env, p.machine, { ...traceFiltersToQuery(p.filters, Date.now()), limit: PAGE }, signal),
    staleTime: 0,
    gcTime: 30_000,
    // Refreshed while nothing older has been asked for (the list would shift under a person who is reading further down).
    refetchInterval: () => (p.live && older().length === 0 ? 10_000 : false),
    refetchIntervalInBackground: false,
    retry: (n: number, e: unknown) =>
      !noTelemetry(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn,
    placeholderData: (prev: TracePage | undefined) => prev,
  }));
  createEffect(on(viewKey, () => (setOlder([]), setMore(undefined), setOlderError(undefined))));
  const first = () => q.data?.traces ?? [];
  const all = createMemo(() => {
    const seen = new Set<string>();
    return [...first(), ...older()].filter((t) => (seen.has(t.trace_id) ? false : (seen.add(t.trace_id), true)));
  });
  const hasMore = () => (older().length === 0 && more() === undefined ? q.data?.truncated === true : more() === true);
  createEffect(() => {
    const s = new Set(services());
    let changed = false;
    for (const t of all()) {
      if (t.service && s.size < 200 && !s.has(t.service)) {
        s.add(t.service);
        changed = true;
      }
    }
    if (changed) setServices([...s].sort());
  });
  const longest = () => Math.max(1, ...all().map((t) => t.duration_ns));

  async function loadOlder() {
    const last = all().at(-1);
    if (!last || loadingOlder()) return;
    setLoadingOlder(true);
    setOlderError(undefined);
    try {
      const f = traceFiltersToQuery(p.filters, Date.now());
      const until = f.until && Date.parse(f.until) < Date.parse(last.start) ? f.until : last.start;
      const page = await fetchTraces(p.env, p.machine, {
        ...f,
        until,
        limit: PAGE,
      });
      const known = new Set(all().map((t) => t.trace_id));
      const fresh = page.traces.filter((t) => !known.has(t.trace_id));
      setOlder((o) => [...o, ...fresh]);
      setMore(fresh.length > 0 && page.truncated === true);
    } catch (e) {
      setOlderError(e);
    } finally {
      setLoadingOlder(false);
    }
  }

  const days = () => {
    const a = all()[0];
    const b = all().at(-1);
    return !!a && !!b && Date.parse(a.start) - Date.parse(b.start) > 20 * 3600 * 1000;
  };
  const when = (t: TraceSummary) => (days() ? `${dayTimeOf(t.start)}:${timeOf(t.start).slice(6, 8)}` : timeOf(t.start));

  return (
    <div class="stack traces" data-testid="traces">
      <Filters f={p.filters} services={services()} onChange={p.onFilters} />
      <Show
        when={!q.isError || all().length > 0}
        fallback={
          <Notice tone="bad" role="alert">
            Couldn't read the traces. {describeError(q.error)}{" "}
            <button type="button" class="btn small" onClick={() => void q.refetch()}>
              Try again
            </button>
          </Notice>
        }
      >
        <Show when={q.data || all().length > 0} fallback={<Loading what="the traces" />}>
          <Show
            when={all().length > 0}
            fallback={
              <EmptyLine role="status" aria-label="Traces">
                <Show
                  when={hasTraceFilters(p.filters)}
                  fallback={
                    <>No trace has arrived yet. Traces appear here as the applications in the machine send them.</>
                  }
                >
                  No trace matches these filters.
                </Show>
              </EmptyLine>
            }
          >
            <div class="table-wrap boxed">
              <table class="t trace-table">
                <caption class="sr-only">Traces, newest first</caption>
                <thead>
                  <tr>
                    <th scope="col">Started</th>
                    <th scope="col">Root span</th>
                    <th scope="col" class="hide-sm">
                      Service
                    </th>
                    <th scope="col">Duration</th>
                    <th scope="col" class="hide-sm">
                      Spans
                    </th>
                    <th scope="col">Errors</th>
                  </tr>
                </thead>
                <tbody>
                  <For each={all()}>
                    {(t) => (
                      <tr class="trace-row" classList={{ error: !!t.errors }} data-trace={t.trace_id}>
                        <td class="mono nowrap">{when(t)}</td>
                        <td class="trace-root">
                          <button
                            type="button"
                            class="link-btn trace-open"
                            aria-label={`Open the trace: ${pieceText(pieces(traceName(t), { newline: "mark", max: 400 }))}`}
                            onClick={() => p.onOpen(t.trace_id)}
                          >
                            <MessageText
                              pieces={pieces(t.root_name || "(part of a trace)", { newline: "mark", max: 256 })}
                            />
                          </button>
                        </td>
                        <td class="hide-sm trace-svc">
                          <MessageText
                            pieces={pieces(t.service ?? "", {
                              newline: "mark",
                              max: 60,
                            })}
                          />
                        </td>
                        <td class="nowrap">
                          <span class="trace-dur">{durationText(t.duration_ns)}</span>
                          <span class="meter m1" aria-hidden="true">
                            <span
                              class="meter-fill"
                              classList={{ err: !!t.errors }}
                              style={{
                                width: `${Math.max(2, Math.round((t.duration_ns / longest()) * 100))}%`,
                              }}
                            />
                          </span>
                        </td>
                        <td class="hide-sm">{t.spans}</td>
                        <td>
                          <Show when={t.errors} fallback={<span class="muted">none</span>}>
                            <Badge tone="bad">{count(t.errors ?? 0, "error")}</Badge>
                          </Show>
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </div>
            <div class="row trace-more">
              <Show
                when={hasMore()}
                fallback={
                  <span class="muted">
                    {all().length === 1 ? "That is the one trace" : `That is all ${all().length} traces`} that{" "}
                    {hasTraceFilters(p.filters) ? "match" : "are kept"}.
                  </span>
                }
              >
                <button type="button" class="btn small" disabled={loadingOlder()} onClick={() => void loadOlder()}>
                  {loadingOlder() ? "Loading..." : "Older traces"}
                </button>
                <span class="muted">Showing the newest {all().length}.</span>
              </Show>
              <Show when={olderError()}>
                <span class="log-err">Couldn't load older traces. {describeError(olderError())}</span>
              </Show>
            </div>
          </Show>
        </Show>
      </Show>
    </div>
  );
}

import { createEffect, createSignal, createUniqueId, For, on, onCleanup, Show } from "solid-js";
import {
  activeFilters,
  hasFilters,
  NO_FILTERS,
  RANGE_CHOICES,
  SEVERITY_CHOICES,
  dayTimeOf,
  type LogFilters as Filters,
  type LogRange,
} from "../../lib/logs";
import { Badge } from "../ui";
import type { Seen } from "./LogList";

/** The ends of a stretch as `datetime-local` has them, in the person's time zone. */
const local = (iso: string) => {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  const d = new Date(t - new Date(t).getTimezoneOffset() * 60000);
  return d.toISOString().slice(0, 16);
};
const fromLocal = (v: string) => (v ? new Date(v).toISOString() : "");

/**
 * What to show of the log: filters that are in the address, so that a view can be sent to somebody and the back button goes to
 * the one before. The text is always at hand; the others are behind a button that says how many are set.
 */
export function LogSearch(p: {
  filters: Filters;
  onChange: (f: Filters) => void;
  open: boolean;
  onToggle: () => void;
  panelId: string;
}) {
  const id = createUniqueId();
  const [text, setText] = createSignal(p.filters.q);
  // What is typed is committed when the typing stops (a step in the history for a word, not for every letter).
  let t1: ReturnType<typeof setTimeout> | undefined;
  createEffect(
    on(
      () => p.filters.q,
      (q) => q !== text() && setText(q),
    ),
  );
  onCleanup(() => clearTimeout(t1));
  const n = () => activeFilters(p.filters);
  return (
    <form
      class="log-search"
      role="search"
      aria-label="Search the log"
      onSubmit={(e) => {
        e.preventDefault();
        clearTimeout(t1);
        p.onChange({ ...p.filters, q: text().trim() });
      }}
    >
      <label class="sr-only" for={`${id}-q`}>
        Text
      </label>
      <input
        id={`${id}-q`}
        class="input"
        type="search"
        maxLength={256}
        value={text()}
        placeholder="Search the text"
        autocomplete="off"
        spellcheck={false}
        onInput={(e) => {
          setText(e.currentTarget.value);
          clearTimeout(t1);
          t1 = setTimeout(() => p.onChange({ ...p.filters, q: text().trim() }), 450);
        }}
      />
      <button type="button" class="btn" aria-expanded={p.open} aria-controls={p.panelId} onClick={p.onToggle}>
        Filters
        <Show when={n() > 0}>
          {" "}
          <Badge class="count solid" data-testid="filters-active">
            {n()}
            <span class="sr-only"> set</span>
          </Badge>
        </Show>
      </button>
      <button type="submit" class="sr-only">
        Search
      </button>
    </form>
  );
}

export function LogFilterPanel(p: {
  filters: Filters;
  seen: Seen;
  onChange: (f: Filters) => void;
  id: string;
  open: boolean;
}) {
  const id = createUniqueId();
  const [unit, setUnit] = createSignal(p.filters.unit);
  const [trace, setTrace] = createSignal(p.filters.trace);
  let t2: ReturnType<typeof setTimeout> | undefined;
  let t3: ReturnType<typeof setTimeout> | undefined;
  // Only a whole trace id (or nothing) is a filter: a half-typed one is not asked for.
  const commitTrace = () => {
    const v = trace().trim().toLowerCase();
    if (v === "" || /^[0-9a-f]{32}$/.test(v))
      set({
        trace: v,
        ...(v && p.filters.source === "journal" ? { source: "" as const } : {}),
      });
  };
  createEffect(
    on(
      () => p.filters.trace,
      (t) => t !== trace() && setTrace(t),
    ),
  );
  onCleanup(() => clearTimeout(t3));
  createEffect(
    on(
      () => p.filters.unit,
      (u) => u !== unit() && setUnit(u),
    ),
  );
  onCleanup(() => clearTimeout(t2));
  const set = (patch: Partial<Filters>) => p.onChange({ ...p.filters, ...patch });
  const bootLabel = (b: { id: string; at: string }, i: number, all: number) =>
    `Start ${i + 1} of ${all}, from ${dayTimeOf(b.at)}`;
  const bootKnown = () => p.seen.boots.some((b) => b.id === p.filters.boot);

  return (
    <div id={p.id} class="log-filters" role="group" aria-label="Filters" hidden={!p.open}>
      <div class="field">
        <label for={`${id}-s`}>Severity</label>
        <select
          id={`${id}-s`}
          class="select"
          value={p.filters.severity}
          onChange={(e) => set({ severity: e.currentTarget.value as Filters["severity"] })}
        >
          <For each={SEVERITY_CHOICES}>
            {(c) => (
              <option value={c.value} selected={p.filters.severity === c.value}>
                {c.label}
              </option>
            )}
          </For>
        </select>
      </div>
      <div class="field">
        <label for={`${id}-u`}>Unit</label>
        <input
          id={`${id}-u`}
          class="input"
          type="text"
          list={`${id}-units`}
          maxLength={256}
          value={unit()}
          placeholder="Any unit"
          autocomplete="off"
          spellcheck={false}
          onInput={(e) => {
            setUnit(e.currentTarget.value);
            clearTimeout(t2);
            t2 = setTimeout(() => set({ unit: unit().trim() }), 600);
          }}
          onChange={(e) => set({ unit: e.currentTarget.value.trim() })}
        />
        <datalist id={`${id}-units`}>
          <For each={p.seen.units}>{(u) => <option value={u} />}</For>
        </datalist>
      </div>
      <div class="field">
        <label for={`${id}-r`}>Time</label>
        <select
          id={`${id}-r`}
          class="select"
          value={p.filters.range}
          onChange={(e) => {
            const r = e.currentTarget.value as LogRange;
            if (r === "custom")
              set({
                range: "custom",
                since: p.filters.since || new Date(Date.now() - 3600_000).toISOString(),
                until: p.filters.until,
              });
            else set({ range: r, since: "", until: "" });
          }}
        >
          <For each={RANGE_CHOICES}>
            {(c) => (
              <option value={c.value} selected={p.filters.range === c.value}>
                {c.label}
              </option>
            )}
          </For>
        </select>
      </div>
      <Show when={p.filters.range === "custom"}>
        <div class="field">
          <label for={`${id}-from`}>From</label>
          <input
            id={`${id}-from`}
            class="input"
            type="datetime-local"
            value={local(p.filters.since)}
            onChange={(e) => set({ since: fromLocal(e.currentTarget.value) })}
          />
        </div>
        <div class="field">
          <label for={`${id}-to`}>To</label>
          <input
            id={`${id}-to`}
            class="input"
            type="datetime-local"
            value={local(p.filters.until)}
            onChange={(e) => set({ until: fromLocal(e.currentTarget.value) })}
          />
        </div>
      </Show>
      <div class="field">
        <label for={`${id}-b`}>Start of the machine</label>
        <select
          id={`${id}-b`}
          class="select"
          value={p.filters.boot}
          onChange={(e) => set({ boot: e.currentTarget.value })}
        >
          <option value="" selected={p.filters.boot === ""}>
            Every start
          </option>
          <For each={p.seen.boots}>
            {(b, i) => (
              <option value={b.id} selected={p.filters.boot === b.id}>
                {bootLabel(b, i(), p.seen.boots.length)}
              </option>
            )}
          </For>
          <Show when={p.filters.boot && !bootKnown()}>
            <option value={p.filters.boot} selected>{`Start ${p.filters.boot.slice(0, 8)}…`}</option>
          </Show>
        </select>
      </div>
      <div class="field">
        <label for={`${id}-src`}>Where from</label>
        <select
          id={`${id}-src`}
          class="select"
          value={p.filters.source}
          onChange={(e) => set({ source: e.currentTarget.value as Filters["source"] })}
        >
          <option value="" selected={p.filters.source === ""}>
            The journal and applications
          </option>
          <option value="journal" selected={p.filters.source === "journal"}>
            Only the journal
          </option>
          <option value="otlp" selected={p.filters.source === "otlp"}>
            Only what applications sent (OpenTelemetry)
          </option>
        </select>
      </div>
      <div class="field">
        <label for={`${id}-trace`}>Trace</label>
        <input
          id={`${id}-trace`}
          class="input mono"
          type="text"
          maxLength={32}
          value={trace()}
          placeholder="Any trace (32 hexadecimal digits)"
          autocomplete="off"
          spellcheck={false}
          aria-invalid={trace() && !/^[0-9a-fA-F]{32}$/.test(trace().trim()) ? "true" : undefined}
          onInput={(e) => {
            setTrace(e.currentTarget.value);
            clearTimeout(t3);
            t3 = setTimeout(commitTrace, 600);
          }}
          onChange={commitTrace}
        />
      </div>
      <Show when={hasFilters(p.filters)}>
        <button type="button" class="btn small" onClick={() => p.onChange({ ...NO_FILTERS })}>
          Clear filters
        </button>
      </Show>
    </div>
  );
}

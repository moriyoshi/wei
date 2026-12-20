// Telemetry of a machine, as the page shows it: traces, metrics and what the daemon did to them.
//
// Everything here that came from the machine (a span's name, an attribute, a metric's labels) is hostile text, as in lib/logs:
// the page makes text nodes of it, `pieces` makes what must not act visible, and nothing in it is made into a link.

import type {
  AppMetricPoint,
  AppMetricRange,
  Span,
  TelemetryDropped,
  TelemetryEbpf,
  TelemetryStatus,
  TraceSummary,
} from "../api/types";
import { clock, isTime } from "./format";
import { count, plural } from "./words";

const TEXT = new TextEncoder();
/** The daemon cuts a value at 1 KiB, a name at 256 bytes, a key at 128, and does not say it did: a text this long probably was. */
export const MAX_VALUE = 1024;
export const MAX_NAME = 256;
export const MAX_KEY = 128;
/** A text of at least `limit - 3` bytes was probably cut at a character boundary of the limit. */
export const probablyCut = (s: string, limit: number) => s.length >= limit / 4 && TEXT.encode(s).length >= limit - 3;

// ---- durations and times ----------------------------------------------------------------------------------------------

/** `850 µs`, `12.3 ms`, `1.20 s`, `2 min 03 s`, `1 h 05 min`: three figures, no more. */
export function durationText(ns: number): string {
  if (!Number.isFinite(ns) || ns < 0) return "?";
  if (ns < 1000) return `${Math.round(ns)} ns`;
  if (ns < 1e6) return `${fig(ns / 1e3)} µs`;
  if (ns < 1e9) return `${fig(ns / 1e6)} ms`;
  const s = ns / 1e9;
  if (s < 60) return `${fig(s)} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min ${String(Math.floor(s % 60)).padStart(2, "0")} s`;
  return `${Math.floor(s / 3600)} h ${String(Math.floor((s % 3600) / 60)).padStart(2, "0")} min`;
}
/** Three significant figures. */
function fig(x: number): string {
  if (x >= 100) return String(Math.round(x));
  if (x >= 10) return x.toFixed(1);
  return x.toFixed(2);
}

// ---- the trace list ---------------------------------------------------------------------------------------------------

export type TraceRange = "" | "15m" | "1h" | "24h" | "7d" | "custom";
export const TRACE_RANGES: {
  value: TraceRange;
  label: string;
  seconds?: number;
}[] = [
  { value: "", label: "Everything kept" },
  { value: "15m", label: "Last 15 minutes", seconds: 900 },
  { value: "1h", label: "Last hour", seconds: 3600 },
  { value: "24h", label: "Last 24 hours", seconds: 86400 },
  { value: "7d", label: "Last 7 days", seconds: 7 * 86400 },
  { value: "custom", label: "From … to …" },
];

export interface TraceFilters {
  service: string;
  name: string;
  errors: boolean;
  /** minimum duration in milliseconds, as typed ("" for none) */
  min: string;
  range: TraceRange;
  since: string;
  until: string;
}
export const NO_TRACE_FILTERS: TraceFilters = {
  service: "",
  name: "",
  errors: false,
  min: "",
  range: "",
  since: "",
  until: "",
};

const one = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v) ?? "";

/** The filters an address holds; what is not understood is left out. */
export function traceFiltersFrom(sp: Record<string, string | string[] | undefined>): TraceFilters {
  const f: TraceFilters = { ...NO_TRACE_FILTERS };
  f.service = one(sp.service).slice(0, 256);
  f.name = one(sp.name).slice(0, 256);
  f.errors = one(sp.errors) === "1";
  const min = one(sp.min);
  if (/^\d{1,9}$/.test(min)) f.min = String(Number(min));
  const r = one(sp.range);
  if (TRACE_RANGES.some((c) => c.value === r)) f.range = r as TraceRange;
  const since = one(sp.since);
  const until = one(sp.until);
  if (isTime(since)) f.since = since;
  if (isTime(until)) f.until = until;
  if (f.since || f.until) f.range = "custom";
  if (f.range === "custom" && !f.since && !f.until) f.range = "";
  if (f.range !== "custom") {
    f.since = "";
    f.until = "";
  }
  return f;
}

export function traceFiltersToParams(f: TraceFilters): Record<string, string | undefined> {
  return {
    service: f.service || undefined,
    name: f.name || undefined,
    errors: f.errors ? "1" : undefined,
    min: f.min || undefined,
    range: f.range && f.range !== "custom" ? f.range : undefined,
    since: f.range === "custom" && f.since ? f.since : undefined,
    until: f.range === "custom" && f.until ? f.until : undefined,
  };
}
export const hasTraceFilters = (f: TraceFilters) => JSON.stringify(f) !== JSON.stringify(NO_TRACE_FILTERS);

/** What the daemon is asked for these filters; `now` is in ms. */
export function traceFiltersToQuery(f: TraceFilters, now: number) {
  const secs = TRACE_RANGES.find((c) => c.value === f.range)?.seconds;
  return {
    service: f.service || undefined,
    name: f.name || undefined,
    errors: f.errors || undefined,
    min_duration_ms: f.min ? Number(f.min) : undefined,
    since: secs ? new Date(now - secs * 1000).toISOString() : f.since ? new Date(f.since).toISOString() : undefined,
    until: f.range === "custom" && f.until ? new Date(f.until).toISOString() : undefined,
  };
}

/** A trace as a screen reader meets it: when, what, how long, how bad. */
export function traceName(t: TraceSummary): string {
  return `${t.root_name || "a part of a trace"}${t.service ? ` of ${t.service}` : ""}, ${durationText(t.duration_ns)}, ${count(t.spans, "span")}${t.errors ? `, ${count(t.errors, "error")}` : ""}`;
}

export const isTraceId = (s: string) => /^[0-9a-fA-F]{32}$/.test(s);

// ---- the waterfall ----------------------------------------------------------------------------------------------------

export interface WaterfallRow {
  span: Span;
  depth: number;
  /** nanoseconds from the start of the trace */
  offset: number;
  /** the span has a parent id that no span of this trace has (only a part of the trace was kept, or the parent never ended) */
  orphan: boolean;
  /** the number of spans under this one (not counting it) */
  below: number;
  error: boolean;
}
export interface Waterfall {
  rows: WaterfallRow[];
  /** nanoseconds from the first start to the last end */
  total: number;
  /** a parent id leads back into its own children: the loop was cut */
  cyclic: boolean;
  start: number;
}

export const isError = (s: Span) => s.status_code === "ERROR";
const startMs = (s: Span) => Date.parse(s.start);

/**
 * The spans as a tree in the order of a depth-first walk, children by start. A span whose parent is not in the trace is a root of
 * its own (marked `orphan`); a span that is its own ancestor (a guest can send anything) is cut, not followed forever.
 */
export function layoutTrace(spans: Span[]): Waterfall {
  const byId = new Map<string, Span>();
  for (const s of spans) if (!byId.has(s.span_id)) byId.set(s.span_id, s);
  const kids = new Map<string, Span[]>();
  const roots: Span[] = [];
  for (const s of byId.values()) {
    const p = s.parent_span_id;
    if (p && p !== s.span_id && byId.has(p)) {
      const l = kids.get(p);
      if (l) l.push(s);
      else kids.set(p, [s]);
    } else roots.push(s);
  }
  const t0 = spans.length ? Math.min(...spans.map(startMs)) : 0;
  const cmp = (a: Span, b: Span) => startMs(a) - startMs(b) || a.span_id.localeCompare(b.span_id);
  const seen = new Set<string>();
  const rows: WaterfallRow[] = [];
  const visit = (s: Span, depth: number, orphan: boolean) => {
    if (seen.has(s.span_id)) return;
    seen.add(s.span_id);
    const at = rows.length;
    rows.push({
      span: s,
      depth,
      offset: (startMs(s) - t0) * 1e6,
      orphan,
      below: 0,
      error: isError(s),
    });
    for (const k of (kids.get(s.span_id) ?? []).sort(cmp)) visit(k, depth + 1, false);
    rows[at]!.below = rows.length - at - 1;
  };
  for (const r of roots.sort(cmp)) visit(r, 0, !!r.parent_span_id && r.parent_span_id !== r.span_id);
  // spans never reached are in a loop of parents with no root: they are roots after all
  let cyclic = false;
  for (const s of [...byId.values()].sort(cmp)) {
    if (!seen.has(s.span_id)) {
      cyclic = true;
      visit(s, 0, true);
    }
  }
  let end = 0;
  for (const r of rows) end = Math.max(end, r.offset + Math.max(0, r.span.duration_ns));
  return { rows, total: end, cyclic, start: t0 };
}

/** Round figures on a time axis of `total` nanoseconds: four to six marks. */
export function durationTicks(total: number): number[] {
  if (!(total > 0)) return [0];
  const raw = total / 5;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 5, 10].map((m) => m * mag).find((s) => s >= raw) ?? raw;
  const out: number[] = [];
  for (let t = 0; t <= total * 1.0001; t += step) out.push(t);
  return out;
}

// ---- metrics ----------------------------------------------------------------------------------------------------------

export type MetricRange = "15m" | "1h" | "6h" | "24h" | "7d";
export const METRIC_RANGES: {
  id: MetricRange;
  label: string;
  seconds: number;
}[] = [
  { id: "15m", label: "15 minutes", seconds: 900 },
  { id: "1h", label: "1 hour", seconds: 3600 },
  { id: "6h", label: "6 hours", seconds: 6 * 3600 },
  { id: "24h", label: "24 hours", seconds: 86400 },
  { id: "7d", label: "7 days", seconds: 7 * 86400 },
];
export const isMetricRange = (s: string): s is MetricRange => METRIC_RANGES.some((r) => r.id === s);

/** The units applications use (UCUM, as OpenTelemetry has them) in words and in how a figure is written. */
export function unitWords(unit: string | undefined): string {
  switch (unit) {
    case undefined:
    case "":
    case "1":
      return "";
    case "s":
      return "seconds";
    case "ms":
      return "milliseconds";
    case "us":
      return "microseconds";
    case "ns":
      return "nanoseconds";
    case "By":
      return "bytes";
    case "KiBy":
      return "KiB";
    case "MiBy":
      return "MiB";
    case "GiBy":
      return "GiB";
    case "%":
      return "percent";
    default:
      return unit;
  }
}

const compact = new Intl.NumberFormat("en-US", { maximumSignificantDigits: 3 });
const bytes = (v: number) => {
  const a = Math.abs(v);
  if (a < 1024) return `${compact.format(v)} B`;
  if (a < 1048576) return `${compact.format(v / 1024)} KiB`;
  if (a < 1073741824) return `${compact.format(v / 1048576)} MiB`;
  return `${compact.format(v / 1073741824)} GiB`;
};
/** One figure with its unit: seconds as durations, bytes in binary steps, the rest as a number and the unit as the application wrote it. */
export function valueText(v: number, unit: string | undefined): string {
  if (!Number.isFinite(v)) return "no figure";
  switch (unit) {
    case "s":
      return durationText(v * 1e9);
    case "ms":
      return durationText(v * 1e6);
    case "us":
      return durationText(v * 1e3);
    case "ns":
      return durationText(v);
    case "By":
      return bytes(v);
    case "KiBy":
      return bytes(v * 1024);
    case "MiBy":
      return bytes(v * 1048576);
    case "GiBy":
      return bytes(v * 1073741824);
    case "%":
      return `${compact.format(v)} %`;
    case undefined:
    case "":
    case "1":
      return compact.format(v);
    default:
      return `${compact.format(v)} ${unit.length > 24 ? unit.slice(0, 24) + "…" : unit}`;
  }
}

/** Round figures for the axis of a chart from `lo` to `hi`. */
export function niceTicks(lo: number, hi: number, want = 4): number[] {
  if (!(hi > lo)) hi = lo + 1;
  const raw = (hi - lo) / want;
  const mag = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw) ?? raw;
  const out: number[] = [];
  for (let t = Math.ceil(lo / step) * step; t <= hi + step * 1e-9; t += step) out.push(Math.round(t / step) * step);
  return out;
}

/** The name of a series for a legend: its labels as `key=value`, the ones that tell it apart first. */
export function seriesName(labels: Record<string, string> | undefined, common: Record<string, string> = {}): string {
  const e = Object.entries(labels ?? {}).filter(([k, v]) => common[k] !== v);
  if (e.length === 0) return Object.keys(labels ?? {}).length ? "(all alike)" : "(no labels)";
  return e.map(([k, v]) => `${k}=${v}`).join(", ");
}
/** The labels that every series of a range has with the same value: said once, not in every legend entry. */
export function commonLabels(r: AppMetricRange): Record<string, string> {
  const [first, ...rest] = r.series;
  if (!first || rest.length === 0) return {};
  const c: Record<string, string> = {};
  for (const [k, v] of Object.entries(first.labels ?? {})) if (rest.every((s) => s.labels?.[k] === v)) c[k] = v;
  return c;
}

export interface Chart {
  kind: string;
  unit: string | undefined;
  t0: number;
  t1: number;
  stepMs: number;
  lo: number;
  hi: number;
  lines: {
    name: string;
    labels: Record<string, string>;
    /** runs of points joined: never over a gap */ runs: AppMetricPoint[][];
    points: AppMetricPoint[];
  }[];
}

/** A gap is a step or more with no point (the machine did not run, the application did not send): the line is not drawn over it. */
export function runsOf(pts: AppMetricPoint[], stepMs: number): AppMetricPoint[][] {
  const out: AppMetricPoint[][] = [];
  let cur: AppMetricPoint[] = [];
  let last = 0;
  for (const p of pts) {
    const t = Date.parse(p.time);
    if (cur.length && t - last > stepMs * 1.5) {
      out.push(cur);
      cur = [];
    }
    cur.push(p);
    last = t;
  }
  if (cur.length) out.push(cur);
  return out;
}

export function chartOf(r: AppMetricRange): Chart {
  const common = commonLabels(r);
  const t0 = Date.parse(r.start);
  const t1 = Date.parse(r.end);
  let lo = Infinity;
  let hi = -Infinity;
  const lines = r.series.map((s) => {
    for (const p of s.points) {
      if (Number.isFinite(p.value)) {
        lo = Math.min(lo, p.value);
        hi = Math.max(hi, p.value);
      }
    }
    return {
      name: seriesName(s.labels, common),
      labels: s.labels ?? {},
      runs: runsOf(s.points, r.step_ms),
      points: s.points,
    };
  });
  // A gauge or a counter that starts at zero is read from zero; a figure that sits far from it (a temperature, a timestamp) is not.
  if (lo === Infinity) {
    lo = 0;
    hi = 1;
  } else if (lo >= 0 && lo < (hi - lo) * 1.5 + 1e-12) lo = 0;
  else if (hi === lo) {
    lo -= 1;
    hi += 1;
  }
  if (!(hi > lo)) hi = lo + 1;
  return {
    kind: r.kind,
    unit: r.unit,
    t0,
    t1,
    stepMs: r.step_ms,
    lo,
    hi: hi + (hi - lo) * 0.05,
    lines,
  };
}

/** The point of a line nearest to a time, if it is within a step of it. */
export function nearestPoint(pts: AppMetricPoint[], t: number, stepMs: number): AppMetricPoint | undefined {
  let best: AppMetricPoint | undefined;
  let bd = Infinity;
  for (const p of pts) {
    const d = Math.abs(Date.parse(p.time) - t);
    if (d < bd) {
      bd = d;
      best = p;
    }
  }
  return bd <= stepMs ? best : undefined;
}

/** What a kind of metric is, in a few words, and how it is drawn. */
export function kindWords(kind: string): string {
  switch (kind) {
    case "gauge":
      return "a value at a time";
    case "sum":
      return "a total that counts up (or the amount since the last report)";
    case "histogram":
      return "a spread of measurements: the line is their mean";
    default:
      return kind;
  }
}

// ---- status in words --------------------------------------------------------------------------------------------------

export function originWords(s: TelemetryStatus): string {
  return s.source === "person"
    ? "Set by a person"
    : s.source === "project"
      ? "Set by the project"
      : "Not set by anyone";
}
export function sourceExplain(s: TelemetryStatus): string {
  switch (s.source) {
    case "person":
      return "Set by a person, in this page or with the command line.";
    case "project":
      return "Set by the project: `telemetry` in the machine's provider block of the Vagrantfile.";
    default:
      return "Not set by anyone: telemetry is off unless somebody turns it on.";
  }
}

// ---- eBPF tracing (OBI) ------------------------------------------------------------------------------------------------

export function ebpfOriginWords(e: TelemetryEbpf): string {
  return e.source === "person"
    ? "Set by a person"
    : e.source === "project"
      ? "Set by the project"
      : "Not set by anyone";
}
export function ebpfSourceExplain(e: TelemetryEbpf): string {
  switch (e.source) {
    case "person":
      return "Set by a person, in this page or with the command line.";
    case "project":
      return "Set by the project: `telemetry_ebpf` in the machine's provider block of the Vagrantfile.";
    default:
      return "Not set by anyone: tracing is off unless somebody turns it on.";
  }
}

/** What the state is, in a few words (the reason, which may be text from the machine, is shown by the page as text, after these). */
export function ebpfStateWords(e: TelemetryEbpf): { head: string; tone: "ok" | "info" | "bad" | "plain" } {
  switch (e.state) {
    case "tracing":
      return { head: "Tracing.", tone: "ok" };
    case "starting":
      return { head: "Starting.", tone: "info" };
    case "waiting":
      return { head: "Waiting for the machine, or for telemetry.", tone: "info" };
    case "unsupported":
      return { head: "Not supported for this machine.", tone: "info" };
    case "failing":
      return { head: "Failing.", tone: "bad" };
    case "no_destination":
      return { head: "No destination: nothing would keep what it traces.", tone: "info" };
    default:
      return { head: "Not tracing.", tone: "plain" };
  }
}

/** Where OBI runs, in words (the daemon says `container` or `vm`; anything else is not guessed at). */
export function ebpfModeWords(mode: TelemetryEbpf["mode"]): string | undefined {
  switch (mode) {
    case "container":
      return "On the host, inside this container.";
    case "vm":
      return "Inside this machine, by its guest agent.";
    default:
      return undefined;
  }
}

/**
 * Why the switch can't be turned on now, or undefined when it can. A person's off is always possible, so it only asks about turning on:
 * telemetry must be on (the daemon refuses otherwise), and the machine must be able to run it.
 */
export function ebpfCantTurnOn(telemetryOn: boolean, e: TelemetryEbpf): string | undefined {
  if (e.enabled) return undefined;
  if (e.state === "unsupported") return "This machine can't trace its services: the reason is below.";
  if (!telemetryOn) return "Turn telemetry on first: tracing sends what it sees where telemetry goes.";
  return undefined;
}

/** What the limits left out, in words: the ones that cost data first. */
export function telemetryDroppedWords(d: TelemetryDropped | undefined): string[] {
  if (!d) return [];
  const out: string[] = [];
  if (d.rate) out.push(`${count(d.rate, "request")} came too fast and ${plural(d.rate, "was", "were")} refused (429)`);
  if (d.queue)
    out.push(
      `${count(d.queue, "request")} found the daemon behind and ${plural(d.queue, "was", "were")} refused (503)`,
    );
  if (d.busy)
    out.push(
      `${count(d.busy, "request")} came while others were being read and ${plural(d.busy, "was", "were")} refused (503)`,
    );
  if (d.size) out.push(`${count(d.size, "request")} were over 2 MiB`);
  if (d.format) out.push(`${count(d.format, "request")} had a content type or body that is not OTLP`);
  if (d.invalid) out.push(`${count(d.invalid, "item")} ${plural(d.invalid, "was", "were")} not valid OTLP`);
  if (d.items)
    out.push(`${count(d.items, "item")} ${plural(d.items, "was", "were")} over the rate or the size of a request`);
  if (d.series)
    out.push(
      `${count(d.series, "data point")} ${plural(d.series, "was", "were")} of series beyond the 1,000 a machine may have`,
    );
  if (d.attributes)
    out.push(`${count(d.attributes, "attribute")} ${plural(d.attributes, "was", "were")} left out for the limits`);
  if (d.store) out.push(`${count(d.store, "item")} ${plural(d.store, "was", "were")} refused by the store`);
  if (d.skewed)
    out.push(
      `${count(d.skewed, "item")} had a time far from the host's and ${plural(d.skewed, "was", "were")} given the arrival time`,
    );
  return out;
}

/** What is taken so far, in one line. */
export function takenWords(s: TelemetryStatus): string {
  const t = s.taken;
  if (!t.requests) return "Nothing has arrived since the daemon began to follow this machine.";
  return `${count(t.requests, "request")}: ${count(t.logs, "log record")}, ${count(t.spans, "span")}, ${count(t.points, "data point")}.`;
}

/** The variables an application is told, as docs/telemetry.md says. */
export const OTEL_ENV = [
  "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318",
  "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
] as const;
export const OTEL_EXPORT = OTEL_ENV.map((l) => `export ${l}`).join("\n");

export const kib = (b: number) =>
  b < 1024 ? `${b} bytes` : b < 1048576 ? `${(b / 1024).toFixed(0)} KiB` : `${(b / 1048576).toFixed(1)} MiB`;

/** A span's attributes with the daemon's own (`wei.*`) apart: they are not the application's word. */
export function splitAttrs(a: Record<string, string> | undefined): {
  app: [string, string][];
  daemon: [string, string][];
} {
  const app: [string, string][] = [];
  const daemon: [string, string][] = [];
  for (const [k, v] of Object.entries(a ?? {}).sort(([x], [y]) => x.localeCompare(y)))
    (k.startsWith("wei.") ? daemon : app).push([k, v]);
  return { app, daemon };
}

/** Marks of a time axis in ms: round times (every 5 minutes, hour, ...) that fall in the window, with their labels. */
export function timeAxis(t0: number, t1: number): { at: number; label: string }[] {
  const span = t1 - t0;
  const STEPS = [60e3, 5 * 60e3, 10 * 60e3, 15 * 60e3, 30 * 60e3, 3600e3, 3 * 3600e3, 6 * 3600e3, 12 * 3600e3, 86400e3];
  const step = STEPS.find((s) => span / s <= 6) ?? 86400e3;
  const days = span > 20 * 3600e3;
  const out: { at: number; label: string }[] = [];
  // Round to the person's clock: the offset of the zone at the start, good enough for a window of a week.
  const off = new Date(t0).getTimezoneOffset() * 60e3;
  for (let t = Math.ceil((t0 - off) / step) * step + off; t <= t1; t += step) {
    const d = new Date(t);
    const hm = clock(d.toISOString());
    const midnight = d.getHours() === 0 && d.getMinutes() === 0;
    out.push({
      at: t,
      label:
        days && (midnight || step >= 86400e3)
          ? d.toLocaleDateString(undefined, { day: "numeric", month: "short" })
          : hm,
    });
  }
  return out;
}

/** The labels an address holds: a JSON list of `key=value` (at most 8, each at most 300 characters); anything else is nothing. */
export function labelsFromAddress(v: string | undefined): string[] {
  try {
    const l = JSON.parse(v || "[]") as unknown;
    return Array.isArray(l)
      ? l.filter((x): x is string => typeof x === "string" && x.length <= 300 && /^[^=\s][^=]*=.+$/.test(x)).slice(0, 8)
      : [];
  } catch {
    return [];
  }
}

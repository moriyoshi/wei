// What a machine uses, as the page draws it: the daemon's series (`getMachineMetrics`), merged as new parts arrive, cut
// into lines that never cross a gap, scaled, named and put into words. No drawing here, so that all of it can be tested.
//
// Rules that every function below keeps:
//  - A figure that isn't there is a null, never a zero, and a line is never drawn across it or across a restart.
//  - Everything that came from the machine's side (a reason, a name) is text: it is cleaned and never read as markup.

import type { MachineLatest, MachineMetrics, MachineTrend, MetricOperation, MetricsSampling } from "../api/types";
import { bytes } from "./format";
import { cleanText, sentence } from "./screen";
import { label } from "./rules";

export type Range = "1h" | "24h";
export const RANGES: {
  id: Range;
  label: string;
  seconds: number;
  step: number;
}[] = [
  { id: "1h", label: "1 hour", seconds: 3600, step: 15 },
  { id: "24h", label: "24 hours", seconds: 86400, step: 60 },
];
export const rangeOf = (r: Range) => RANGES.find((x) => x.id === r)!;

/** The names of the figures, after OpenTelemetry's conventions (docs of the daemon's API). */
export const N = {
  cpu: "system.cpu.usage",
  cpuLimit: "system.cpu.limit",
  mem: "system.memory.usage",
  memCached: "system.memory.cached",
  memLimit: "system.memory.limit",
  disk: "system.disk.io",
  fs: "system.filesystem.usage",
  fsLimit: "system.filesystem.limit",
  net: "system.network.io",
} as const;

export type Num = number | null;

export interface Col {
  /** name plus direction, which is what tells two series of one name apart */
  key: string;
  name: string;
  dir?: string;
  unit: string;
  values: Num[];
  /** Only when a step is more than one sample: the highest value in it. */
  max?: Num[];
}

export interface Unavailable {
  key: string;
  name: string;
  dir?: string;
  reason: string;
}

export interface UsageModel {
  /** seconds since 1970 */
  start: number;
  end: number;
  step: number;
  times: number[];
  cols: Col[];
  unavailable: Unavailable[];
  operations: MetricOperation[];
  restarts: number[];
  historySince?: number;
  sampling: MetricsSampling;
  /** The length of the window these figures are for, in seconds (3600 or 86400): the figures say which chart they belong to. */
  window: number;
}

const keyOf = (name: string, dir?: string) => (dir ? `${name}|${dir}` : name);
const num = (v: unknown): Num => (typeof v === "number" && Number.isFinite(v) ? v : null);
const secs = (iso: string | undefined) => {
  const t = iso ? Date.parse(iso) : NaN;
  return Number.isNaN(t) ? undefined : Math.floor(t / 1000);
};

/** What the daemon sent, as the page keeps it. Anything that is not a finite number is a gap. */
export function fromAPI(m: MachineMetrics): UsageModel {
  const n = m.times.length;
  const cols: Col[] = [];
  for (const s of m.series ?? []) {
    const dir = s.attributes?.direction;
    const values = Array.from({ length: n }, (_, i) => num(s.values?.[i]));
    const max = s.max ? Array.from({ length: n }, (_, i) => num(s.max![i])) : undefined;
    cols.push({
      key: keyOf(s.name, dir),
      name: s.name,
      ...(dir ? { dir } : {}),
      unit: s.unit,
      values,
      ...(max ? { max } : {}),
    });
  }
  return {
    start: secs(m.start) ?? m.times[0] ?? 0,
    end: secs(m.end) ?? m.times.at(-1) ?? 0,
    step: m.step_seconds,
    times: [...m.times],
    cols,
    unavailable: (m.unavailable ?? []).map((u) => ({
      key: keyOf(u.name, u.attributes?.direction),
      name: u.name,
      ...(u.attributes?.direction ? { dir: u.attributes.direction } : {}),
      reason: cleanText(u.reason, 200),
    })),
    operations: [...(m.operations ?? [])],
    restarts: [...(m.restarts ?? [])],
    ...(secs(m.history_since) !== undefined ? { historySince: secs(m.history_since)! } : {}),
    sampling: m.sampling,
    window: 0,
  };
}

/**
 * The new part of the figures, put onto what is already kept: points of the same time are replaced (the last step was not
 * finished when it was first read), later ones are added, and what falls out of the window is dropped. A series that the new
 * part has no figure for gets gaps for its times, not the old line carried on.
 */
export function mergeUsage(prev: UsageModel | undefined, next: UsageModel, windowSeconds: number): UsageModel {
  const end = next.end;
  const start = end - windowSeconds;
  if (!prev || prev.step !== next.step) return cut({ ...next, window: windowSeconds }, start);
  const at = new Map<number, number>();
  const times: number[] = [];
  const add = (t: number) => {
    if (t >= start && !at.has(t)) {
      at.set(t, 0);
      times.push(t);
    }
  };
  prev.times.forEach(add);
  next.times.forEach(add);
  times.sort((a, b) => a - b);
  times.forEach((t, i) => at.set(t, i));
  const keys = new Map<string, Col>();
  for (const c of [...prev.cols, ...next.cols]) if (!keys.has(c.key)) keys.set(c.key, c);
  const cols: Col[] = [];
  for (const [key, proto] of keys) {
    const was = prev.cols.find((c) => c.key === key);
    const now = next.cols.find((c) => c.key === key);
    const values: Num[] = times.map(() => null);
    const withMax = Boolean(was?.max || now?.max);
    const max: Num[] | undefined = withMax ? times.map(() => null) : undefined;
    prev.times.forEach((t, i) => {
      const j = at.get(t);
      if (j === undefined || !was) return;
      values[j] = was.values[i] ?? null;
      if (max) max[j] = was.max?.[i] ?? null;
    });
    // The new part speaks for all of its times, also where it has nothing: that is a gap, not the old value.
    next.times.forEach((t, i) => {
      const j = at.get(t);
      if (j === undefined) return;
      values[j] = now?.values[i] ?? null;
      if (max) max[j] = now?.max?.[i] ?? null;
    });
    cols.push({
      key,
      name: proto.name,
      ...(proto.dir ? { dir: proto.dir } : {}),
      unit: proto.unit,
      values,
      ...(max ? { max } : {}),
    });
  }
  const ops = new Map<string, MetricOperation>();
  for (const o of [...prev.operations, ...next.operations]) ops.set(o.id, o);
  const restarts = [...new Set([...prev.restarts, ...next.restarts])].sort((a, b) => a - b);
  return cut(
    {
      ...next,
      window: windowSeconds,
      start,
      times,
      cols,
      operations: [...ops.values()].sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at)),
      restarts,
      ...(prev.historySince !== undefined && next.historySince === undefined
        ? { historySince: prev.historySince }
        : {}),
    },
    start,
  );
}

/** Only what is inside the window. */
function cut(m: UsageModel, start: number): UsageModel {
  const keep = (t: number) => t >= start;
  const first = m.times.findIndex(keep);
  const from = first < 0 ? m.times.length : first;
  const slice = <T>(a: T[]) => a.slice(from);
  return {
    ...m,
    start,
    times: slice(m.times),
    cols: m.cols.map((c) => ({
      ...c,
      values: slice(c.values),
      ...(c.max ? { max: slice(c.max) } : {}),
    })),
    restarts: m.restarts.filter((r) => r >= start),
    operations: m.operations.filter((o) => (secs(o.finished_at) ?? m.end) >= start),
  };
}

/**
 * What to ask for, to bring `prev` up to date: from the last step that is kept (it may not have been complete) and no
 * earlier than the window, or the whole window when nothing is kept or what is kept is too old to join.
 */
export function wanted(
  prev: UsageModel | undefined,
  range: Range,
  nowSeconds: number,
): { since?: string; step: number } {
  const r = rangeOf(range);
  const last = prev?.times.at(-1);
  if (prev && last !== undefined && prev.step === r.step && nowSeconds - last < r.seconds * 0.9) {
    return {
      since: new Date((last - r.step) * 1000).toISOString(),
      step: r.step,
    };
  }
  // A little less than 24 hours: the daemon keeps 24 hours and refuses a time before that.
  const since = range === "24h" ? new Date((nowSeconds - r.seconds + 120) * 1000).toISOString() : undefined;
  return { ...(since ? { since } : {}), step: r.step };
}

/** How long to wait before asking again, from what the daemon says it does. */
export function pollMs(m: UsageModel | undefined): number {
  const s = m?.sampling.interval_seconds;
  return Math.min(300, Math.max(5, s && s > 0 ? s : 15)) * 1000;
}

// ---- what is drawn ------------------------------------------------------------------------------------------------------------

export type Kind = "cpu" | "bytes" | "rate";

export interface SeriesDef {
  /** word for the series, in the legend, the tooltip and the table */
  label: string;
  name: string;
  dir?: string;
  /** a slot of the chart palette (1 and 2: see `.usage` in styles.css) */
  slot: 1 | 2;
}
export interface ChartDef {
  id: "cpu" | "memory" | "network" | "disk" | "space";
  title: string;
  kind: Kind;
  /** what the axis counts, in words, for the summary */
  noun: string;
  series: SeriesDef[];
  /** The machine's limit, or for a level its size: a dashed line, named by `label` ("limit", "size"). */
  limit?: { name: string; label: string };
  /**
   * A level of a total (used space of a file system), not a rate and not a use that may run past a limit: the axis ends at the
   * total, so that the line says how full it is; the line is not broken by a restart, since a restart does not empty a disk.
   */
  level?: boolean;
  /** A figure that older daemons do not give: with no line and no reason from the daemon, the chart is left out, not shown empty. */
  optional?: boolean;
}

export const CHARTS: ChartDef[] = [
  {
    id: "cpu",
    title: "Processors in use",
    kind: "cpu",
    noun: "processors",
    series: [{ label: "In use", name: N.cpu, slot: 1 }],
    limit: { name: N.cpuLimit, label: "limit" },
  },
  {
    id: "memory",
    title: "Memory",
    kind: "bytes",
    noun: "memory",
    series: [
      { label: "Used", name: N.mem, slot: 1 },
      { label: "Cache", name: N.memCached, slot: 2 },
    ],
    limit: { name: N.memLimit, label: "limit" },
  },
  {
    id: "network",
    title: "Network",
    kind: "rate",
    noun: "network traffic",
    series: [
      { label: "Received", name: N.net, dir: "receive", slot: 1 },
      { label: "Sent", name: N.net, dir: "transmit", slot: 2 },
    ],
  },
  {
    id: "disk",
    title: "Disk",
    kind: "rate",
    noun: "disk traffic",
    series: [
      { label: "Read", name: N.disk, dir: "read", slot: 1 },
      { label: "Written", name: N.disk, dir: "write", slot: 2 },
    ],
  },
  {
    id: "space",
    title: "Disk space",
    kind: "bytes",
    noun: "disk space",
    series: [{ label: "Used", name: N.fs, slot: 1 }],
    limit: { name: N.fsLimit, label: "size" },
    level: true,
    optional: true,
  },
];

/** The charts that have something to say: an optional one that has no line and no reason from the daemon is not there at all. */
export const shown = (charts: ChartData[]): ChartData[] =>
  charts.filter((c) => !(c.def.optional && c.lines.length === 0 && !c.missing.some((m) => m.reason)));

/** "65%": how full a level is, of its size; none when the size is not known. */
export function percentOf(v: number, size: number | undefined): string | undefined {
  return size !== undefined && size > 0
    ? `${Math.round((Math.min(Math.max(v, 0), size * 9.99) / size) * 100)}%`
    : undefined;
}

export interface Line {
  def: SeriesDef;
  values: Num[];
  max?: Num[];
}
export interface ChartData {
  def: ChartDef;
  lines: Line[];
  /** the limit, when the machine has one and it is known */
  limit?: number;
  /** why there is no line for a series that is missing, in words (a sentence) */
  missing: { label: string; reason: string }[];
  /** the whole chart has no figures: what to say where it would be */
  empty?: string;
}

const hasAny = (v: Num[]) => v.some((x) => x !== null);
/** Index of the last value that is there; -1 when there is none. */
export function lastHas(v: Num[]): number {
  for (let i = v.length - 1; i >= 0; i--) if (v[i] !== null) return i;
  return -1;
}

export function chartData(m: UsageModel, def: ChartDef): ChartData {
  const lines: Line[] = [];
  const missing: ChartData["missing"] = [];
  for (const s of def.series) {
    const c = m.cols.find((x) => x.key === keyOf(s.name, s.dir));
    if (c && hasAny(c.values)) {
      lines.push({
        def: s,
        values: c.values,
        ...(c.max ? { max: c.max } : {}),
      });
      continue;
    }
    const why = m.unavailable.find((u) => u.key === keyOf(s.name, s.dir) || (u.name === s.name && !u.dir));
    missing.push({ label: s.label, reason: why?.reason ?? "" });
  }
  let limit: number | undefined;
  if (def.limit) {
    const c = m.cols.find((x) => x.name === def.limit!.name);
    const v = c ? c.values[lastHas(c.values)] : undefined;
    if (v !== undefined && v !== null && v > 0) limit = v;
  }
  const out: ChartData = {
    def,
    lines,
    ...(limit !== undefined ? { limit } : {}),
    missing,
  };
  if (lines.length === 0) out.empty = emptyWhy(m, missing);
  return out;
}

/** What to say where a chart would be and has nothing: the daemon's reason for the figure, or else what the sampler does. */
export function emptyWhy(m: UsageModel, missing: { reason: string }[]): string {
  const why = missing.map((x) => x.reason).find(Boolean);
  if (why) return sentence(why, 200);
  const s = samplingWords(m.sampling);
  if (s && m.sampling.state !== "sampling") return s;
  return "There are no figures for this yet.";
}

/** The sampler's state in words; empty when it samples as usual. */
export function samplingWords(s: MetricsSampling): string {
  const why = cleanText(s.reason, 200);
  switch (s.state) {
    case "idle":
      return "No machine is running, so nothing is being measured.";
    case "paused":
      return why ? `Measuring is paused: ${why.replace(/[.]+$/, "")}.` : "Measuring is paused.";
    case "backing_off":
      return `Incus is slow to answer, so a sample is taken only every ${s.interval_seconds} seconds for now.`;
    case "no_incus":
      return "Incus can't be reached, so nothing is being measured.";
    default:
      return "";
  }
}

/** Index ranges of the points that are joined by a line: a gap or a restart between two points breaks it. */
export function runs(times: number[], values: Num[], restarts: number[]): [number, number][] {
  const out: [number, number][] = [];
  let from = -1;
  const rs = [...restarts].sort((a, b) => a - b);
  let r = 0;
  for (let i = 0; i < values.length; i++) {
    if (values[i] === null) {
      if (from >= 0) out.push([from, i - 1]);
      from = -1;
      continue;
    }
    if (from >= 0) {
      // A restart in (times[i-1], times[i]] begins a counter anew: this point does not continue the line before it.
      while (r < rs.length && rs[r]! <= times[i - 1]!) r++;
      if (r < rs.length && rs[r]! <= times[i]!) {
        out.push([from, i - 1]);
        from = i;
      }
    }
    if (from < 0) from = i;
  }
  if (from >= 0) out.push([from, values.length - 1]);
  return out;
}

// ---- scales, units, words ----------------------------------------------------------------------------------------------------

const NICE = [1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10];
const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB"];

export interface Scale {
  max: number;
  ticks: number[];
  /** one unit for all the tick labels of the axis (bytes only) */
  unit?: number;
}

/** A top for the axis that is a round number, and ticks at 0, half and the top. */
export function scaleFor(kind: Kind, top: number): Scale {
  const t = Number.isFinite(top) && top > 0 ? top : 0;
  if (kind === "cpu") {
    const max = nice(t || 1);
    return { max, ticks: [0, max / 2, max] };
  }
  const u = t <= 0 ? 1 : Math.min(BYTE_UNITS.length - 1, Math.max(0, Math.floor(Math.log(t) / Math.log(1024))));
  const max = nice(t / 1024 ** u || 1) * 1024 ** u;
  return { max, ticks: [0, max / 2, max], unit: u };
}

function nice(x: number): number {
  const e = Math.pow(10, Math.floor(Math.log10(x)));
  const f = x / e;
  const n = NICE.find((v) => v >= f - 1e-9) ?? 10;
  return n * e;
}

/** Tick labels: "0", "256 MiB", "512 MiB". */
export function tickLabel(kind: Kind, v: number, scale: Scale): string {
  if (v === 0) return "0";
  if (kind === "cpu") return trim(v);
  const u = scale.unit ?? 0;
  return `${trim(v / 1024 ** u)} ${BYTE_UNITS[u]}${kind === "rate" ? "/s" : ""}`;
}

const trim = (v: number) => (Math.abs(v) >= 100 ? v.toFixed(0) : Number(v.toPrecision(3)).toString());

/** A value in the words of its kind: "0.52", "312 MiB", "1.2 MiB/s". Processors are not suffixed: the title says what they are. */
export function valueText(kind: Kind, v: number): string {
  if (kind === "cpu") return v >= 10 ? v.toFixed(1) : v.toFixed(2);
  return `${bytes(Math.max(0, v))}${kind === "rate" ? "/s" : ""}`;
}

// Clock times follow the browser's language: 24 hours or 12, as the person's own clock does.
const hm = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
});
const hms = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});
const dayHm = new Intl.DateTimeFormat(undefined, {
  weekday: "short",
  hour: "2-digit",
  minute: "2-digit",
});
const day = new Intl.DateTimeFormat(undefined, { weekday: "short" });
export const timeHM = (t: number) => hm.format(new Date(t * 1000));
export const timeHMS = (t: number) => hms.format(new Date(t * 1000));
/** With the day of the week, for a window of a day: 14:03 alone would be two moments. */
export const timeDay = (t: number) => day.format(new Date(t * 1000));
export const timeDayHM = (t: number) => dayHm.format(new Date(t * 1000));

/** The times at which the axis has a tick: round local times, about every 10 minutes for an hour, every 4 hours for a day. */
export function timeTicks(t0: number, t1: number, range: Range): number[] {
  const every = range === "24h" ? 4 * 3600 : 10 * 60;
  const offset = -new Date(t0 * 1000).getTimezoneOffset() * 60;
  const out: number[] = [];
  for (let t = Math.ceil((t0 + offset) / every) * every - offset; t <= t1; t += every) out.push(t);
  return out;
}

export function operationName(o: MetricOperation): string {
  const a = label(o.action);
  const name = a.charAt(0).toUpperCase() + a.slice(1);
  const status = o.status === "running" ? "running" : o.status === "succeeded" ? "finished" : o.status;
  return `${name}, ${status}`;
}

/** Nearest index of `times` to `t`; -1 when there is none. */
export function nearest(times: number[], t: number): number {
  if (times.length === 0) return -1;
  let lo = 0;
  let hi = times.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (times[mid]! < t) lo = mid + 1;
    else hi = mid;
  }
  return lo > 0 && Math.abs(times[lo - 1]! - t) <= Math.abs(times[lo]! - t) ? lo - 1 : lo;
}

export interface Summary {
  /** "Now 0.52, highest 0.91 at 14:12." or what there is instead */
  text: string;
  now?: number;
  highest?: { v: number; t: number };
}

/**
 * The summary of a chart: what it shows now, and its highest value with the time. "Now" is the last figure only when it is
 * recent (within three steps of the end of the window): a machine that stopped has none, and the page says so.
 */
export function summarize(m: UsageModel, d: ChartData, range: Range): Summary {
  if (d.lines.length === 0) return { text: d.empty ?? "" };
  const fmt = (v: number) => valueText(d.def.kind, v);
  const at = range === "24h" ? timeDayHM : timeHM;
  const parts: string[] = [];
  let anyNow = false;
  let best: { v: number; t: number } | undefined;
  let nowOf: number | undefined;
  for (const l of d.lines) {
    const vs = l.max ?? l.values;
    let top: { v: number; t: number } | undefined;
    vs.forEach((v, i) => {
      if (v !== null && (!top || v > top.v)) top = { v, t: m.times[i]! };
    });
    const li = lastHas(l.values);
    const fresh = li >= 0 && m.end - m.times[li]! <= 3 * m.step + m.sampling.interval_seconds;
    const now = fresh ? l.values[li]! : undefined;
    if (now !== undefined) anyNow = true;
    if (d.lines.length === 1 || nowOf === undefined) nowOf = now ?? nowOf;
    if (top && (!best || top.v > best.v)) best = top;
    const who = d.lines.length > 1 ? `${l.def.label.toLowerCase()} ` : "";
    parts.push(
      `${now !== undefined ? `${who}${fmt(now)}` : `${who}no figure now`}${top ? `, highest ${fmt(top.v)} at ${at(top.t)}` : ""}`,
    );
  }
  const word = d.def.limit?.label ?? "limit";
  const pct = d.def.level && nowOf !== undefined ? percentOf(nowOf, d.limit) : undefined;
  const lim =
    d.limit !== undefined
      ? ` ${word.charAt(0).toUpperCase()}${word.slice(1)} ${fmt(d.limit)}${pct ? `, ${pct} full` : ""}.`
      : "";
  return {
    text: `${anyNow ? "Now " : ""}${parts.join("; ")}.${lim}`,
    ...(nowOf !== undefined ? { now: nowOf } : {}),
    ...(best ? { highest: best } : {}),
  };
}

/** The scale's top for a chart: the highest value it draws, and the limit when it is not too far above it to read the lines. */
export function topOf(d: ChartData): number {
  let top = 0;
  for (const l of d.lines) for (const v of l.max ?? l.values) if (v !== null && v > top) top = v;
  // A level is read against its total, however small the line is beside it: the axis ends at the total.
  if (d.def.level && d.limit !== undefined) return Math.max(top, d.limit);
  if (d.limit !== undefined && d.limit <= Math.max(top * 4, 0)) top = Math.max(top, d.limit);
  return top;
}

/**
 * The scale of a chart. A level with a known total ends exactly at it (a "nice" top would put the total below the edge, and
 * a disk of 63 GiB would end at 80); the others have a round top.
 */
export function chartScale(d: ChartData): Scale {
  const top = topOf(d);
  if (!d.def.level || d.limit === undefined) return scaleFor(d.def.kind, top);
  const u = Math.min(BYTE_UNITS.length - 1, Math.max(0, Math.floor(Math.log(top) / Math.log(1024))));
  return { max: top, ticks: [0, top / 2, top], unit: u };
}

/** The limit is drawn at the top edge, as a note, when the lines are too small beside it to be read. */
export const limitOutOfScale = (d: ChartData) => d.limit !== undefined && d.limit > topOf(d);

const ROW = 40;
/**
 * A height for each of the plots (four, or five with the disk's space) that lets them and the rest of the page's top fit a
 * window of this height: a chart's heading and gaps take `ROW` of the 470 that the page's top and the four of them take.
 */
export function plotHeight(viewportH: number, charts = 4): number {
  return Math.max(56, Math.min(104, Math.floor((viewportH - 470 - (charts - 4) * ROW) / charts)));
}

// ---- the latest figures, for the list of machines -----------------------------------------------------------------------------

export interface Latest {
  cpu?: number;
  mem?: number;
}
export function latestOf(m: MachineLatest | undefined): Latest {
  const out: Latest = {};
  for (const v of m?.values ?? []) {
    if (!Number.isFinite(v.value)) continue;
    if (v.name === N.cpu) out.cpu = v.value;
    if (v.name === N.mem) out.mem = v.value;
  }
  return out;
}

// ---- the small chart of a list ------------------------------------------------------------------------------------------------

/** What the small chart of a machine covers, and the seconds between its points. */
export const TREND_SECONDS = 1800;
export const TREND_STEP = 30;

export interface SparkChart {
  id: "cpu" | "memory" | "network" | "disk";
  /** the word on the box: "CPU", "Memory", "Network", "Disk" (the order of the big charts) */
  label: string;
  /** the figure now, in words ("0.52", "276 MiB", "1.2 MiB/s"); empty when there is none */
  value: string;
  /** One path for each line (the colours of the big chart: slot 1, then slot 2), `d` for an SVG of `w` by `h`. */
  paths: string[];
  /** the words of the tooltip: the lowest and highest value of the window */
  title: string;
}

const last = (v: Num[] | undefined, recent: number): number | undefined => {
  for (let i = (v?.length ?? 0) - 1; i >= Math.max(0, (v?.length ?? 0) - recent); i--)
    if (v![i] !== null && v![i] !== undefined && Number.isFinite(v![i])) return v![i]!;
  return undefined;
};

/** The figures now: the last value of the last three steps (a sample is missed now and then), none if there is none. */
export function trendLatest(m: MachineTrend | undefined): Latest {
  const out: Latest = {};
  const cpu = last(m?.cpu, 3);
  const mem = last(m?.memory, 3);
  if (cpu !== undefined) out.cpu = cpu;
  if (mem !== undefined) out.mem = mem;
  return out;
}

const range = (v: Num[]) => {
  const xs = v.filter((x): x is number => x !== null && Number.isFinite(x));
  return xs.length ? { lo: Math.min(...xs), hi: Math.max(...xs) } : undefined;
};

/**
 * The four small charts of a machine, each on the scale of its big chart (a round top: `scaleFor`, of the highest point of
 * all its lines), over the window that ends at `end`. Disk and network have two lines, as the big ones do (read and written,
 * received and sent: the colours of slot 1 and 2); their figure now is the two added up. A gap breaks a line; there is no axis.
 */
export function sparksOf(m: MachineTrend, end: number, w: number, h: number, seconds = TREND_SECONDS): SparkChart[] {
  const t0 = end - seconds;
  const defs: {
    id: SparkChart["id"];
    label: string;
    kind: Kind;
    series: (Num[] | undefined)[];
  }[] = [
    { id: "cpu", label: "CPU", kind: "cpu", series: [m.cpu] },
    { id: "memory", label: "Memory", kind: "bytes", series: [m.memory] },
    {
      id: "network",
      label: "Network",
      kind: "rate",
      series: [m.network_receive, m.network_transmit],
    },
    {
      id: "disk",
      label: "Disk",
      kind: "rate",
      series: [m.disk_read, m.disk_write],
    },
  ];
  return defs.map((d) => {
    const series = d.series.map((v) => v ?? []);
    const top = Math.max(0, ...series.flatMap((v) => v.map((x) => x ?? 0)));
    const max = scaleFor(d.kind, top).max;
    const x = (t: number) => (((t - t0) / seconds) * w).toFixed(1);
    const y = (n: number) => (1 + (1 - Math.min(n, max) / max) * (h - 2)).toFixed(1);
    const paths = series.map((v) => {
      let path = "";
      for (const [a, b] of runs(m.times, v, [])) {
        for (let i = a; i <= b; i++) path += `${i === a ? "M" : "L"}${x(m.times[i]!)} ${y(v[i]!)}`;
        // a single point is a dot, not nothing
        if (a === b) path += `l0.1 0`;
      }
      return path;
    });
    const r = range(series.flat());
    const now = series.map((v) => last(v, 3)).filter((v): v is number => v !== undefined);
    const sum = now.length ? now.reduce((a, b) => a + b, 0) : undefined;
    return {
      id: d.id,
      label: d.label,
      value: sum === undefined ? "" : valueText(d.kind, sum),
      paths,
      title: r
        ? `${d.label}, last ${Math.round(seconds / 60)} minutes: ${valueText(d.kind, r.lo)} to ${valueText(d.kind, r.hi)}`
        : `${d.label}: no figures in the last half hour`,
    };
  });
}

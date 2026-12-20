// A machine's logs, as the page shows them: the daemon's records put into words, and the filters in the address bar.
//
// Everything that comes from the machine is hostile text: it is never read as markup (the page makes text nodes of it), its
// control characters and bidirectional overrides are made visible here (`pieces`), and nothing in it is made into a link.

import type { LogDropped, LogRecord, LogSeverity, LogStatus } from "../api/types";

// ---- text from the machine ------------------------------------------------------------------------------------------

/** A stretch of a message: text as it is, or a mark for a character that must not act (a control character, an override). */
export interface Piece {
  text: string;
  /** a mark that stands for a character, not text of the message */
  mark?: boolean;
  /** what the character is, for a title */
  title?: string;
}

const C0 = [
  "NUL",
  "SOH",
  "STX",
  "ETX",
  "EOT",
  "ENQ",
  "ACK",
  "BEL",
  "BS",
  "HT",
  "LF",
  "VT",
  "FF",
  "CR",
  "SO",
  "SI",
  "DLE",
  "DC1",
  "DC2",
  "DC3",
  "DC4",
  "NAK",
  "SYN",
  "ETB",
  "CAN",
  "EM",
  "SUB",
  "ESC",
  "FS",
  "GS",
  "RS",
  "US",
];
const INVISIBLE: Record<number, string> = {
  0x00ad: "soft hyphen",
  0x061c: "ALM",
  0x180e: "Mongolian vowel separator",
  0x200b: "ZWSP",
  0x200c: "ZWNJ",
  0x200d: "ZWJ",
  0x200e: "LRM",
  0x200f: "RLM",
  0x2028: "line separator",
  0x2029: "paragraph separator",
  0x202a: "LRE",
  0x202b: "RLE",
  0x202c: "PDF",
  0x202d: "LRO",
  0x202e: "RLO",
  0x2060: "word joiner",
  0x2061: "function application",
  0x2062: "invisible times",
  0x2063: "invisible separator",
  0x2064: "invisible plus",
  0x2066: "LRI",
  0x2067: "RLI",
  0x2068: "FSI",
  0x2069: "PDI",
  0xfeff: "BOM",
  0xfff9: "annotation anchor",
  0xfffa: "annotation separator",
  0xfffb: "annotation terminator",
};

/** What a character that must not act is called, or undefined when it is ordinary text. */
export function controlName(code: number): string | undefined {
  if (code < 0x20) return C0[code];
  if (code === 0x7f) return "DEL";
  if (code >= 0x80 && code <= 0x9f) return `U+${code.toString(16).toUpperCase().padStart(4, "0")}`;
  return INVISIBLE[code];
}

/** How many characters of a message are marks. */
export function countControls(s: string): number {
  let n = 0;
  for (let i = 0; i < s.length; i++) if (controlName(s.charCodeAt(i)) !== undefined) n++;
  return n;
}

/**
 * A message as stretches of text and marks. `newline`: `"mark"` makes a line feed a mark (a row of the list is one line) and
 * `"keep"` leaves it (the details show the lines), as it does a tab. At most `max` characters are looked at.
 */
export function pieces(s: string, o: { newline: "mark" | "keep"; max?: number } = { newline: "mark" }): Piece[] {
  const max = o.max ?? s.length;
  const text = s.length > max ? s.slice(0, max) : s;
  const out: Piece[] = [];
  let start = 0;
  const flush = (end: number) => {
    if (end > start) out.push({ text: text.slice(start, end) });
  };
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c >= 0x20 && c < 0x7f) continue;
    if (c >= 0xd800 && c <= 0xdfff) continue; // a surrogate: part of a character, shown as it is
    if (o.newline === "keep" && (c === 10 || c === 9)) continue;
    const name = controlName(c);
    if (name === undefined) continue;
    flush(i);
    start = i + 1;
    if (c === 10 && o.newline === "mark") out.push({ text: "↵", mark: true, title: "line break" });
    else if (c === 9) out.push({ text: "⇥", mark: true, title: "tab" });
    else
      out.push({
        text: `‹${name}›`,
        mark: true,
        title: `${name} (U+${c.toString(16).toUpperCase().padStart(4, "0")}) is not shown, only marked`,
      });
  }
  flush(text.length);
  return out;
}

/** The text of the pieces, as it would be read: what a copy of a row's message is. */
export const pieceText = (ps: Piece[]) => ps.map((p) => p.text).join("");

// ---- records in words -----------------------------------------------------------------------------------------------

export const SEVERITIES: LogSeverity[] = ["emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"];
export const SEVERITY_SHORT: Record<string, string> = {
  emerg: "emerg",
  alert: "alert",
  crit: "crit",
  err: "err",
  warning: "warn",
  notice: "notice",
  info: "info",
  debug: "debug",
};
/** The levels a person can ask for: this one and the more severe. */
export const SEVERITY_CHOICES: { value: LogSeverity | ""; label: string }[] = [
  { value: "", label: "Every severity" },
  { value: "debug", label: "Debug and above (all)" },
  { value: "info", label: "Info and above" },
  { value: "notice", label: "Notice and above" },
  { value: "warning", label: "Warning and above" },
  { value: "err", label: "Error and above" },
  { value: "crit", label: "Critical and above" },
];

const n = (x: number, one: string, many: string) => `${x.toLocaleString("en-US")} ${x === 1 ? one : many}`;

const lines = (x: number) => n(x, "line", "lines");
const was = (x: number) => (x === 1 ? "was" : "were");
const had = (x: number) => (x === 1 ? "had" : "had");

/** What the limits did to lines, in words a person uses: the ones that cost lines first. */
export function droppedWords(d: LogDropped | undefined): string[] {
  if (!d) return [];
  const out: string[] = [];
  if (d.rate) out.push(`${lines(d.rate)} came too fast and ${was(d.rate)} not kept`);
  if (d.store) out.push(`${lines(d.store)} did not fit in the store and ${was(d.store)} not kept`);
  if (d.oversize) out.push(`${n(d.oversize, "very large line", "very large lines")} ${was(d.oversize)} cut to 16 KiB`);
  if (d.truncated) out.push(`${n(d.truncated, "long line", "long lines")} ${was(d.truncated)} cut at 64 KiB`);
  if (d.fields) out.push(`${lines(d.fields)} ${had(d.fields)} some fields left out`);
  if (d.control) out.push(`${lines(d.control)} ${had(d.control)} control characters, shown as marks`);
  if (d.binary) out.push(`${lines(d.binary)} ${had(d.binary)} bytes that are not text`);
  return out;
}

/** Only what cost lines: for the line that says how it goes. */
export const lostWords = (d: LogDropped | undefined): string[] =>
  droppedWords(d && { ...(d.rate ? { rate: d.rate } : {}), ...(d.store ? { store: d.store } : {}) });

const clock = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});
const clockDay = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});
const clockFull = new Intl.DateTimeFormat("en-GB", {
  year: "numeric",
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

const ms = (t: number) => String(t % 1000).padStart(3, "0");
/** `12:03:41.250`, in the person's time zone. */
export function timeOf(iso: string): string {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? "?" : `${clock.format(t)}.${ms(t)}`;
}
/** `17 Dec, 12:03`: for a stretch that is more than a day. */
export function dayTimeOf(iso: string): string {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? "?" : clockDay.format(t);
}
/** `17 Dec 2026, 12:03:41.250` */
export function fullTimeOf(iso: string): string {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? "?" : `${clockFull.format(t)}.${ms(t)}`;
}

/** What a row that is not a line of the journal says. */
export function marginWords(r: LogRecord): string {
  switch (r.kind) {
    case "gap": {
      const g = r.gap;
      const lost = (g as { entries?: number } | undefined)?.entries;
      const span = g?.from && g?.to ? ` from ${fullTimeOf(g.from)} to ${fullTimeOf(g.to)}` : "";
      const why = g?.reason ? `: ${g.reason.replace(/[.\s]+$/, "")}` : "";
      return `The machine's journal no longer had ${lost ? `${n(lost, "line", "lines")}` : "the lines"}${span}${why}. They are missing here.`;
    }
    case "dropped": {
      const w = droppedWords(r.dropped);
      return w.length
        ? `${w.map((x, i) => (i === 0 ? x[0]!.toUpperCase() + x.slice(1) : x)).join("; ")}.`
        : "Some lines were left out here.";
    }
    case "restored":
      return "The machine was restored to an earlier state. The lines after this row are from another history: some of the lines before it never happened there.";
    case "started":
      return "Following began here. What the machine wrote before this, or while logs were off, is not in the log.";
    default:
      return "";
  }
}

/** A row of the list that is a fact about the log and not a line of it. */
export const isMargin = (r: LogRecord) => r.kind !== "entry";

/** What a line is called to a screen reader: when, how bad, where from, what. */
export function rowName(r: LogRecord, message: string): string {
  if (isMargin(r)) return marginWords(r);
  return `${timeOf(r.received_at)}, ${r.severity ?? "no severity"}, ${r.unit || r.identifier || "no unit"}: ${message}`;
}

// ---- states in words ------------------------------------------------------------------------------------------------

export function behindWords(seconds: number | undefined): string {
  if (!seconds || seconds < 1) return "a moment";
  if (seconds < 90) return `${seconds} seconds`;
  if (seconds < 5400) return `${Math.round(seconds / 60)} minutes`;
  if (seconds < 172800) return `${Math.round(seconds / 3600)} hours`;
  return `${Math.round(seconds / 86400)} days`;
}

export function sourceWords(s: LogStatus): string {
  switch (s.source) {
    case "person":
      return "Set by a person, in this page or with the command line.";
    case "project":
      return "Set by the project: `logs` in the machine's provider block of the Vagrantfile.";
    default:
      return "Not set by anyone: logs are off unless somebody turns them on.";
  }
}

// ---- the view in the address bar --------------------------------------------------------------------------------------

export type LogRange = "" | "1h" | "24h" | "7d" | "custom";
export interface LogFilters {
  q: string;
  severity: LogSeverity | "";
  unit: string;
  range: LogRange;
  /** only with range=custom: a date and time, as the address has them */
  since: string;
  until: string;
  boot: string;
  /** only the lines an application wrote inside this trace (32 hexadecimal digits) */
  trace: string;
  /** where the lines came from: the machine's journal, or applications over OpenTelemetry; empty for both */
  source: "" | "journal" | "otlp";
}
export const NO_FILTERS: LogFilters = {
  q: "",
  severity: "",
  unit: "",
  range: "",
  since: "",
  until: "",
  boot: "",
  trace: "",
  source: "",
};

export const RANGE_CHOICES: { value: LogRange; label: string; seconds?: number }[] = [
  { value: "", label: "Everything kept" },
  { value: "1h", label: "Last hour", seconds: 3600 },
  { value: "24h", label: "Last 24 hours", seconds: 86400 },
  { value: "7d", label: "Last 7 days", seconds: 7 * 86400 },
  { value: "custom", label: "From … to …" },
];

const one = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v) ?? "";
const isTime = (s: string) => s !== "" && !Number.isNaN(Date.parse(s));

/** The filters an address holds. What is not understood is left out (an address can say anything). */
export function filtersFrom(sp: Record<string, string | string[] | undefined>): LogFilters {
  const f: LogFilters = { ...NO_FILTERS };
  f.q = one(sp.q).slice(0, 256);
  const sev = one(sp.severity);
  if (SEVERITIES.includes(sev as LogSeverity)) f.severity = sev as LogSeverity;
  f.unit = one(sp.unit).slice(0, 256);
  const r = one(sp.range);
  if (RANGE_CHOICES.some((c) => c.value === r)) f.range = r as LogRange;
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
  const boot = one(sp.boot);
  if (/^[0-9a-fA-F]{1,64}$/.test(boot)) f.boot = boot.toLowerCase();
  const trace = one(sp.trace);
  if (/^[0-9a-fA-F]{32}$/.test(trace)) f.trace = trace.toLowerCase();
  const source = one(sp.source);
  if (source === "journal" || source === "otlp") f.source = source;
  // a trace is only in what applications sent
  if (f.trace && f.source === "journal") f.source = "";
  return f;
}

/** The query part of an address for these filters: only what is set, so that a view is as short to share as it can be. */
export function filtersToParams(f: LogFilters): Record<string, string | undefined> {
  return {
    q: f.q || undefined,
    severity: f.severity || undefined,
    unit: f.unit || undefined,
    range: f.range && f.range !== "custom" ? f.range : undefined,
    since: f.range === "custom" && f.since ? f.since : undefined,
    until: f.range === "custom" && f.until ? f.until : undefined,
    boot: f.boot || undefined,
    trace: f.trace || undefined,
    source: f.source || undefined,
  };
}

export const hasFilters = (f: LogFilters) => JSON.stringify(f) !== JSON.stringify(NO_FILTERS);
/** How many of the filters behind the Filters button are set (the text is in the bar, not behind it). */
export const activeFilters = (f: LogFilters) =>
  [f.severity, f.unit, f.range, f.boot, f.trace, f.source].filter(Boolean).length;

/** What the daemon is asked for these filters; `now` is in ms. */
export function filtersToQuery(f: LogFilters, now: number): Record<string, string | undefined> {
  const secs = RANGE_CHOICES.find((c) => c.value === f.range)?.seconds;
  return {
    q: f.q || undefined,
    severity: f.severity || undefined,
    unit: f.unit || undefined,
    boot: f.boot || undefined,
    trace: f.trace || undefined,
    source: f.source || undefined,
    since: secs ? new Date(now - secs * 1000).toISOString() : f.since ? new Date(f.since).toISOString() : undefined,
    until: f.range === "custom" && f.until ? new Date(f.until).toISOString() : undefined,
  };
}

/** The view reaches the present, so that lines can go on arriving into it. */
export const reachesNow = (f: LogFilters) => !(f.range === "custom" && f.until !== "");

/** Whether a line that arrived live belongs to the view: the daemon's follow filters q, severity, unit and boot; the time is the view's. */
export function fitsView(r: LogRecord, f: LogFilters): boolean {
  if (f.range === "custom" && f.since && Date.parse(r.received_at) < Date.parse(f.since)) return false;
  // the daemon's follow does not filter by trace or source
  if (f.trace && r.trace_id !== f.trace) return false;
  if (f.source && (r.source ?? "journal") !== f.source) return false;
  return true;
}

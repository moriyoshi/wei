import { describe, expect, it } from "vitest";
import type { AppMetricRange, Span, TelemetryEbpf } from "../src/api/types";
import { HM } from "./clock";
import {
  chartOf,
  commonLabels,
  durationText,
  durationTicks,
  ebpfCantTurnOn,
  ebpfModeWords,
  ebpfOriginWords,
  ebpfStateWords,
  isTraceId,
  labelsFromAddress,
  layoutTrace,
  niceTicks,
  probablyCut,
  runsOf,
  splitAttrs,
  telemetryDroppedWords,
  timeAxis,
  traceFiltersFrom,
  traceFiltersToParams,
  traceFiltersToQuery,
  valueText,
} from "../src/lib/telemetry";
import { filtersFrom, filtersToParams, filtersToQuery, fitsView, NO_FILTERS } from "../src/lib/logs";

const T = Date.parse("2026-12-19T12:00:00Z");
const span = (id: string, parent: string | undefined, startMs: number, durMs: number, o: Partial<Span> = {}): Span => ({
  trace_id: "a".repeat(32),
  span_id: id.padEnd(16, "0"),
  ...(parent ? { parent_span_id: parent.padEnd(16, "0") } : {}),
  name: id,
  start: new Date(T + startMs).toISOString(),
  duration_ns: durMs * 1e6,
  ...o,
});

describe("durations", () => {
  it("are written with three figures and the unit that fits", () => {
    expect(durationText(850)).toBe("850 ns");
    expect(durationText(12_300)).toBe("12.3 µs");
    expect(durationText(1_234_000)).toBe("1.23 ms");
    expect(durationText(250e6)).toBe("250 ms");
    expect(durationText(1.2e9)).toBe("1.20 s");
    expect(durationText(123e9)).toBe("2 min 03 s");
    expect(durationText(3900e9)).toBe("1 h 05 min");
    expect(durationText(-1)).toBe("?");
  });
  it("have round marks on an axis", () => {
    expect(durationTicks(1e9)).toEqual([0, 2e8, 4e8, 6e8, 8e8, 1e9]);
    expect(durationTicks(0)).toEqual([0]);
  });
});

describe("the waterfall's tree", () => {
  it("is in the order of a walk down the tree, children by start", () => {
    const wf = layoutTrace([
      span("c2", "r", 30, 5),
      span("r", undefined, 0, 100),
      span("c1", "r", 10, 5),
      span("g", "c1", 11, 1),
    ]);
    expect(wf.rows.map((r) => [r.span.name, r.depth])).toEqual([
      ["r", 0],
      ["c1", 1],
      ["g", 2],
      ["c2", 1],
    ]);
    expect(wf.rows[0]!.below).toBe(3);
    expect(wf.rows[1]!.below).toBe(1);
    expect(wf.total).toBe(100e6);
    expect(wf.rows[3]!.offset).toBe(30e6);
  });
  it("makes a root of a span whose parent is not in the trace, and says so", () => {
    const wf = layoutTrace([span("r", undefined, 0, 10), span("lost", "gone", 5, 3)]);
    expect(wf.rows.map((r) => [r.span.name, r.depth, r.orphan])).toEqual([
      ["r", 0, false],
      ["lost", 0, true],
    ]);
  });
  it("is not led in circles by parents that name each other, nor by a span that is its own parent", () => {
    const wf = layoutTrace([span("a", "b", 0, 1), span("b", "a", 1, 1), span("s", "s", 2, 1)]);
    expect(wf.rows).toHaveLength(3);
    expect(wf.cyclic).toBe(true);
    expect(new Set(wf.rows.map((r) => r.span.span_id)).size).toBe(3);
  });
  it("counts a span with the same id once", () => {
    expect(layoutTrace([span("a", undefined, 0, 1), span("a", undefined, 0, 1)]).rows).toHaveLength(1);
  });
  it("marks an error by the status and by nothing else", () => {
    const wf = layoutTrace([
      span("r", undefined, 0, 9, { status_code: "ERROR", name: "OK" }),
      span("k", "r", 1, 1, { status_code: "OK", name: "ERROR" }),
    ]);
    expect(wf.rows.map((r) => r.error)).toEqual([true, false]);
  });
});

describe("the trace filters in the address", () => {
  it("round-trip, and leave out what is not understood", () => {
    const f = traceFiltersFrom({ service: "shop", name: "GET", errors: "1", min: "250", range: "24h", bogus: "x" });
    expect(f).toEqual({ service: "shop", name: "GET", errors: true, min: "250", range: "24h", since: "", until: "" });
    expect(traceFiltersToParams(f)).toEqual({
      service: "shop",
      name: "GET",
      errors: "1",
      min: "250",
      range: "24h",
      since: undefined,
      until: undefined,
    });
    expect(traceFiltersFrom({ min: "-5", range: "yesterday", errors: "yes" })).toMatchObject({
      min: "",
      range: "",
      errors: false,
    });
  });
  it("make a custom time of since and until, and ask for them as dates", () => {
    const f = traceFiltersFrom({ since: "2026-12-19T10:00:00Z", until: "not a date" });
    expect(f.range).toBe("custom");
    expect(traceFiltersToQuery(f, T)).toMatchObject({ since: "2026-12-19T10:00:00.000Z", until: undefined });
  });
  it("ask for a time ago from now, a minimum in milliseconds and errors only when set", () => {
    const q = traceFiltersToQuery(traceFiltersFrom({ range: "1h", min: "40", errors: "1" }), T);
    expect(q).toMatchObject({ since: new Date(T - 3600_000).toISOString(), min_duration_ms: 40, errors: true });
    expect(traceFiltersToQuery(traceFiltersFrom({}), T).errors).toBeUndefined();
  });
  it("knows a trace id", () => {
    expect(isTraceId("0123456789abcdef0123456789ABCDEF")).toBe(true);
    expect(isTraceId("0123")).toBe(false);
    expect(isTraceId("zz".repeat(16))).toBe(false);
  });
});

describe("text that was probably cut at the daemon's limit", () => {
  it("is a text at the limit in bytes, not in characters", () => {
    expect(probablyCut("v".repeat(1024), 1024)).toBe(true);
    expect(probablyCut("v".repeat(1000), 1024)).toBe(false);
    expect(probablyCut("日".repeat(341), 1024)).toBe(true); // 1023 bytes: the next character did not fit
    expect(probablyCut("日".repeat(100), 1024)).toBe(false);
  });
});

describe("attributes", () => {
  it("keep the daemon's apart from the application's", () => {
    const { app, daemon } = splitAttrs({ b: "1", "wei.machine": "web", a: "2" });
    expect(app).toEqual([
      ["a", "2"],
      ["b", "1"],
    ]);
    expect(daemon).toEqual([["wei.machine", "web"]]);
  });
});

describe("figures with their units", () => {
  it("are written as a duration, in binary steps, or as the application's own unit", () => {
    expect(valueText(0.25, "s")).toBe("250 ms");
    expect(valueText(1536, "By")).toBe("1.5 KiB");
    expect(valueText(180e6, "By")).toBe("172 MiB");
    expect(valueText(0.4, "1")).toBe("0.4");
    expect(valueText(42, "{request}")).toBe("42 {request}");
    expect(valueText(NaN, "s")).toBe("no figure");
  });
  it("have round marks on an axis", () => {
    expect(niceTicks(0, 100)).toEqual([0, 25, 50, 75, 100]);
    expect(niceTicks(0, 1)).toEqual([0, 0.25, 0.5, 0.75, 1]);
    expect(niceTicks(5, 5).length).toBeGreaterThan(0);
  });
  it("have round times on the time axis", () => {
    const a = timeAxis(Date.parse("2026-12-19T10:03:00"), Date.parse("2026-12-19T11:03:00"));
    expect(a.length).toBeGreaterThanOrEqual(4);
    expect(a.every((x) => new RegExp(`^${HM}$`).test(x.label))).toBe(true);
    expect(a.every((x) => x.at % 60000 === 0)).toBe(true);
  });
});

const range = (series: AppMetricRange["series"], o: Partial<AppMetricRange> = {}): AppMetricRange => ({
  name: "m",
  kind: "gauge",
  unit: "1",
  start: new Date(T).toISOString(),
  end: new Date(T + 600_000).toISOString(),
  step_ms: 60_000,
  series,
  ...o,
});
const pt = (min: number, value: number) => ({ time: new Date(T + min * 60_000).toISOString(), value });

describe("a metric chart", () => {
  it("is drawn in runs: a stretch with no points is a gap, not a line", () => {
    const runs = runsOf([pt(0, 1), pt(1, 2), pt(5, 3), pt(6, 4), pt(9, 5)], 60_000);
    expect(runs.map((r) => r.length)).toEqual([2, 2, 1]);
    expect(runsOf([], 60_000)).toEqual([]);
  });
  it("starts at zero for a figure that is near it and not for one that is far", () => {
    expect(chartOf(range([{ points: [pt(0, 2), pt(1, 8)] }])).lo).toBe(0);
    expect(chartOf(range([{ points: [pt(0, 1000), pt(1, 1010)] }])).lo).toBe(1000);
    expect(chartOf(range([])).hi).toBeGreaterThan(chartOf(range([])).lo);
  });
  it("names a series by the labels that tell it apart, and says the others once", () => {
    const r = range([
      { labels: { "service.name": "shop", route: "/a" }, points: [] },
      { labels: { "service.name": "shop", route: "/b" }, points: [] },
    ]);
    expect(commonLabels(r)).toEqual({ "service.name": "shop" });
    expect(chartOf(r).lines.map((l) => l.name)).toEqual(["route=/a", "route=/b"]);
  });
});

describe("what the limits left out", () => {
  it("is in words, the ones that cost data first, and nothing when nothing was", () => {
    expect(telemetryDroppedWords(undefined)).toEqual([]);
    expect(telemetryDroppedWords({})).toEqual([]);
    const w = telemetryDroppedWords({ attributes: 3, rate: 1, skewed: 2 });
    expect(w[0]).toMatch(/1 request came too fast and was refused/);
    expect(w.at(-1)).toMatch(/2 items had a time far/);
  });
});

describe("the labels in the address", () => {
  it("are a list of key=value that anything else is not", () => {
    expect(labelsFromAddress('["a=b","c=d"]')).toEqual(["a=b", "c=d"]);
    expect(labelsFromAddress('["nokey", "=x", 5, "ok=1"]')).toEqual(["ok=1"]);
    expect(labelsFromAddress("garbage")).toEqual([]);
    expect(labelsFromAddress(undefined)).toEqual([]);
  });
});

describe("logs of a trace", () => {
  it("are asked for with trace and source, and a trace is only of what applications sent", () => {
    const f = filtersFrom({ trace: "0123456789ABCDEF0123456789abcdef", source: "journal" });
    expect(f.trace).toBe("0123456789abcdef0123456789abcdef");
    expect(f.source).toBe("");
    expect(filtersToQuery(f, T).trace).toBe(f.trace);
    expect(filtersToParams(f).trace).toBe(f.trace);
    expect(filtersFrom({ trace: "nope", source: "otlp" })).toMatchObject({ trace: "", source: "otlp" });
    expect(filtersToQuery(NO_FILTERS, T).trace).toBeUndefined();
  });
  it("keep, as they arrive, the lines of the trace and the source only", () => {
    const f = { ...NO_FILTERS, trace: "a".repeat(32) };
    const rec = (o: object) =>
      ({ id: "1", kind: "entry", time: "", received_at: new Date(T).toISOString(), ...o }) as never;
    expect(fitsView(rec({ trace_id: "a".repeat(32), source: "otlp" }), f)).toBe(true);
    expect(fitsView(rec({ trace_id: "b".repeat(32) }), f)).toBe(false);
    expect(fitsView(rec({}), f)).toBe(false);
    expect(fitsView(rec({}), { ...NO_FILTERS, source: "journal" })).toBe(true);
    expect(fitsView(rec({ source: "otlp" }), { ...NO_FILTERS, source: "journal" })).toBe(false);
  });
});

describe("eBPF tracing in words", () => {
  const e = (o: Partial<TelemetryEbpf> = {}): TelemetryEbpf => ({
    enabled: false,
    source: "default",
    state: "off",
    ...o,
  });
  it("says each state in a few words and with a tone that is not the only sign", () => {
    expect(ebpfStateWords(e()).head).toBe("Not tracing.");
    expect(ebpfStateWords(e({ state: "tracing" }))).toEqual({ head: "Tracing.", tone: "ok" });
    expect(ebpfStateWords(e({ state: "starting" })).head).toBe("Starting.");
    expect(ebpfStateWords(e({ state: "waiting" })).head).toMatch(/^Waiting for the machine, or for telemetry/);
    expect(ebpfStateWords(e({ state: "unsupported" })).head).toMatch(/^Not supported/);
    expect(ebpfStateWords(e({ state: "failing" }))).toMatchObject({ head: "Failing.", tone: "bad" });
    expect(ebpfStateWords(e({ state: "no_destination" })).head).toMatch(/^No destination/);
  });
  it("says where it runs, and says nothing of a mode it does not know", () => {
    expect(ebpfModeWords("container")).toBe("On the host, inside this container.");
    expect(ebpfModeWords("vm")).toBe("Inside this machine, by its guest agent.");
    expect(ebpfModeWords(undefined)).toBeUndefined();
  });
  it("says whose choice it is", () => {
    expect(ebpfOriginWords(e({ source: "person" }))).toBe("Set by a person");
    expect(ebpfOriginWords(e({ source: "project" }))).toBe("Set by the project");
    expect(ebpfOriginWords(e())).toBe("Not set by anyone");
  });
  it("refuses to turn on while telemetry is off or the machine can't, and never refuses to turn off", () => {
    expect(ebpfCantTurnOn(true, e())).toBeUndefined();
    expect(ebpfCantTurnOn(false, e())).toMatch(/Turn telemetry on first/);
    expect(ebpfCantTurnOn(true, e({ state: "unsupported" }))).toMatch(/can't trace/);
    expect(ebpfCantTurnOn(false, e({ enabled: true, state: "waiting" }))).toBeUndefined();
    expect(ebpfCantTurnOn(true, e({ enabled: true, state: "unsupported" }))).toBeUndefined();
  });
});

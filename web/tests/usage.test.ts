import { describe, expect, it } from "vitest";
import type { MachineMetrics } from "../src/api/types";
import { HM } from "./clock";
import {
  CHARTS,
  chartData,
  emptyWhy,
  fromAPI,
  latestOf,
  limitOutOfScale,
  sparksOf,
  trendLatest,
  mergeUsage,
  nearest,
  percentOf,
  plotHeight,
  chartScale,
  shown,
  pollMs,
  runs,
  samplingWords,
  scaleFor,
  summarize,
  tickLabel,
  timeTicks,
  topOf,
  valueText,
  wanted,
  type Num,
} from "../src/lib/usage";

const T0 = 1_800_000_000; // a multiple of 60 and of 15
const iso = (s: number) => new Date(s * 1000).toISOString();
const MiB = 1048576;

function api(o: Partial<MachineMetrics> & { times: number[]; series?: MachineMetrics["series"] }): MachineMetrics {
  return {
    machine: "web",
    start: iso(o.times[0] ?? T0),
    end: iso(o.times.at(-1) ?? T0),
    step_seconds: 15,
    series: [],
    unavailable: [],
    operations: [],
    restarts: [],
    sampling: { state: "sampling", interval_seconds: 15 },
    ...o,
  } as MachineMetrics;
}
const cpu = (values: Num[], max?: Num[]) => ({
  name: "system.cpu.usage",
  unit: "{cpu}",
  values,
  ...(max ? { max } : {}),
});
const times = (n: number, step = 15, from = T0) => Array.from({ length: n }, (_, i) => from + i * step);

describe("fromAPI", () => {
  it("keeps a null as a gap, never a zero, and anything that is no number is a gap too", () => {
    const m = fromAPI(api({ times: times(4), series: [cpu([0, null, 1, "x" as unknown as number])] }));
    expect(m.cols[0]!.values).toEqual([0, null, 1, null]);
  });
  it("tells the two directions of a series apart", () => {
    const m = fromAPI(
      api({
        times: times(1),
        series: [
          { name: "system.network.io", unit: "By/s", attributes: { direction: "receive" }, values: [1] },
          { name: "system.network.io", unit: "By/s", attributes: { direction: "transmit" }, values: [2] },
        ],
      }),
    );
    expect(m.cols.map((c) => c.key)).toEqual(["system.network.io|receive", "system.network.io|transmit"]);
  });
  it("cleans the reason of a figure that is not there: it is a machine's side's text", () => {
    const m = fromAPI(
      api({ times: times(1), unavailable: [{ name: "system.disk.io", reason: "<b>x</b>\u202e\u0007  y" }] }),
    );
    expect(m.unavailable[0]!.reason).toBe("<b>x</b> y");
  });
});

describe("mergeUsage", () => {
  const first = fromAPI(api({ times: times(4), series: [cpu([1, 2, 3, 4])] }));
  it("replaces the points of the same time and adds the later ones", () => {
    const next = fromAPI(api({ times: times(3, 15, T0 + 45), series: [cpu([40, 50, 60])] }));
    const m = mergeUsage(first, next, 3600);
    expect(m.times).toEqual(times(6));
    expect(m.cols[0]!.values).toEqual([1, 2, 3, 40, 50, 60]);
  });
  it("says which window its figures are for, from the first answer on", () => {
    expect(mergeUsage(undefined, first, 3600).window).toBe(3600);
    expect(mergeUsage(first, fromAPI(api({ times: times(1, 15, T0 + 60), series: [cpu([1])] })), 3600).window).toBe(
      3600,
    );
  });
  it("drops what falls out of the window", () => {
    const next = fromAPI(api({ times: times(2, 15, T0 + 3600), series: [cpu([9, 9])] }));
    const m = mergeUsage(first, next, 3600);
    expect(m.times).toEqual([T0 + 15, T0 + 30, T0 + 45, T0 + 3600, T0 + 3615]);
    expect(m.cols[0]!.values).toEqual([2, 3, 4, 9, 9]);
  });
  it("gives a series that the new part has no figure for gaps, not the old value carried on", () => {
    const next = fromAPI(api({ times: times(2, 15, T0 + 60), series: [] }));
    const m = mergeUsage(first, next, 3600);
    expect(m.cols[0]!.values.slice(4)).toEqual([null, null]);
    expect(m.cols[0]!.values.slice(0, 4)).toEqual([1, 2, 3, 4]);
  });
  it("starts a series that appears later with gaps before it", () => {
    const next = fromAPI(
      api({
        times: times(2, 15, T0 + 60),
        series: [cpu([7, 8]), { name: "system.memory.usage", unit: "By", values: [5, 6] }],
      }),
    );
    const m = mergeUsage(first, next, 3600);
    expect(m.cols.find((c) => c.name === "system.memory.usage")!.values).toEqual([null, null, null, null, 5, 6]);
  });
  it("keeps the restarts and the operations of both, once each", () => {
    const op = { id: "a", action: "up" as const, status: "succeeded" as const, created_at: iso(T0 + 5) };
    const a = fromAPI(api({ times: times(2), restarts: [T0 + 10], operations: [op] }));
    const b = fromAPI(
      api({ times: times(2, 15, T0 + 15), restarts: [T0 + 10, T0 + 20], operations: [op, { ...op, id: "b" }] }),
    );
    const m = mergeUsage(a, b, 3600);
    expect(m.restarts).toEqual([T0 + 10, T0 + 20]);
    expect(m.operations.map((o) => o.id)).toEqual(["a", "b"]);
  });
  it("starts anew when the step changed", () => {
    const next = fromAPI(api({ times: times(2, 60, T0), step_seconds: 60, series: [cpu([1, 2])] }));
    expect(mergeUsage(first, next, 86400).times).toEqual(times(2, 60));
  });
  it("carries the maximum along, and a gap in the maximum is a gap", () => {
    const a = fromAPI(api({ times: times(2, 60), step_seconds: 60, series: [cpu([1, 2], [2, 3])] }));
    const b = fromAPI(api({ times: times(2, 60, T0 + 60), step_seconds: 60, series: [cpu([5, null], [6, null])] }));
    const m = mergeUsage(a, b, 86400);
    expect(m.cols[0]!.values).toEqual([1, 5, null]);
    expect(m.cols[0]!.max).toEqual([2, 6, null]);
  });
});

describe("wanted", () => {
  const prev = fromAPI(api({ times: times(240, 15), series: [cpu(Array(240).fill(1))] }));
  const now = T0 + 239 * 15 + 5;
  it("asks the first time for the whole window: for an hour, what the daemon gives by default", () => {
    expect(wanted(undefined, "1h", now)).toEqual({ step: 15 });
  });
  it("asks for a day a little short of 24 hours, which is what the daemon keeps", () => {
    const w = wanted(undefined, "24h", now);
    expect(w.step).toBe(60);
    expect(Date.parse(w.since!) / 1000).toBe(now - 86400 + 120);
  });
  it("then asks only from the last step kept, which may not have been complete", () => {
    expect(wanted(prev, "1h", now)).toEqual({ since: iso(prev.times.at(-1)! - 15), step: 15 });
  });
  it("asks for the whole window when what is kept is too old to join", () => {
    expect(wanted(prev, "1h", now + 3600)).toEqual({ step: 15 });
  });
  it("asks every interval the daemon states, 15 seconds by default, never faster than 5", () => {
    expect(pollMs(undefined)).toBe(15_000);
    expect(pollMs({ ...prev, sampling: { state: "backing_off", interval_seconds: 60 } })).toBe(60_000);
    expect(pollMs({ ...prev, sampling: { state: "sampling", interval_seconds: 1 } })).toBe(5_000);
  });
});

describe("runs: the lines", () => {
  const t = times(8);
  it("never joins over a gap", () => {
    expect(runs(t, [1, 2, null, 4, 5, null, null, 8], [])).toEqual([
      [0, 1],
      [3, 4],
      [7, 7],
    ]);
  });
  it("a single point is a run of its own", () => {
    expect(runs(t, [null, 1, null], [])).toEqual([[1, 1]]);
    expect(runs(t, [null, null], [])).toEqual([]);
  });
  it("breaks at the restart of a machine, even where both sides have a figure", () => {
    expect(runs(t, [1, 2, 3, 4, 5, 6, 7, 8], [t[3]! - 5])).toEqual([
      [0, 2],
      [3, 7],
    ]);
    expect(runs(t, [1, 2, 3, 4, 5, 6, 7, 8], [t[3]!])).toEqual([
      [0, 2],
      [3, 7],
    ]);
    // a restart before the first point or after the last breaks nothing
    expect(runs(t, [1, 2, 3, 4, 5, 6, 7, 8], [t[0]! - 100, t[7]! + 100])).toEqual([[0, 7]]);
  });
  it("two restarts in one step make one break", () => {
    expect(runs(t, [1, 2, 3, 4, 5, 6, 7, 8], [t[3]! - 5, t[3]! - 1])).toEqual([
      [0, 2],
      [3, 7],
    ]);
  });
});

describe("scales and words", () => {
  it("the top of an axis is a round number and the ticks are at nought, half and the top", () => {
    expect(scaleFor("cpu", 0.91)).toMatchObject({ max: 1, ticks: [0, 0.5, 1] });
    expect(scaleFor("cpu", 1.6)).toMatchObject({ max: 2 });
    expect(scaleFor("cpu", 0)).toMatchObject({ max: 1 });
    const s = scaleFor("bytes", 312 * MiB);
    expect(s.max).toBe(400 * MiB);
    expect(s.ticks.map((v) => tickLabel("bytes", v, s))).toEqual(["0", "200 MiB", "400 MiB"]);
    const r = scaleFor("rate", 40_000);
    expect(r.ticks.map((v) => tickLabel("rate", v, r))).toEqual(["0", "20 KiB/s", "40 KiB/s"]);
    expect(scaleFor("rate", 0).max).toBeGreaterThan(0);
    expect(scaleFor("rate", NaN).max).toBeGreaterThan(0);
  });
  it("values in the words of their kind", () => {
    expect(valueText("cpu", 0.5)).toBe("0.50");
    expect(valueText("cpu", 12.34)).toBe("12.3");
    expect(valueText("bytes", 312 * MiB)).toBe("312 MiB");
    expect(valueText("bytes", 1.5 * 1024 * MiB)).toBe("1.5 GiB");
    expect(valueText("rate", 20_000)).toBe("19.5 KiB/s");
    expect(valueText("rate", 0)).toBe("0 B/s");
  });
  it("time ticks are round local times", () => {
    const ts = timeTicks(T0 + 7, T0 + 3607, "1h");
    expect(ts.length).toBeGreaterThanOrEqual(6);
    for (const t of ts) expect(new Date(t * 1000).getMinutes() % 10).toBe(0);
    const ds = timeTicks(T0, T0 + 86400, "24h");
    for (const t of ds) expect(new Date(t * 1000).getHours() % 4).toBe(0);
  });
  it("finds the nearest point", () => {
    const t = times(5);
    expect(nearest(t, T0 + 20)).toBe(1);
    expect(nearest(t, T0 + 23)).toBe(2);
    expect(nearest(t, T0 - 100)).toBe(0);
    expect(nearest(t, T0 + 1000)).toBe(4);
    expect(nearest([], 1)).toBe(-1);
  });
  it("a plot is lower in a lower window, and never smaller than can be read", () => {
    expect(plotHeight(720)).toBeLessThan(plotHeight(1080));
    expect(plotHeight(300)).toBeGreaterThanOrEqual(56);
    expect(plotHeight(5000)).toBeLessThanOrEqual(104);
    // four plots and the rest of the machine's page fit a window of 720
    expect(4 * plotHeight(720)).toBeLessThanOrEqual(720 - 440);
  });
  it("says what the sampler does, in words, and nothing when it samples as usual", () => {
    expect(samplingWords({ state: "sampling", interval_seconds: 15 })).toBe("");
    expect(samplingWords({ state: "idle", interval_seconds: 15 })).toContain("nothing is being measured");
    expect(samplingWords({ state: "paused", interval_seconds: 15, reason: "the disk is busy." })).toBe(
      "Measuring is paused: the disk is busy.",
    );
    expect(samplingWords({ state: "backing_off", interval_seconds: 60 })).toContain("every 60 seconds");
    expect(samplingWords({ state: "no_incus", interval_seconds: 15 })).toContain("Incus can't be reached");
    expect(samplingWords({ state: "paused", interval_seconds: 15, reason: "<img src=x>\u0007" })).toBe(
      "Measuring is paused: <img src=x>.",
    );
  });
});

describe("a chart's data and its summary", () => {
  const n = 61;
  const ts = times(n);
  const model = (series: MachineMetrics["series"], extra: Partial<MachineMetrics> = {}) =>
    fromAPI(api({ times: ts, series, ...extra }));
  const cpuDef = CHARTS[0]!;
  const memDef = CHARTS[1]!;

  it("says now and the highest with its time", () => {
    const vals = ts.map((_, i) => (i === 20 ? 0.91 : 0.5));
    const m = model([cpu(vals)]);
    const s = summarize(m, chartData(m, cpuDef), "1h");
    expect(s.now).toBe(0.5);
    expect(s.highest).toEqual({ v: 0.91, t: ts[20] });
    expect(s.text).toMatch(new RegExp(`^Now 0\\.50, highest 0\\.91 at ${HM}\\.$`));
  });
  it("has no 'now' for a machine whose last figure is old: it stopped", () => {
    const vals = ts.map((_, i) => (i < 30 ? 0.5 : null));
    const m = model([cpu(vals)]);
    const s = summarize(m, chartData(m, cpuDef), "1h");
    expect(s.now).toBeUndefined();
    expect(s.text).toContain("no figure now");
    expect(s.text).not.toMatch(/^Now/);
  });
  it("over a day, the highest is the highest of the steps, not of the means", () => {
    const m = fromAPI(
      api({
        times: times(5, 60),
        step_seconds: 60,
        series: [cpu([0.1, 0.2, 0.1, 0.1, 0.1], [0.3, 0.9, 0.3, 0.3, 0.3])],
      }),
    );
    expect(summarize(m, chartData(m, cpuDef), "24h").highest).toEqual({ v: 0.9, t: T0 + 60 });
  });
  it("names both lines of a chart of two, and the limit", () => {
    const m = model([
      { name: "system.memory.usage", unit: "By", values: ts.map(() => 300 * MiB) },
      { name: "system.memory.cached", unit: "By", values: ts.map(() => 100 * MiB) },
      { name: "system.memory.limit", unit: "By", values: ts.map(() => 2048 * MiB) },
    ]);
    const d = chartData(m, memDef);
    expect(d.lines.map((l) => l.def.label)).toEqual(["Used", "Cache"]);
    expect(d.limit).toBe(2048 * MiB);
    const at = new RegExp(`at (${HM})`).exec(summarize(m, d, "1h").text)![1];
    expect(summarize(m, d, "1h").text).toBe(
      `Now used 300 MiB, highest 300 MiB at ${at}; cache 100 MiB, highest 100 MiB at ${at}. Limit 2.0 GiB.`,
    );
  });
  it("a limit far above the lines is not put on the axis: it would flatten them", () => {
    const m = model([cpu(ts.map(() => 0.2)), { name: "system.cpu.limit", unit: "{cpu}", values: ts.map(() => 16) }]);
    const d = chartData(m, cpuDef);
    expect(limitOutOfScale(d)).toBe(true);
    expect(topOf(d)).toBe(0.2);
    const near = model([cpu(ts.map(() => 1.2)), { name: "system.cpu.limit", unit: "{cpu}", values: ts.map(() => 2) }]);
    expect(limitOutOfScale(chartData(near, cpuDef))).toBe(false);
    expect(topOf(chartData(near, cpuDef))).toBe(2);
  });
  it("a series with only gaps is missing, with the reason of the daemon", () => {
    const m = model([cpu(ts.map(() => null))], {
      unavailable: [
        { name: "system.cpu.usage", reason: "a virtual machine without the Incus agent has no processor time" },
      ],
    });
    const d = chartData(m, cpuDef);
    expect(d.lines).toEqual([]);
    expect(d.empty).toBe("A virtual machine without the Incus agent has no processor time.");
  });
  it("without a reason, the empty chart says what the sampler does, or that there is nothing yet", () => {
    expect(emptyWhy(model([]), [])).toBe("There are no figures for this yet.");
    expect(emptyWhy(model([], { sampling: { state: "paused", interval_seconds: 15, reason: "busy" } }), [])).toBe(
      "Measuring is paused: busy.",
    );
  });
  it("only one of the two directions may be missing: the other is drawn and the missing one is told", () => {
    const m = model(
      [{ name: "system.disk.io", unit: "By/s", attributes: { direction: "read" }, values: ts.map(() => 5) }],
      { unavailable: [{ name: "system.disk.io", attributes: { direction: "write" }, reason: "not given" }] },
    );
    const d = chartData(m, CHARTS[3]!);
    expect(d.lines.map((l) => l.def.label)).toEqual(["Read"]);
    expect(d.missing).toEqual([{ label: "Written", reason: "not given" }]);
  });
});

describe("the latest figures", () => {
  it("takes processors and memory, and ignores what is not a number", () => {
    expect(
      latestOf({
        machine: "web",
        unavailable: [],
        values: [
          { name: "system.cpu.usage", unit: "{cpu}", value: 0.5 },
          { name: "system.memory.usage", unit: "By", value: 3 * MiB },
          { name: "system.network.io", unit: "By/s", value: 9 },
        ],
      }),
    ).toEqual({ cpu: 0.5, mem: 3 * MiB });
    expect(
      latestOf({ machine: "web", unavailable: [], values: [{ name: "system.cpu.usage", unit: "{cpu}", value: NaN }] }),
    ).toEqual({});
    expect(latestOf(undefined)).toEqual({});
  });
});

describe("the small chart of a list", () => {
  const end = 10_000;
  const times = [0, 1, 2, 3, 4, 5].map((i) => end - 150 + i * 30);
  const m = {
    machine: "web",
    times,
    cpu: [0.5, 1, null, 2, 1.5, 1],
    memory: [MiB, 2 * MiB, null, 4 * MiB, 3 * MiB, 2 * MiB],
    disk_read: [],
    disk_write: [],
    network_receive: [],
    network_transmit: [],
  };
  it("takes the last figures of the last three steps, none when they are gone", () => {
    expect(trendLatest(m)).toEqual({ cpu: 1, mem: 2 * MiB });
    expect(trendLatest({ ...m, cpu: [1, 1, 1, null, null, null], memory: [] })).toEqual({});
    expect(trendLatest(undefined)).toEqual({});
  });
  const full = {
    ...m,
    disk_read: [1000, 2000, null, 3000, 1000, 1000],
    disk_write: [500, 500, null, 500, 500, 1500],
    network_receive: [],
    network_transmit: [],
  };
  it("makes four charts, each on a round top; a gap breaks a line", () => {
    const s = sparksOf(full, end, 120, 20);
    expect(s.map((c) => c.label)).toEqual(["CPU", "Memory", "Network", "Disk"]);
    expect(s[0]!.paths).toHaveLength(1);
    expect(s[0]!.paths[0]!.match(/M/g)).toHaveLength(2);
    // the highest point of processors (2) is on a scale to 2: y = 1
    expect(s[0]!.paths[0]).toContain(" 1.0");
    // disk has two lines (read, written), network has none to draw
    expect(s[3]!.paths).toHaveLength(2);
    expect(s[3]!.paths.every((d) => d.match(/M/g)!.length === 2)).toBe(true);
    expect(s[2]!.paths.join("")).toBe("");
  });
  it("says the figure now (the two directions added up) and the lowest and highest in words", () => {
    const s = sparksOf(full, end, 120, 20);
    expect(s[0]!.value).toBe("1.00");
    expect(s[1]!.value).toBe("2.0 MiB");
    expect(s[3]!.value).toBe("2.4 KiB/s");
    expect(s[2]!.value).toBe("");
    expect(s[0]!.title).toMatch(/^CPU, last 30 minutes: .* to .*$/);
    expect(s[2]!.title).toBe("Network: no figures in the last half hour");
  });
  it("puts the charts in the order of the machine page's Usage section, the fixed four: disk space is not among them", () => {
    const s = sparksOf(full, end, 120, 20);
    expect(s.map((c) => c.id)).toEqual(CHARTS.filter((c) => c.id !== "space").map((c) => c.id));
  });
  it("draws nothing for a machine with no figures", () => {
    const s = sparksOf(
      {
        machine: "web",
        times,
        cpu: [],
        memory: [],
        disk_read: [],
        disk_write: [],
        network_receive: [],
        network_transmit: [],
      },
      end,
      120,
      20,
    );
    expect(s.map((c) => c.paths.join("") + c.value)).toEqual(["", "", "", ""]);
  });
});

describe("disk space: a level of a total", () => {
  const GiB = 1024 * MiB;
  const ts = times(61);
  const spaceDef = CHARTS.find((c) => c.id === "space")!;
  const fs = (used: Num[], size: Num[] = ts.map(() => 63 * GiB)): MachineMetrics["series"] => [
    { name: "system.filesystem.usage", unit: "By", values: used },
    { name: "system.filesystem.limit", unit: "By", values: size },
  ];
  const model = (series: MachineMetrics["series"], extra: Partial<MachineMetrics> = {}) =>
    fromAPI(api({ times: ts, series, ...extra }));

  it("comes after the four, and is one line of used space against the size", () => {
    expect(CHARTS.map((c) => c.id)).toEqual(["cpu", "memory", "network", "disk", "space"]);
    const d = chartData(model(fs(ts.map(() => 26 * GiB))), spaceDef);
    expect(d.lines.map((l) => l.def.label)).toEqual(["Used"]);
    expect(d.limit).toBe(63 * GiB);
  });
  it("ends its axis at the size, however small the line is beside it, and at the size exactly", () => {
    const d = chartData(model(fs(ts.map(() => 1 * GiB))), spaceDef);
    expect(topOf(d)).toBe(63 * GiB);
    expect(limitOutOfScale(d)).toBe(false);
    const sc = chartScale(d);
    expect(sc.max).toBe(63 * GiB);
    expect(sc.ticks.map((v) => tickLabel("bytes", v, sc))).toEqual(["0", "31.5 GiB", "63 GiB"]);
    // the other charts keep a round top: 63 would be 80 there
    expect(scaleFor("bytes", 63 * GiB).max).toBe(80 * GiB);
  });
  it("is not narrowed by a figure above the size (a disk that shrank): the line stays on the plot", () => {
    const d = chartData(model(fs(ts.map(() => 70 * GiB))), spaceDef);
    expect(topOf(d)).toBe(70 * GiB);
  });
  it("without a size, has a round top like the others", () => {
    const m = model([{ name: "system.filesystem.usage", unit: "By", values: ts.map(() => 26 * GiB) }]);
    const d = chartData(m, spaceDef);
    expect(d.limit).toBeUndefined();
    expect(chartScale(d).max).toBe(30 * GiB);
  });
  it("says how full it is, in the summary", () => {
    const used = ts.map((_, i) => (i < 60 ? 40 * GiB : 41 * GiB));
    const m = model(fs(used));
    const s = summarize(m, chartData(m, spaceDef), "1h");
    expect(s.now).toBe(41 * GiB);
    expect(s.text).toMatch(new RegExp(`^Now 41\\.0 GiB, highest 41\\.0 GiB at ${HM}\\. Size 63\\.0 GiB, 65% full\\.$`));
  });
  it("has no percentage for a machine that stopped: no 'now'", () => {
    const m = model(fs(ts.map((_, i) => (i < 20 ? 41 * GiB : null))));
    const s = summarize(m, chartData(m, spaceDef), "1h");
    expect(s.text).toContain("no figure now");
    expect(s.text).toMatch(/Size 63\.0 GiB\.$/);
  });
  it("percent of the size, and nothing without one", () => {
    expect(percentOf(41 * GiB, 63 * GiB)).toBe("65%");
    expect(percentOf(63 * GiB, 63 * GiB)).toBe("100%");
    expect(percentOf(1, 0)).toBeUndefined();
    expect(percentOf(1, undefined)).toBeUndefined();
  });
  it("is left out when the daemon gives no such figure and says nothing about it", () => {
    const m = model([cpu(ts.map(() => 0.5))]);
    const all = CHARTS.map((c) => chartData(m, c));
    expect(shown(all).map((c) => c.def.id)).toEqual(["cpu", "memory", "network", "disk"]);
  });
  it("is kept, with the reason, when the daemon says why there is no figure", () => {
    const m = model([cpu(ts.map(() => 0.5))], {
      unavailable: [{ name: "system.filesystem.usage", reason: "no Incus agent" }],
    });
    const space = shown(CHARTS.map((c) => chartData(m, c))).find((c) => c.def.id === "space")!;
    expect(space.lines).toEqual([]);
    expect(space.empty).toBe("No Incus agent.");
  });
  it("is kept when the series is there but is all gaps and has a reason, and left out when it is all gaps and has none", () => {
    const gaps = fs(ts.map(() => null));
    const without = model(gaps);
    expect(shown(CHARTS.map((c) => chartData(without, c))).map((c) => c.def.id)).not.toContain("space");
  });
  it("five plots and the rest of the page fit a window of 720 as four did", () => {
    expect(plotHeight(720, 5)).toBeGreaterThanOrEqual(56);
    expect(plotHeight(800, 5)).toBeLessThan(plotHeight(800, 4));
    expect(plotHeight(720, 4)).toBe(plotHeight(720));
  });
});

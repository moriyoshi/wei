import { fireEvent, render, screen, within } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import { describe, expect, it } from "vitest";
import type { MachineMetrics } from "../src/api/types";
import { UsageCharts } from "../src/components/usage/UsageCharts";
import { fromAPI, type Num } from "../src/lib/usage";

const END = Math.floor(Date.now() / 1000 / 15) * 15;
const MiB = 1048576;
const iso = (s: number) => new Date(s * 1000).toISOString();
const times = Array.from({ length: 241 }, (_, i) => END - 3600 + i * 15);

function answer(o: {
  cpu?: Num[];
  restarts?: number[];
  unavailable?: MachineMetrics["unavailable"];
  sampling?: MachineMetrics["sampling"];
  operations?: MachineMetrics["operations"];
  noDisk?: boolean;
}) {
  const cpu = o.cpu ?? times.map((_, i) => 0.5 + (i % 10) / 20);
  return fromAPI({
    machine: "web",
    start: iso(times[0]!),
    end: iso(END),
    step_seconds: 15,
    times,
    series: [
      { name: "system.cpu.usage", unit: "{cpu}", values: cpu },
      { name: "system.memory.usage", unit: "By", values: times.map(() => 300 * MiB) },
      { name: "system.memory.cached", unit: "By", values: times.map(() => 100 * MiB) },
      { name: "system.network.io", unit: "By/s", attributes: { direction: "receive" }, values: times.map(() => 2e4) },
      { name: "system.network.io", unit: "By/s", attributes: { direction: "transmit" }, values: times.map(() => 5e3) },
      ...(o.noDisk
        ? []
        : [
            { name: "system.disk.io", unit: "By/s", attributes: { direction: "read" }, values: times.map(() => 1e5) },
            { name: "system.disk.io", unit: "By/s", attributes: { direction: "write" }, values: times.map(() => 2e5) },
          ]),
    ],
    unavailable: o.unavailable ?? [],
    operations: o.operations ?? [],
    restarts: o.restarts ?? [],
    sampling: o.sampling ?? { state: "sampling", interval_seconds: 15 },
  });
}
const chartOf = (title: string) => screen.getByRole("heading", { name: title }).closest("section")!;

describe("the four charts", () => {
  it("are four sections with a title, a summary and a plot that the keyboard reaches", () => {
    render(() => <UsageCharts model={answer({})} range="1h" />);
    for (const t of ["Processors in use", "Memory", "Network", "Disk"]) {
      const c = chartOf(t);
      const plot = within(c).getByRole("group", { name: new RegExp(`^${t}\\. `) });
      expect(plot.getAttribute("tabindex")).toBe("0");
      expect(plot.getAttribute("aria-roledescription")).toBe("chart");
      expect(c.querySelector(".usage-readout")!.textContent).toMatch(/highest/);
    }
  });

  it("draw one line for the figures with no gap, two for the figures with a gap, and nothing for a gap", () => {
    const cpu = times.map((_, i) => (i === 100 || i === 101 ? null : 1));
    render(() => <UsageCharts model={answer({ cpu })} range="1h" />);
    expect(chartOf("Processors in use").querySelectorAll("path.usage-line")).toHaveLength(2);
    expect(chartOf("Memory").querySelectorAll("path.usage-line")).toHaveLength(2); // used and cache: one each
    // and never a line over the gap: the second part begins after the first ends
    const [a, b] = [...chartOf("Processors in use").querySelectorAll("path.usage-line")].map((p) =>
      p.getAttribute("d")!,
    );
    const lastX = Number([...a!.matchAll(/L([\d.]+) /g)].at(-1)![1]);
    const firstX = Number(/^M([\d.]+) /.exec(b!)![1]);
    expect(firstX).toBeGreaterThan(lastX);
  });

  it("break the line at a restart even when there is a figure on both sides", () => {
    render(() => <UsageCharts model={answer({ restarts: [times[100]! - 3] })} range="1h" />);
    expect(chartOf("Processors in use").querySelectorAll("path.usage-line")).toHaveLength(2);
  });

  it("draw a point that stands alone as a dot, not as nothing", () => {
    const cpu = times.map((_, i) => (i === 50 ? 1 : null));
    render(() => <UsageCharts model={answer({ cpu })} range="1h" />);
    expect(chartOf("Processors in use").querySelectorAll("path.usage-line")).toHaveLength(0);
    expect(chartOf("Processors in use").querySelectorAll("circle.usage-dot")).toHaveLength(1);
  });

  it("move one crosshair on all four with the arrow keys, and let go with Escape", async () => {
    render(() => <UsageCharts model={answer({})} range="1h" />);
    const plot = within(chartOf("Network")).getByRole("group", { name: /^Network\. / });
    plot.focus();
    fireEvent.keyDown(plot, { key: "ArrowLeft" });
    expect(document.querySelectorAll(".usage-cursor")).toHaveLength(4);
    const xs = [...document.querySelectorAll(".usage-cursor")].map((l) => l.getAttribute("x1"));
    expect(new Set(xs).size).toBe(1);
    expect(chartOf("Network").querySelector(".usage-readout")!.textContent).toMatch(
      /^At \d\d:\d\d:\d\d: received 19\.5 KiB\/s, sent 4\.9 KiB\/s\.$/,
    );
    expect(chartOf("Network").querySelector(".usage-readout")!.getAttribute("aria-live")).toBe("polite");
    fireEvent.keyDown(plot, { key: "Home" });
    const home = Number(document.querySelector(".usage-cursor")!.getAttribute("x1"));
    fireEvent.keyDown(plot, { key: "End" });
    expect(Number(document.querySelector(".usage-cursor")!.getAttribute("x1"))).toBeGreaterThan(home);
    fireEvent.keyDown(plot, { key: "Escape" });
    expect(document.querySelectorAll(".usage-cursor")).toHaveLength(0);
  });

  it("keep the crosshair at the same time when new figures come in and the window moves on", () => {
    const [m, setM] = createSignal(answer({}));
    render(() => <UsageCharts model={m()} range="1h" />);
    const plot = within(chartOf("Network")).getByRole("group", { name: /^Network\. / });
    plot.focus();
    fireEvent.keyDown(plot, { key: "Home" });
    fireEvent.keyDown(plot, { key: "ArrowRight", shiftKey: true });
    const before = chartOf("Network").querySelector(".usage-readout")!.textContent!;
    const t = before.match(/^At (\d\d:\d\d:\d\d)/)![1];
    const x0 = Number(document.querySelector(".usage-cursor")!.getAttribute("x1"));
    // four steps later: the first four points are gone and four are added
    const later = fromAPI({
      machine: "web",
      start: iso(times[4]!),
      end: iso(END + 60),
      step_seconds: 15,
      times: [...times.slice(4), ...[1, 2, 3, 4].map((i) => END + i * 15)],
      series: [
        { name: "system.network.io", unit: "By/s", attributes: { direction: "receive" }, values: Array(241).fill(2e4) },
        {
          name: "system.network.io",
          unit: "By/s",
          attributes: { direction: "transmit" },
          values: Array(241).fill(5e3),
        },
      ],
      unavailable: [],
      operations: [],
      restarts: [],
      sampling: { state: "sampling", interval_seconds: 15 },
    });
    setM(later);
    expect(chartOf("Network").querySelector(".usage-readout")!.textContent).toMatch(new RegExp(`^At ${t}:`));
    expect(Number(document.querySelector(".usage-cursor")!.getAttribute("x1"))).toBeLessThan(x0);
    // and when that time has left the window altogether, there is no crosshair, not one on another time
    setM(
      fromAPI({
        machine: "web",
        start: iso(END + 3000),
        end: iso(END + 4000),
        step_seconds: 15,
        times: [END + 3000, END + 3015],
        series: [],
        unavailable: [],
        operations: [],
        restarts: [],
        sampling: { state: "sampling", interval_seconds: 15 },
      }),
    );
    expect(document.querySelectorAll(".usage-cursor")).toHaveLength(0);
  });

  it("keep a table behind a button, with the same figures in words", () => {
    render(() => <UsageCharts model={answer({ cpu: times.map((_, i) => (i === 240 ? null : 0.25)) })} range="1h" />);
    const c = chartOf("Processors in use");
    expect(c.querySelector("table")).toBeNull();
    fireEvent.click(within(c).getByRole("button", { name: "Table" }));
    const rows = c.querySelectorAll("tbody tr");
    expect(rows).toHaveLength(241);
    expect(rows[0]!.textContent).toMatch(/no figure/);
    expect(rows[1]!.textContent).toMatch(/0\.25/);
  });

  it("say why a figure is missing where its chart would be, as text", () => {
    render(() => (
      <UsageCharts
        model={answer({
          noDisk: true,
          unavailable: [
            {
              name: "system.disk.io",
              attributes: { direction: "read" },
              reason: "<img src=x onerror=alert(1)>\u202e no disk",
            },
          ],
        })}
        range="1h"
      />
    ));
    const c = chartOf("Disk");
    expect(c.querySelector("img")).toBeNull();
    expect(c.querySelector("svg")).toBeNull();
    expect(c.querySelector(".usage-empty")!.textContent).toBe("<img src=x onerror=alert(1)> no disk.");
    expect(c.querySelector("[role=alert]")).toBeNull();
  });

  it("say it once when every chart has the same thing to say", () => {
    const m = answer({ unavailable: [] });
    m.cols = [];
    m.unavailable = ["system.cpu.usage", "system.memory.usage", "system.network.io|receive", "system.disk.io|read"].map(
      (key) => ({
        key,
        name: key.split("|")[0]!,
        ...(key.includes("|") ? { dir: key.split("|")[1]! } : {}),
        reason: "the machine is not running",
      }),
    );
    render(() => <UsageCharts model={m} range="1h" />);
    expect(document.querySelectorAll(".usage-empty")).toHaveLength(1);
    expect(document.querySelector(".usage-empty")!.textContent).toBe("The machine is not running.");
    expect(document.querySelectorAll("section.usage-chart")).toHaveLength(0);
  });

  it("show the restarts and the operations as marks with names, in time order", () => {
    render(() => (
      <UsageCharts
        model={answer({
          restarts: [END - 1200],
          operations: [
            {
              id: "b",
              action: "snapshot_save",
              status: "failed",
              created_at: iso(END - 1800),
              finished_at: iso(END - 1790),
            },
            {
              id: "a",
              action: "provision",
              status: "succeeded",
              created_at: iso(END - 2400),
              finished_at: iso(END - 2300),
            },
          ],
        })}
        range="1h"
      />
    ));
    const marks = within(screen.getByTestId("usage-events")).getAllByRole("button");
    expect(marks.map((m) => m.getAttribute("aria-label")!.replace(/\d\d:\d\d:\d\d/, "T"))).toEqual([
      "Provision, finished, T, took 1m 40s",
      "Snapshot save, failed, T, took 10s",
      "The machine restarted, T",
    ]);
    expect(marks.map((m) => m.tabIndex)).toEqual([0, -1, -1]);
    marks[0]!.focus();
    fireEvent.keyDown(marks[0]!.parentElement!, { key: "ArrowRight" });
    expect(document.activeElement).toBe(marks[1]);
    fireEvent.keyDown(marks[1]!.parentElement!, { key: "End" });
    expect(document.activeElement).toBe(marks[2]);
  });

  it("do not show an operation or a restart that is outside the window", () => {
    render(() => <UsageCharts model={answer({ restarts: [END - 7200] })} range="1h" />);
    expect(screen.getByTestId("usage-events").textContent).toMatch(/No restarts or operations in this time/);
  });
});

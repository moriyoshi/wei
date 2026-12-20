import { beforeEach, describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { AppMetricRange, Environment, Machine, Span, TelemetryStatus } from "../src/api/types";
import { MetricChart } from "../src/components/telemetry/MetricChart";
import { SpanDetails } from "../src/components/telemetry/SpanDetails";
import { Waterfall } from "../src/components/telemetry/Waterfall";
import Telemetry from "../src/pages/machine/Telemetry";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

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
const machine = (o: Partial<Machine> = {}): Machine => ({
  name: "web",
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  instance: "shop-web",
  ...o,
});
const env = (): Environment => ({
  name: "shop",
  project_path: "/p",
  spec_updated_at: "2026-01-01T00:00:00Z",
  host_steps: false,
  machines: [machine()],
});
const status = (o: Partial<TelemetryStatus> = {}): TelemetryStatus => ({
  machine: "web",
  enabled: false,
  source: "default",
  state: "off",
  taken: { requests: 0, bytes: 0, logs: 0, spans: 0, points: 0 },
  ...o,
});
const isStatus = (u: string) => u.includes("/telemetry/status");

beforeEach(async () => {
  await signIn();
  history.replaceState(null, "", "/");
});

describe("the waterfall", () => {
  const spans = [
    span("root", undefined, 0, 100, { service: "api", status_code: "ERROR" }),
    span("kid", "root", 10, 30, { service: "db" }),
    span("<img src=x onerror=alert(1)>‮", "kid", 12, 5, { service: "db" }),
  ];
  it("is a list of spans in tree order, each a button that names it, with the error said in words", () => {
    render(() => <Waterfall spans={spans} selected={undefined} onSelect={() => {}} />);
    const rows = screen.getAllByRole("listitem");
    expect(rows).toHaveLength(3);
    expect(screen.getByRole("button", { name: /^root, api, 100 ms, error, 2 below/ })).toBeTruthy();
    expect(rows[0]!.hasAttribute("data-error")).toBe(true);
    expect(rows[1]!.hasAttribute("data-error")).toBe(false);
  });
  it("shows a name from a machine as text, with what must not act marked, and no element made of it", () => {
    const { container } = render(() => <Waterfall spans={spans} selected={undefined} onSelect={() => {}} />);
    expect(container.querySelector("img, script")).toBeNull();
    const text = container.querySelectorAll(".wf-text")[2]!;
    expect(text.textContent).toContain("<img src=x onerror=alert(1)>");
    expect(text.querySelector(".log-mark")).toBeTruthy();
  });
  it("hands over the span chosen, and folds what is under one", async () => {
    let got = "";
    render(() => <Waterfall spans={spans} selected={undefined} onSelect={(id) => (got = id)} />);
    await userEvent.click(screen.getByRole("button", { name: /^kid,/ }));
    expect(got).toBe("kid".padEnd(16, "0"));
    await userEvent.click(screen.getByRole("button", { name: "Fold root" }));
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: "Unfold root" }));
    expect(screen.getAllByRole("listitem")).toHaveLength(3);
  });
  it("puts bars on the axis of the whole trace", () => {
    const { container } = render(() => <Waterfall spans={spans} selected={undefined} onSelect={() => {}} />);
    const bars = [...container.querySelectorAll<HTMLElement>(".wf-bar")].map((b) => [
      parseFloat(b.style.left),
      parseFloat(b.style.width),
    ]);
    expect(bars[0]).toEqual([0, 100]);
    expect(bars[1]).toEqual([10, 30]);
  });
});

describe("the details of a span", () => {
  it("keep the application's words apart from the daemon's, and say a value at the limit was probably cut", () => {
    const s = span("a", undefined, 0, 5, {
      attributes: { path: "/x", long: "v".repeat(1024) },
      resource: { "service.name": "shop", "wei.machine": "web" },
      events: [{ time: new Date(T + 2).toISOString(), name: "exception", attributes: { "exception.message": "boom" } }],
    });
    const { container } = render(() => <SpanDetails span={s} traceStart={T} onClose={() => {}} />);
    const dt = [...container.querySelectorAll("dt")].map((d) => d.textContent);
    expect(dt).toContain("path");
    expect(screen.getByText("Added by the daemon")).toBeTruthy();
    expect(container.querySelectorAll(".log-flag")).toHaveLength(1);
    expect(container.textContent).toContain("exception");
    expect(container.textContent).toContain("+2.00 ms");
  });
});

const series = (labels: Record<string, string>, pts: [number, number][]): AppMetricRange["series"][number] => ({
  labels,
  points: pts.map(([m, v]) => ({ time: new Date(T + m * 60_000).toISOString(), value: v })),
});
const range = (s: AppMetricRange["series"], o: Partial<AppMetricRange> = {}): AppMetricRange => ({
  name: "queue.depth",
  kind: "gauge",
  unit: "1",
  start: new Date(T).toISOString(),
  end: new Date(T + 600_000).toISOString(),
  step_ms: 60_000,
  series: s,
  ...o,
});

describe("a metric chart", () => {
  it("draws a run for each stretch of points, so that a gap is a gap", () => {
    const { container } = render(() => (
      <MetricChart
        range={range([
          series({ q: "a" }, [
            [0, 1],
            [1, 2],
            [2, 3],
            [7, 4],
            [8, 5],
          ]),
        ])}
      />
    ));
    expect(container.querySelectorAll("path.mc-line")).toHaveLength(2);
    expect(screen.getByRole("group", { name: /^queue\.depth/ }).getAttribute("tabindex")).toBe("0");
  });
  it("reads the figures at a time with the keys, and in words", async () => {
    render(() => (
      <MetricChart
        range={range([
          series({ q: "a" }, [
            [0, 1],
            [5, 3],
            [10, 5],
          ]),
          series({ q: "b" }, [
            [0, 2],
            [5, 4],
            [10, 6],
          ]),
        ])}
      />
    ));
    const plot = screen.getByRole("group", { name: /^queue\.depth/ });
    fireEvent.keyDown(plot, { key: "End" });
    expect(screen.getByTestId("metric-readout").textContent).toMatch(/q=a 5, q=b 6/);
    fireEvent.keyDown(plot, { key: "Escape" });
    expect(screen.getByTestId("metric-readout").textContent).toMatch(/2 series/);
  });
  it("says a histogram is a mean, and has the observations in its table", async () => {
    const r = range([{ labels: { r: "a" }, points: [{ time: new Date(T).toISOString(), value: 0.2, count: 7 }] }], {
      kind: "histogram",
      unit: "s",
    });
    render(() => <MetricChart range={r} />);
    expect(screen.getByText(/no percentiles are drawn/)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Table" }));
    const t = screen.getByRole("region", { name: /as a table/ });
    expect(within(t).getByText("Observations")).toBeTruthy();
    expect(t.textContent).toContain("200 ms");
  });
});

describe("the Telemetry tab", () => {
  const traces = {
    traces: [
      {
        trace_id: "a".repeat(32),
        root_name: "GET /x",
        service: "shop",
        start: "2026-12-19T12:00:00Z",
        duration_ns: 5e6,
        spans: 3,
        errors: 1,
      },
    ],
  };
  it("is off by default, says what it does, and turns on with the daemon's answer", async () => {
    let st = status();
    const calls = stubApi(
      serverReady,
      runningOps(),
      (u, i) =>
        isStatus(u)
          ? sync(st)
          : u.endsWith("/telemetry/settings") && i.method === "PUT"
            ? ((st = status({ enabled: true, source: "person", state: "listening", listen: ["127.0.0.1:4318"] })),
              sync(st))
            : undefined,
      (u) => (u.includes("/telemetry/traces") ? sync({ traces: [] }) : undefined),
    );
    renderApp(() => <Telemetry env={env()} m={machine()} />);
    const sw = await screen.findByRole("switch", { name: "Take this machine's telemetry" });
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(sw.getAttribute("aria-describedby")).toBeTruthy();
    expect(screen.getByText(/often holds secrets/)).toBeTruthy();
    expect(screen.getByText("OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318", { exact: false })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Traces" })).toBeNull();
    await userEvent.click(sw);
    await waitFor(() => expect(sw.getAttribute("aria-checked")).toBe("true"));
    expect(JSON.parse(calls.find((c) => c.init.method === "PUT")!.init.body as string)).toEqual({ enabled: true });
    expect(await screen.findByText(/No trace has arrived yet/)).toBeTruthy();
    expect(screen.getByText("Set by a person")).toBeTruthy();
  });
  it("lists the traces it is given, with the error in words, and asks with the filters of the address", async () => {
    const calls = stubApi(serverReady, runningOps(), (u) =>
      isStatus(u)
        ? sync(status({ enabled: true, source: "project", state: "listening" }))
        : u.includes("/telemetry/traces")
          ? sync(traces)
          : undefined,
    );
    history.replaceState(null, "", "/?service=shop&errors=1&min=20");
    renderApp(() => <Telemetry env={env()} m={machine()} />);
    const row = (await screen.findByRole("table", { name: /Traces, newest first/ })).querySelector("tbody tr")!;
    expect(row.textContent).toContain("GET /x");
    expect(row.textContent).toContain("1 error");
    expect(row.textContent).toContain("5.00 ms");
    const url = decodeURIComponent(calls.find((c) => c.url.includes("/telemetry/traces"))!.url);
    expect(url).toContain("service=shop");
    expect(url).toContain("errors=true");
    expect(url).toContain("min_duration_ms=20");
    expect((screen.getByLabelText("Service") as HTMLInputElement).value).toBe("shop");
  });
  it("says what the states are, and a daemon with no telemetry says so", async () => {
    stubApi(serverReady, runningOps(), (u) =>
      isStatus(u)
        ? sync(
            status({
              enabled: true,
              source: "project",
              state: "unsupported",
              reason: "the Windows guest agent does not take OpenTelemetry yet",
            }),
          )
        : undefined,
    );
    renderApp(() => <Telemetry env={env()} m={machine()} />);
    expect(await screen.findByText(/not supported for this machine: the Windows guest agent/)).toBeTruthy();
    expect((screen.getByRole("switch") as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("table")).toBeNull();
  });
  it("says a daemon that takes no telemetry takes none", async () => {
    stubApi(serverReady, runningOps(), (u) => (isStatus(u) ? fail(501, "no telemetry") : undefined));
    renderApp(() => <Telemetry env={env()} m={machine()} />);
    expect(await screen.findByText(/This daemon doesn't take telemetry from machines/)).toBeTruthy();
  });
  it("says in words what the limits left out", async () => {
    stubApi(serverReady, runningOps(), (u) =>
      isStatus(u)
        ? sync(
            status({
              enabled: true,
              state: "listening",
              taken: { requests: 9, bytes: 1, logs: 1, spans: 2, points: 3 },
              dropped: { rate: 2, attributes: 5 },
            }),
          )
        : u.includes("/telemetry/traces")
          ? sync({ traces: [] })
          : undefined,
    );
    renderApp(() => <Telemetry env={env()} m={machine()} />);
    expect((await screen.findByTestId("telemetry-dropped")).textContent).toMatch(
      /2 requests came too fast.*5 attributes were left out/,
    );
    expect(screen.getByTestId("telemetry-taken").textContent).toContain(
      "9 requests: 1 log record, 2 spans, 3 data points.",
    );
  });
});

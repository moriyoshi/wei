import { mkdirSync } from "node:fs";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Telemetry tab, against the mock (web/mock/telemetry.mjs: traces and metrics made from an index and the clock, hostile text
// among them). The scenarios are told in the head of that file. Pictures: telemetry-<scene>-<theme>.png in SHOTS_DIR.
const DIR = process.env.SHOTS_DIR ?? "test-results/shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
const TEL = "/environments/shop/machines/web/telemetry";
const scenario = (page: Page, name: string, n?: number, machine = "web") =>
  page.request.post("/__mock/telemetry/scenario", {
    data: { env: "shop", machine, scenario: name, ...(n ? { n } : {}) },
  });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/telemetry/calls")).json()) as {
      calls: { kind: string; search: string }[];
    }
  ).calls;
const logCalls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/logs/calls")).json()) as {
      calls: { kind: string; search: string }[];
    }
  ).calls;
const traceTable = (page: Page) => page.getByRole("table", { name: "Traces, newest first" });
const traceRows = (page: Page) => traceTable(page).locator("tbody tr");
const state = (page: Page) => page.getByRole("status", { name: "State of the telemetry" });
const sw = (page: Page) => page.getByRole("switch", { name: "Take this machine's telemetry" });
/** The id of the nth trace of the mock (0 is the newest). */
const tid = (o: number) => `7ace${(o + 100000).toString(16).padStart(6, "0")}0123456789abcdef012345`;

test.beforeEach(async ({ app }) => app.reset());

test("Telemetry is a tab of the machine, off by default, and says what switching on does, that it holds secrets, and how to send", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await page.getByRole("tab", { name: "Telemetry" }).click();
  await expect(page).toHaveURL(/\/machines\/web\/telemetry$/);
  await expect(sw(page)).toHaveAttribute("aria-checked", "false");
  await expect(sw(page)).toHaveAccessibleDescription(/keeps it with the machine.s logs.*secrets/s);
  await expect(page.getByTestId("telemetry-origin")).toHaveText("Not set by anyone");
  await expect(state(page)).toHaveText(/Telemetry is off/);
  await expect(page.getByRole("button", { name: "Traces", exact: true })).toHaveCount(0);
  // how to point an application at it is in the settings, which are open while it is off
  const how = page.getByRole("group", {
    name: "Export these in the machine, where the application starts",
  });
  await expect(how).toContainText("export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318");
  await expect(how).toContainText("export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf");
  await expect(page.getByTestId("telemetry-listen")).toHaveText("127.0.0.1:4318");
});

test("switching on listens and says nothing has arrived; the setting says whose it is, and can be forgotten", async ({
  page,
  app,
}) => {
  await app.login(TEL);
  await sw(page).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "true");
  await expect(page.getByTestId("telemetry-origin")).toHaveText("Set by a person");
  await expect(state(page)).toContainText("Listening on 127.0.0.1:4318");
  await expect(state(page)).toContainText("Nothing has arrived yet");
  await expect(page.getByRole("status", { name: "Traces" })).toContainText("No trace has arrived yet");
  await page.getByRole("button", { name: "Metrics", exact: true }).click();
  await expect(page.getByRole("status", { name: "Metrics" })).toContainText("No metric has arrived yet");
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "Forget this choice" }).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "false");
  await expect(page.getByTestId("telemetry-origin")).toHaveText("Not set by anyone");
});

test("the traces are listed newest first, a page at a time, with what each is made of", async ({ page, app }) => {
  await scenario(page, "data", 120);
  await app.login(TEL);
  await expect(traceRows(page)).toHaveCount(50);
  const starts = await traceRows(page).locator("td:first-child").allInnerTexts();
  expect([...starts].sort().reverse()).toEqual(starts);
  const first = traceRows(page).first();
  await expect(first).toContainText("GET /orders");
  await expect(first).toContainText(/\d+(\.\d+)? ms/);
  await expect(first.locator("td").nth(4)).toHaveText("6");
  // a trace with an error says so in words, and in colour
  const bad = page.locator("tr.trace-row.error").first();
  await expect(bad).toContainText(/\d+ errors?/);
  await page.getByRole("button", { name: "Older traces" }).click();
  await expect(traceRows(page)).toHaveCount(100);
  await page.getByRole("button", { name: "Older traces" }).click();
  await expect(traceRows(page)).toHaveCount(120);
  await expect(page.getByText("That is all 120 traces that are kept.")).toBeVisible();
  const ids = await traceRows(page).evaluateAll((rs) => rs.map((r) => (r as HTMLElement).dataset.trace));
  expect(new Set(ids).size).toBe(120);
});

test("filters: service, span name, errors, duration and time; they are in the address, and clear", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 120);
  await app.login(TEL);
  await expect(traceRows(page)).toHaveCount(50);
  await page.getByLabel("Service").fill("db-worker");
  await expect(page).toHaveURL(/service=db-worker/);
  await expect(traceRows(page).first()).toBeVisible();
  await page.getByLabel("Span name contains").fill("pg.exec");
  await expect(page).toHaveURL(/name=pg\.exec/);
  await page.getByLabel("Only traces with an error").check();
  await expect(page).toHaveURL(/errors=1/);
  await expect(page.locator("tr.trace-row")).toHaveCount(17); // every 7th of 120 begins at 2
  await expect(page.locator("tr.trace-row:not(.error)")).toHaveCount(0);
  const q = (await calls(page)).filter((c) => c.kind === "traces").at(-1)!.search;
  expect(q).toContain("service=db-worker");
  expect(q).toContain("errors=true");
  await page.getByLabel("At least (ms)").fill("100000");
  await expect(page.getByRole("status", { name: "Traces" })).toContainText("No trace matches these filters");
  await page.getByRole("button", { name: "Clear filters" }).click();
  await expect(traceRows(page)).toHaveCount(50);
  await page.getByLabel("Started").selectOption("15m");
  await expect(page).toHaveURL(/range=15m/);
  await expect.poll(() => traceRows(page).count()).toBeGreaterThanOrEqual(28); // one every 30 seconds
  expect(await traceRows(page).count()).toBeLessThanOrEqual(31);
  // the view in the address is the view: a reload brings it back
  await page.getByLabel("At least (ms)").fill("1000");
  await expect(page).toHaveURL(/min=1000/);
  await page.reload();
  await expect(page.getByLabel("At least (ms)")).toHaveValue("1000");
  await expect(page.getByLabel("Started")).toHaveValue("15m");
});

test("a trace is a waterfall: a tree of spans on a time axis, errors marked in more than colour, the details of a span beside it", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 120);
  await app.login(`${TEL}?trace=${tid(2)}`);
  const wf = page.getByTestId("waterfall");
  await expect(wf.locator("li.wf-row")).toHaveCount(6);
  await expect(page.getByTestId("trace-id")).toHaveText(tid(2));
  await expect(page.getByTestId("trace-view")).toContainText(/\d errors?/);
  // the tree: the root, then its children, the grandchild under its parent
  const names = await wf.locator(".wf-text").allInnerTexts();
  expect(names).toEqual(["GET /orders", "auth.check", "db.query", "pg.exec", "cache.get", "render"]);
  expect(await wf.locator("li.wf-row").evaluateAll((rs) => rs.map((r) => (r as HTMLElement).dataset.depth))).toEqual([
    "0",
    "1",
    "1",
    "2",
    "1",
    "1",
  ]);
  // an error is a mark with a name, not only a colour
  const err = wf.locator("li.wf-row[data-error]");
  await expect(err).toHaveCount(2);
  await expect(err.first().locator(".wf-errmark")).toHaveAttribute("title", /status is error/);
  await expect(err.first().getByRole("button", { name: /error/ }).first()).toBeVisible();
  // bars lie on the axis: the child begins after the root and ends within it
  const geo = await wf
    .locator(".wf-bar")
    .evaluateAll((bs) =>
      bs.map((b) => [parseFloat((b as HTMLElement).style.left), parseFloat((b as HTMLElement).style.width)]),
    );
  expect(geo[0]![0]).toBe(0);
  expect(geo[0]![1]).toBeCloseTo(100, 0);
  for (const [l, w] of geo.slice(1)) expect(l! + w!).toBeLessThanOrEqual(100.5);
  // a span opens its details
  await wf.getByRole("button", { name: /^pg\.exec/ }).click();
  const d = page.getByTestId("span-details");
  await expect(d).toContainText("deadlock detected");
  await expect(d).toContainText("http.route");
  await expect(d).toContainText("exception");
  await expect(d).toContainText("Added by the daemon");
  await expect(d).toContainText("wei.machine");
  await expect(page).toHaveURL(/span=[0-9a-f]{16}/);
  await d.getByRole("button", { name: "Close" }).click();
  await expect(d).toHaveCount(0);
  // folding hides what is under a span; the keys move between spans
  await wf.getByRole("button", { name: /^Fold db\.query/ }).click();
  await expect(wf.locator("li.wf-row")).toHaveCount(5);
  await wf.getByRole("button", { name: /^Unfold db\.query/ }).click();
  await wf.getByRole("button", { name: /^GET \/orders/ }).focus();
  await page.keyboard.press("ArrowDown");
  await expect(wf.getByRole("button", { name: /^auth\.check/ })).toBeFocused();
});

test("a trace with a span whose parent is missing, one that is fourteen levels deep, and one that was never sent", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 120);
  await app.login(`${TEL}?trace=${tid(3)}`);
  const wf = page.getByTestId("waterfall");
  await expect(wf.getByText("parent missing")).toBeVisible();
  await expect(wf.locator("li.wf-row")).toHaveCount(7);
  await page.goto(`${TEL}?trace=${tid(5)}`);
  await expect(wf.locator("li.wf-row")).toHaveCount(6 + 14);
  await expect(wf.locator(".wf-depth").first()).toBeVisible(); // past the indent that fits: the depth is a number
  expect(await clippedContent(page)).toEqual([]);
  await page.goto(`${TEL}?trace=${"0".repeat(32)}`);
  await expect(page.getByRole("status", { name: "The trace" })).toContainText("has no spans of the trace");
  await page.goto(`${TEL}?trace=notatrace`);
  await expect(traceTable(page)).toBeVisible(); // not an id: the list
});

test("the log lines of a trace are one press away, in the Logs tab filtered by the trace, and back", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 120);
  await page.request.post("/__mock/logs/scenario", {
    data: { env: "shop", machine: "web", scenario: "following", n: 3000 },
  });
  await app.login(`${TEL}?trace=${tid(3)}`);
  await page.getByRole("link", { name: "Log lines of this trace" }).click();
  await expect(page).toHaveURL(new RegExp(`/machines/web/logs\\?trace=${tid(3)}`));
  await expect(page.getByTestId("log-trace-filter")).toContainText(tid(3));
  const grid = page.getByRole("grid", { name: "Log lines" });
  await expect(grid.getByRole("row").first()).toBeVisible();
  const n = await grid.getByRole("row").count();
  expect(n).toBeGreaterThan(0);
  expect(n).toBeLessThan(10);
  expect((await logCalls(page)).some((c) => c.kind === "query" && c.search.includes(`trace=${tid(3)}`))).toBe(true);
  // a line says where it came from and has the way back
  await grid.getByRole("row").first().click();
  const dlg = page.getByRole("dialog", { name: "Log line" });
  await expect(dlg.getByTestId("log-trace")).toHaveText(tid(3));
  await expect(dlg).toContainText("An application, over OpenTelemetry");
  await dlg.getByRole("button", { name: "Open the trace" }).click();
  await expect(page).toHaveURL(new RegExp(`/machines/web/telemetry\\?trace=${tid(3)}`));
  await expect(page.getByTestId("waterfall")).toBeVisible();
  // from a line of the Logs tab to "only this trace" and to every line again
  await page.goto("/environments/shop/machines/web/logs?source=otlp");
  await page.getByRole("grid", { name: "Log lines" }).getByRole("row").first().click();
  await page.getByRole("dialog", { name: "Log line" }).getByRole("button", { name: "Only this trace" }).click();
  await expect(page).toHaveURL(/trace=7ace/);
  await page.getByRole("button", { name: "Show every line" }).click();
  await expect(page).not.toHaveURL(/trace=/);
});

test("everything a machine says is text: markup, escapes and overrides are marked, a long value says it was cut, nothing is a link", async ({
  page,
  app,
}) => {
  await scenario(page, "hostile");
  await app.login(TEL);
  await expect(traceRows(page).first()).toBeVisible();
  await page.getByLabel("Span name contains").fill("gnp");
  const row = traceRows(page).first();
  await expect(row).toContainText("<img src=x onerror=alert(1)>");
  await expect(row.locator(".log-mark").first()).toBeVisible();
  await expect(page.locator("main img, main script")).toHaveCount(0);
  await row.getByRole("button").click();
  const wf = page.getByTestId("waterfall");
  await wf.getByRole("button", { name: /^<img/ }).first().click();
  const d = page.getByTestId("span-details");
  await expect(d).toContainText("<script>alert(1)</script>");
  await expect(d.locator(".log-mark").first()).toBeVisible();
  await expect(d.locator(".tag", { hasText: "cut" }).first()).toBeVisible();
  await expect(d.locator("a, img, script, iframe")).toHaveCount(0);
  await expect(page.locator("main a[href*='evil.example']")).toHaveCount(0);
  expect(await page.evaluate(() => (window as unknown as { __x?: number }).__x)).toBeUndefined();
  expect(await clippedContent(page)).toEqual([]);
});

test("metrics: the names with kind, unit and series; a chart of the one chosen, a gap as a gap, the time, a label, and a table", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 20);
  await app.login(TEL);
  await page.getByRole("button", { name: "Metrics", exact: true }).click();
  await expect(page).toHaveURL(/view=metrics/);
  const table = page.getByRole("table", { name: "Metrics" });
  await expect(table.locator("tbody tr")).toHaveCount(5);
  await expect(table.getByRole("row", { name: /queue\.depth/ })).toContainText("gauge");
  await expect(table.getByRole("row", { name: /http\.server\.request\.duration/ })).toContainText("histogram");
  await page.getByLabel("Find a metric").fill("queue");
  await expect(table.locator("tbody tr")).toHaveCount(1);
  await page.getByRole("button", { name: "Chart queue.depth" }).click();
  await expect(page).toHaveURL(/metric=queue\.depth/);
  const chart = page.getByTestId("metric-chart");
  await expect(chart).toBeVisible();
  // two series, and each is drawn in two runs: a quarter of an hour with no figure is a gap
  await expect(chart.locator("g[data-series]")).toHaveCount(2);
  await expect(chart.locator("g[data-series] path.mc-line")).toHaveCount(4);
  await expect(chart.getByRole("list", { name: "Series" })).toContainText("queue=emails");
  // the crosshair reads the figures
  const plot = chart.getByRole("group", { name: /^queue\.depth/ });
  await plot.focus();
  await page.keyboard.press("End");
  await expect(page.getByTestId("metric-readout")).toContainText(/^At \d{1,2}:\d\d:\d\d\.\d{3}(?:\s?[AP]M)?: queue=/);
  await expect(page.getByTestId("metric-tip")).toBeVisible();
  // a label narrows it; the label is in the address
  await page.getByLabel("Only series with the label").fill("queue=emails");
  await page.getByRole("button", { name: "Add", exact: true }).click();
  await expect(chart.locator("g[data-series]")).toHaveCount(1);
  expect(decodeURIComponent((await calls(page)).filter((c) => c.kind === "metrics/range").at(-1)!.search)).toContain(
    "label=queue=emails",
  );
  await page.getByRole("button", { name: "Remove the label queue=emails" }).click();
  await expect(chart.locator("g[data-series]")).toHaveCount(2);
  // another time asks again
  await page.getByRole("button", { name: "6 hours" }).click();
  await expect(page).toHaveURL(/mrange=6h/);
  await expect
    .poll(async () => decodeURIComponent((await calls(page)).filter((c) => c.kind === "metrics/range").at(-1)!.search))
    .toContain("step_ms=");
  await chart.getByRole("button", { name: "Table" }).click();
  await expect(page.getByRole("region", { name: /as a table/ })).toContainText("queue=invoices");
});

test("a histogram is its mean, and the page says why there are no percentiles; a sum is drawn as it was sent", async ({
  page,
  app,
}) => {
  await scenario(page, "data", 20);
  await app.login(`${TEL}?view=metrics&metric=http.server.request.duration`);
  const chart = page.getByTestId("metric-chart");
  await expect(chart.locator("g[data-series]")).toHaveCount(3);
  await expect(chart).toContainText("no percentiles are drawn");
  await expect(page.getByTestId("metrics")).toContainText("a spread of measurements");
  await chart.getByRole("button", { name: "Table" }).click();
  await expect(page.getByRole("region", { name: /as a table/ })).toContainText("Observations");
  await page.goto(`${TEL}?view=metrics&metric=http.server.request.count`);
  await expect(page.getByTestId("metrics")).toContainText("a total that counts up");
  await page.goto(`${TEL}?view=metrics&metric=no.such.metric`);
  await expect(page.getByRole("status", { name: "The series" })).toContainText("no metric of that name");
});

test("what the limits left out is said in words; stopped, Windows, port taken and a store with no telemetry each say what it is", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/Failed to load resource/); // the 501 of a daemon that takes no telemetry is the point
  await scenario(page, "dropped");
  await app.login(TEL);
  await expect(page.getByTestId("telemetry-dropped")).toContainText("12 requests came too fast");
  await expect(page.getByTestId("telemetry-dropped")).toContainText("41 attributes were left out");
  await expect(page.getByTestId("telemetry-taken")).toContainText("requests:");
  await scenario(page, "waiting");
  await page.reload();
  await expect(state(page)).toContainText("Waiting for the machine: the machine is not running");
  await expect(traceRows(page).first()).toBeVisible(); // what was kept is readable
  await scenario(page, "unsupported");
  await page.reload();
  await expect(state(page)).toContainText("not supported for this machine");
  await expect(sw(page)).toBeDisabled();
  await expect(traceTable(page)).toHaveCount(0);
  await scenario(page, "failing");
  await page.reload();
  await expect(state(page)).toContainText("127.0.0.1:4318 is in use");
  await scenario(page, "nostore");
  await page.reload();
  await expect(page.getByText("This daemon doesn't take telemetry from machines")).toBeVisible();
  await expect(sw(page)).toHaveCount(0);
});

test("a machine that is stopped has the tab, and what it says", async ({ page, app }) => {
  await app.login("/environments/blog/machines/site/telemetry");
  await expect(sw(page)).toHaveAttribute("aria-checked", "false");
  await sw(page).click();
  await expect(state(page)).toContainText("Waiting for the machine");
});

test("the AI clients page offers observation with its warning, and puts it in the command", async ({ page, app }) => {
  await app.login("/ai");
  await page.getByRole("button", { name: "How to connect", exact: true }).click();
  await page.getByRole("radio", { name: /Somewhere else, or wants a URL/ }).check();
  const obs = page.getByRole("checkbox", {
    name: /Observation: read logs, traces and metrics/,
  });
  await expect(obs).not.toBeChecked();
  await expect(obs).toHaveAccessibleDescription(/read what the machines' logs and telemetry hold.*secrets/s);
  await expect(page.getByText(/--allow terminal --expires/)).toBeVisible();
  await obs.check();
  await expect(page.getByText(/--allow terminal,observe --expires/)).toBeVisible();
  await page.getByRole("checkbox", { name: /^Terminals$/ }).uncheck();
  await expect(page.getByText(/--allow observe --expires/)).toBeVisible();
});

for (const theme of ["light", "dark"] as const) {
  test(`telemetry views are accessible and fit, ${theme} theme`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await scenario(page, "data", 120);
    await app.login(TEL);
    await expect(traceRows(page).first()).toBeVisible();
    await scan(page, "telemetry traces");
    expect(await clippedContent(page)).toEqual([]);
    await page.screenshot({
      path: `${DIR}/telemetry-traces-${theme}.png`,
      fullPage: true,
    });
    await traceRows(page).nth(2).getByRole("button").click();
    await page
      .getByTestId("waterfall")
      .getByRole("button", { name: /^pg\.exec/ })
      .click();
    await expect(page.getByTestId("span-details")).toBeVisible();
    await scan(page, "telemetry trace");
    expect(await clippedContent(page)).toEqual([]);
    await page.screenshot({
      path: `${DIR}/telemetry-trace-${theme}.png`,
      fullPage: true,
    });
    await page.goto(`${TEL}?view=metrics&metric=queue.depth`);
    await expect(page.getByTestId("metric-chart")).toBeVisible();
    await scan(page, "telemetry metrics");
    expect(await clippedContent(page)).toEqual([]);
    await page.screenshot({
      path: `${DIR}/telemetry-metrics-${theme}.png`,
      fullPage: true,
    });
  });
}

test("a narrow window keeps the waterfall and the chart inside it", async ({ page, app }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await scenario(page, "data", 120);
  await app.login(`${TEL}?trace=${tid(2)}`);
  await expect(page.getByTestId("waterfall")).toBeVisible();
  await page
    .getByTestId("waterfall")
    .getByRole("button", { name: /^pg\.exec/ })
    .click();
  expect(await clippedContent(page)).toEqual([]);
  await page.goto(`${TEL}?view=metrics&metric=queue.depth`);
  await expect(page.getByTestId("metric-chart")).toBeVisible();
  expect(await clippedContent(page)).toEqual([]);
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1),
  ).toBe(true);
});

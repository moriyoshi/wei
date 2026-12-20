import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// What a machine uses: charts on one time axis (processors, memory, network, disk traffic and disk space), the restarts and operations of the
// machine as marks, and the words for everything that is not a line. The daemon's answers come from mock/metrics.mjs, whose
// scenarios (normal, fresh, restart, nodisk, filling, nofs, hostfs, paused, stopped, nearlimit, backoff, noincus, hostile) are told in its head.

const USAGE = "/environments/shop/machines/web";
// The usage is a section of the Overview, and its charts come when it nears the window: this brings it there.
const openUsage = async (app: { login(p?: string): Promise<void> }, page: Page, path = USAGE) => {
  await app.login(path);
  await page.locator("#usage").scrollIntoViewIfNeeded();
};
const CHARTS = ["cpu", "memory", "network", "disk", "space"] as const;

async function scenario(page: Page, name: string, machine = "web", env = "shop") {
  await page.request.post("/__mock/metrics/scenario", {
    data: { env, machine, scenario: name },
  });
}
const chart = (page: Page, id: (typeof CHARTS)[number]) => page.locator(`[data-chart="${id}"]`);
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/metrics/calls")).json()) as {
      calls: {
        kind: string;
        machine?: string;
        machines?: string;
        since?: string;
        step?: string;
        env: string;
      }[];
    }
  ).calls;

test.beforeEach(async ({ app }) => app.reset());

test("Usage is a section of the machine's Overview, and shows five charts with a summary each", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await expect(page.getByRole("tab", { name: "Usage" })).toHaveCount(0);
  await page.locator("#usage").scrollIntoViewIfNeeded();
  await expect(page).toHaveURL(/\/machines\/web$/);
  for (const [id, title] of [
    ["cpu", "Processors in use"],
    ["memory", "Memory"],
    ["network", "Network"],
    ["disk", "Disk"],
    ["space", "Disk space"],
  ] as const) {
    await expect(chart(page, id).getByRole("heading", { name: title })).toBeVisible();
    const plot = chart(page, id).getByRole("group", {
      name: new RegExp(`^${title}\\. `),
    });
    await expect(plot).toBeVisible();
    // the summary: now, the highest and when
    await expect(plot).toHaveAccessibleName(/(Now|, highest) .*highest .* at \d{1,2}:\d\d(?:\s?[AP]M)?/);
  }
  await expect(page.getByRole("button", { name: "1 hour" })).toHaveAttribute("aria-pressed", "true");
});

test("each chart has one unit on its axis, and the lines of a chart are of that unit", async ({ page, app }) => {
  await openUsage(app, page);
  const ticks = async (id: (typeof CHARTS)[number]) =>
    (await chart(page, id).locator(".usage-tick").allTextContents()).filter((t) => t !== "0");
  await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  expect(await ticks("cpu")).toEqual(expect.arrayContaining([expect.stringMatching(/^\d+(\.\d+)?$/)]));
  for (const t of await ticks("memory")) expect(t).toMatch(/ MiB$/);
  for (const id of ["network", "disk"] as const) for (const t of await ticks(id)) expect(t).toMatch(/ [KMG]?i?B\/s$/);
  // space is bytes (not a rate), up to the size of the file system
  expect(await ticks("space")).toEqual(["16 GiB", "32 GiB"]);
  // two lines in the charts of two; the legend names them, and a line of one chart is of one colour
  await expect(chart(page, "network").getByRole("list", { name: "Key" })).toContainText("Received");
  await expect(chart(page, "network").getByRole("list", { name: "Key" })).toContainText("Sent");
  await expect(chart(page, "memory").getByRole("list", { name: "Key" })).toContainText("Cache");
  await expect(chart(page, "memory").getByRole("list", { name: "Key" })).toContainText(/Limit 2\.0 GiB/);
  // 2 GiB is far above what this machine uses (a few hundred MiB): the line would flatten the others, so the limit is a note
  await expect(chart(page, "memory").locator("svg.usage-svg .usage-limit")).toHaveCount(0);
  await expect(chart(page, "memory").getByTestId("usage-readout")).toContainText("Limit 2.0 GiB");
});

test("one crosshair on all five charts, with the tooltip in the chart that is pointed at", async ({ page, app }) => {
  await openUsage(app, page);
  const net = chart(page, "network").locator(".usage-hit");
  await expect(net).toBeVisible();
  const box = (await net.boundingBox())!;
  await page.mouse.move(box.x + box.width * 0.4, box.y + box.height / 2);
  for (const id of CHARTS) await expect(chart(page, id).locator(".usage-cursor")).toHaveCount(1);
  const xs = await Promise.all(CHARTS.map((id) => chart(page, id).locator(".usage-cursor").getAttribute("x1")));
  expect(new Set(xs).size).toBe(1);
  await expect(page.getByTestId("usage-tip")).toHaveCount(1);
  await expect(chart(page, "network").getByTestId("usage-tip")).toBeVisible();
  await expect(chart(page, "network").getByTestId("usage-tip")).toContainText(/Received/);
  await expect(chart(page, "network").getByTestId("usage-tip")).toContainText(/Sent/);
  // the others say what they were at that time, in their header
  for (const id of ["cpu", "memory", "disk", "space"] as const)
    await expect(chart(page, id).getByTestId("usage-readout")).toHaveText(/^At \d{1,2}:\d\d:\d\d(?:\s?[AP]M)?: /);
  await page.mouse.move(box.x - 200, box.y - 100);
  await expect(page.locator(".usage-cursor")).toHaveCount(0);
  await expect(page.getByTestId("usage-tip")).toHaveCount(0);
});

test("the keyboard moves the crosshair, announces it, and lets go with Escape", async ({ page, app }) => {
  await openUsage(app, page);
  const cpu = chart(page, "cpu").getByRole("group", {
    name: /^Processors in use/,
  });
  await cpu.focus();
  await expect(chart(page, "cpu").locator(".usage-cursor")).toHaveCount(0);
  await page.keyboard.press("ArrowLeft");
  const readout = chart(page, "cpu").getByTestId("usage-readout");
  await expect(readout).toHaveText(/^At \d{1,2}:\d\d:\d\d(?:\s?[AP]M)?: \d\.\d\d\.$/);
  await expect(readout).toHaveAttribute("aria-live", "polite");
  const first = await readout.textContent();
  await page.keyboard.press("ArrowLeft");
  await expect(readout).not.toHaveText(first!);
  await page.keyboard.press("Home");
  const x0 = Number(await chart(page, "cpu").locator(".usage-cursor").getAttribute("x1"));
  await page.keyboard.press("End");
  const x1 = Number(await chart(page, "cpu").locator(".usage-cursor").getAttribute("x1"));
  expect(x1).toBeGreaterThan(x0 + 100);
  // the other charts follow the same crosshair
  await expect(chart(page, "memory").locator(".usage-cursor")).toHaveAttribute("x1", String(x1));
  await page.keyboard.press("Escape");
  await expect(page.locator(".usage-cursor")).toHaveCount(0);
  await expect(readout).toHaveAttribute("aria-live", "off");
  await expect(readout).toHaveText(/^(Now )?\d\.\d\d, highest \d\.\d\d at \d{1,2}:\d\d(?:\s?[AP]M)?\./);
});

test("a table is behind a button, with a row for each time and 'no figure' for a gap", async ({ page, app }) => {
  await scenario(page, "restart");
  await openUsage(app, page);
  const c = chart(page, "cpu");
  await expect(c.locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  await expect(c.getByRole("table")).toHaveCount(0);
  const btn = c.getByRole("button", { name: "Table" });
  await expect(btn).toHaveAttribute("aria-expanded", "false");
  await btn.click();
  await expect(btn).toHaveAttribute("aria-expanded", "true");
  await expect(btn).toHaveText("Table");
  const table = c.getByRole("table");
  await expect(table.locator("thead th")).toHaveText(["Time", "In use"]);
  expect(await table.locator("tbody tr").count()).toBeGreaterThan(200);
  await expect(table.getByRole("cell", { name: "no figure" }).first()).toBeVisible();
  await expect(c.getByRole("region", { name: "Processors in use, as a table" })).toBeVisible();
  await btn.click();
  await expect(c.getByRole("table")).toHaveCount(0);
});

test("a restart breaks the line: a gap is not joined, and the restart is a mark with a name", async ({ page, app }) => {
  await scenario(page, "restart");
  await openUsage(app, page);
  const cpu = chart(page, "cpu");
  await expect(cpu.locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  expect(await cpu.locator("path.usage-line").count(), "the line is in two parts").toBe(2);
  // a part of a line is a run of points that are joined; no two parts touch
  const ds = await cpu.locator("path.usage-line").evaluateAll((ps) => ps.map((p) => p.getAttribute("d")!));
  const lastX = (d: string) => Number([...d.matchAll(/L([\d.]+) /g)].at(-1)![1]);
  const firstX = (d: string) => Number(/^M([\d.]+) /.exec(d)![1]);
  expect(firstX(ds[1]!) - lastX(ds[0]!), "a gap between the parts").toBeGreaterThan(3);
  const events = page.getByTestId("usage-events");
  await expect(events.getByRole("button")).toHaveCount(4);
  await expect(
    events.getByRole("button", {
      name: /^The machine restarted, \d{1,2}:\d\d:\d\d(?:\s?[AP]M)?$/,
    }),
  ).toHaveCount(1);
  await expect(
    events.getByRole("button", {
      name: /^Provision, finished, \d{1,2}:\d\d:\d\d(?:\s?[AP]M)?, took 2m 0s$/,
    }),
  ).toHaveCount(1);
  await expect(events.getByRole("button", { name: /^Snapshot save, failed, / })).toHaveCount(1);
  // a thin hairline at the time of each, on every chart
  for (const id of CHARTS) await expect(chart(page, id).locator(".usage-event")).toHaveCount(4);
});

test("the marks have names on hover and on focus, and are one stop for the keyboard", async ({ page, app }) => {
  await scenario(page, "restart");
  await openUsage(app, page);
  const events = page.getByTestId("usage-events");
  const marks = events.getByRole("button");
  await expect(marks).toHaveCount(4);
  await marks.nth(1).hover();
  await expect(page.getByTestId("usage-mark-tip")).toContainText(/Snapshot save, failed/);
  await page.mouse.move(0, 0);
  await expect(page.getByTestId("usage-mark-tip")).toHaveCount(0);
  // only one of them is in the order of tabs
  await expect(events.locator("button[tabindex='0']")).toHaveCount(1);
  await expect(events.locator("button[tabindex='-1']")).toHaveCount(3);
  await marks.first().focus();
  await expect(page.getByTestId("usage-mark-tip")).toContainText("Provision, finished");
  await page.keyboard.press("ArrowRight");
  await expect(page.getByTestId("usage-mark-tip")).toContainText("Snapshot save, failed");
  await expect(marks.nth(1)).toBeFocused();
  await page.keyboard.press("End");
  await expect(page.getByTestId("usage-mark-tip")).toContainText(/Up, finished|restarted/);
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("usage-mark-tip")).toHaveCount(0);
});

test("a fresh machine has two points, and says from when there are figures", async ({ page, app }) => {
  await scenario(page, "fresh");
  await openUsage(app, page);
  await expect(page.getByTestId("usage-since")).toContainText(
    /^Figures begin at \d{1,2}:\d\d(?:\s?[AP]M)?: the daemon began to keep them then/,
  );
  const cpu = chart(page, "cpu");
  await expect(cpu.locator("path.usage-line")).toHaveCount(1);
  await cpu.getByRole("button", { name: "Table" }).click();
  const rows = cpu.getByRole("table").locator("tbody tr");
  // the hour has points all through, but only the last two have a figure: the rest are not zeros
  await expect(rows.filter({ hasText: "no figure" })).not.toHaveCount(0);
  expect(await rows.filter({ hasNotText: "no figure" }).count()).toBeLessThanOrEqual(3);
  expect(await rows.filter({ hasNotText: "no figure" }).count()).toBeGreaterThanOrEqual(1);
  // the time before is shaded, and is no line
  await expect(cpu.locator(".usage-nohistory")).toHaveCount(1);
});

// A machine that came up seconds ago has figures in the minute it is in, and that minute is not over: the day by the minute has
// them whatever second of the minute it is (the daemon's store gives the step that is not over, with what there is of it).
for (const second of [3, 29, 31, 58]) {
  test(`24 hours, a machine that came up half a minute ago, ${second} seconds into the minute: its figures are there`, async ({
    page,
    app,
  }) => {
    const T = new Date(`2026-12-17T10:00:${String(second).padStart(2, "0")}Z`);
    await scenario(page, "fresh");
    await page.clock.install({ time: T });
    await page.request.post("/__mock/metrics/clock", {
      data: { now: T.toISOString() },
    });
    await openUsage(app, page);
    await page.getByRole("button", { name: "24 hours" }).click();
    await expect(page.getByRole("button", { name: "24 hours" })).toHaveAttribute("aria-pressed", "true");
    const cpu = chart(page, "cpu");
    await expect(cpu.locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
    await expect(cpu.getByTestId("usage-readout")).toHaveText(/highest \d\.\d\d at /);
    await expect(page.getByText("There are no figures for this yet.")).toHaveCount(0);
  });
}

test("a figure that Incus does not give says why where its chart would be, as a note and not as an error", async ({
  page,
  app,
}) => {
  await scenario(page, "nodisk");
  await openUsage(app, page);
  const disk = chart(page, "disk");
  await expect(disk.getByRole("heading", { name: "Disk" })).toBeVisible();
  await expect(disk.getByTestId("usage-empty")).toHaveText(
    "Incus gives no disk figures for a virtual machine that has no Incus agent.",
  );
  await expect(disk.locator("svg")).toHaveCount(0);
  await expect(disk.getByRole("alert")).toHaveCount(0);
  await expect(page.locator(".usage-body").getByRole("alert")).toHaveCount(0);
  // the others still draw
  await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  // the colour of the note is the colour of other small print, not an error's
  const [note, muted] = await Promise.all([
    disk.getByTestId("usage-empty").evaluate((e) => getComputedStyle(e).color),
    page.getByTestId("usage-meta").evaluate((e) => getComputedStyle(e).color),
  ]);
  expect(note).toBe(muted);
});

test("a stopped machine says so once, not five times, and has no charts", async ({ page, app }) => {
  await openUsage(app, page, "/environments/blog/machines/site");
  await expect(page.getByTestId("usage-empty")).toHaveCount(1);
  await expect(page.getByTestId("usage-empty")).toHaveText("The machine is not running.");
  await expect(page.getByRole("status", { name: "What is measured" })).toHaveText(
    "No machine is running, so nothing is being measured.",
  );
  await expect(page.locator(".usage-plot")).toHaveCount(0);
});

test("a machine that was never created is not asked about", async ({ page, app }) => {
  await openUsage(app, page, "/environments/lab/machines/build");
  await expect(page.getByText("This machine hasn't been created yet, so there is nothing to measure.")).toBeVisible();
  expect((await calls(page)).filter((c) => c.kind === "machine" && c.machine === "build")).toEqual([]);
});

const STATES: [string, RegExp, string][] = [
  [
    "paused",
    /^Measuring is paused: reading the figures would stall the machine, which is writing to its disk\.$/,
    "paused",
  ],
  ["backoff", /^Incus is slow to answer, so a sample is taken only every 60 seconds for now\.$/, "backing_off"],
  ["noincus", /^Incus can't be reached, so nothing is being measured\.$/, "no_incus"],
];
for (const [name, text, state] of STATES) {
  test(`the sampler's state "${state}" is told in words, and is not an error`, async ({ page, app }) => {
    await scenario(page, name);
    await openUsage(app, page);
    const s = page.getByRole("status", { name: "What is measured" });
    await expect(s).toHaveText(text);
    await expect(s).toHaveAttribute("data-state", state);
    await expect(page.locator(".usage-body").getByRole("alert")).toHaveCount(0);
  });
}

test("a paused sampler leaves the last figures, and says there is no 'now'", async ({ page, app }) => {
  await scenario(page, "paused");
  await openUsage(app, page);
  const cpu = chart(page, "cpu");
  await expect(cpu.locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  await expect(cpu.getByTestId("usage-readout")).toHaveText(
    /no figure now, highest \d\.\d\d at \d{1,2}:\d\d(?:\s?[AP]M)?\./,
  );
});

test("a limit nearly reached is on the chart, with the figures against it", async ({ page, app }) => {
  await scenario(page, "nearlimit");
  await openUsage(app, page);
  const mem = chart(page, "memory");
  await expect(mem.locator("svg.usage-svg .usage-limit").first()).toBeAttached();
  await expect(mem.locator(".usage-limit-text")).toHaveText("limit 2.0 GiB");
  await expect(mem.getByTestId("usage-readout")).toHaveText(
    /Now used 1\.\d GiB, highest 1\.\d GiB at \d{1,2}:\d\d(?:\s?[AP]M)?; cache 100 MiB, highest 100 MiB at \d{1,2}:\d\d(?:\s?[AP]M)?\. Limit 2\.0 GiB\.$/,
  );
  const cpu = chart(page, "cpu");
  await expect(cpu.locator(".usage-limit-text")).toHaveText("limit 2.00");
  // the line is close under the limit line: within a fifth of the plot
  const [lim, line] = await Promise.all([
    cpu.locator("line.usage-limit").first().getAttribute("y1"),
    cpu
      .locator("path.usage-line")
      .first()
      .evaluate((p) => Number(/M[\d.]+ ([\d.]+)/.exec(p.getAttribute("d")!)![1])),
  ]);
  expect(Math.abs(line - Number(lim))).toBeLessThan(25);
});

test("24 hours: the mean with the highest as a band, from the one request for the day", async ({ page, app }) => {
  await openUsage(app, page);
  const cpu = chart(page, "cpu");
  await expect(cpu.locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  await expect(cpu.locator(".usage-band")).toHaveCount(0);
  await page.getByRole("button", { name: "24 hours" }).click();
  await expect(page.getByRole("button", { name: "24 hours" })).toHaveAttribute("aria-pressed", "true");
  await expect(cpu.locator(".usage-band").first()).toBeVisible();
  await expect(cpu.locator(".usage-wash")).toHaveCount(0);
  await expect(cpu.getByTestId("usage-readout")).toHaveText(
    /highest \d\.\d\d at (Mon|Tue|Wed|Thu|Fri|Sat|Sun) \d{1,2}:\d\d(?:\s?[AP]M)?/,
  );
  const last = (await calls(page)).filter((c) => c.kind === "machine").at(-1)!;
  expect(last.step).toBe("60");
  expect(Date.parse(last.since!)).toBeLessThan(Date.now() - 23 * 3600_000);
  await cpu.getByRole("button", { name: "Table" }).click();
  await expect(cpu.getByRole("table").locator("thead th")).toHaveText(["Time", "In use", "In use, highest"]);
  // the day's tooltip names the highest of the step beside the mean
  const box = (await cpu.locator(".usage-hit").boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + 20);
  await expect(cpu.getByTestId("usage-tip")).toContainText(/highest/);
});

test("the axes are on the same times, so that a mark is at one place on all five charts", async ({ page, app }) => {
  await scenario(page, "restart");
  await openUsage(app, page);
  const xs = await Promise.all(CHARTS.map((id) => chart(page, id).locator(".usage-event").first().getAttribute("x1")));
  expect(new Set(xs).size).toBe(1);
  const widths = await Promise.all(CHARTS.map((id) => chart(page, id).locator("svg.usage-svg").getAttribute("width")));
  expect(new Set(widths).size).toBe(1);
});

test("what comes from the machine's side is text: reasons with markup and control characters", async ({
  page,
  app,
}) => {
  await scenario(page, "hostile");
  await openUsage(app, page);
  await expect(page.getByRole("status", { name: "What is measured" })).toContainText("<img src=x onerror=alert(1)>");
  await expect(page.locator(".usage-body img")).toHaveCount(0);
  const disk = chart(page, "disk");
  await expect(disk.getByTestId("usage-empty")).toContainText("<b>bold</b>");
  await expect(page.locator(".usage-body b")).toHaveCount(0);
  const all = await page.locator(".usage-body").innerText();
  expect(all).not.toMatch(/[\u0000-\u0008\u202e]/);
  expect(all.length).toBeLessThan(4000);
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  expect(await clippedContent(page)).toEqual([]);
});

test("a daemon that does not keep figures says so, and is not asked again", async ({ page, app, allow }) => {
  allow.console.push(/501/);
  await page.request.post("/__mock/metrics/unkept", { data: { on: true } });
  await openUsage(app, page);
  await expect(page.getByText("This daemon doesn't keep figures of what machines use.")).toBeVisible();
  const n = (await calls(page)).length;
  expect(n).toBe(1);
});

test("the page makes no motion of its own", async ({ page, app }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await openUsage(app, page);
  await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  const box = (await chart(page, "cpu").locator(".usage-hit").boundingBox())!;
  await page.mouse.move(box.x + 50, box.y + 20);
  const animations = await page.evaluate(
    () =>
      document.getAnimations().filter((a) => (a.effect as KeyframeEffect | null)?.target?.closest?.(".usage")).length,
  );
  expect(animations).toBe(0);
});

// ---- how it asks -----------------------------------------------------------------------------------------------------------

test.describe("polling", () => {
  const T = new Date("2026-12-17T10:00:07Z");
  async function begin(page: Page, app: { login(p?: string): Promise<void> }) {
    await page.clock.install({ time: T });
    await page.request.post("/__mock/metrics/clock", {
      data: { now: T.toISOString() },
    });
    await openUsage(app, page);
    await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  }
  const machineCalls = async (page: Page) => (await calls(page)).filter((c) => c.kind === "machine");

  test("the first request is for the hour; the next ones only for the new part, every 15 seconds", async ({
    page,
    app,
  }) => {
    await begin(page, app);
    let cs = await machineCalls(page);
    expect(cs).toHaveLength(1);
    expect(cs[0]).toMatchObject({ since: "", step: "15" });
    await page.request.post("/__mock/metrics/clock", { data: { advance: 15 } });
    await page.clock.runFor(15_500);
    await expect.poll(async () => (await machineCalls(page)).length).toBe(2);
    cs = await machineCalls(page);
    expect(cs[1]!.step).toBe("15");
    // from the last step that was kept: a step before the end of the first answer
    const since = Date.parse(cs[1]!.since!) / 1000;
    expect(since).toBeGreaterThan(Date.parse(T.toISOString()) / 1000 - 40);
    expect(since).toBeLessThanOrEqual(Date.parse(T.toISOString()) / 1000);
    // the chart moved on: the window is still an hour and the figures joined without a hole
    await chart(page, "cpu").getByRole("button", { name: "Table" }).click();
    const rows = await chart(page, "cpu").getByRole("table").locator("tbody tr").count();
    expect(rows).toBeGreaterThanOrEqual(240);
    expect(rows).toBeLessThanOrEqual(242);
    await expect(chart(page, "cpu").locator("path.usage-line")).toHaveCount(1);
  });

  test("nothing is asked while the page is hidden, and the figures are brought up to date when it is shown", async ({
    page,
    app,
  }) => {
    await begin(page, app);
    const hide = (hidden: boolean) =>
      page.evaluate((h) => {
        Object.defineProperty(document, "visibilityState", {
          configurable: true,
          get: () => (h ? "hidden" : "visible"),
        });
        Object.defineProperty(document, "hidden", {
          configurable: true,
          get: () => h,
        });
        document.dispatchEvent(new Event("visibilitychange"));
      }, hidden);
    await hide(true);
    const n = (await machineCalls(page)).length;
    await page.request.post("/__mock/metrics/clock", {
      data: { advance: 120 },
    });
    await page.clock.runFor(120_000);
    await page.waitForTimeout(200);
    expect((await machineCalls(page)).length, "nothing while it is hidden").toBe(n);
    await hide(false);
    await expect.poll(async () => (await machineCalls(page)).length).toBe(n + 1);
    const last = (await machineCalls(page)).at(-1)!;
    expect(last.since, "only what is new").not.toBe("");
  });

  test("the stated interval is kept: a sampler that backs off is asked less often", async ({ page, app }) => {
    await scenario(page, "backoff");
    await begin(page, app);
    const n = (await machineCalls(page)).length;
    await page.request.post("/__mock/metrics/clock", { data: { advance: 30 } });
    await page.clock.runFor(30_000);
    await page.waitForTimeout(200);
    expect((await machineCalls(page)).length, "not after 30 seconds").toBe(n);
    await page.request.post("/__mock/metrics/clock", { data: { advance: 40 } });
    await page.clock.runFor(31_000);
    await expect.poll(async () => (await machineCalls(page)).length).toBe(n + 1);
  });

  test("leaving the Overview stops it", async ({ page, app }) => {
    await begin(page, app);
    await page.getByRole("tab", { name: "Snapshots" }).click();
    await expect(page.getByRole("tab", { name: "Snapshots" })).toHaveAttribute("aria-selected", "true");
    const n = (await machineCalls(page)).length;
    await page.clock.runFor(60_000);
    await page.waitForTimeout(200);
    expect((await machineCalls(page)).length).toBe(n);
  });
});

// ---- the environment's page --------------------------------------------------------------------------------------------------

test.describe("disk space", () => {
  const space = (page: Page) => chart(page, "space");
  const drawn = (page: Page) => space(page).locator("path.usage-line, circle.usage-dot").first();

  test("is a level against the size of the file system: the axis ends at the size, and the words say how full it is", async ({
    page,
    app,
  }) => {
    await openUsage(app, page);
    await expect(drawn(page)).toBeAttached();
    // 40 to 46 % of 32 GiB; the size is the top edge, named by the key and by the top tick
    await expect(space(page).getByTestId("usage-readout")).toHaveText(
      /^Now 1\d\.\d GiB, highest 1\d\.\d GiB at \d{1,2}:\d\d(?:\s?[AP]M)?\. Size 32\.0 GiB, 4\d% full\.$/,
    );
    await expect(space(page).getByRole("list", { name: "Key" })).toContainText("Size 32.0 GiB");
    await expect(space(page).locator(".usage-tick")).toHaveText(["0", "16 GiB", "32 GiB"]);
    await expect(space(page).locator("svg.usage-svg line.usage-limit")).toHaveAttribute("y1", "8");
    await expect(space(page).locator(".usage-limit-text")).toHaveCount(0);
    await expect(space(page).getByRole("group", { name: /^Disk space\. Now 1\d\.\d GiB/ })).toBeVisible();
    // the used line is in the lower half, a level that is well under its size, not scaled up to fill the plot
    const [top, y] = await Promise.all([
      space(page).locator("svg.usage-svg line.usage-limit").getAttribute("y1"),
      drawn(page).evaluate((p) => Number(/M[\d.]+ ([\d.]+)/.exec(p.getAttribute("d")!)![1])),
    ]);
    const plot = (await space(page).locator("svg.usage-svg").boundingBox())!;
    expect(y - Number(top)).toBeGreaterThan((plot.height - 11) * 0.45);
  });

  test("the tooltip and the table say how full it was, and the table has one column", async ({ page, app }) => {
    await openUsage(app, page);
    await expect(drawn(page)).toBeAttached();
    const box = (await space(page).locator(".usage-hit").boundingBox())!;
    await page.mouse.move(box.x + box.width * 0.5, box.y + box.height / 2);
    await expect(space(page).getByTestId("usage-tip")).toContainText(/1\d\.\d GiB\s*Used\s*4\d% of 32\.0 GiB/);
    await expect(space(page).getByTestId("usage-readout")).toHaveText(
      /^At \d{1,2}:\d\d:\d\d(?:\s?[AP]M)?: 1\d\.\d GiB \(4\d% of 32\.0 GiB\)\.$/,
    );
    await page.mouse.move(0, 0);
    await space(page).getByRole("button", { name: "Table" }).click();
    await expect(space(page).getByRole("table").locator("thead th")).toHaveText(["Time", "Used"]);
    await expect(space(page).getByRole("table").locator("tbody tr").first().locator("td")).toHaveText(/^1\d\.\d GiB$/);
  });

  test("a filling disk is a line that runs up to the size, and says so", async ({ page, app }) => {
    await scenario(page, "filling");
    await openUsage(app, page);
    await expect(drawn(page)).toBeAttached();
    await expect(space(page).getByTestId("usage-readout")).toHaveText(/Size 32\.0 GiB, 9[67]% full\.$/);
    const [top, y] = await Promise.all([
      space(page).locator("svg.usage-svg line.usage-limit").getAttribute("y1"),
      drawn(page).evaluate((p) => Number(/([\d.]+)$/.exec(p.getAttribute("d")!)![1])),
    ]);
    // the end of the line is within a tenth of the plot of the size
    const plot = (await space(page).locator("svg.usage-svg").boundingBox())!;
    expect(y - Number(top)).toBeLessThan(plot.height * 0.1);
    // over a day it climbs from about half
    await page.getByRole("button", { name: "24 hours" }).click();
    await expect(page.getByRole("button", { name: "24 hours" })).toHaveAttribute("aria-pressed", "true");
    await expect(space(page).locator(".usage-band").first()).toBeVisible();
    const first = await drawn(page).evaluate((p) => Number(/M[\d.]+ ([\d.]+)/.exec(p.getAttribute("d")!)![1]));
    expect(first - Number(top)).toBeGreaterThan(plot.height * 0.3);
  });

  test("a restart does not break its line: a restart does not empty a disk", async ({ page, app }) => {
    await scenario(page, "restart");
    await openUsage(app, page);
    await expect(drawn(page)).toBeAttached();
    // the marks are on it as on the others, but the line goes through: the processors' line is cut in two there
    await expect(space(page).locator(".usage-event").first()).toBeAttached();
    await expect(space(page).locator("path.usage-line")).toHaveCount(1);
    await expect(chart(page, "cpu").locator("path.usage-line")).toHaveCount(2);
  });

  test("an older daemon that gives no such figure has no chart for it, and no empty one", async ({ page, app }) => {
    await scenario(page, "nofs");
    await openUsage(app, page);
    await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
    await expect(page.locator("[data-chart]")).toHaveCount(4);
    await expect(space(page)).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "Disk space" })).toHaveCount(0);
    await expect(page.getByTestId("usage-empty")).toHaveCount(0);
    await expect(page.getByTestId("usage-note")).toHaveCount(0);
  });

  test("when the daemon says why it has none, the chart says it where it would be, as a note", async ({
    page,
    app,
  }) => {
    await scenario(page, "hostfs");
    await openUsage(app, page);
    await expect(space(page).getByRole("heading", { name: "Disk space" })).toBeVisible();
    await expect(space(page).getByTestId("usage-empty")).toHaveText(
      "Incus gives no file system figures for a virtual machine that has no Incus agent.",
    );
    await expect(space(page).locator("svg")).toHaveCount(0);
    await expect(space(page).getByRole("alert")).toHaveCount(0);
    await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
  });

  test("the environment page keeps its four small charts: space is not one of them", async ({ page, app }) => {
    await app.login("/environments/shop");
    const row = page.locator(".mrow[data-state='running']").first();
    await expect(row.getByTestId("usage-chart-cpu").locator(".uchart-value")).toHaveText(/^\d\.\d\d$/);
    await expect(row.locator("[data-testid^='usage-chart-']")).toHaveCount(4);
  });
});

test.describe("environment page", () => {
  test("shows what each running machine uses now in its chart boxes, from one request for all", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    const running = page.locator(".mrow[data-state='running']");
    const cpu = running.getByTestId("usage-chart-cpu").locator(".uchart-value");
    const memory = running.getByTestId("usage-chart-memory").locator(".uchart-value");
    await expect(cpu.first()).toHaveText(/^\d\.\d\d$/);
    await expect(memory.first()).toHaveText(/^\d+ MiB$/);
    // one filled pair per running machine; a machine that doesn't run has empty boxes
    const n = await running.count();
    expect(await cpu.count()).toBe(n);
    await expect(page.locator(".mrow[data-state='running'] [data-testid='usage-spark'][data-ready]")).toHaveCount(n);
    for (const t of await cpu.allTextContents()) expect(t).toMatch(/^\d\.\d\d$/);
    for (const t of await memory.allTextContents()) expect(t).toMatch(/^\d+ MiB$/);
    await expect(
      page.locator(".mrow:not([data-state='running']) [data-testid='usage-chart-cpu'] .uchart-value"),
    ).toHaveText(Array(await page.locator(".mrow:not([data-state='running'])").count()).fill("\u2013"));
    const cs = (await calls(page)).filter((c) => c.kind === "trend");
    expect(cs).toHaveLength(1);
    expect(cs[0]!.step).toBe("30");
    expect((await calls(page)).filter((c) => c.kind === "machine" || c.kind === "environment")).toEqual([]);
  });

  // The figures sit in boxes of a fixed width, beside the badges and the addresses: they never run over a neighbour, however long.
  for (const width of [1280, 1024, 768, 390]) {
    test(`no two texts of a machine's row overlap at ${width}px, with long figures (12.75 processors, 1023 MiB) too`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize({ width, height: 900 });
      for (const machine of ["web", "db", "worker"]) await scenario(page, "big", machine);
      await app.login("/environments/shop");
      await expect(page.locator(".mrow").first()).toBeVisible();
      const first = page.locator(".mrow[data-state='running']").first();
      await expect(first.getByTestId("usage-chart-cpu").locator(".uchart-value")).toHaveText("12.8");
      await expect(first.getByTestId("usage-chart-memory").locator(".uchart-value")).toHaveText("1023 MiB");
      await page.waitForTimeout(300);
      const overlaps = await page.evaluate(() => {
        type R = {
          x: number;
          y: number;
          r: number;
          b: number;
          text: string;
          el: Element;
        };
        const out: string[] = [];
        for (const row of document.querySelectorAll(".mrow")) {
          const rects: R[] = [];
          const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
          for (let n = walk.nextNode(); n; n = walk.nextNode()) {
            const el = n.parentElement!;
            if (!n.textContent!.trim() || el.closest(".sr-only, [hidden]")) continue;
            const range = document.createRange();
            range.selectNodeContents(n);
            for (const c of range.getClientRects())
              if (c.width > 1 && c.height > 1)
                rects.push({
                  x: c.x,
                  y: c.y,
                  r: c.right,
                  b: c.bottom,
                  text: n.textContent!.trim().slice(0, 30),
                  el,
                });
          }
          for (let i = 0; i < rects.length; i++) {
            for (let j = i + 1; j < rects.length; j++) {
              const a = rects[i]!,
                b = rects[j]!;
              if (a.el === b.el) continue;
              const w = Math.min(a.r, b.r) - Math.max(a.x, b.x);
              const h = Math.min(a.b, b.b) - Math.max(a.y, b.y);
              if (w > 1 && h > 1) out.push(`"${a.text}" over "${b.text}" (${Math.round(w)}x${Math.round(h)})`);
            }
          }
        }
        return out;
      });
      expect(overlaps).toEqual([]);
      expect(await clippedContent(page), "the page").toEqual([]);
    });
  }

  test("is asked for once, and shown, on a phone's width too", async ({ page, app }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await app.login("/environments/shop");
    await expect(page.getByTestId("usage-chart-cpu").first().locator(".uchart-value")).toHaveText(/^\d\.\d\d$/);
    await page.waitForTimeout(300);
    expect((await calls(page)).filter((c) => c.kind === "trend")).toHaveLength(1);
  });

  test("a daemon that doesn't keep figures shows none, and is asked once", async ({ page, app, allow }) => {
    allow.console.push(/501/);
    await page.request.post("/__mock/metrics/unkept", { data: { on: true } });
    await app.login("/environments/shop");
    await expect(page.locator(".mrow").first()).toBeVisible();
    await expect.poll(async () => (await calls(page)).filter((c) => c.kind === "trend").length).toBe(1);
    await expect(page.getByTestId("usage-spark")).toHaveCount(0);
    await expect(page.locator(".uchart")).toHaveCount(0);
    await page.waitForTimeout(300);
    expect((await calls(page)).filter((c) => c.kind === "trend")).toHaveLength(1);
    await expect(page.locator(".toast-region.top")).toHaveText("");
  });
});

// ---- sizes -----------------------------------------------------------------------------------------------------------------

const SIZES = [
  { width: 360, height: 740 },
  { width: 390, height: 844 },
  { width: 768, height: 900 },
  { width: 1280, height: 720 },
  { width: 1440, height: 900 },
];
for (const size of SIZES) {
  test(`the charts fit at ${size.width}x${size.height}, with a restart, a table open and a name shown`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await scenario(page, "restart");
    await openUsage(app, page);
    await expect(chart(page, "disk").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
    await expect(chart(page, "space").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
    // on a laptop's screen the plots and their axis end close to the bottom of the window: not a page of its own
    if (size.height === 720) {
      await page.evaluate(() => document.getElementById("usage")!.scrollIntoView());
      const axis = (await page.locator(".usage-axis").boundingBox())!;
      expect(
        axis.y + axis.height,
        "the axis of the charts ends near the bottom of a window of 720",
      ).toBeLessThanOrEqual(size.height + 40);
    }
    await chart(page, "network").getByRole("button", { name: "Table" }).click();
    await page.getByTestId("usage-events").getByRole("button").first().focus();
    await expect(page.getByTestId("usage-mark-tip")).toBeVisible();
    await page.waitForTimeout(150);
    expect(await clippedContent(page)).toEqual([]);
    // no page that scrolls sideways
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth),
    ).toBeLessThanOrEqual(0);
    // every plot is as wide as the room allows and tall enough to read
    for (const id of CHARTS) {
      const b = (await chart(page, id).locator(".usage-svg").boundingBox())!;
      expect(b.height, id).toBeGreaterThanOrEqual(56);
      expect(b.width, id).toBeGreaterThanOrEqual(Math.min(size.width - 80, 260));
    }
  });
}

for (const theme of ["light", "dark"] as const) {
  test(`accessibility of the charts, ${theme}: the page, a table, a name on a mark and the crosshair`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await scenario(page, "restart");
    await openUsage(app, page);
    await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
    await scan(page, "usage");
    await chart(page, "memory").getByRole("button", { name: "Table" }).click();
    await scan(page, "usage with a table");
    await page.getByTestId("usage-events").getByRole("button").first().focus();
    await scan(page, "usage with a name on a mark");
    const box = (await chart(page, "cpu").locator(".usage-hit").boundingBox())!;
    await page.mouse.move(box.x + box.width * 0.6, box.y + 20);
    await expect(chart(page, "cpu").getByTestId("usage-tip")).toBeVisible();
    await scan(page, "usage with the crosshair");
    await page.getByRole("button", { name: "24 hours" }).click();
    await expect(chart(page, "cpu").locator(".usage-band").first()).toBeVisible();
    await scan(page, "usage, 24 hours");
    await page.goto("/environments/blog/machines/site");
    await page.locator("#usage").scrollIntoViewIfNeeded();
    await expect(page.getByTestId("usage-empty")).toBeVisible();
    await scan(page, "usage of a stopped machine");
  });
}

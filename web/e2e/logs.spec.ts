import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The Logs tab, against the mock (web/mock/logs.mjs: lines made from an index, hostile ones among them). The scenarios are told in
// the head of that file. Pictures: logs-<scene>-<theme>-<size>.png in SHOTS_DIR.
const DIR = process.env.SHOTS_DIR ?? "test-results/shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
const LOGS = "/environments/shop/machines/web/logs";
const scenario = (page: Page, name: string, n?: number, machine = "web") =>
  page.request.post("/__mock/logs/scenario", { data: { env: "shop", machine, scenario: name, ...(n ? { n } : {}) } });
const emit = (page: Page, count: number, hostile = false) =>
  page.request.post("/__mock/logs/emit", { data: { env: "shop", machine: "web", count, hostile } });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/logs/calls")).json()) as {
      calls: { kind: string; search: string; inflight: number }[];
    }
  ).calls;
const grid = (page: Page) => page.getByRole("grid", { name: "Log lines" });
const rows = (page: Page) => grid(page).getByRole("row");
const listState = (page: Page) => page.getByRole("status", { name: "State of the list" });
const newest = (page: Page) => rows(page).last();
/** The filters are behind a button: open them (once) before using one. */
const filters = async (page: Page) => {
  const b = page.getByRole("button", { name: /^Filters/ });
  if ((await b.getAttribute("aria-expanded")) !== "true") await b.click();
};

test.beforeEach(async ({ app }) => app.reset());

test("Logs is a tab of the machine, off by default, and says what switching on does and that logs hold secrets", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await page.getByRole("tab", { name: "Logs" }).click();
  await expect(page).toHaveURL(/\/machines\/web\/logs$/);
  const sw = page.getByRole("switch", { name: "Keep this machine's logs" });
  await expect(sw).toHaveAttribute("aria-checked", "false");
  await expect(sw).toHaveAccessibleDescription(/keep the lines on the host.*secrets/s);
  await expect(page.getByTestId("log-source")).toHaveText(/Not set by anyone/);
  await expect(page.getByRole("status", { name: "State of the logs" })).toHaveText(/Logs are off/);
  await expect(grid(page)).toHaveCount(0);
  // What the daemon's operations printed is a section of the Overview ("Operations"), not a tab that sounds like this one
  await expect(page.getByRole("tab", { name: "Log", exact: true })).toHaveCount(0);
});

test("switching on keeps lines from now; the setting says where it comes from, and can be forgotten", async ({
  page,
  app,
}) => {
  await app.login(LOGS);
  await page.getByRole("switch", { name: "Keep this machine's logs" }).click();
  await expect(page.getByRole("switch", { name: "Keep this machine's logs" })).toHaveAttribute("aria-checked", "true");
  await expect(page.getByRole("status", { name: "State of the logs" })).toHaveText(/Following the machine's journal/);
  await expect(page.getByTestId("log-source")).toHaveText(/Set by a person/);
  // the first row says that following began here, in words
  await expect(newest(page)).toContainText("Following began here");
  await emit(page, 2);
  await expect(newest(page)).toContainText("(2 of 2)");
  // forgetting the choice goes back to the default: off, and what was kept stays
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "Forget this choice" }).click();
  await expect(page.getByRole("switch", { name: "Keep this machine's logs" })).toHaveAttribute("aria-checked", "false");
  await expect(page.getByTestId("log-source")).toHaveText(/Not set by anyone/);
  await expect(page.getByTestId("log-kept")).toContainText("lines are kept");
});

test("the newest line is at the bottom, as in a journal; the oldest page is loaded when one comes to the top", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 3000);
  await app.login(LOGS);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "500");
  await expect(newest(page)).toContainText("a line that was cut"); // the 3000th
  const at = await grid(page).evaluate((g) => [g.scrollTop + g.clientHeight, g.scrollHeight]);
  expect(at[0]).toBeGreaterThanOrEqual(at[1]! - 40);
  // the time of a row runs on downwards
  const times = await rows(page).locator(".log-time").allInnerTexts();
  expect([...times].sort()).toEqual(times);
  await grid(page).evaluate((g) => (g.scrollTop = 0));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1000");
  expect((await calls(page)).some((c) => c.kind === "query" && c.search.includes("page="))).toBe(true);
  // what one looked at stays where it was: the first row on show is the one that was on top
  const top = await grid(page).evaluate((g) => g.scrollTop);
  expect(top).toBeGreaterThan(300 * 26);
});

test("following: new lines come at the bottom; scrolling away stops it and counts what comes; the count is a button back", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 2000);
  await app.login(LOGS);
  await expect(page.getByRole("button", { name: "Follow" })).toHaveAttribute("aria-pressed", "true");
  const said = await listState(page).innerText();
  await emit(page, 5);
  await expect(newest(page)).toContainText("live line 2005");
  // a reader is not told of every line: the state of the list does not change with them
  await emit(page, 40);
  await expect(newest(page)).toContainText("live line 2045");
  expect(await listState(page).innerText()).toBe(said);
  // away from the bottom: not following, and the lines that come are counted
  await grid(page).evaluate((g) => (g.scrollTop = g.scrollTop - 900));
  await expect(page.getByRole("button", { name: "Follow" })).toHaveAttribute("aria-pressed", "false");
  await emit(page, 3);
  await expect(page.getByRole("button", { name: "3 new lines ↓" })).toBeVisible();
  await emit(page, 1);
  await expect(page.getByRole("button", { name: "4 new lines ↓" })).toBeVisible();
  await expect(listState(page)).toHaveText(/Not following/);
  await page.getByRole("button", { name: "4 new lines ↓" }).click();
  await expect(page.getByRole("button", { name: /new lines/ })).toHaveCount(0);
  await expect(newest(page)).toContainText("live line 2049");
  await expect(page.getByRole("button", { name: "Follow" })).toHaveAttribute("aria-pressed", "true");
  // Follow, pressed, stops it for good until pressed again
  await page.getByRole("button", { name: "Follow" }).click();
  await expect(page.getByRole("button", { name: "Follow" })).toHaveAttribute("aria-pressed", "false");
  await emit(page, 2);
  await expect(page.getByRole("button", { name: "2 new lines ↓" })).toBeVisible();
});

test("a stream that the daemon cut off comes back from the last line, with none lost or twice", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 1000);
  await app.login(LOGS);
  await emit(page, 3);
  await expect(newest(page)).toContainText("live line 1003");
  await page.request.post("/__mock/logs/lag", { data: { env: "shop", machine: "web" } });
  await emit(page, 2); // while it is away
  await expect(newest(page)).toContainText("live line 1005", { timeout: 20_000 });
  const texts = await rows(page).locator(".log-msg").allInnerTexts();
  expect(texts.filter((t) => t.includes("live line 1004")).length).toBe(1);
  expect(texts.filter((t) => t.includes("live line 1003")).length).toBe(1);
});

test("a hundred thousand lines: a few dozen rows in the page, and it loads, scrolls and follows", async ({
  page,
  app,
}) => {
  await scenario(page, "big");
  const t0 = Date.now();
  await app.login(LOGS);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "500");
  expect(Date.now() - t0).toBeLessThan(8000);
  expect(await rows(page).count()).toBeLessThan(80);
  // go up through the pages that are loaded
  for (let k = 0; k < 6; k++) {
    await grid(page).evaluate((g) => (g.scrollTop = 0));
    await expect(grid(page)).toHaveAttribute("aria-rowcount", String(500 * (k + 2)));
  }
  expect(await rows(page).count()).toBeLessThan(80);
  await page.keyboard.press("End"); // not in the grid: nothing happens; focus it first
  await grid(page).focus();
  await page.keyboard.press("End");
  await emit(page, 30);
  await expect(newest(page)).toContainText("live line 100030");
  expect(await rows(page).count()).toBeLessThan(80);
});

test("the filters are in the address: a view can be shared, and the back button goes to the one before", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 4000);
  await app.login(LOGS);
  await page.getByLabel("Text").fill("request 1");
  await expect(page).toHaveURL(/[?&]q=request\+1|[?&]q=request%201/);
  await filters(page);
  await page.getByLabel("Severity").selectOption("err");
  await expect(page).toHaveURL(/severity=err/);
  await expect(rows(page).first()).toBeVisible();
  for (const r of await rows(page).locator(".log-sev").allInnerTexts())
    expect(["err", "crit", "alert", "emerg", ""]).toContain(r);
  await page.getByLabel("Unit").fill("sshd.service");
  await page.getByLabel("Unit").press("Enter");
  await expect(page).toHaveURL(/unit=sshd\.service/);
  await page.getByLabel("Time").selectOption("1h");
  await expect(page).toHaveURL(/range=1h/);
  await page.getByLabel("Start of the machine").selectOption({ index: 1 });
  await expect(page).toHaveURL(/boot=[0-9a-f]{32}/);
  // the daemon was asked with all of it
  const last = (await calls(page)).filter((c) => c.kind === "query").at(-1)!;
  for (const k of ["q=request+1", "severity=err", "unit=sshd.service", "since=", "boot="])
    expect(last.search, k).toContain(k);
  // back, back: the view before
  await page.goBack();
  await expect(page).not.toHaveURL(/boot=/);
  await expect(page.getByLabel("Start of the machine")).toHaveValue("");
  await page.goBack();
  await expect(page).not.toHaveURL(/range=/);
  // an address that is sent to somebody shows the same
  const url = page.url();
  await page.goto("about:blank");
  await page.goto(url);
  await expect(page.getByLabel("Text")).toHaveValue("request 1");
  await expect(page.getByTestId("filters-active")).toHaveText("2 set"); // severity and unit; the text is not counted
  await filters(page);
  await expect(page.getByLabel("Severity")).toHaveValue("err");
  await expect(page.getByLabel("Unit")).toHaveValue("sshd.service");
  await page.getByRole("button", { name: "Clear filters" }).click();
  await expect(page).not.toHaveURL(/[?&](q|severity|unit)=/);
  // an address can say anything: what is not understood is left out
  await page.goto(`${LOGS}?severity=nonsense&boot=zz&since=never&range=%3Cb%3E#login=dev`);
  await filters(page);
  await expect(page.getByLabel("Severity")).toHaveValue("");
  await expect(page.getByLabel("Time")).toHaveValue("");
  await expect(page.getByTestId("filters-active")).toHaveCount(0);
});

test("no line matches: it says so, and offers to clear the filters", async ({ page, app }) => {
  await scenario(page, "following", 500);
  await app.login(`${LOGS}?q=zzzzzz`);
  await expect(page.getByText("No line matches these filters.")).toBeVisible();
  await page.getByRole("button", { name: "Clear filters", exact: true }).last().click();
  await expect(rows(page).first()).toBeVisible();
});

test("a gap, a drop, a restore and a start are rows of their own, in words", async ({ page, app }) => {
  await scenario(page, "following", 3000);
  await app.login(LOGS);
  await expect(grid(page).getByRole("row", { name: /journal no longer had/ })).toBeVisible();
  await expect(grid(page).getByRole("row", { name: /came too fast/ })).toBeVisible();
  await grid(page).evaluate((g) => (g.scrollTop = 0));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1000");
  await grid(page).evaluate((g) => (g.scrollTop = 0));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1500");
  await grid(page).evaluate((g) => (g.scrollTop = 0)); // the row of the restore is the first of what is loaded
  await expect(grid(page).getByRole("row", { name: /restored to an earlier state/ })).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("status", { name: "State of the logs" })).toContainText(
    "5,300 lines came too fast and were not kept",
  );
});

test("a message the daemon cut says so, in the row and in the details", async ({ page, app }) => {
  await scenario(page, "following", 3000);
  await app.login(LOGS);
  const last = newest(page);
  await expect(last.locator(".log-flag", { hasText: "cut" })).toBeVisible();
  await last.click();
  const d = page.getByRole("dialog", { name: "Log line" });
  await expect(d).toContainText("The daemon cut this message");
  await page.keyboard.press("Escape");
  await expect(d).toHaveCount(0);
});

test.describe("text from a machine is only text", () => {
  test("markup is shown as it is, control characters and overrides are marks, and nothing is a link", async ({
    page,
    app,
  }) => {
    await scenario(page, "following", 4000);
    await app.login(`${LOGS}?q=onerror`);
    await expect(rows(page).first()).toContainText("<img src=x onerror=alert(250)>");
    expect(await grid(page).locator("img, script, b, a").count()).toBe(0);
    await page.goto("about:blank");
    await app.login(`${LOGS}?q=cleared+the+screen`);
    const row = rows(page).first();
    await expect(row.locator(".log-mark", { hasText: "‹ESC›" }).first()).toBeVisible();
    await expect(row.locator(".log-mark", { hasText: "‹RLO›" })).toBeVisible();
    await expect(row.locator(".log-mark", { hasText: "‹LRI›" })).toBeVisible();
    expect(await row.evaluate((e) => /[‪-‮⁦-⁩\u001b]/.test(e.textContent ?? ""))).toBe(false); // none of them is in the page
    await row.click();
    const d = page.getByRole("dialog", { name: "Log line" });
    await expect(d).toContainText("control or direction-changing characters");
    await expect(d.locator(".log-mark").first()).toBeVisible();
    expect(await d.locator("a[href]").count()).toBe(0);
    // fields are text as well
    await expect(d.getByText("evil<b>")).toBeVisible();
    expect(await d.locator("b").count()).toBe(0);
  });

  test("a link in a message is not a link; a line of 20 000 characters stays in its row; a stack trace is one row and lines in the details", async ({
    page,
    app,
  }) => {
    await scenario(page, "following", 4000);
    await app.login(`${LOGS}?q=evil.example`);
    await expect(rows(page).first()).toContainText("https://evil.example/login");
    expect(await page.locator("a[href*='evil'], a[href^='javascript']").count()).toBe(0);
    await page.goto("about:blank");
    await app.login(`${LOGS}?q=end+1250`);
    const long = rows(page).first();
    await expect(long).toContainText("LLLLL");
    const [rw, gw, pw, iw] = await long.evaluate((r) => [
      r.scrollWidth,
      (r.parentElement!.parentElement as HTMLElement).clientWidth,
      document.documentElement.scrollWidth,
      innerWidth,
    ]);
    expect(rw, "the row does not grow with its text").toBeLessThanOrEqual(gw! + 1);
    expect(pw, "nor the page").toBeLessThanOrEqual(iw!);
    expect(await long.evaluate((r) => r.getBoundingClientRect().height)).toBeLessThanOrEqual(27);
    await long.click();
    const d = page.getByRole("dialog", { name: "Log line" });
    await expect(d.getByRole("button", { name: "Show all 20,009 characters" })).toBeVisible(); // 20 000 are shown at once, the rest is a press away
    await page.keyboard.press("Escape");
    await page.goto("about:blank");
    await app.login(`${LOGS}?q=Traceback`);
    const trace = rows(page).first();
    await expect(trace).toContainText("Traceback");
    expect(await trace.evaluate((r) => r.getBoundingClientRect().height)).toBeLessThanOrEqual(27);
    await trace.click();
    await expect(page.getByRole("dialog", { name: "Log line" }).locator(".log-pre")).toContainText(
      'File "app.py", line 12, in main',
    );
  });

  test("Japanese, combining marks and a message over 64 KiB", async ({ page, app }) => {
    await scenario(page, "following", 4000);
    await app.login(`${LOGS}?q=${encodeURIComponent("ログイン失敗")}`);
    await expect(rows(page).first()).toContainText("管理者");
    await page.goto("about:blank");
    await app.login(`${LOGS}?q=zero+width+space`);
    await expect(rows(page).first().locator(".log-mark", { hasText: "‹ZWSP›" })).toBeVisible();
    await expect(rows(page).first().locator(".log-mark", { hasText: "‹NUL›" })).toBeVisible();
    expect(
      await rows(page)
        .first()
        .evaluate((r) => r.getBoundingClientRect().height),
    ).toBeLessThanOrEqual(27);
    await page.goto("about:blank");
    await app.login(`${LOGS}?q=MMMMMMMMMM`);
    await rows(page).first().click();
    const d = page.getByRole("dialog", { name: "Log line" });
    await expect(d).toContainText("The daemon cut this message");
    await expect(d.getByRole("button", { name: /Show all 65,536 characters/ })).toBeVisible();
    await d.getByRole("button", { name: /Show all/ }).click();
    await expect(d.getByRole("button", { name: /Show all/ })).toHaveCount(0);
  });

  test("hostile lines that arrive live are text as well", async ({ page, app }) => {
    await scenario(page, "following", 600);
    await app.login(LOGS);
    await emit(page, 8, true);
    await expect(newest(page)).toBeVisible();
    await expect(grid(page)).toContainText("<img src=x onerror=alert(");
    expect(await grid(page).locator("img, script, a").count()).toBe(0);
  });

  test("copying puts the marks on the clipboard, never the characters; JSON is escaped", async ({
    page,
    app,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]).catch(() => {});
    await scenario(page, "following", 4000);
    await app.login(`${LOGS}?q=cleared+the+screen`);
    await rows(page).first().click();
    const d = page.getByRole("dialog", { name: "Log line" });
    await d.getByRole("button", { name: "Copy the line" }).click();
    await expect(d.getByRole("button", { name: "Copy the line" }).getByText("Copied", { exact: true })).toBeVisible();
    const text = await page.evaluate(() => navigator.clipboard.readText());
    expect(text).toContain("‹ESC›");
    expect(/[\u001b‮⁦]/.test(text)).toBe(false);
    await d.getByRole("button", { name: "Copy as JSON" }).click();
    const json = await page.evaluate(() => navigator.clipboard.readText());
    expect(/[\u001b‮]/.test(json)).toBe(false);
    expect(JSON.parse(json).kind).toBe("entry");
  });
});

test("keyboard: the list is one tab stop; arrows move, Enter opens the details, Escape gives the focus back", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 800);
  await app.login(LOGS);
  await expect(rows(page).first()).toBeVisible();
  await grid(page).focus();
  await expect(grid(page)).toHaveAttribute("aria-activedescendant", /.+/);
  const first = await grid(page).getAttribute("aria-activedescendant");
  await page.keyboard.press("ArrowUp");
  const second = await grid(page).getAttribute("aria-activedescendant");
  expect(second).not.toBe(first);
  await page.keyboard.press("PageUp");
  await expect(grid(page)).toHaveAttribute("aria-activedescendant", /.+/);
  await page.keyboard.press("Home"); // to the top of what is loaded: the older page comes, and the same line stays in view
  await expect(grid(page).locator('[aria-selected="true"]')).toHaveCount(1);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "800");
  await page.keyboard.press("Enter");
  const d = page.getByRole("dialog", { name: /Log (line|note)/ });
  await expect(d).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(d).toHaveCount(0);
  await expect(grid(page)).toBeFocused();
  await page.keyboard.press("End");
  await expect(newest(page)).toBeVisible();
});

test.describe("states, each with what one can do", () => {
  const state = (page: Page) => page.getByRole("status", { name: "State of the logs" });
  test("behind", async ({ page, app }) => {
    await scenario(page, "behind");
    await app.login(LOGS);
    await expect(state(page)).toContainText("Catching up: the newest line read is 9 minutes behind");
    await expect(rows(page).first()).toBeVisible();
  });
  test("waiting", async ({ page, app }) => {
    await scenario(page, "waiting");
    await app.login(LOGS);
    await expect(state(page)).toContainText("Waiting for the machine: the machine is not running");
    await expect(state(page)).toContainText("start it");
    await expect(rows(page).first()).toBeVisible();
  });
  test("no journal", async ({ page, app }) => {
    await scenario(page, "no_journal");
    await app.login(LOGS);
    await expect(state(page)).toContainText("no systemd journal");
    await expect(grid(page)).toHaveCount(0);
  });
  test("unsupported", async ({ page, app }) => {
    await scenario(page, "unsupported");
    await app.login(LOGS);
    await expect(state(page)).toContainText("not supported for this kind of machine");
    await expect(page.getByRole("switch")).toBeDisabled();
  });
  test("failing: the lines that were kept are shown, with the reason and a way to check again", async ({
    page,
    app,
  }) => {
    await scenario(page, "failing");
    await app.login(LOGS);
    await expect(state(page)).toContainText("the journal could not be read: exit status 1");
    await expect(rows(page).first()).toBeVisible();
    await state(page).getByRole("button", { name: "Check again" }).click();
  });
  test("the log store is not running: said as that, with a way to try again", async ({ page, app, allow }) => {
    allow.console.push(/503|Failed to load/);
    await scenario(page, "nostore");
    await app.login(LOGS);
    await expect(state(page)).toContainText("the log store is not running");
    const alert = page.getByRole("alert").filter({ hasText: "isn't running" });
    await expect(alert).toContainText("The program that keeps the logs isn't running");
    await expect(alert.getByRole("button", { name: "Try again" })).toBeVisible();
    // the setting still works: it is the daemon's own
    await expect(page.getByRole("switch")).toBeEnabled();
  });
  test("this daemon keeps no logs", async ({ page, app, allow }) => {
    allow.console.push(/501|Failed to load/);
    await scenario(page, "nologs");
    await app.login(LOGS);
    await expect(page.getByText("This daemon doesn't keep machine logs.")).toBeVisible();
    await expect(page.getByRole("switch")).toHaveCount(0);
  });
  test("off with lines kept: they are shown, with the way to delete them", async ({ page, app }) => {
    await scenario(page, "offkept");
    await app.login(LOGS);
    await expect(state(page)).toContainText("What was kept before is below");
    await expect(rows(page).first()).toBeVisible();
    await expect(listState(page)).not.toHaveText(/Following/);
    await expect(page.getByRole("button", { name: "Follow" })).toHaveCount(0);
    await page.getByRole("button", { name: "Delete the kept lines" }).click();
    const d = page.getByRole("dialog", { name: "Delete the kept logs?" });
    await expect(d).toContainText("300 lines");
    await d.getByRole("button", { name: "Delete the lines" }).click();
    await expect(page.getByTestId("log-kept")).toHaveCount(0);
    await expect(grid(page)).toHaveCount(0);
  });
});

for (const [w, h] of [
  [360, 740],
  [768, 900],
  [1280, 720],
] as const) {
  test(`${w}x${h}: the page does not grow sideways, the filters and the list are in the window, and rows are one line`, async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: w, height: h });
    await scenario(page, "following", 4000);
    await app.login(`${LOGS}?q=request`);
    await expect(rows(page).first()).toBeVisible();
    await filters(page);
    const m = await page.evaluate(() => {
      const g = document.querySelector(".log-scroll")!.getBoundingClientRect();
      const f = document.querySelector(".log-filters")!.getBoundingClientRect();
      const rs = [...document.querySelectorAll(".log-row")].map((r) => r.getBoundingClientRect());
      return {
        sw: document.documentElement.scrollWidth,
        iw: innerWidth,
        g: [g.left, g.right],
        f: [f.left, f.right],
        rowsOver: rs.filter((r) => r.right > g.right + 1 || r.height > 27).length,
      };
    });
    expect(m.sw).toBeLessThanOrEqual(m.iw);
    expect(m.g[1]!).toBeLessThanOrEqual(m.iw);
    expect(m.f[1]!).toBeLessThanOrEqual(m.iw);
    expect(m.rowsOver).toBe(0);
  });
}

test("once logs are on, the page is about the list: one line over it, filters and settings folded, the list takes the window", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 3000);
  await page.setViewportSize({ width: 1280, height: 800 });
  await app.login(LOGS);
  await expect(rows(page).first()).toBeVisible();
  const box = async () =>
    grid(page).evaluate((g) => ({
      top: g.getBoundingClientRect().top,
      bottom: g.getBoundingClientRect().bottom,
      h: g.getBoundingClientRect().height,
      win: innerHeight,
    }));
  let b = await box();
  expect(b.top).toBeLessThan(360); // it began at 530, with ten lines in sight
  expect(b.h).toBeGreaterThanOrEqual(300);
  expect(b.bottom).toBeLessThanOrEqual(b.win);
  expect(b.win - b.bottom).toBeLessThan(40);
  // one control for the settings, one for the filters, both folded; one Follow, no second "Live"
  await expect(page.getByRole("button", { name: "Settings" })).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByRole("button", { name: /^Filters/ })).toHaveAttribute("aria-expanded", "false");
  await expect(page.locator(".logs").getByText("Live", { exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Follow" })).toHaveCount(1);
  await expect(page.getByRole("switch", { name: "Keep this machine's logs" })).toBeVisible();
  await expect(page.getByTestId("log-origin")).toHaveText("Set by a person");
  // the state is in the line of Follow
  const bar = page.locator(".log-bar");
  await expect(bar.getByRole("status", { name: "State of the logs" })).toContainText("Following the machine's journal");
  await expect(bar.getByRole("button", { name: "Follow" })).toBeVisible();
  // the settings, opened, hold the explanation, the origin's way back, the counts and the delete
  await page.getByRole("button", { name: "Settings" }).click();
  await expect(page.getByRole("button", { name: "Delete the kept lines" })).toBeVisible();
  await expect(page.getByTestId("log-kept")).toContainText("3,000 lines are kept");
  await page.getByRole("button", { name: "Settings" }).click();
  await expect(page.getByRole("button", { name: "Delete the kept lines" })).toBeHidden();
  // the filters say how many are set
  await page.getByRole("button", { name: /^Filters/ }).click();
  await page.getByLabel("Severity").selectOption("err");
  await expect(page.getByRole("button", { name: "Filters 1 set" })).toBeVisible();
  b = await box();
  expect(b.bottom).toBeLessThanOrEqual(b.win);
  expect(b.h).toBeGreaterThanOrEqual(300);
  // a phone: the same, with at least 300 px of list
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(async () => (await box()).h).toBeGreaterThanOrEqual(300);
  b = await box();
  // it takes what is left of the window, and no less than 300 px: when the header above is tall, the page scrolls instead
  expect(b.bottom <= b.win || Math.abs(b.h - 300) < 1).toBe(true);
});

test("the lines that came too fast are said in words; one line is not '1 lines'; a severity is said once", async ({
  page,
  app,
}) => {
  await scenario(page, "following", 1);
  await app.login(LOGS);
  await expect(page.getByRole("status", { name: "State of the logs" })).toContainText(
    "Since logs were switched on, 5,300 lines came too fast and were not kept.",
  );
  await expect(page.locator(".log-count")).not.toHaveText(/\b1 lines/);
  await page.getByRole("button", { name: "Settings" }).click();
  await expect(page.getByTestId("log-kept")).toContainText(/\b1 line is kept/);
  await page.getByRole("button", { name: "Settings" }).click();
  await scenario(page, "following", 3000);
  await app.login(`${LOGS}?q=request+1`);
  await rows(page).filter({ hasText: "request 1" }).first().click();
  const d = page.getByRole("dialog", { name: "Log line" });
  await expect(d.getByText(/^(info|notice|warning|err|debug)$/).first()).toBeVisible();
  await expect(d).not.toContainText(/(\w+) \(\1\)/);
  await expect(d).not.toContainText("notice (notice)");
});

test("destroying a machine, or its environment, says how many log lines go too", async ({ page, app }) => {
  await scenario(page, "following", 3000);
  await app.login("/environments/shop/machines/web");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Destroy..." }).click();
  await expect(page.getByRole("dialog", { name: "Destroy web?" }).getByTestId("destroy-logs")).toContainText(
    "3,000 lines of its logs",
  );
  await page.keyboard.press("Escape");
  await page.goto("about:blank");
  await app.login("/environments/shop");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /Destroy all/ }).click();
  await expect(page.getByRole("dialog").getByTestId("destroy-logs")).toContainText("3,000 lines of their logs");
  await page.keyboard.press("Escape");
  // no kept lines: nothing is said
  await page.goto("about:blank");
  await app.reset();
  await app.login("/environments/shop/machines/web");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Destroy..." }).click();
  await expect(page.getByRole("dialog", { name: "Destroy web?" })).toBeVisible();
  await expect(page.getByTestId("destroy-logs")).toHaveCount(0);
});

test.describe("a search that matches little comes in short pages, and goes on until there is no `next`", () => {
  const searching = (page: Page) => page.getByTestId("log-searching");
  const queries = async (page: Page) => (await calls(page)).filter((c) => c.kind === "query");
  test("it says how far back it has looked, never says no line matches until the end, asks one at a time, and finds the line", async ({
    page,
    app,
  }) => {
    await scenario(page, "sparse", 6000);
    await app.login(`${LOGS}?q=line+17+of+the+journal`);
    await expect(searching(page)).toContainText(/Searched back to .*still searching/);
    await expect(page.getByText("No line matches these filters.")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Stop searching" })).toBeVisible();
    await expect(rows(page).first()).toContainText("line 17 of the journal", { timeout: 20_000 });
    await expect(searching(page)).toHaveCount(0);
    const q = await queries(page);
    expect(q.length).toBeGreaterThanOrEqual(8); // 6000 lines, 700 looked at a request
    expect(q.every((c) => c.inflight === 0)).toBe(true);
    expect(q.slice(1).every((c) => c.search.includes("page="))).toBe(true);
    // the page said so in words, with a time; "no more above" is only said when there is no `next`
    await expect(page.getByText("This is the start of what is kept.")).toBeVisible();
  });

  test("when nothing matches it says so only at the end, with Clear filters; before that it can be stopped and taken up again", async ({
    page,
    app,
  }) => {
    await scenario(page, "sparse", 6000);
    await app.login(`${LOGS}?q=zzzz`);
    await expect(searching(page)).toContainText("still searching");
    await page.getByRole("button", { name: "Stop searching" }).click();
    await expect(searching(page)).toContainText("The search is stopped");
    const n = (await queries(page)).length;
    await page.waitForTimeout(800);
    expect((await queries(page)).length).toBeLessThanOrEqual(n + 1); // the request that was on its way
    await expect(page.getByText("No line matches these filters.")).toHaveCount(0);
    await page.getByRole("button", { name: "Search on" }).click();
    await expect(page.getByText("No line matches these filters.")).toBeVisible({ timeout: 20_000 });
    await expect(page.getByRole("button", { name: "Clear filters", exact: true }).last()).toBeVisible();
  });

  test("changing the filter ends the search that was running", async ({ page, app }) => {
    await scenario(page, "sparse", 6000);
    await app.login(`${LOGS}?q=zzzz`);
    await expect(searching(page)).toContainText("still searching");
    await page.getByRole("button", { name: "Clear filters", exact: true }).last().click();
    await expect(rows(page).first()).toBeVisible();
    await expect(searching(page)).toHaveCount(0);
    const n = (await queries(page)).length;
    await page.waitForTimeout(800);
    expect((await queries(page)).length).toBeLessThanOrEqual(n + 1);
    expect((await queries(page)).slice(n).every((c) => !c.search.includes("zzzz"))).toBe(true);
  });

  test("a hidden page does not go on searching; when it is shown again it does", async ({ page, app }) => {
    await scenario(page, "sparse", 6000);
    await app.login(`${LOGS}?q=zzzz`);
    await expect(searching(page)).toContainText("still searching");
    const hide = (state: string) =>
      page.evaluate((v) => {
        Object.defineProperty(document, "visibilityState", { value: v, configurable: true });
        document.dispatchEvent(new Event("visibilitychange"));
      }, state);
    await hide("hidden");
    await page.waitForTimeout(400); // the request on its way is answered
    const n = (await queries(page)).length;
    await page.waitForTimeout(1000);
    expect((await queries(page)).length).toBe(n);
    await hide("visible");
    await expect(page.getByText("No line matches these filters.")).toBeVisible({ timeout: 20_000 });
  });
});

test("pictures: the logs tab, light and dark", async ({ page, app, allow }) => {
  test.setTimeout(120_000);
  allow.console.push(/503|Failed to load/); // the scene of a log store that is not running
  for (const theme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    const fresh = async (path: string) => {
      await page.goto("about:blank");
      await app.login(path);
    };
    const shot = (name: string) => page.screenshot({ path: join(DIR, `logs-${name}-${theme}.png`) });
    await page.setViewportSize({ width: 1280, height: 800 });
    await app.reset();
    await fresh(LOGS);
    await expect(page.getByRole("status", { name: "State of the logs" })).toBeVisible();
    await shot("off-1280x800");
    await scenario(page, "following", 4000);
    await fresh(LOGS);
    await expect(rows(page).first()).toBeVisible();
    await page.waitForTimeout(200);
    await shot("following-1280x800");
    await page.getByRole("button", { name: "Settings" }).click();
    await shot("settings-open-1280x800");
    await page.getByRole("button", { name: "Settings" }).click();
    await filters(page);
    await page.getByLabel("Severity").selectOption("warning");
    await page.waitForTimeout(300);
    await shot("filters-open-1280x800");
    await fresh(`${LOGS}?severity=warning`);
    await expect(rows(page).first()).toBeVisible();
    await grid(page).evaluate((g) => (g.scrollTop = 0));
    await page.waitForTimeout(300);
    await grid(page).evaluate((g) => (g.scrollTop = g.scrollHeight - 700));
    await shot("filtered-1280x800");
    await scenario(page, "following", 4000);
    await fresh(`${LOGS}?q=cleared+the+screen`);
    await rows(page).first().click();
    await expect(page.getByRole("dialog", { name: "Log line" })).toBeVisible();
    await shot("details-hostile-1280x800");
    await page.keyboard.press("Escape");
    await fresh(`${LOGS}`);
    await emit(page, 7);
    await grid(page).evaluate((g) => (g.scrollTop = g.scrollTop - 1200));
    await emit(page, 12);
    await expect(page.getByRole("button", { name: /new lines/ })).toBeVisible();
    await shot("behind-new-lines-1280x800");
    for (const st of ["waiting", "failing", "no_journal", "nostore"]) {
      await scenario(page, st);
      await fresh(LOGS);
      await expect(page.getByRole("status", { name: "State of the logs" })).toBeVisible();
      await shot(`state-${st}-1280x800`);
    }
    await page.setViewportSize({ width: 390, height: 844 });
    await scenario(page, "following", 4000);
    await fresh(LOGS);
    await expect(rows(page).first()).toBeVisible();
    await shot("following-390x844");
    await fresh(`${LOGS}?q=cleared+the+screen`);
    await rows(page).first().click();
    await shot("details-390x844");
  }
});

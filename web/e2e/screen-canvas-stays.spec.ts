// The screen's canvas must stay in the page once it is there: taking it out (and putting it back) is a flash, loses the
// keyboard focus and the first clicks of a person, and makes a driver's element go stale. The page does it when
// something its screen tab reads suspends again, for instance the list of screens being fetched once more while the
// screen is open: the daemon takes a moment to answer that in real life, which the mock is made to do here.
//
// The observer is the one the end-to-end driver runs in every page (test/browser/backend.mjs, watchCanvas).
import { test, expect } from "./fixtures";
import { openNotices } from "./checks";

test.beforeEach(async ({ app }) => app.reset());
const WEB = "/environments/shop/machines/web/screen";

function watchCanvas() {
  const w = window as any;
  if (w.__canvasLog) return;
  w.__canvasLog = [];
  const t0 = performance.now();
  const sel = 'canvas[role="application"]';
  const canvases = (n: Node): HTMLElement[] =>
    n instanceof Element ? ((n.matches(sel) ? [n] : [...n.querySelectorAll(sel)]) as HTMLElement[]) : [];
  const who = (n: Node) =>
    n instanceof Element
      ? n.tagName.toLowerCase() +
        (n.className && typeof n.className === "string"
          ? "." + n.className.trim().split(/\s+/).slice(0, 2).join(".")
          : "")
      : "#" + n.nodeName;
  const note = (op: string, c: HTMLElement, n: Node, parent: Node) =>
    w.__canvasLog.push({
      t: Math.round(performance.now() - t0),
      op,
      picture: Number(c.dataset.guestWidth) > 1,
      name: c.getAttribute("aria-label") || "",
      node: who(n),
      parent: who(parent),
    });
  new MutationObserver((muts) => {
    for (const m of muts) {
      for (const n of m.removedNodes) for (const c of canvases(n)) note("removed", c, n, m.target);
      for (const n of m.addedNodes) for (const c of canvases(n)) note("added", c, n, m.target);
    }
  }).observe(document, { childList: true, subtree: true });
}

test("the screen's canvas is not taken out of the page while the list of screens is fetched again", async ({
  page,
  app,
}) => {
  await page.addInitScript(watchCanvas);
  // The list of screens answers slowly, as it does when the daemon has to ask the machine's agent.
  await page.route(/\/machines\/web\/screens(\?.*)?$/, async (route) => {
    if (route.request().method() === "GET") await new Promise((r) => setTimeout(r, 400));
    await route.continue();
  });
  await page.request.post("/__mock/screen/missing", {
    data: { env: "shop", machine: "web", missing: true },
  });
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
  await expect
    .poll(async () =>
      page.evaluate(
        () => Number((document.querySelector("canvas.screen-canvas") as HTMLElement | null)?.dataset.guestWidth) > 1,
      ),
    )
    .toBe(true);
  // Something that changes what the page knows of the machine while the screen is open: an operation runs on it (here
  // the installation of D-Bus), which the page follows live, and which makes it ask for the list of screens again.
  await openNotices(page);
  const note = page.getByRole("group", { name: "D-Bus is missing" });
  await note.getByRole("button", { name: "Install D-Bus" }).click();
  await expect(note).toHaveCount(0, { timeout: 15_000 });
  await page.waitForTimeout(1000);
  const events: {
    op: string;
    picture: boolean;
    node: string;
    parent: string;
    t: number;
  }[] = await page.evaluate(() => (window as any).__canvasLog);
  const out = events.filter((e) => e.op === "removed" && e.picture);
  expect(
    out,
    `the canvas was taken out of the page after it showed a picture:\n${JSON.stringify(events, null, 1)}`,
  ).toEqual([]);
});

// ---- what happens around an open screen or terminal never takes it out of the page ----

const API = "/wei/1.0";
const events = async (page: import("@playwright/test").Page) =>
  (await (await page.request.get("/__mock/screen/events")).json()) as string[];

function watchTerminal() {
  const w = window as any;
  if (w.__termLog) return;
  w.__termLog = [];
  // The terminal's own xterm only (it lives in `.term-host`): the Overview shows the operation output in an xterm of its own,
  // which is made and taken out each time that tab is shown, as it should be.
  new MutationObserver((muts) => {
    for (const m of muts)
      for (const n of m.removedNodes)
        if (
          n instanceof Element &&
          (n.matches(".term-host") ||
            n.querySelector(".term-host") ||
            (n.matches(".xterm") && (m.target as Element).matches?.(".term-host")))
        )
          w.__termLog.push(performance.now());
  }).observe(document, { childList: true, subtree: true });
}

test("a person types while an operation runs, the stream reconnects, the lists are slow and the tabs are switched: the canvas stays, the focus stays, no key is lost", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/ERR_/);
  test.setTimeout(120_000);
  await page.addInitScript(watchCanvas);
  await page.route(/\/machines\/web\/(screens|desktop\/apps|desktop\/windows)(\?.*)?$/, async (route) => {
    if (route.request().method() === "GET") await new Promise((r) => setTimeout(r, 300));
    await route.continue();
  });
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
  await expect
    .poll(async () =>
      page.evaluate(
        () => Number((document.querySelector("canvas.screen-canvas") as HTMLElement | null)?.dataset.guestWidth) > 1,
      ),
    )
    .toBe(true);
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const auth = { Authorization: `Bearer ${token}` };
  await page.request.post("/__mock/screen/ctl/clear");
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();

  const text = "abcdefghijklmnopqrstuvwxyz0123456789";
  let typing = true;
  const meanwhile = (async () => {
    // A machine operation (its state and agent change, so the lists are asked again), a reconnect of the state stream, and
    // a look at the list of screens again, over and over, while the keys go.
    for (let i = 0; typing; i++) {
      if (i % 3 === 0)
        await page.request.post(`${API}/environments/shop/:provision`, {
          headers: auth,
          data: { machines: ["web"] },
        });
      if (i % 3 === 1) await page.request.post("/__mock/drop-events");
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await new Promise((r) => setTimeout(r, 120));
    }
  })();
  for (const ch of text) await page.keyboard.press(ch, { delay: 12 });
  typing = false;
  await meanwhile;
  await page.waitForTimeout(800);
  const keys = (await events(page)).filter((e) => e.startsWith("key "));
  expect(keys.filter((e) => e.startsWith("key down")).length, keys.join(", ")).toBe(text.length);
  expect(keys.filter((e) => e.startsWith("key up")).length).toBe(text.length);
  expect(await page.evaluate(() => document.activeElement?.className ?? ""), "the focus moved").toContain(
    "screen-canvas",
  );
  const log: { op: string; picture: boolean }[] = await page.evaluate(() => (window as any).__canvasLog);
  expect(
    log.filter((e) => e.op === "removed" && e.picture),
    "the canvas was taken out of the page",
  ).toEqual([]);

  // and each tab switch: it is hidden, never taken out
  for (let i = 0; i < 6; i++) {
    await page.getByRole("tab", { name: "Terminal", exact: true }).click();
    await page.getByRole("tab", { name: "Screen", exact: true }).click();
  }
  await page.waitForTimeout(500);
  const log2: { op: string; picture: boolean }[] = await page.evaluate(() => (window as any).__canvasLog);
  expect(
    log2.filter((e) => e.op === "removed" && e.picture),
    "the canvas was taken out of the page by a tab switch",
  ).toEqual([]);
});

test("the terminal stays in the page, too, through an operation, a reconnect of the stream, slow lists and tab switches", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/ERR_/);
  test.setTimeout(120_000);
  await page.addInitScript(watchTerminal);
  await page.route(/\/machines\/web\/(screens|web-terminals)(\?.*)?$/, async (route) => {
    if (route.request().method() === "GET") await new Promise((r) => setTimeout(r, 300));
    await route.continue();
  });
  await app.login("/environments/shop/machines/web/terminal");
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const auth = { Authorization: `Bearer ${token}` };
  await page.locator(".logbox.term").click();
  let busy = true;
  const meanwhile = (async () => {
    for (let i = 0; busy; i++) {
      if (i % 3 === 0)
        await page.request.post(`${API}/environments/shop/:provision`, {
          headers: auth,
          data: { machines: ["web"] },
        });
      if (i % 3 === 1) await page.request.post("/__mock/drop-events");
      await new Promise((r) => setTimeout(r, 150));
    }
  })();
  await page.keyboard.type("echo kept-through-everything");
  await page.keyboard.press("Enter");
  for (let i = 0; i < 4; i++) {
    await page.getByRole("tab", { name: "Overview", exact: true }).click();
    await page.getByRole("tab", { name: "Terminal", exact: true }).click();
  }
  busy = false;
  await meanwhile;
  await expect
    .poll(async () => (await page.locator(".term-host .xterm-rows").innerText()).includes("kept-through-everything"))
    .toBe(true);
  expect(await page.evaluate(() => (window as any).__termLog), "the terminal was taken out of the page").toEqual([]);
});

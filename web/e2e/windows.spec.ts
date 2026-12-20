import { openNotices } from "./checks";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The window switcher of a desktop, against the mock daemon's fake guest (web/mock/screens.mjs, which answers as the fake in
// internal/screen/screentest does: windows tied to the menu, a start that shows the window of a running app, a close that
// may be answered with a question).

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web/screen";
const status = (page: Page) => page.locator(".screen-status");
const panel = (page: Page) => page.getByRole("region", { name: "Windows" });
const list = (page: Page) => panel(page).getByRole("list", { name: "Open windows" });
const mockState = async (page: Page) =>
  (await page.request.get("/__mock/screen/state")).json() as Promise<{
    desktops: Record<string, any>;
  }>;
const config = (page: Page, c: object) => page.request.post("/__mock/config", { data: c });
const addWindow = (page: Page, w: object) =>
  page.request.post("/__mock/screen/window", {
    data: { env: "shop", machine: "web", ...w },
  });

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(panel(page)).toBeVisible();
}
async function startApp(page: Page, name: RegExp) {
  await page.getByRole("button", { name: "Apps" }).click();
  await page.getByRole("dialog", { name: "Start an app" }).getByRole("button", { name }).click();
  await expect(page.getByRole("dialog", { name: "Start an app" })).toBeHidden();
}

test("a desktop with nothing open says so, and an app that is started shows up with its name and the keyboard", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await expect(panel(page)).toContainText("No windows are open");
  await startApp(page, /Terminal/);
  await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText("Terminal opened a window."); // a short word goes beside the state
  await expect(status(page)).toContainText("Keys go to the machine now"); // which is not replaced
  await expect(page.getByRole("button", { name: /notice/ })).toHaveCount(0);
  const row = list(page).getByRole("listitem").first();
  await expect(row).toContainText("Terminal");
  await expect(row.locator('button[aria-current="true"]')).toContainText("has the keyboard");
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
});

test("starting an app that is running shows its window instead, and the list marks it as running", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await startApp(page, /Terminal/);
  await expect(list(page).getByRole("listitem")).toHaveCount(1);
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  const first = d.getByRole("list", { name: "Apps" }).getByRole("listitem").first();
  await expect(first).toContainText("Terminal");
  await expect(first).toContainText("Running");
  await first.getByRole("button").click();
  await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText(
    "Terminal was already open: its window is shown.",
  );
  await expect(list(page).getByRole("listitem")).toHaveCount(1);
});

test("what became of a command: nothing appeared, and a program that ended with its output", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  const run = async (cmd: string) => {
    await page.getByRole("button", { name: "Run a command" }).click();
    await page.getByRole("textbox", { name: "Command" }).fill(cmd);
    await page.getByRole("button", { name: "Run", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Run a command" })).toBeHidden();
  };
  await run("sleep 100");
  const note = page.getByRole("status", { name: "Last request" });
  await openNotices(page); // a warning waits behind the button in the status line
  await expect(note).toContainText("No window appeared for sleep");
  await expect(note).toContainText("not started again");
  await run("false");
  await openNotices(page);
  await expect(note).toContainText("false ended with status 1 before it showed a window.");
  await expect(note).toContainText("false: it was told to fail");
  await run("true");
  await openNotices(page);
  await expect(note).toContainText("true ended with status 0");
});

test("a click raises a window, gives the keyboard back to the screen, and the mark moves", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await startApp(page, /Terminal/);
  await startApp(page, /Web Browser/);
  const rows = list(page).getByRole("listitem");
  await expect(rows).toHaveCount(2);
  // by window id: the terminal (started first) stays first although the browser is on top
  await expect(rows.nth(0)).toContainText("Terminal");
  await expect(rows.nth(1).locator('button[aria-current="true"]')).toBeVisible();
  await rows.nth(0).getByRole("button").first().click();
  await expect(rows.nth(0).locator('button[aria-current="true"]')).toBeVisible();
  await expect(rows.nth(1).locator('button[aria-current="true"]')).toHaveCount(0);
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  expect((await mockState(page)).desktops["shop/web"].switched).toEqual([1]);
});

test("a window can be switched with the keyboard alone", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await startApp(page, /Terminal/);
  await startApp(page, /Web Browser/);
  const rows = list(page).getByRole("listitem");
  await expect(rows).toHaveCount(2);
  await page.getByRole("button", { name: "Type in the screen" }).focus();
  await rows.nth(0).getByRole("button").first().focus();
  await page.keyboard.press("Enter");
  await expect(rows.nth(0).locator('button[aria-current="true"]')).toBeVisible();
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
});

test("a close that works removes the window; one that opens a question lists the dialog and says the program may be asking", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await startApp(page, /Terminal/);
  await addWindow(page, {
    title: "report.txt",
    app_id: "gedit",
    closes: "dialog",
  });
  const rows = list(page).getByRole("listitem");
  await expect(rows).toHaveCount(2);
  // The close button sits inside its window's title box, at its right, not beside it.
  const row = page.locator(".win-row", {
    has: page.getByRole("button", { name: /^Close gedit: report\.txt/ }),
  });
  const [box, close] = [
    (await row.boundingBox())!,
    (await page.getByRole("button", { name: /^Close gedit: report\.txt/ }).boundingBox())!,
  ];
  expect(close.x).toBeGreaterThan(box.x);
  expect(close.x + close.width).toBeLessThanOrEqual(box.x + box.width + 0.5);
  expect(close.y).toBeGreaterThanOrEqual(box.y);
  expect(close.y + close.height).toBeLessThanOrEqual(box.y + box.height + 0.5);
  expect(await row.evaluate((e) => getComputedStyle(e).borderTopWidth)).toBe("1px");
  expect(
    await page
      .getByRole("button", { name: /^Close gedit: report\.txt/ })
      .evaluate((e) => getComputedStyle(e).borderTopWidth),
  ).toBe("0px");
  await page.getByRole("button", { name: /^Close gedit: report\.txt/ }).click();
  const note = page.getByRole("status", { name: "Last request" });
  await openNotices(page);
  await expect(note).toContainText("gedit: report.txt may be asking something");
  await expect(note).toContainText("not repeated");
  const dialogs = page.getByRole("list", {
    name: "Dialogs of gedit: report.txt",
  });
  await expect(dialogs.getByRole("button", { name: /^gedit Save changes\?/ })).toBeVisible();
  expect((await mockState(page)).desktops["shop/web"].closed).toEqual([2]); // asked once
  // the one that works
  await page.getByRole("button", { name: /^Close Terminal/ }).click();
  await expect(rows).toHaveCount(2); // gedit and its dialog are left
  expect((await mockState(page)).desktops["shop/web"].closed).toEqual([2, 1]);
});

test("a close that does nothing, and a switch while someone moves a window, say so", async ({ page, app, allow }) => {
  allow.console.push(/409/); // the refusal is the daemon's answer, which the browser logs
  await app.login(WEB);
  await openDesktop(page);
  await addWindow(page, {
    title: "busy",
    app_id: "busyapp",
    closes: "nothing",
  });
  const note = page.getByRole("status", { name: "Last request" });
  await page.getByRole("button", { name: /^Close busyapp: busy/ }).click();
  await openNotices(page);
  await expect(note).toContainText("did not close yet");
  await config(page, { switch_busy: true });
  await page.getByRole("button", { name: /^busyapp busy/ }).click();
  await openNotices(page);
  await expect(note).toContainText("Someone is moving or resizing a window");
});

test("the list follows the desktop by itself: a window that opens, without anything being pressed", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await expect(panel(page)).toContainText("No windows are open");
  await addWindow(page, { title: "from elsewhere", app_id: "xclock" });
  await expect(list(page)).toContainText("from elsewhere");
  await addWindow(page, { title: "second", app_id: "xeyes" });
  await expect(list(page).getByRole("listitem")).toHaveCount(2);
});

test("an agent that can't hold a request is polled slowly, and the list still follows", async ({ page, app }) => {
  await config(page, { windows_old: true });
  await app.login(WEB);
  await openDesktop(page);
  const polls = async () => (await mockState(page)).desktops["shop/web"].polls as number;
  const n = await polls();
  await addWindow(page, { title: "late", app_id: "xclock" });
  await expect(list(page)).toContainText("late", { timeout: 10_000 });
  // slowly: nowhere near a request every few hundred milliseconds
  expect((await polls()) - n).toBeLessThanOrEqual(4);
});

test("nothing is asked while the page is hidden, and the list is asked for again when it is shown", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => "hidden",
    });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  const polls = async () => (await mockState(page)).desktops["shop/web"].polls as number;
  await page.waitForTimeout(500);
  const n = await polls();
  await addWindow(page, { title: "while hidden", app_id: "xclock" });
  await page.waitForTimeout(2500);
  expect(await polls()).toBe(n);
  await expect(list(page)).toHaveCount(0);
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => "visible",
    });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect(list(page)).toContainText("while hidden");
});

test("no request for the windows is made once the screen is closed", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.reload(); // the session is closed as the page goes
  await expect(panel(page)).toHaveCount(0);
  await page.waitForTimeout(300);
  const n = ((await mockState(page)).desktops["shop/web"]?.polls ?? 0) as number;
  await page.waitForTimeout(2000);
  expect(((await mockState(page)).desktops["shop/web"]?.polls ?? 0) as number).toBe(n);
});

test("a hostile title is text, cut to a line, and does not widen the page", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 800 });
  await app.login(WEB);
  await openDesktop(page);
  await addWindow(page, {
    title: "<img src=x onerror=alert(1)>‮elif.txt\u0007" + "W".repeat(400),
    app_id: "A".repeat(300),
  });
  const b = list(page).getByRole("button").first();
  await expect(b).toContainText("<img src=x onerror=alert(1)>");
  expect(await b.locator("img").count()).toBe(0);
  expect(await b.textContent()).not.toMatch(/[‮\u0007]/);
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
  const box = (await panel(page).boundingBox())!;
  expect(box.x + box.width).toBeLessThanOrEqual(360);
});

// Keys typed while the list of windows keeps changing all arrive: what the page does when the list changes (rows added,
// dropped, marked) must not move the keyboard focus away from the screen, even for a moment.
test("typing in the screen while the window list changes loses no key and never drops the focus", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  // Every time the focus is not on the screen (the body has it), with what was active before.
  await page.evaluate(() => {
    const w = window as any;
    w.__lost = [];
    document.addEventListener(
      "focusout",
      (e) => !e.relatedTarget && w.__lost.push(`${(e.target as HTMLElement).className} -> nothing`),
      true,
    );
  });
  await page.request.post("/__mock/screen/ctl/clear");
  const text = "windows-keep-changing";
  let n = 0;
  const changer = (async () => {
    while (n >= 0) {
      await addWindow(page, {
        title: `Window ${n++}`,
        app_id: "org.foot.Foot",
        app: "Foot",
      });
      await page.waitForTimeout(40);
    }
  })();
  for (let round = 0; round < 5; round++) for (const ch of text) await page.keyboard.press(ch, { delay: 6 });
  n = -1;
  await changer;
  await page.waitForTimeout(300);
  const keys = ((await (await page.request.get("/__mock/screen/events")).json()) as string[]).filter((e) =>
    e.startsWith("key "),
  );
  expect(await page.evaluate(() => (window as any).__lost), "focus left the screen").toEqual([]);
  expect(keys.filter((e) => e.startsWith("key down")).length, "downs").toBe(text.length * 5);
  expect(keys.filter((e) => e.startsWith("key up")).length, "ups").toBe(text.length * 5);
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
});

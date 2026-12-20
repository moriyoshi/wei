import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The Screen and Terminal tabs fit the window: the whole stage (the whole terminal) is in view with the page at rest, the
// desktop is asked for exactly the size the stage has, and nothing that comes and goes around the stage resizes it.

const API = "/wei/1.0";
const WEB = "/environments/shop/machines/web";
const SIZES: [number, number][] = [
  [1280, 720],
  [1280, 800],
  [1440, 900],
  [1920, 1080],
  [2560, 1440],
  [390, 844],
  [900, 700],
  [1366, 650],
  [1280, 600],
];
const REM = 16;
const MIN_STAGE = 18 * REM;
const MIN_TERM = 16 * REM;

const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const post = async (page: Page, path: string, data: object = {}) =>
  page.request.post(`${API}${path}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });
const status = (page: Page) => page.locator(".screen-status");
const asks = async (page: Page) =>
  ((await (await page.request.get("/__mock/screen/events")).json()) as string[]).filter((e) =>
    e.startsWith("agent monitors"),
  );
const even = (n: number) => Math.floor(n) & ~1;

/** What the page shows right now, as the window shows it. */
const look = (page: Page) =>
  page.evaluate(() => {
    const box = (s: string) => {
      const e = document.querySelector(s) as HTMLElement | null;
      if (!e) return null;
      const b = e.getBoundingClientRect();
      return {
        x: b.x,
        y: b.y,
        w: b.width,
        h: b.height,
        bottom: b.bottom,
        cw: e.clientWidth,
        ch: e.clientHeight,
      };
    };
    const d = document.documentElement;
    return {
      stage: box(".screen-stage"),
      view: box(".screen-view"),
      term: box(".logbox.term"),
      innerHeight: window.innerHeight,
      scrollY: d.scrollHeight - d.clientHeight,
      scrollX: d.scrollWidth - d.clientWidth,
    };
  });

async function openWithWindows(page: Page, app: { login: (p: string) => Promise<void> }, many = true) {
  await app.login(`${WEB}/screen`);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  if (many) {
    await post(page, `/environments/shop/machines/web/desktop/:launch`, {
      app: "firefox.desktop",
    });
    await post(page, `/environments/shop/machines/web/desktop/:launch`, {
      app: "foot.desktop",
    });
    await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2, {
      timeout: 10_000,
    });
  }
}

test.beforeEach(async ({ app }) => app.reset());

for (const [w, h] of SIZES) {
  test(`${w}x${h}: opening the Screen tab shows the whole stage in the window, with the page at rest`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: w, height: h });
    const bodies: { width?: number; height?: number }[] = [];
    page.on(
      "request",
      (r) => r.method() === "POST" && r.url().endsWith("/machines/web/screens") && bodies.push(r.postDataJSON()),
    );
    await openWithWindows(page, app);
    await page.waitForTimeout(900); // the debounce of the viewer's size
    const g = await look(page);
    const s = g.stage!;
    const atMinimum = s.h <= MIN_STAGE + 1;
    expect(s.bottom, "the stage ends inside the window").toBeLessThanOrEqual(g.innerHeight + (atMinimum ? 1e6 : 0.5));
    if (!atMinimum) expect(g.scrollY, "the page doesn't scroll vertically").toBeLessThanOrEqual(0);
    expect(g.scrollX, "no horizontal scrollbar").toBeLessThanOrEqual(0);
    if (w === 1280 && h === 800) expect(s.y, "the stage starts high on a laptop's window").toBeLessThanOrEqual(250);
    // A desktop that is started is asked for the stage's own size: no second resize after opening.
    const v = g.view!; // the viewer's own rectangle, which the page measured before it asked, and the viewer asks for
    const want = {
      width: Math.max(320, even(v.w)),
      height: Math.max(200, even(v.h)),
    };
    {
      expect(bodies).toHaveLength(1);
      expect(bodies[0]).toMatchObject(want);
      // and the viewer, which sees the mock's desktop at its own default size, asks once, for the same size
      expect(await asks(page)).toEqual([`agent monitors ${want.width}x${want.height}`]);
    }
  });

  test(`${w}x${h}: the terminal's last line is in view, with the page at rest`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: w, height: h });
    await app.login(`${WEB}/terminal`);
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    await page.waitForTimeout(500);
    const g = await look(page);
    const t = g.term!;
    const atMinimum = t.h <= MIN_TERM + 1;
    expect(t.bottom, "the terminal ends inside the window").toBeLessThanOrEqual(
      g.innerHeight + (atMinimum ? 1e6 : 0.5),
    );
    // the terminal's own rows end inside its box, and its box inside the window
    const rows = await page.evaluate(() => {
      const r = (document.querySelector(".xterm-screen") as HTMLElement).getBoundingClientRect();
      const box = (document.querySelector(".logbox.term") as HTMLElement).getBoundingClientRect();
      return { bottom: r.bottom, boxBottom: box.bottom };
    });
    expect(rows.bottom).toBeLessThanOrEqual(rows.boxBottom + 0.5);
    expect(g.scrollX).toBeLessThanOrEqual(0);
    if (!atMinimum) expect(g.scrollY, "the page doesn't scroll vertically").toBeLessThanOrEqual(0);
  });
}

test("the stage is asked for once per change: a taller window, the sidebar hidden and shown, a window half the size (200% zoom), full screen, and not for a look at another tab", async ({
  page,
  app,
}) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 2400, height: 1500 });
  await openWithWindows(page, app, false);
  await page.waitForTimeout(900);
  const wantNow = async () => {
    const v = (await look(page)).view!;
    return `agent monitors ${even(v.w)}x${even(v.h)}`;
  };
  const list: string[] = [];
  // One change, one ask for the size the stage then has; then quiet (the debounce is the viewer's, as before).
  const change = async (what: string, f: () => Promise<void>) => {
    const before = (await asks(page)).length;
    await f();
    await expect
      .poll(async () => (await asks(page)).length, {
        message: what,
        timeout: 8000,
      })
      .toBe(before + 1);
    await page.waitForTimeout(800);
    const now = await asks(page);
    expect(now, `${what}: exactly one ask`).toHaveLength(before + 1);
    expect(now.at(-1), what).toBe(await wantNow());
    list.push(now.at(-1)!);
  };
  expect(await asks(page)).toEqual([await wantNow()]);
  await change("a taller window", () => page.setViewportSize({ width: 2400, height: 1600 }));
  await change("the sidebar hidden", () => page.getByRole("button", { name: "Hide sidebar" }).click());
  await change("the sidebar shown", () => page.getByRole("button", { name: "Show sidebar" }).click());
  await change("a window half the size (200% zoom)", () => page.setViewportSize({ width: 1200, height: 800 }));
  await change("a window as it was", () => page.setViewportSize({ width: 2400, height: 1500 }));
  // a look at another tab and back: nothing changed, nothing is asked
  const n = (await asks(page)).length;
  await page.getByRole("tab", { name: "Snapshots" }).click();
  await page.waitForTimeout(500);
  await page.getByRole("tab", { name: "Screen" }).click();
  await page.waitForTimeout(1000);
  expect(await asks(page)).toHaveLength(n);
  // full screen: the viewer is the window's size, then the stage's again
  await change("full screen", async () => {
    await page.getByRole("button", { name: "Full screen" }).click();
  });
  await change("leaving full screen", async () => {
    await page.evaluate(() => document.exitFullscreen());
  });
  expect(new Set(list).size).toBeGreaterThan(2);
});

test("nothing that comes and goes around the stage changes its size: windows in the strip, a message, the clipboard's explanation, a notice", async ({
  page,
  app,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  await openWithWindows(page, app, false);
  await page.waitForTimeout(900);
  const rect = async () => {
    const s = (await look(page)).stage!;
    return [s.x, s.y, s.w, s.h].join(",");
  };
  const first = await rect();
  const count = async () => (await asks(page)).length;
  const n = await count();
  // windows come into the strip (it was there, empty)
  await post(page, `/environments/shop/machines/web/desktop/:launch`, {
    app: "firefox.desktop",
  });
  await post(page, `/environments/shop/machines/web/desktop/:launch`, {
    app: "foot.desktop",
  });
  await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2, {
    timeout: 10_000,
  });
  expect(await rect()).toBe(first);
  // a message about a start, and its dismissal
  await page.getByRole("button", { name: "Apps" }).click();
  await page
    .getByRole("dialog", { name: "Start an app" })
    .getByRole("button", { name: /Calculator/ })
    .click();
  await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText("Calculator opened a window."); // a short message is beside the state
  await expect(status(page)).toContainText("Keys go to the machine now"); // which is still said
  expect(await rect()).toBe(first);
  await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText("", { timeout: 12_000 }); // and leaves it
  expect(await rect()).toBe(first);
  // a warning is a notice behind a button of the status line, which opens over the picture and takes no room either
  await page.getByRole("button", { name: "Run a command" }).click();
  await page.getByRole("textbox", { name: "Command" }).fill("sleep 100");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.getByRole("button", { name: "1 notice" })).toBeVisible();
  expect(await rect()).toBe(first);
  await page.getByRole("button", { name: "1 notice" }).click();
  await expect(page.getByRole("status", { name: "Last request" })).toBeVisible();
  expect(await rect()).toBe(first);
  await page.getByRole("button", { name: "Dismiss this message" }).click();
  await expect(page.getByRole("status", { name: "Last request" })).toHaveCount(0);
  expect(await rect()).toBe(first);
  // the clipboard: its explanation lies over the stage while it is on
  const clip = page.getByRole("switch", { name: "Clipboard" });
  await clip.click();
  await expect(page.locator(".clip-pop.shown")).toBeVisible();
  expect(await rect()).toBe(first);
  await expect(clip).toHaveAttribute("aria-checked", "true");
  await expect(clip).toHaveAccessibleDescription(/On for this session/);
  await clip.press("Escape");
  await expect(page.locator(".clip-pop.shown")).toHaveCount(0);
  await clip.click();
  await expect(clip).toHaveAccessibleDescription(/Off\. Nothing you copy/);
  expect(await rect()).toBe(first);
  // a long list of windows scrolls sideways: the strip keeps its height and the page its width
  for (let i = 0; i < 8; i++)
    await post(page, `/environments/shop/machines/web/desktop/:launch`, {
      command: ["foot", "-T", `a window with a rather long title number ${i}`, "--server"],
    });
  await expect
    .poll(async () => page.getByRole("list", { name: "Open windows" }).getByRole("listitem").count())
    .toBeGreaterThan(8);
  expect(await rect()).toBe(first);
  expect((await look(page)).scrollX).toBeLessThanOrEqual(0);
  // none of it asked the machine for another size
  await page.waitForTimeout(800);
  expect(await count()).toBe(n);
});

test("only the Screen and Terminal tabs are as wide as the window; the other tabs keep their readable width", async ({
  page,
  app,
}) => {
  await page.setViewportSize({ width: 2560, height: 1000 });
  await app.login(`${WEB}/operations`);
  const width = async () => (await page.locator("#main").boundingBox())!.width;
  expect(await width()).toBeLessThanOrEqual(76 * REM + 1);
  await page.getByRole("tab", { name: "Screen" }).click();
  expect(await width()).toBeGreaterThan(2000);
  await page.getByRole("tab", { name: "Terminal" }).click();
  expect(await width()).toBeGreaterThan(2000);
  await page.getByRole("tab", { name: "Snapshots" }).click();
  expect(await width()).toBeLessThanOrEqual(76 * REM + 1);
});

test("the machine page's head has no Open terminal or Open screen: the tabs are the way", async ({ page, app }) => {
  await app.login(`${WEB}/screen`);
  for (const tab of ["Screen", "Terminal", "Overview"]) {
    await page.getByRole("tab", { name: tab }).click();
    await expect(page.getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
    await expect(page.getByRole("link", { name: /^Open (terminal|screen)/ })).toHaveCount(0);
  }
});

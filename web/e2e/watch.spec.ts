import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { openNotices } from "./checks";

// The watching page: while an AI client holds the screen, the Screen tab shows it, read only, and the person can take it over.

const API = "/wei/1.0";
const WEB = "/environments/shop/machines/web/screen";
const DIR = process.env.SHOTS_DIR ?? "test-results/watch-shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
test.beforeEach(async ({ app }) => app.reset());

const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const api = async (page: Page, method: "POST" | "GET", path: string, data?: object) =>
  page.request.fetch(`${API}${path}`, {
    method,
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });
const control = (page: Page, path: string, data: object = {}) => page.request.post(`/__mock/${path}`, { data });
const hold = async (page: Page, o: Record<string, unknown> = {}) =>
  (
    (await (
      await control(page, "ai/screen", {
        environment: "shop",
        machine: "web",
        kind: "desktop",
        client: "Claude Code",
        ...o,
      })
    ).json()) as { id: string }
  ).id;
const mockEvents = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
const mockSessions = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/screen/state")).json()) as {
      sessions: {
        id: string;
        kind: string;
        watch: boolean;
        channels: number;
      }[];
    }
  ).sessions;
const status = (page: Page) => page.getByRole("status", { name: "Screen state" });
const canvas = (page: Page) => page.locator("canvas.screen-canvas");
const picture = (page: Page) => canvas(page).evaluate((c: HTMLCanvasElement) => c.toDataURL());
/** The alerts of the Screen tab (the page has its own region for error toasts, which is also an alert). */
const alerts = (page: Page) => page.locator(".screen-tab").getByRole("alert");
const bar = (page: Page) => page.getByRole("group", { name: "Screen controls" });
const WATCHING = /Claude Code is using this desktop\. You're watching\./;

/** The tab is opened, with a client holding the desktop: the watch is there without a press. */
async function watch(page: Page, app: { login: (p: string) => Promise<void> }, o: Record<string, unknown> = {}) {
  const id = await hold(page, o);
  await app.login(WEB);
  await expect(status(page)).toHaveText(WATCHING, { timeout: 20_000 });
  await expect(status(page)).toHaveAttribute("data-state", "connected", {
    timeout: 20_000,
  });
  await expect(canvas(page)).toBeVisible();
  return id;
}

test("a desktop that an AI client holds is watched when the tab opens, with no press", async ({ page, app }) => {
  await watch(page, app);
  expect(await page.getByRole("button", { name: "Open the desktop" }).count()).toBe(0);
  const s = await mockSessions(page);
  expect(s).toHaveLength(1);
  expect(s[0]).toMatchObject({ kind: "desktop", watch: true });
  await expect(page.locator(".screen-stagebox")).toHaveAttribute("data-watching", "");
  // the picture of the machine is shown: it draws what the client does
  await control(page, "screen/ctl/paint?x=0&y=0&w=300&h=200&color=ff0000");
  const before = await picture(page);
  await control(page, "screen/ctl/paint?x=300&y=0&w=300&h=200&color=00ff00");
  await expect.poll(() => picture(page)).not.toBe(before);
});

test("Take over is the main button; full screen, screenshot and fit stay; everything that acts is gone", async ({
  page,
  app,
}) => {
  await watch(page, app);
  const b = bar(page);
  await expect(b.getByRole("button", { name: "Take over" })).toHaveClass(/primary/);
  await expect(b.getByRole("button", { name: "Full screen" })).toBeVisible();
  await expect(b.getByRole("button", { name: "Screenshot" })).toBeVisible();
  await expect(b.getByLabel("Fit").locator("option")).toHaveText(["Scale to fit", "Actual size"]);
  for (const name of ["Type in the screen", "Apps", "Run a command", "Stop desktop", "Ctrl+Alt+Del"])
    await expect(b.getByRole("button", { name })).toHaveCount(0);
  await expect(b.getByRole("switch")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Keyboard layout/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Take over the desktop/ })).toHaveCount(0);
  // what taking over does to the client is said before the press
  await expect(page.locator("#takeover-hint")).toContainText("ends Claude Code's use of the desktop");
  await expect(page.getByRole("button", { name: "Take over" })).toHaveAccessibleDescription(
    /Nothing in the machine is stopped/,
  );
});

test("a screenshot of the watched screen works", async ({ page, app }) => {
  await watch(page, app);
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Screenshot" }).click();
  expect((await download).suggestedFilename()).toMatch(/\.png$/);
});

test("nothing a person types or clicks over the picture reaches the machine, and the keys stay with the page", async ({
  page,
  app,
}) => {
  await watch(page, app);
  await page.waitForTimeout(500);
  const before = (await mockEvents(page)).length;
  const box = (await canvas(page).boundingBox())!;
  await page.mouse.move(box.x + 100, box.y + 100);
  await page.mouse.down();
  await page.mouse.up();
  await page.mouse.wheel(0, 300);
  await canvas(page).click({ position: { x: 50, y: 50 } });
  await page.keyboard.type("hello");
  await page.keyboard.press("Control+Alt+Delete");
  await page.waitForTimeout(500);
  const sent = (await mockEvents(page))
    .slice(before)
    .filter((e) => /^(key|mouse|agent (clipboard|preedit|commit))/.test(e));
  expect(sent).toEqual([]);
  // Tab walks on through the page's own controls: the picture takes no focus
  await page.getByRole("button", { name: "Take over" }).focus();
  await page.keyboard.press("Tab");
  expect(await page.evaluate(() => document.activeElement?.className ?? "")).not.toContain("screen-canvas");
  expect(await canvas(page).evaluate((c) => getComputedStyle(c).cursor)).toBe("default");
});

test("the window strip shows the client's windows and has nothing to press", async ({ page, app }) => {
  await watch(page, app);
  await control(page, "screen/window", {
    env: "shop",
    machine: "web",
    title: "Docs",
    app: "firefox.desktop",
  });
  await control(page, "screen/window", {
    env: "shop",
    machine: "web",
    title: "~ : zsh",
    app: "foot.desktop",
  });
  const list = page.getByRole("list", { name: "Open windows" });
  await expect(list.getByRole("listitem")).toHaveCount(2, { timeout: 15_000 });
  await expect(list.getByRole("button")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Close / })).toHaveCount(0);
  await expect(list).toContainText("Docs");
});

test("taking over opens the normal screen without another click, and the client is told", async ({ page, app }) => {
  const id = await watch(page, app);
  await page.getByRole("button", { name: "Take over" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
  await expect(page.getByRole("button", { name: "Type in the screen" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Take over" })).toHaveCount(0);
  await expect(page.locator(".screen-stagebox")).not.toHaveAttribute("data-watching", "");
  const ai = (await (await page.request.get("/__mock/ai/screens")).json()) as {
    id: string;
    state: string;
    reason?: string;
  }[];
  expect(ai.find((s) => s.id === id)).toMatchObject({
    state: "ended",
    reason: "a person took the desktop over",
  });
  expect((await mockSessions(page)).filter((s) => s.watch)).toHaveLength(0);
});

test("the client closes its screen: 'has finished', with Open, and nothing opens by itself", async ({ page, app }) => {
  const id = await watch(page, app);
  await control(page, "ai/screen-end", { id, reason: "closed by the client" });
  await expect(page.getByText("Claude Code has finished with the desktop.")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(/closed by the client/), "said once, in the page's words").toHaveCount(0);
  await expect(alerts(page)).toHaveCount(0);
  await page.waitForTimeout(1500);
  expect(await mockSessions(page)).toHaveLength(0);
  await page.screenshot({ path: join(DIR, "watch-finished.png") });
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
});

test("the daemon's reason for the end is shown where it adds something", async ({ page, app }) => {
  const id = await watch(page, app);
  await control(page, "ai/screen-end", { id, reason: "idle for 10m0s" });
  await expect(page.getByText("Claude Code has finished with the desktop.")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("Why: Idle for 10m0s.")).toBeVisible();
});

test("a person takes the screen over from somebody else: says so, and offers nothing by itself", async ({
  page,
  app,
}) => {
  await watch(page, app);
  await control(page, "screen/close", {
    env: "shop",
    machine: "web",
    kind: "desktop",
    code: 4011,
    reason: "A person took the screen over.",
  });
  await expect(page.getByText("Somebody else took the desktop over.")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText("A person took the screen over.", { exact: false }), "said once").toHaveCount(0);
  await expect(alerts(page)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible();
});

test("an AI client takes the idle screen you had: you go on watching it, with a message, and no 'Screen closed' on the way", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
  const seen: string[] = [];
  await page.exposeFunction("sawText", (t: string) => seen.push(t));
  await page.evaluate(() => {
    new MutationObserver(() => {
      const t = document.body.innerText;
      if (/Screen closed|stopped working|was closed/.test(t)) (window as any).sawText(t.slice(0, 200));
    }).observe(document.body, {
      subtree: true,
      childList: true,
      characterData: true,
    });
  });
  await hold(page, { takes_over: true });
  await expect(status(page)).toHaveText(/Claude Code took the desktop over\. You're watching\./, { timeout: 15_000 });
  // why it is so is a notice, behind the button of the status line (nothing of ours lies on the picture), and the tag is in the line too
  await expect(page.locator(".screen-status-row .tag")).toHaveText("Watching");
  await openNotices(page);
  await expect(page.getByLabel("Why you are watching")).toContainText(
    "An AI client (Claude Code) took the desktop over",
  );
  await expect(page.getByRole("button", { name: "Take over" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Type in the screen" })).toHaveCount(0);
  expect(seen, "no alert for the screen that was closed").toEqual([]);
  await expect(alerts(page)).toHaveCount(0);
  await page.screenshot({ path: join(DIR, "watch-taken-over-from-you.png") });
});

test("when the client is gone by the time the watch is asked for, the normal chooser says so", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/409/);
  // The list of the client's screens is a few seconds old: the page sees a screen that the daemon no longer has.
  await page.route("**/mcp/screens", (route) =>
    route.fulfill({
      json: {
        type: "sync",
        status_code: 200,
        metadata: {
          screens: [
            {
              id: "scr_0123456789abcdef",
              environment: "shop",
              machine: "web",
              kind: "desktop",
              owner: "token:x",
              client: "Claude Code",
              state: "open",
              created_at: new Date().toISOString(),
              last_used_at: new Date().toISOString(),
            },
          ],
        },
      },
    }),
  );
  await app.login(WEB);
  await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("status", { name: "Why the screen is closed" })).toContainText(
    "No AI client is using the desktop",
  );
  await expect(alerts(page)).toHaveCount(0);
});

test("a screen that eight people already watch says so, and offers to take over", async ({ page, app, allow }) => {
  allow.console.push(/409/);
  await hold(page);
  await app.login("/environments/shop");
  for (let i = 0; i < 8; i++)
    expect(
      (
        await api(page, "POST", "/environments/shop/machines/web/screens", {
          kind: "desktop",
          watch: true,
        })
      ).status(),
    ).toBe(201);
  await page.goto(WEB);
  await expect(page.getByText("The desktop has all the watchers it allows.")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Watch the desktop" })).toHaveCount(0);
  await page.screenshot({ path: join(DIR, "watch-full.png") });
  await page.getByRole("button", { name: "Take over the desktop" }).click();
  await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
});

test("the daemon's own words: watch needs a held screen, and nothing but the kind", async ({ page, app, allow }) => {
  allow.console.push(/40\d/);
  await app.login("/environments/shop");
  const r = await api(page, "POST", "/environments/shop/machines/web/screens", {
    kind: "desktop",
    watch: true,
  });
  expect(r.status()).toBe(409);
  expect(((await r.json()) as { metadata: { code: string } }).metadata.code).toBe("screen_not_held");
  await hold(page);
  const bad = await api(page, "POST", "/environments/shop/machines/web/screens", {
    kind: "desktop",
    watch: true,
    take_over: true,
    width: 800,
  });
  expect(bad.status()).toBe(400);
  expect(JSON.stringify(await bad.json())).toMatch(/take_over[\s\S]*width|width[\s\S]*take_over/);
  const ok = await api(page, "POST", "/environments/shop/machines/web/screens", { kind: "desktop", watch: true });
  expect(ok.status()).toBe(201);
  expect((await ok.json()) as object).toMatchObject({
    metadata: { read_only: true, client: "Claude Code" },
  });
  const list = (await (await api(page, "GET", "/mcp/screens")).json()) as {
    metadata: { screens: { watchers?: number }[] };
  };
  expect(list.metadata.screens[0]!.watchers).toBe(1);
});

test("a lost connection offers Reconnect, which watches again", async ({ page, app }) => {
  await watch(page, app);
  await control(page, "screen/close", {
    env: "shop",
    machine: "web",
    kind: "desktop",
    drop: true,
  });
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible({
    timeout: 10_000,
  });
  await expect(alerts(page)).toContainText("stopped working");
  await page.getByRole("button", { name: "Reconnect" }).click();
  await expect(status(page)).toHaveText(WATCHING, { timeout: 20_000 });
  expect((await mockSessions(page)).filter((s) => s.watch)).toHaveLength(1);
});

test("the AI clients page offers Watch, which leads to the Screen tab, watching", async ({ page, app }) => {
  await hold(page);
  await app.login("/ai");
  const link = page.getByRole("link", { name: /^Watch the desktop of web/ });
  await expect(link).toBeVisible();
  await expect(page.getByRole("link", { name: /Open screen/ })).toHaveCount(0);
  await link.click();
  await expect(status(page)).toHaveText(WATCHING, { timeout: 20_000 });
});

test("when the client last read the clipboard has its place in the status line", async ({ page, app }) => {
  const id = await watch(page, app);
  await expect(page.getByLabel("Clipboard use")).toHaveCount(0);
  await control(page, "ai/screen-clipboard", { id, ago_ms: 2 * 60_000 });
  await expect(page.getByLabel("Clipboard use")).toHaveText("It read the clipboard 2 minutes ago.", {
    timeout: 15_000,
  });
  await expect(status(page)).toHaveText(WATCHING); // the sentence that is read out does not change
});

test("the state is announced once, as a status; no alert comes with the watch", async ({ page, app }) => {
  await page.addInitScript(() => {
    (window as any).__said = [];
    new MutationObserver((ms) => {
      for (const m of ms) {
        const el = (m.target instanceof Element ? m.target : m.target.parentElement)?.closest(
          "[role=status],[role=alert]",
        );
        if (el && /watching/i.test(el.textContent ?? ""))
          (window as any).__said.push(`${el.getAttribute("role")}:${el.textContent}`);
      }
    }).observe(document, {
      subtree: true,
      childList: true,
      characterData: true,
    });
  });
  await watch(page, app);
  await page.waitForTimeout(1000);
  const said = await page.evaluate(() => (window as any).__said as string[]);
  expect(said.filter((s) => s.startsWith("alert:"))).toEqual([]);
  expect([...new Set(said)], "one sentence").toEqual([`status:Claude Code is using this desktop. You're watching.`]);
});

for (const [w, h] of [
  [1280, 720],
  [1280, 800],
  [1920, 1080],
  [390, 844],
] as [number, number][]) {
  test(`${w}x${h}: the watching state fits the window, with the page at rest, and nothing is asked of the machine's size`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: w, height: h });
    const id = await watch(page, app);
    await control(page, "ai/screen-clipboard", { id, ago_ms: 5 * 60_000 });
    await control(page, "screen/window", {
      env: "shop",
      machine: "web",
      title: "Docs",
      app: "firefox.desktop",
    });
    await control(page, "screen/window", {
      env: "shop",
      machine: "web",
      title: "~ : zsh",
      app: "foot.desktop",
    });
    await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2, {
      timeout: 15_000,
    });
    await expect(page.getByLabel("Clipboard use")).toBeVisible({
      timeout: 15_000,
    });
    await page.waitForTimeout(900);
    const g = await page.evaluate(() => {
      const r = (s: string) => {
        const e = document.querySelector(s) as HTMLElement | null;
        const b = e?.getBoundingClientRect();
        return b
          ? {
              y: b.y,
              h: b.height,
              w: b.width,
              bottom: b.bottom,
              right: b.right,
            }
          : null;
      };
      const d = document.documentElement;
      return {
        stage: r(".screen-stage"),
        take: r(".screen-toolbar .btn.primary"),
        innerHeight: window.innerHeight,
        innerWidth: window.innerWidth,
        scrollX: d.scrollWidth - d.clientWidth,
        scrollY: d.scrollHeight - d.clientHeight,
      };
    });
    expect(g.scrollX, "no horizontal scrolling").toBeLessThanOrEqual(0);
    expect(g.stage!.h, "the stage keeps its minimum").toBeGreaterThanOrEqual(18 * 16 - 1);
    if (g.stage!.h > 18 * 16 + 1) expect(g.stage!.bottom).toBeLessThanOrEqual(g.innerHeight + 0.5);
    expect(g.take!.right, "Take over is in the window").toBeLessThanOrEqual(g.innerWidth);
    expect(await page.getByRole("button", { name: "Take over" }).isVisible()).toBe(true);
    // a watch never asks the machine for another size
    expect((await mockEvents(page)).filter((e) => e.startsWith("agent monitors"))).toEqual([]);
    await page.screenshot({ path: join(DIR, `watch-${w}x${h}.png`) });
  });
}

test("an AI client working in the desktop, watched on a narrow window: the picture follows it, and nothing is cut off", async ({
  page,
  app,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 390, height: 844 });
  await watch(page, app);
  await control(page, "screen/window", {
    env: "shop",
    machine: "web",
    title: "A very long title of a window that the client opened, which will not fit",
    app: "firefox.desktop",
  });
  await control(page, "screen/window", {
    env: "shop",
    machine: "web",
    title: "~ : zsh",
    app: "foot.desktop",
  });
  await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2, {
    timeout: 15_000,
  });
  const frames: string[] = [];
  for (const color of ["ff0000", "00ff00", "0000ff"]) {
    await control(page, `screen/ctl/paint?x=0&y=0&w=600&h=400&color=${color}`);
    await page.waitForTimeout(300);
    frames.push(await picture(page));
  }
  expect(new Set(frames).size, "each of the client's changes is seen").toBe(3);
  const g = await page.evaluate(() => {
    const d = document.documentElement;
    return { scrollX: d.scrollWidth - d.clientWidth };
  });
  expect(g.scrollX).toBeLessThanOrEqual(0);
  await page.screenshot({ path: join(DIR, "watch-390-client-working.png") });
});

test("pictures: the watching page, light and dark", async ({ page, app }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await watch(page, app);
  await control(page, "ai/screen-clipboard", { id, ago_ms: 2 * 60_000 });
  await control(page, "screen/window", {
    env: "shop",
    machine: "web",
    title: "Docs",
    app: "firefox.desktop",
  });
  await control(page, "screen/ctl/paint?x=0&y=0&w=500&h=300&color=3060c0");
  await expect(page.getByLabel("Clipboard use")).toBeVisible({
    timeout: 15_000,
  });
  for (const theme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await page.waitForTimeout(300);
    await page.screenshot({ path: join(DIR, `watch-${theme}.png`) });
  }
});

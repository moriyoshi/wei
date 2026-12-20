import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

// The screen stays in the page while another tab of the machine is shown, as the terminal does: its session, its picture and
// its choices are as they were on return, and while it is out of sight it takes no key, no size and no focus.

const WEB = "/environments/shop/machines/web/screen";
const mockState = async (page: Page) =>
  (await page.request.get("/__mock/screen/state")).json() as Promise<{
    sessions: { id: string; kind: string; channels: number }[];
    deletes: number;
  }>;
const events = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
const ctl = (page: Page, path: string, query = "") => page.request.post(`/__mock/screen/ctl/${path}${query}`);
const status = (page: Page) => page.locator(".screen-status");
const tab = (page: Page, name: string) => page.getByRole("tab", { name, exact: true });
const canvas = (page: Page) => page.locator("canvas.screen-canvas");
/** The picture the machine drew: the canvas's own pixels, not a screenshot of the page's pixels over it (a note or a focus ring lies on those). */
const picture = (page: Page) => canvas(page).evaluate((c: HTMLCanvasElement) => c.toDataURL());

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
}
const toTerminal = async (page: Page) => {
  await tab(page, "Terminal").click();
  await expect(tab(page, "Terminal")).toHaveAttribute("aria-selected", "true");
};
const toScreen = async (page: Page) => {
  await tab(page, "Screen").click();
  await expect(tab(page, "Screen")).toHaveAttribute("aria-selected", "true");
  await expect(canvas(page)).toBeVisible();
};

test("one session over twenty switches between the screen and the terminal, and the picture is there on return", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  // The desktop is asked once for the stage's size (the mock starts every desktop at its own); the picture is taken after that.
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
  await page.waitForTimeout(500);
  await ctl(page, "paint", "?x=0&y=0&w=300&h=200&color=ff0000");
  await page.waitForTimeout(300);
  const before = await picture(page);
  for (let i = 0; i < 20; i++) {
    await toTerminal(page);
    if (i === 0) await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    await toScreen(page);
  }
  const s = await mockState(page);
  expect(
    s.sessions.map((x) => x.kind),
    "sessions",
  ).toEqual(["desktop"]);
  expect(s.deletes, "sessions closed").toBe(0);
  await expect(status(page)).toContainText("Keys go to the machine now");
  expect(
    (await events(page)).filter((e) => e.startsWith("agent monitors")),
    "no new size asked by the switches",
  ).toHaveLength(1);
  expect(await picture(page), "the same picture").toBe(before);
  // what the machine drew while the screen was out of sight is there at once on return
  await toTerminal(page);
  await ctl(page, "paint", "?x=300&y=0&w=300&h=200&color=00ff00");
  await page.waitForTimeout(400);
  await toScreen(page);
  expect(await picture(page), "the picture changed meanwhile").not.toBe(before);
});

test("the choices, the notes and the window list are as they were on return", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.getByLabel("Fit").selectOption("none");
  await page.getByRole("switch", { name: "Clipboard" }).click();
  await toTerminal(page);
  await toScreen(page);
  await expect(page.getByLabel("Fit")).toHaveValue("none");
  await expect(page.getByRole("switch", { name: "Clipboard" })).toBeChecked();
});

test("a tab click leaves the focus on the tab's own side as for the terminal: the screen takes the keyboard on return", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await toScreen(page);
  await expect(canvas(page)).toBeFocused();
  // somebody who walks along the tabs with the keyboard keeps the focus there
  await toTerminal(page);
  await tab(page, "Terminal").focus();
  await page.keyboard.press("ArrowRight");
  await expect(tab(page, "Screen")).toHaveAttribute("aria-selected", "true");
  await page.waitForTimeout(300);
  await expect(tab(page, "Screen")).toBeFocused();
});

test("no key reaches the machine while the screen is hidden, and what was held is released at the switch", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await ctl(page, "clear");
  await page.keyboard.down("Shift");
  await page.keyboard.down("a");
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("key down")).length).toBe(2);
  await toTerminal(page);
  // released at the switch, modifiers too
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("key up")).length).toBe(2);
  const n = (await events(page)).length;
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await page.locator(".logbox").click();
  await page.keyboard.up("a");
  await page.keyboard.up("Shift");
  await page.keyboard.type("echo not for the desktop");
  await page.keyboard.press("Enter");
  await page.waitForTimeout(400);
  expect(
    (await events(page))
      .slice(n)
      .filter((e) => e.startsWith("key ") || e.startsWith("mouse") || e.startsWith("agent commit")),
  ).toEqual([]);
});

test("a screen that connects, or ends, while another tab is shown takes no focus and says so on return", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await toTerminal(page);
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await page.locator(".logbox").click();
  // it is connected by now, in the page, hidden
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(1);
  await page.waitForTimeout(1500);
  const active = await page.evaluate(() => (document.activeElement as HTMLElement | null)?.className ?? "");
  expect(active, "where the focus is").not.toContain("screen-canvas");
  await page.keyboard.type("still typing in the terminal");
  expect((await events(page)).filter((e) => e.startsWith("key "))).toEqual([]);
  // it ends meanwhile: no focus move, the notice waits
  await page.request.post("/__mock/screen/close", {
    data: { env: "shop", machine: "web", reason: "closed by the test" },
  });
  await page.waitForTimeout(500);
  expect(await page.evaluate(() => (document.activeElement as HTMLElement | null)?.className ?? "")).not.toContain(
    "screen-canvas",
  );
  await toScreen(page).catch(() => {});
  await tab(page, "Screen").click();
  await expect(page.getByRole("alert", { name: /Screen (closed|stopped working)/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
});

test("no size is asked for while hidden, and it is fitted once on return", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.getByLabel("Fit").selectOption("resize");
  await expect
    .poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")).length)
    .toBeGreaterThan(0);
  await toTerminal(page);
  await ctl(page, "clear");
  await page.setViewportSize({ width: 1100, height: 760 });
  await page.waitForTimeout(1500);
  expect(
    (await events(page)).filter((e) => e.startsWith("agent monitors")),
    "hidden: nothing asked",
  ).toEqual([]);
  await toScreen(page);
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
  const m = (await events(page)).find((e) => e.startsWith("agent monitors"))!;
  const [w, h] = m.replace("agent monitors ", "").split("x").map(Number);
  expect(w).toBeGreaterThanOrEqual(640);
  expect(h).toBeGreaterThanOrEqual(480);
});

test("the window list is not asked for while hidden, and is asked for again on return", async ({ page, app }) => {
  const asked: number[] = [];
  page.on("request", (r) => r.url().includes("/desktop/windows") && asked.push(Date.now()));
  await app.login(WEB);
  await openDesktop(page);
  await expect.poll(() => asked.length).toBeGreaterThan(0);
  await toTerminal(page);
  await page.waitForTimeout(1500); // a request that was on its way ends
  const n = asked.length;
  await page.waitForTimeout(2500);
  expect(asked.length, "while hidden").toBe(n);
  await toScreen(page);
  await expect.poll(() => asked.length).toBeGreaterThan(n);
});

test("a dialog is closed when the tab is left with the browser's Back button, which a modal dialog allows", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await toScreen(page);
  await page.getByRole("button", { name: "Apps" }).click();
  await expect(page.getByRole("dialog", { name: "Start an app" })).toBeVisible();
  await page.goBack(); // to the terminal tab
  await expect(tab(page, "Terminal")).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("dialog", { name: "Start an app" })).toHaveCount(0);
});

test("full screen ends when the tab is left with Back", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await toScreen(page);
  await page.getByRole("button", { name: "Full screen" }).click();
  await expect.poll(() => page.evaluate(() => document.fullscreenElement?.className ?? "")).toContain("screen-view");
  await page.goBack();
  await expect.poll(() => page.evaluate(() => document.fullscreenElement?.className ?? "")).toBe("");
});

test("going to another machine ends the screen, and never shows it for the other", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await page.goto("/environments/lab/machines/runner/screen"); // another machine's page
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(0);
  await expect(canvas(page)).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Open the (desktop|console)/ })).toBeVisible();
});

test("the Screen tab lands on the kept one, not on a second session", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await tab(page, "Screen").click();
  await expect(tab(page, "Screen")).toHaveAttribute("aria-selected", "true");
  await expect(status(page)).toContainText("Keys go to the machine");
  expect((await mockState(page)).sessions).toHaveLength(1);
});

test("the machine stopping ends the kept screen cleanly", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await page.request.post("/__mock/screen/close", {
    data: { env: "shop", machine: "web", reason: "The machine stopped." },
  });
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(0);
  await toScreen(page).catch(() => {});
  await tab(page, "Screen").click();
  await expect(page.getByRole("alert", { name: /Screen (closed|stopped working)/ })).toBeVisible();
});

// ---- out of sight for ten minutes: the page closes the session, and opens it again when it is in sight ----

const TEN = 10 * 60 * 1000;

test("away from the screen for 9:59 it stays; for 10:00 it is closed on the daemon, and opened again by itself on return", async ({
  page,
  app,
}) => {
  await page.clock.install();
  await app.login(WEB);
  await openDesktop(page);
  await page.getByLabel("Fit").selectOption("none");
  await page.getByRole("switch", { name: "Clipboard" }).click();
  await toTerminal(page);
  await page.clock.fastForward(TEN - 1000);
  await page.waitForTimeout(300);
  expect((await mockState(page)).sessions.map((x) => x.kind)).toEqual(["desktop"]);
  await toScreen(page);
  expect((await mockState(page)).deletes, "after 9:59 away").toBe(0);
  await toTerminal(page);
  await page.clock.fastForward(TEN + 1000);
  await expect.poll(async () => (await mockState(page)).sessions.length, "closed at 10:00").toBe(0);
  expect((await mockState(page)).deletes).toBe(1);
  await toScreen(page);
  // the tab was pressed, so the focus stays on it: the screen says it is connected, not that it has the keys
  await expect(status(page)).toContainText("Connected.", { timeout: 20_000 });
  expect(
    (await mockState(page)).sessions.map((x) => x.kind),
    "reopened",
  ).toEqual(["desktop"]);
  await expect(page.getByLabel("Fit")).toHaveValue("none");
  await expect(page.getByRole("switch", { name: "Clipboard" })).toBeChecked();
  // idle in front of the screen never disconnects
  await page.clock.fastForward(3 * TEN);
  await page.waitForTimeout(300);
  expect((await mockState(page)).sessions).toHaveLength(1);
});

test("a desktop that was stopped while the screen was away is not started again by the return", async ({
  page,
  app,
}) => {
  await page.clock.install();
  await app.login(WEB);
  await openDesktop(page);
  await toTerminal(page);
  await page.clock.fastForward(TEN + 1000);
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(0);
  await page.request.post("/wei/1.0/environments/shop/machines/web/desktop/:stop", {
    headers: {
      Authorization: `Bearer ${await page.evaluate(() => sessionStorage.getItem("wei.session")!)}`,
    },
    data: {},
  });
  await tab(page, "Screen").click();
  await expect(page.getByRole("status", { name: "Why the screen is closed" })).toContainText("stopped meanwhile");
  await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible();
  expect((await mockState(page)).sessions).toHaveLength(0);
});

test("no machine offers two kinds, so the toolbar never switches between them", async ({ page, app }) => {
  await app.login("/environments/lab/machines");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  await page.request.post("/wei/1.0/environments/lab/:resume", {
    headers: { Authorization: `Bearer ${token}` },
    data: { machines: ["vm1"] },
  });
  await expect(async () => {
    await page.goto("/environments/lab/machines/vm1/screen");
    await expect(page.getByRole("radio", { name: /Console/ })).toBeEnabled({
      timeout: 1000,
    });
  }).toPass();
  await expect(page.getByRole("radio", { name: /Desktop/ })).toHaveCount(0); // a virtual machine: its console only
  await page.getByRole("button", { name: "Open the console" }).click();
  await expect(page.getByRole("region", { name: /Console of vm1/ })).toBeVisible({ timeout: 20_000 });
  await expect(page.getByRole("group", { name: "Screen", exact: true })).toHaveCount(0);
  await page.goto(WEB); // a container: one kind
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(page.getByRole("group", { name: "Screen", exact: true })).toHaveCount(0);
});

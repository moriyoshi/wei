import { test, expect } from "./fixtures";
import { runningOperationId } from "./pages";

test.beforeEach(async ({ app }) => app.reset());

const stats = async (request: import("@playwright/test").APIRequestContext) =>
  (await (await request.get("/__mock/stats")).json()) as {
    stateClients: number;
    opSubscribers: number;
  };

test("one state stream per tab, and reconnecting shows quietly then recovers", async ({
  page,
  app,
  request,
  allow,
}) => {
  allow.console.push(/503/, /ERR_/);
  await app.login();
  await expect(page.getByText("Live").first()).toBeVisible();
  expect((await stats(request)).stateClients).toBe(1);
  await app.config({ events_down: true });
  await request.post("/__mock/drop-events");
  await expect(page.getByText("Reconnecting...").first()).toBeVisible();
  // The rest of the page keeps working with what it has.
  await expect(page.getByRole("region", { name: "shop" })).toBeVisible();
  await app.config({ events_down: false });
  await expect(page.getByText("Live").first()).toBeVisible({ timeout: 20_000 });
  await expect.poll(async () => (await stats(request)).stateClients).toBe(1);
});

test("live updates arrive without reloading: another client halts a machine", async ({ page, app, request }) => {
  await app.login("/environments/shop/machines/db");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session"));
  const pane = page.getByRole("region", { name: "Status", exact: true });
  await expect(pane.locator(".state", { hasText: "Running" })).toBeVisible();
  await request.post("/wei/1.0/environments/shop/:halt", {
    headers: { Authorization: `Bearer ${token}` },
    data: { machines: ["db"] },
  });
  await expect(pane.locator(".state", { hasText: "Stopped" })).toBeVisible();
});

test("a tab holds at most one operation stream, and none when no log is open", async ({ page, app, request }) => {
  await app.login("/environments/lab/machines/runner/operations");
  await expect(page.getByRole("link", { name: "Log of provision" })).toBeVisible();
  await expect.poll(async () => (await stats(request)).opSubscribers).toBe(0); // the table streams nothing
  await page.getByRole("link", { name: "Log of provision" }).click();
  await expect.poll(() => app.termText()).toContain("tick 1");
  await expect.poll(async () => (await stats(request)).opSubscribers).toBe(1);
  await page.goBack();
  await expect.poll(async () => (await stats(request)).opSubscribers).toBe(0);
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session"));
  const id = await runningOperationId(request, token!);
  await page.goto(`/activity/${id}`);
  await expect.poll(async () => (await stats(request)).opSubscribers).toBe(1);
  expect((await stats(request)).stateClients).toBe(1);
});

test("terminal: connects, echoes, resizes, ends cleanly and starts a new session", async ({ page, app }) => {
  await app.login("/environments/shop/machines/web/terminal");
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await expect.poll(() => app.termText()).toContain("Welcome to web");
  await page.locator(".logbox").click();
  await page.keyboard.type("echo hello from the browser");
  await page.keyboard.press("Enter");
  await expect.poll(() => app.termText()).toMatch(/hello from the browser\s*\n.*\$/);
  await page.keyboard.type("size");
  await page.keyboard.press("Enter");
  await expect.poll(async () => /\d+x\d+/.test(await app.termText())).toBe(true);
  const before = (await app.termText()).match(/(\d+)x(\d+)/);
  await page.setViewportSize({ width: 900, height: 700 });
  // The window resize reaches the daemon a moment later, so ask again until the answer changes.
  await expect
    .poll(async () => {
      await page.keyboard.type("size");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(400);
      const all = [...(await app.termText()).matchAll(/(\d+)x(\d+)/g)];
      return all.at(-1)?.[1];
    })
    .not.toBe(before![1]);
  await page.keyboard.type("exit");
  await page.keyboard.press("Enter");
  await expect(page.getByText("The shell exited with status 0.")).toBeVisible();
  await expect(page.getByText("Ended", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "New session" }).click();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await expect.poll(() => app.termText()).toContain("Welcome to web");
});

test("terminal for a machine that isn't running says so", async ({ page, app }) => {
  await app.login("/environments/blog/machines/site/terminal");
  await expect(page.getByRole("heading", { name: "The terminal isn't available yet" })).toBeVisible();
});

test("terminal ticket is single use", async ({ page, app, request, allow }) => {
  allow.console.push(/WebSocket connection/);
  await app.login("/environments/shop/machines/web");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session"));
  const t = await (
    await request.post("/wei/1.0/environments/shop/machines/web/:terminal-ticket", {
      headers: { Authorization: `Bearer ${token}` },
    })
  ).json();
  const url = `ws://127.0.0.1:8470/wei/1.0/environments/shop/machines/web/terminal?ticket=${t.metadata.token}`;
  const results = await page.evaluate(async (u) => {
    const tryOnce = () =>
      new Promise<string>((res) => {
        const ws = new WebSocket(u);
        ws.onopen = () => {
          ws.close();
          res("open");
        };
        ws.onerror = () => res("refused");
      });
    return [await tryOnce(), await tryOnce()];
  }, url);
  expect(results).toEqual(["open", "refused"]);
});

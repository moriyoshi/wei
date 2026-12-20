import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The terminal that the daemon keeps (docs/web-terminal.md), against the mock daemon's toy shell (mock/webterm.mjs): `echo`,
// `seq N`, `size`, `vi` (a full-screen program, left with q), `exit [N]`.

test.beforeEach(async ({ app }) => app.reset());

const TERM = "/environments/shop/machines/web/terminal";
const input = (page: Page) => page.getByLabel("Terminal input");
const rows = (page: Page) => page.locator(".xterm-rows").first();
const connected = (page: Page) => expect(page.getByText("Connected", { exact: true })).toBeVisible();
const ctl = async (page: Page, op: string, data: object = {}) =>
  (await page.request.post(`/__mock/webterm/${op}`, { data })).json();
const state = (page: Page) =>
  ctl(page, "state") as Promise<{
    stats: { creates: number; attaches: number };
    sessions: {
      id: string;
      state: string;
      reason?: string;
      buf: string;
      viewers: number;
    }[];
  }>;
async function run(page: Page, line: string) {
  await input(page).focus();
  await page.keyboard.type(line);
  await page.keyboard.press("Enter");
}
const endButton = (page: Page) => page.getByRole("button", { name: "End session", exact: true });

test("a reload brings back the same shell with what it printed, without a question", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "seq 80");
  await run(page, "echo marker-keep");
  await expect(rows(page)).toContainText("marker-keep");
  await page.reload();
  await connected(page);
  await expect(rows(page)).toContainText("marker-keep");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  const s = await state(page);
  expect(s.stats.creates).toBe(1);
  expect(s.stats.attaches).toBe(2);
  // and it is still the shell: typing goes on
  await run(page, "echo after-reload");
  await expect(rows(page)).toContainText("after-reload");
});

test("a visit to another page and back is the same shell", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "echo marker-visit");
  await expect(rows(page)).toContainText("marker-visit");
  await page.getByRole("navigation", { name: "Breadcrumb" }).getByRole("link", { name: "shop" }).click();
  await expect(page).toHaveURL(/\/environments\/shop$/);
  await page.goBack();
  await connected(page);
  await expect(rows(page)).toContainText("marker-visit");
  expect((await state(page)).stats.creates).toBe(1);
});

test("the hint says how long a shell is kept, with the time the daemon reports", async ({ page, app }) => {
  await app.config({ webterm_detach_minutes: 3 });
  await app.login(TERM);
  await connected(page);
  await expect(
    page.getByText(/kept on the machine for 3 minutes after you leave this page, with what it printed/),
  ).toBeVisible();
  await expect(page.getByText(/unless the daemon is set otherwise/)).toHaveCount(0);
});

test("an older daemon that doesn't say how long gets the default, with a caveat", async ({ page, app }) => {
  await app.config({ webterm_no_minutes: true });
  await app.login(TERM);
  await connected(page);
  await expect(
    page.getByText(
      /kept on the machine for 10 minutes after you leave this page \(unless the daemon is set otherwise\)/,
    ),
  ).toBeVisible();
});

test("another session is offered to pick up, only while there is one", async ({ page, app, browser }) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "echo from-the-first");
  await expect(rows(page)).toContainText("from-the-first");
  await expect(page.getByRole("heading", { name: "Sessions on this machine" })).toHaveCount(0);

  // a second tab starts a shell of its own, and is offered the first one, which nobody looks at once this tab leaves it
  await page.goto("/environments/shop");
  const ctx = await browser.newContext();
  const other = await ctx.newPage();
  await other.goto(`${TERM}#login=dev`);
  await expect(other.getByText("Connected", { exact: true })).toBeVisible();
  await expect(rows(other)).not.toContainText("from-the-first");
  const list = other.getByRole("list", {
    name: "Other sessions on this machine",
  });
  await expect(list.getByRole("listitem")).toHaveCount(1);
  await expect(list).toContainText("Nobody is looking at it; it ends at");
  await list.getByRole("button", { name: /^Use this session/ }).click();
  await expect(rows(other)).toContainText("from-the-first");
  // the one it left is now the other one
  await expect(list.getByRole("listitem")).toHaveCount(1);
  await ctx.close();
});

test("End session ends it at once, says so, and one button starts a new one", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "echo first-shell");
  await expect(rows(page)).toContainText("first-shell");
  await endButton(page).click();
  await expect(page.getByRole("dialog")).toHaveCount(0); // nothing full-screen: no question
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveText("This session was ended by a person.");
  await expect(endButton(page)).toHaveCount(0);
  const s = await state(page);
  expect(s.sessions).toHaveLength(0);
  await page.getByRole("button", { name: "New session" }).click();
  await connected(page);
  await expect(rows(page)).not.toContainText("first-shell");
  expect((await state(page)).sessions).toHaveLength(1);
});

test("End session asks only while a full-screen program shows", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "vi");
  await expect.poll(async () => (await state(page)).sessions.length).toBe(1);
  await expect.poll(async () => (await ctl(page, "state")).sessions[0].full_screen).toBe(true);
  await endButton(page).click();
  const d = page.getByRole("dialog", { name: "End this session?" });
  await expect(d).toBeVisible();
  await expect(d).toContainText("full-screen program");
  await d.getByRole("button", { name: "Cancel" }).click();
  await expect(d).toBeHidden();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  expect((await state(page)).sessions).toHaveLength(1);
  await endButton(page).click();
  await d.getByRole("button", { name: "End session" }).click();
  await expect(page.getByRole("status", { name: "Session ended" })).toContainText("ended by a person");
  expect((await state(page)).sessions).toHaveLength(0);
});

test("a shell that exits says so, keeps its last screen over a reload, and New session replaces it", async ({
  page,
  app,
}) => {
  await app.login(TERM);
  await connected(page);
  await run(page, "echo last-words");
  await run(page, "exit 3");
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveText("The shell exited with status 3.");
  await expect(page.getByText("Ended", { exact: true })).toBeVisible();
  await expect(rows(page)).toContainText("last-words");
  await page.reload();
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveText("The shell exited with status 3.");
  await expect(rows(page)).toContainText("last-words");
  await page.getByRole("button", { name: "New session" }).click();
  await connected(page);
  await expect(rows(page)).not.toContainText("last-words");
  await expect.poll(async () => (await state(page)).sessions.map((x) => x.state)).toEqual(["running"]);
});

test("a session the daemon ended says why in words, and one button starts a new one", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  const id = (await state(page)).sessions[0]!.id;
  await ctl(page, "end", { id, reason: "nobody came back in 10 minutes" });
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveText(
    "Nobody came back within 10 minutes, so the shell was ended.",
  );
  await page.getByRole("button", { name: "New session" }).click();
  await connected(page);
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveCount(0);
});

test("coming back to a shell that ended while the page was away starts a new one, and says why the old one is gone", async ({
  page,
  app,
}) => {
  await app.login(TERM);
  await connected(page);
  const id = (await state(page)).sessions[0]!.id;
  await page.goto("/environments/shop");
  await ctl(page, "end", { id, reason: "nobody came back in 10 minutes" });
  await page.goBack();
  await connected(page);
  await expect(page.getByRole("status", { name: "About this session" })).toHaveText(
    "Nobody came back within 10 minutes, so the shell was ended. This is a new session.",
  );
});

test("a machine that stops ends the shell, and the page says the machine stopped", async ({ page, app }) => {
  await app.login(TERM);
  await connected(page);
  const id = (await state(page)).sessions[0]!.id;
  await ctl(page, "end", { id, reason: "the machine stopped" });
  await expect(page.getByRole("status", { name: "Session ended" })).toHaveText(
    "The machine stopped, which ends the shells in it.",
  );
});

test("a dropped connection goes back to the same shell by itself", async ({ page, app, allow }) => {
  allow.console.push(/WebSocket connection/); // the browser logs a connection that ends without a close
  await app.login(TERM);
  await connected(page);
  await run(page, "echo survive");
  await expect(rows(page)).toContainText("survive");
  const id = (await state(page)).sessions[0]!.id;
  await ctl(page, "drop", { id });
  await expect.poll(async () => (await state(page)).stats.attaches, { timeout: 15_000 }).toBe(2);
  await connected(page);
  await expect(rows(page)).toContainText("survive");
  expect((await state(page)).stats.creates).toBe(1);
});

test("a daemon that was restarted has forgotten the shell: a new one starts, with a note", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/WebSocket connection|404/);
  await app.login(TERM);
  await connected(page);
  await run(page, "echo before-restart");
  const id = (await state(page)).sessions[0]!.id;
  await ctl(page, "forget", { id });
  await connected(page);
  await expect(page.getByRole("status", { name: "About this session" })).toContainText("is gone");
  await expect(rows(page)).not.toContainText("before-restart");
  expect((await state(page)).stats.creates).toBe(2);
});

test("at the limit the page says to end one first, and offers the shells that are there", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/409/);
  await app.login("/environments/shop/machines/web");
  for (let i = 0; i < 4; i++) await ctl(page, "create", { env: "shop", machine: "web" });
  await page.getByRole("tab", { name: "Terminal" }).click();
  await expect(page.getByText("Not connected", { exact: true })).toBeVisible();
  await expect(page.getByText(/End one first/)).toBeVisible();
  const list = page.getByRole("list", {
    name: "Other sessions on this machine",
  });
  await expect(list.getByRole("listitem")).toHaveCount(4);
  await list
    .getByRole("button", { name: /^Use this session/ })
    .first()
    .click();
  await connected(page);
});

test("a daemon without these routes gets the old terminal", async ({ page, app, allow }) => {
  allow.console.push(/404/);
  await app.config({ webterm_old: true });
  await app.login(TERM);
  await connected(page);
  await expect(page.getByText("Leaving the page ends it.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Restart session" })).toBeVisible();
  await expect(endButton(page)).toHaveCount(0);
  await run(page, "echo old-terminal");
  await expect(rows(page)).toContainText("old-terminal");
  // it ends with its connection, as before: Closed, and Reconnect starts a new shell
  await run(page, "exit");
  await expect(page.getByText("The shell exited with status 0.")).toBeVisible();
  await expect(page.getByText("Closed", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Reconnect" }).click();
  await connected(page);
});

test("two viewers of one shell see each other, and the one that did not set the size is told", async ({
  page,
  app,
  browser,
}) => {
  await app.login(TERM);
  await connected(page);
  const id = (await state(page)).sessions[0]!.id;
  const ctx = await browser.newContext({
    viewport: { width: 700, height: 600 },
  });
  const other = await ctx.newPage();
  await other.goto(`${TERM}#login=dev`);
  await expect(other.getByText("Connected", { exact: true })).toBeVisible();
  // the other tab starts its own shell; pick the first one so that both look at it
  await other.getByRole("button", { name: /^Use this session/ }).click();
  await expect(page.getByText("This session is open in another tab or window as well")).toBeVisible();
  await expect(other.getByText("This session is open in another tab or window as well")).toBeVisible();
  await run(other, "echo said-by-the-other");
  await expect(rows(page)).toContainText("said-by-the-other");
  await expect(page.getByText(/the size another viewer set/)).toBeVisible();
  void id;
  await ctx.close();
});

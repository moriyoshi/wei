import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

const post = (page: Page, path: string, data: object = {}) => page.request.post(`/__mock/ai/${path}`, { data });
const addSession = async (page: Page, data: object = {}) =>
  ((await (await post(page, "session", data)).json()) as { id: string }).id;
const state = async (page: Page) =>
  (await (await page.request.get("/__mock/ai/state")).json()) as {
    id: string;
    controller: string;
    watchers: number;
    typed: string[];
    takeovers: number;
    state: string;
  }[];
const addScreen = async (page: Page, data: object = {}) =>
  ((await (await post(page, "screen", data)).json()) as { id: string }).id;
const screenState = async (page: Page) =>
  (await (await page.request.get("/__mock/ai/screens")).json()) as {
    id: string;
    state: string;
    reason?: string;
    closes: number;
  }[];
const screenRows = (page: Page) => page.getByRole("table", { name: "Screens held by AI clients" }).locator("tbody tr");
const rows = (page: Page) => page.getByRole("table", { name: "Terminals held by AI clients" }).locator("tbody tr");
const screenText = (page: Page) => page.locator(".watchbox .xterm-rows");
const nav = (page: Page) => page.getByRole("navigation", { name: "Main" });

test("the sidebar always has the AI clients (MCP) entry, and counts the open ones", async ({ page, app }) => {
  await app.login();
  // Always there: it is also where a person finds how to connect a client, before any has connected.
  await expect(nav(page).getByRole("link", { name: "AI clients (MCP)" })).toBeVisible();
  await expect(
    nav(page)
      .getByRole("link", { name: /AI clients/ })
      .locator(".badge"),
  ).toHaveCount(0);
  await expect(nav(page).getByRole("link", { name: /AI clients/ })).toHaveCount(1);
  await addSession(page);
  await expect(nav(page).getByRole("link", { name: /AI clients/ })).toBeVisible({ timeout: 12_000 });
  await expect(nav(page).getByRole("link", { name: /AI clients/ })).toContainText("1");
  await expect(
    nav(page)
      .getByRole("link", { name: /AI clients/ })
      .locator(".sr-only"),
  ).toHaveText(" open");
});

test("the sidebar entry and its count also come from a screen alone", async ({ page, app }) => {
  await app.login();
  await addScreen(page);
  await addScreen(page, {
    kind: "console",
    machine: "db",
    state: "ended",
    reason: "idle for 10 minutes",
  });
  const link = nav(page).getByRole("link", { name: /AI clients/ });
  await expect(link).toBeVisible({ timeout: 12_000 });
  // Only the open one counts.
  await expect(link).toContainText("1");
  await addSession(page);
  await expect(link).toContainText("2", { timeout: 12_000 });
});

test("a machine with only a screen held is marked too, and the mark leads to the list", async ({ page, app }) => {
  await addScreen(page, { client: "Screen Bot" });
  await app.login("/environments/shop");
  const mark = page.locator(".mrow", { hasText: "web" }).getByRole("link", {
    name: /AI client at work in web: Screen Bot, 1 screen/,
  });
  await expect(mark).toBeVisible({ timeout: 10_000 });
  await expect(page.locator(".mrow", { hasText: "db" }).getByRole("link", { name: /AI client at work/ })).toHaveCount(
    0,
  );
  await mark.click();
  await expect(page).toHaveURL(/\/ai$/);
  await expect(screenRows(page)).toHaveCount(1);
});

test("with no terminal the page says so, and still shows the tokens and the commands", async ({ page, app }) => {
  await app.login("/ai");
  await expect(page.getByRole("heading", { level: 1, name: "AI clients (MCP)" })).toBeVisible();
  await expect(page.getByText("No AI client has a terminal open")).toBeVisible();
  await expect(page.getByText(/No AI client has a screen open/)).toBeVisible();
  // The mock has a token, so the instructions are folded; the command is said once, there, and not in the lists.
  await expect(page.getByRole("heading", { name: "Connect a client" })).toBeVisible();
  await expect(page.getByText("claude mcp add wei -- wei mcp")).toHaveCount(0);
  await page.getByRole("button", { name: "How to connect", exact: true }).click();
  await expect(page.getByText("claude mcp add wei -- wei mcp")).toHaveCount(1);
  await expect(page.getByRole("heading", { name: "Access tokens" })).toBeVisible();
});

test("a machine an AI client works in is marked, and the mark leads to the watch page", async ({ page, app }) => {
  const id = await addSession(page);
  await app.login("/environments/shop");
  const mark = page.locator(".mrow", { hasText: "web" }).getByRole("link", { name: /AI client at work in web/ });
  await expect(mark).toBeVisible({ timeout: 10_000 });
  await expect(page.locator(".mrow", { hasText: "db" }).getByRole("link", { name: /AI client at work/ })).toHaveCount(
    0,
  );
  await page.goto("/environments/shop/machines/web");
  await expect(page.locator(".page-head").getByRole("link", { name: /AI client at work in web/ })).toHaveAttribute(
    "href",
    `/ai/${id}`,
  );
  await page.goto("/boxes/a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90");
  await expect(
    page.getByRole("row", { name: /^web/ }).getByRole("link", { name: /AI client at work in web/ }),
  ).toBeVisible();
  await page
    .getByRole("row", { name: /^web/ })
    .getByRole("link", { name: /AI client at work in web/ })
    .click();
  await expect(page).toHaveURL(new RegExp(`/ai/${id}$`));
  await expect(page.getByText("Watching", { exact: true }).first()).toBeVisible();
});

test("the list shows client, machine, state, keyboard and last use, with the AI client's words as plain text", async ({
  page,
  app,
}) => {
  page.on("dialog", (d) => {
    throw new Error(`script ran: ${d.message()}`);
  });
  await addSession(page, { client: "Claude Code" });
  await addSession(page, {
    client: "<img src=x onerror=alert(1)>" + String.fromCharCode(0x202e) + "x".repeat(300),
    machine: "db",
  });
  await addSession(page, { state: "exited", exit_code: 2, machine: "db" });
  await addSession(page, {
    state: "ended",
    reason: "idle for 30 minutes",
    machine: "db",
  });
  await app.login("/ai");
  await expect(rows(page)).toHaveCount(4);
  const first = rows(page).filter({ hasText: "Claude Code" }).first();
  await expect(first).toContainText("web");
  await expect(first).toContainText("Running");
  await expect(first).toContainText("The AI client");
  await expect(first.locator("time")).toBeVisible();
  await expect(first.getByRole("link", { name: "web", exact: true })).toHaveAttribute(
    "href",
    "/environments/shop/machines/web",
  );
  const evil = rows(page).filter({ hasText: "<img src=x" }).first();
  expect(await page.locator("table img, table script").count()).toBe(0);
  expect((await evil.locator("td").first().innerText()).length).toBeLessThan(150);
  expect(await evil.innerText()).not.toContain(String.fromCharCode(0x202e));
  await expect(rows(page).filter({ hasText: "The shell exited with status 2." })).toHaveCount(1);
  await expect(rows(page).filter({ hasText: "Idle for 30 minutes." })).toHaveCount(1);
  // An ended terminal can be watched (its last screen), not ended again.
  await expect(rows(page).filter({ hasText: "Idle for 30" }).getByRole("button", { name: /^End/ })).toHaveCount(0);
});

test("screens: client, machine, kind, size, state and last use, with the AI client's words as plain text, and ended ones with the reason", async ({
  page,
  app,
}) => {
  page.on("dialog", (d) => {
    throw new Error(`script ran: ${d.message()}`);
  });
  await addScreen(page, { client: "Claude Code", width: 1280, height: 800 });
  await addScreen(page, {
    client: "<img src=x onerror=alert(1)>" + String.fromCharCode(0x202e) + "x".repeat(300),
    kind: "console",
    machine: "db",
  });
  await addScreen(page, {
    state: "ended",
    reason: "a person took the desktop over",
    machine: "db",
  });
  await app.login("/ai");
  await expect(screenRows(page)).toHaveCount(3);
  const first = screenRows(page).filter({ hasText: "Claude Code" }).first();
  await expect(first).toContainText("web");
  await expect(first).toContainText("Desktop");
  await expect(first).toContainText("1280 by 800");
  await expect(first).toContainText("Open");
  await expect(first.locator("time")).toBeVisible();
  await expect(first.getByRole("link", { name: "web", exact: true })).toHaveAttribute(
    "href",
    "/environments/shop/machines/web",
  );
  await expect(first.getByRole("link", { name: /^Watch the desktop of web/ })).toHaveAttribute(
    "href",
    "/environments/shop/machines/web/screen",
  );
  const evil = screenRows(page).filter({ hasText: "<img src=x" }).first();
  expect(await page.locator("table img, table script").count()).toBe(0);
  expect((await evil.locator("td").first().innerText()).length).toBeLessThan(150);
  expect(await evil.innerText()).not.toContain(String.fromCharCode(0x202e));
  await expect(evil).toContainText("Console");
  const ended = screenRows(page).filter({
    hasText: "A person took the desktop over.",
  });
  await expect(ended).toHaveCount(1);
  await expect(ended.getByRole("button")).toHaveCount(0);
  await expect(ended.getByRole("link", { name: /^Watch the/ })).toHaveCount(0);
});

test("a screen says when its client last read the clipboard, in the watching page's words", async ({ page, app }) => {
  const id = await addScreen(page);
  await addScreen(page, { machine: "db" });
  await app.login("/ai");
  const row = screenRows(page).filter({ hasText: "web" }).first();
  await expect(page.getByTestId("clipboard-read")).toHaveCount(0);
  await page.request.post("/__mock/ai/screen-clipboard", {
    data: { id, ago_ms: 2 * 60_000 },
  });
  await page.reload();
  await expect(row.getByTestId("clipboard-read")).toHaveText("It read the clipboard 2 minutes ago.");
  await expect(page.getByTestId("clipboard-read")).toHaveCount(1); // the other screen was not read
});

test("ending a screen asks first, says what it does, and the list shows it ended", async ({ page, app }) => {
  const id = await addScreen(page);
  await app.login("/ai");
  await screenRows(page)
    .first()
    .getByRole("button", { name: /^End Claude Code's desktop of web/ })
    .click();
  const d = page.getByRole("dialog", { name: "End this screen?" });
  await expect(d).toContainText("Nothing in the machine is stopped");
  await expect(d).toContainText("Claude Code");
  await d.getByRole("button", { name: "Cancel" }).click();
  expect((await screenState(page))[0]!.state).toBe("open");
  await screenRows(page).first().getByRole("button", { name: /^End / }).click();
  await d.getByRole("button", { name: "End screen" }).click();
  await expect(page.getByText("Ended Claude Code's desktop of web.")).toBeVisible();
  await expect(screenRows(page).first()).toContainText("A person closed it.");
  await expect(screenRows(page).first().getByRole("button")).toHaveCount(0);
  expect((await screenState(page))[0]).toMatchObject({
    id,
    state: "ended",
    closes: 1,
  });
});

test("a screen that an AI client holds is taken over from the machine's Screen tab, and the list then shows why it ended", async ({
  page,
  app,
  allow,
}) => {
  test.setTimeout(60_000);
  allow.console.push(/409/);
  const id = await addScreen(page, { machine: "web", kind: "desktop" });
  await app.login("/environments/shop/machines/web/screen");
  // The tab shows what the client holds, read only, by itself; what taking over does is said next to its button.
  await expect(page.getByRole("status", { name: "Screen state" })).toHaveText(
    "Claude Code is using this desktop. You're watching.",
    { timeout: 20_000 },
  );
  await expect(page.locator("#takeover-hint")).toContainText("Nothing in the machine is stopped");
  await page.getByRole("button", { name: "Take over" }).click();
  await expect(page.locator(".screen-status").getByText("Keys go to the machine now")).toBeVisible({ timeout: 20_000 });
  expect((await screenState(page))[0]).toMatchObject({
    id,
    state: "ended",
    reason: "a person took the desktop over",
  });
  await page.goto("/ai");
  await expect(screenRows(page).first()).toContainText("A person took the desktop over.");
});

test("watch: read-only first, then take the keyboard, type, and give it back", async ({ page, app }) => {
  const id = await addSession(page);
  await app.login("/ai");
  await rows(page)
    .first()
    .getByRole("link", { name: /^Watch Claude Code/ })
    .click();
  await expect(page).toHaveURL(new RegExp(`/ai/${id}$`));
  await expect(page.locator(".logbar .badge")).toHaveText("Watching");
  await expect(screenText(page)).toContainText("make test");
  await expect(screenText(page)).toContainText("FAIL shop/pay");
  await expect(page.getByText("The AI client has the keyboard. You are only watching.")).toBeVisible();
  await expect.poll(async () => (await state(page))[0]!.watchers).toBe(1);
  // What the AI client does shows live.
  await post(page, "output", { id, text: "\r\nlive-from-the-client" });
  await expect(screenText(page)).toContainText("live-from-the-client");
  // Typing while only watching goes nowhere.
  await page.locator(".watchbox .xterm-helper-textarea").focus();
  await page.keyboard.type("nope");
  await page.waitForTimeout(300);
  expect((await state(page))[0]!.typed).toEqual([]);

  await page.getByRole("button", { name: "Take over keyboard" }).click();
  await expect(page.getByText("You have the keyboard. The AI client can't type until you give it back.")).toBeVisible();
  // The list says the same at once, not at the next poll (which is 5 seconds away).
  await expect(rows(page).first()).toContainText("A person", { timeout: 1500 });
  await expect(rows(page).first()).not.toContainText("The AI client");
  await expect(page.getByRole("group", { name: "Live terminal, you have the keyboard" })).toBeVisible();
  await expect(page.locator(".watchbox .xterm-helper-textarea")).toBeFocused();
  await page.keyboard.type("ls");
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await state(page))[0]!.typed.join("")).toBe("ls\r");
  // The AI client is refused while the person has it.
  expect((await post(page, "client-send", { id, text: "x" })).status()).toBe(409);
  await expect(screenText(page)).toContainText("ls");
  await page.getByRole("button", { name: "Give back" }).click();
  await expect(page.getByText("The AI client has the keyboard. You are only watching.")).toBeVisible();
  await expect(rows(page).first()).toContainText("The AI client", {
    timeout: 1500,
  });
  await expect(page.getByRole("button", { name: "Take over keyboard" })).toBeFocused();
  expect((await post(page, "client-send", { id, text: "back-again" })).status()).toBe(200);
  await expect(screenText(page)).toContainText("back-again");
  // Typing is ignored again.
  await page.locator(".watchbox .xterm-helper-textarea").focus();
  await page.keyboard.type("zz");
  await page.waitForTimeout(300);
  expect((await state(page))[0]!.typed.join("")).toBe("ls\r");
});

test("leaving the page while holding the keyboard gives it back", async ({ page, app }) => {
  const id = await addSession(page);
  await app.login(`/ai/${id}`);
  await page.getByRole("button", { name: "Take over keyboard" }).click();
  await expect(page.getByRole("button", { name: "Give back" })).toBeVisible();
  await page.goto("/");
  await expect.poll(async () => (await state(page))[0]!.controller).toBe("client");
  expect((await post(page, "client-send", { id, text: "x" })).status()).toBe(200);
});

test("End asks first, says what it closes, and the watcher sees why it stopped", async ({ page, app }) => {
  const id = await addSession(page);
  await app.login(`/ai/${id}`);
  await expect(page.locator(".logbar .badge")).toHaveText("Watching");
  await page.getByRole("button", { name: "End", exact: true }).click();
  const d = page.getByRole("dialog", { name: "End this terminal?" });
  await expect(d).toContainText("closes the shell in web and everything running in it");
  await expect(d).toContainText("Claude Code");
  await d.getByRole("button", { name: "Cancel" }).click();
  expect((await state(page))[0]!.state).toBe("running");
  await page.getByRole("button", { name: "End", exact: true }).click();
  await d.getByRole("button", { name: "End terminal" }).click();
  await expect(page.getByText("Ended Claude Code's terminal in web.")).toBeVisible();
  await expect(page).toHaveURL(/\/ai$/);
  await expect(rows(page).first()).toContainText("Closed.");
  expect((await state(page))[0]!.state).toBe("ended");
});

test("the watcher is told when the terminal ends under it, and when the machine stops", async ({ page, app }) => {
  const id = await addSession(page);
  await app.login(`/ai/${id}`);
  await expect(page.locator(".logbar .badge")).toHaveText("Watching");
  await post(page, "end", { id, reason: "idle for 30 minutes" });
  await expect(page.locator(".logbar .badge")).toHaveText("Over");
  await expect(page.getByText("The terminal ended: idle for 30 minutes.")).toBeVisible();
  // ... and so does the list, at once.
  await expect(rows(page).first()).toContainText("Idle for 30 minutes.", {
    timeout: 1500,
  });
  await expect(page.getByRole("button", { name: "Take over keyboard" })).toBeDisabled();

  const id2 = await addSession(page);
  await page.goto(`/ai/${id2}`);
  await expect(page.locator(".logbar .badge")).toHaveText("Watching");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  await page.request.post("/wei/1.0/environments/shop/:halt", {
    headers: { Authorization: `Bearer ${token}` },
    data: { machines: ["web"] },
  });
  await expect(page.getByText("The terminal ended: the machine stopped.")).toBeVisible({ timeout: 15_000 });
});

test("a terminal that isn't held any more says so", async ({ page, app }) => {
  await app.login("/ai/term_0000000000000000");
  await expect(page.getByText("That terminal isn't held any more.")).toBeVisible();
});

test("tokens: name, machines, tools, expiry, last use, and the commands to make and revoke one", async ({
  page,
  app,
}) => {
  page.on("dialog", (d) => {
    throw new Error(`script ran: ${d.message()}`);
  });
  await app.login("/ai");
  const table = page.getByRole("table", { name: "MCP tokens" });
  await expect(table.locator("tbody tr")).toHaveCount(3);
  const laptop = table.getByRole("row", { name: /laptop/ });
  await expect(laptop).toContainText("shop, blog");
  await expect(laptop).toContainText("terminal, screen");
  await expect(table.getByRole("row", { name: /\bci\b/ })).not.toContainText("screen");
  await expect(laptop).toContainText("wei mcp token revoke 0a1b2c3d4e5f6071");
  await expect(laptop.locator("time")).toHaveCount(2);
  const ci = table.getByRole("row", { name: /\bci\b/ });
  await expect(ci).toContainText("Every environment, including ones made later");
  await expect(ci).toContainText("Expired");
  await expect(ci).toContainText("Not since the daemon started");
  expect(await table.locator("img").count()).toBe(0);
  expect(await table.innerText()).not.toContain(String.fromCharCode(0x202e));
  await expect(page.getByText("Tokens are made and revoked on the command line")).toBeVisible();
  // The command to make one is built in "Connect a client", where the form explains each choice.
  await expect(page.getByRole("button", { name: "Build the command to make one" })).toBeVisible();
  // No control to make or revoke a token is offered here.
  await expect(page.getByRole("button", { name: /^(revoke|create|new)/i })).toHaveCount(0);
  await laptop.getByRole("button", { name: /Copy the command to revoke laptop/ }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("wei mcp token revoke 0a1b2c3d4e5f6071");
});

test("no token yet: the page says the web address doesn't answer", async ({ page, app }) => {
  await app.login();
  await post(page, "tokens", { tokens: [] });
  await page.goto("/ai");
  await expect(page.getByText(/No token exists yet/)).toBeVisible();
});

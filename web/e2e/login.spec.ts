import { test, expect, act } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

test("login link is swapped for a session, removed from the address and history, and stored in sessionStorage only", async ({
  page,
  context,
  app,
}) => {
  const tokens: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/wei/1.0/")) tokens.push(r.headers()["authorization"] ?? "");
  });
  await app.login();
  expect(page.url()).not.toContain("login");
  expect(await page.evaluate(() => location.hash)).toBe("");
  const sess = await page.evaluate(() => JSON.stringify(sessionStorage));
  expect(sess).toContain("wei.session");
  expect(await page.evaluate(() => Object.keys(localStorage).filter((k) => !k.includes("theme")))).toEqual([]);
  expect(await context.cookies()).toEqual([]);
  expect(tokens.filter(Boolean).length).toBeGreaterThan(0);
  expect(tokens.filter(Boolean).every((t) => t.startsWith("Bearer "))).toBe(true);
  // Going back must not land on a URL that holds the token.
  const entries = await page.evaluate(() => history.length);
  expect(entries).toBeLessThanOrEqual(2);
});

test("a login link works once", async ({ page, request, allow }) => {
  allow.console.push(/401/);
  const { token } = await (await request.post("/__mock/login-token")).json();
  await page.goto(`/#login=${token}`);
  await expect(page.getByRole("heading", { name: "Overview", level: 1 })).toBeVisible();
  const second = await page.context().newPage();
  second.on("console", () => {});
  await second.goto(`/#login=${token}`);
  await expect(second.getByRole("heading", { name: "That login link didn't work" })).toBeVisible();
  await expect(second.getByText("weid ui")).toBeVisible();
  await second.close();
});

test("with no session the login screen explains how to get one", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in to continue" })).toBeVisible();
  await expect(page.getByText("weid ui")).toBeVisible();
});

test("a 401 anywhere shows the login screen and keeps the page; a new link returns to it", async ({
  page,
  app,
  request,
  allow,
}) => {
  allow.console.push(/401/);
  await app.login("/environments/shop/machines/web");
  await expect(page.getByRole("heading", { level: 1, name: "web" })).toBeVisible();
  await request.post("/__mock/expire-sessions");
  await act(page, "Halt");
  await expect(page.getByRole("heading", { name: "Your session ended" })).toBeVisible();
  expect(new URL(page.url()).pathname).toBe("/environments/shop/machines/web");
  // A fresh link in the same tab.
  await page.goto(`/environments/shop/machines/web#login=dev`);
  await expect(page.getByRole("heading", { level: 1, name: "web" })).toBeVisible();
});

test("log out drops the session", async ({ page, app, allow }) => {
  allow.console.push(/401/);
  await app.login();
  await page.getByRole("button", { name: "Log out" }).first().click();
  await expect(page.getByRole("heading", { name: "You're logged out" })).toBeVisible();
  expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  await page.reload();
  await expect(page.getByRole("heading", { name: "Sign in to continue" })).toBeVisible();
});

test("wrong Host header is refused by the daemon", async ({ request, baseURL }) => {
  const r = await request.get(baseURL! + "/wei/1.0/", {
    headers: { Host: "evil.example:8470" },
  });
  expect(r.status()).toBe(403);
});

test("a 401 that is not the daemon's own is shown as the proxy's, with what it asked for", async ({ page, allow }) => {
  allow.console.push(/401|Failed to load resource/);
  await page.route("**/wei/1.0/sessions", (r) =>
    r.fulfill({
      status: 401,
      headers: { "www-authenticate": "tunnel" },
      body: "",
    }),
  );
  await page.goto("/#login=abc");
  await expect(
    page.getByRole("heading", {
      name: "A proxy or tunnel in front of the daemon refused the request",
    }),
  ).toBeVisible();
  await expect(page.getByTestId("login-diagnostics")).toContainText("asked for: tunnel");
});

test("the daemon's own refusals say which rule failed and where the page is", async ({ page, allow }) => {
  allow.console.push(/403|Failed to load resource/);
  await page.route("**/wei/1.0/sessions", (r) =>
    r.fulfill({
      status: 403,
      contentType: "application/json",
      body: JSON.stringify({
        type: "error",
        error: "unexpected Origin header: https://x is not http://y",
        error_code: 403,
        metadata: { code: "origin_not_allowed" },
      }),
    }),
  );
  await page.goto("/#login=abc");
  await expect(
    page.getByRole("heading", {
      name: "The daemon refused this page's origin",
    }),
  ).toBeVisible();
  const d = page.getByTestId("login-diagnostics");
  await expect(d).toContainText(new URL(page.url()).origin);
  await expect(d).toContainText("unexpected Origin header");
});

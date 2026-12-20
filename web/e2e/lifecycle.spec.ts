import type { APIRequestContext, Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The application inside a machine (box lifecycle, phase 2): the banner that says a changed setting needs a restart, the confirmation that
// is the only way to restart it, the failed restart that is not rolled back, the Parameters card, and the same state in a second window.
// The mock's machine "store" of "blog" is the PostgreSQL service; /__mock/lifecycle gives a machine what the daemon would say of it, and
// /__mock/new-machine adds a valkey-like "cache" with one parameter of each `apply`. See web/mock/lifecycle.mjs.

test.beforeEach(async ({ app }) => app.reset());

const STORE = "/environments/blog/machines/store";
const CACHE = "/environments/blog/machines/cache";
const WIDTHS = [360, 390, 768, 1280] as const;
const FAILURE =
  "the application did not come back: nothing listens on port 5432 for 300 seconds (nothing was rolled back: change the answer back and run `up`, or restore a snapshot)";

const say = (request: APIRequestContext, data: object, machine = "store", env = "blog") =>
  request.post("/__mock/lifecycle", { data: { env, machine, ...data } });
const pend = (request: APIRequestContext, names: string[] | null, machine = "store", more: object = {}) =>
  say(request, { lifecycle: names ? { pending: names } : {}, ...more }, machine);
const calls = async (request: APIRequestContext) =>
  ((await (await request.get("/__mock/lifecycle/calls")).json()).calls as { what: string; body: object }[]) ?? [];
const banner = (page: Page) => page.getByTestId("restart-banner");
const text = (page: Page) => page.getByTestId("restart-text");
const dialog = (page: Page) => page.getByRole("dialog", { name: "Restart the application" });
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);

/** Nothing sticks out of the window, nothing is cut off, and axe has nothing to say, for what the page shows now. */
async function sound(page: Page, what: string) {
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    `${what}: sideways scroll`,
  ).toBe(true);
  expect(await clippedContent(page), `${what}: clipped`).toEqual([]);
  await scan(page, what);
}

/** The same state in both themes and at the widths the layout tests use. */
async function everywhere(page: Page, what: string) {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    for (const width of WIDTHS) {
      await page.setViewportSize({ width, height: 900 });
      await sound(page, `${what}, ${colorScheme}, ${width}`);
    }
  }
}

test("the banner names what changed, is on every tab, and the badge is in the header and on the environment's row", async ({
  page,
  app,
  request,
}) => {
  await pend(request, ["log_level"]);
  await app.login(STORE);
  await expect(text(page)).toHaveText("log_level changed. The application needs a restart to use it.");
  await expect(banner(page).getByRole("button", { name: "Restart application" })).toBeVisible();
  await expect(banner(page).getByRole("button", { name: "Not now" })).toBeVisible();
  await expect(page.getByTestId("restart-pending-badge")).toHaveText("Restart pending");
  for (const tab of ["Operations", "Snapshots", "Settings", "Logs", "Overview"]) {
    await page.getByRole("tab", { name: tab }).click();
    await expect(text(page), `on the ${tab} tab`).toHaveText(/log_level changed/);
  }
  // nothing was asked of the daemon but the state
  expect(await calls(request)).toEqual([]);
  // the environment's row says it too, as words (not colour alone)
  await page.goto("/environments/blog");
  await expect(page.getByRole("heading", { level: 2, name: "blog" })).toBeVisible();
  const row = page.locator("li.mrow", { has: page.getByRole("link", { name: "store", exact: true }) });
  await expect(row.getByTestId("restart-pending-badge")).toHaveText("Restart pending");
  await expect(
    page
      .locator("li.mrow", { has: page.getByRole("link", { name: "site", exact: true }) })
      .getByTestId("restart-pending-badge"),
  ).toHaveCount(0);
  await scan(page, "environment with a pending row");
});

test("'Not now' turns the banner away until the page is reloaded", async ({ page, app, request }) => {
  await pend(request, ["log_level"]);
  await app.login(STORE);
  await banner(page).getByRole("button", { name: "Not now" }).click();
  await expect(banner(page)).toHaveCount(0);
  await page.getByRole("tab", { name: "Settings" }).click();
  await expect(banner(page)).toHaveCount(0);
  await page.reload();
  await expect(text(page)).toHaveText(/log_level changed/);
});

test("Restart application asks first; confirming restarts, shows it, and the banner goes with what was pending", async ({
  page,
  app,
  request,
}) => {
  await pend(request, ["log_level", "maxmemory"], "store", { restart_ms: 6000 });
  await app.login(STORE);
  await expect(text(page)).toHaveText("log_level and maxmemory changed. The application needs a restart to use them.");
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  const d = dialog(page);
  await expect(d).toBeVisible();
  await expect(d).toContainText("unavailable");
  await expect(d).toContainText("up to 5 minutes");
  await expect(d).toContainText("The machine itself is not restarted");
  await expect(d.getByRole("checkbox", { name: /Take a snapshot first/ })).not.toBeChecked();
  expect(await calls(request), "pressing the button restarts nothing").toEqual([]);
  await scan(page, "restart dialog");
  await d.getByRole("button", { name: "Restart application" }).click();
  await expect(d).toHaveCount(0);
  await expect(text(page)).toHaveText("Restarting the application...");
  await expect(banner(page).getByRole("link", { name: "View log" })).toBeVisible();
  await expect(banner(page).getByRole("button")).toHaveCount(0);
  await scan(page, "restarting banner");
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.getByTestId("restart-pending-badge")).toHaveCount(0);
  const made = await calls(request);
  expect(made).toEqual([{ what: "restart-app", env: "blog", machine: "store", body: {} }]);
  // the Operations tab and the change log have it, in words
  await page.getByRole("tab", { name: "Operations" }).click();
  await expect(page.getByRole("cell", { name: "restarting the application", exact: true })).toBeVisible();
  await page.goto("/activity?kind=lifecycle");
  await expect(page.getByTestId("change")).toHaveCount(3);
  await expect(page.getByTestId("changes")).toContainText("Application: restart pending for log_level, maxmemory");
  await expect(page.getByTestId("changes")).toContainText("Application restarted");
  await expect(page.getByTestId("changes")).toContainText("Application: nothing pending any more");
});

test("Take a snapshot first saves the snapshot, then restarts; the restart waits for it", async ({
  page,
  app,
  request,
}) => {
  await pend(request, ["log_level"]);
  await app.login(STORE);
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  const d = dialog(page);
  await d.getByRole("checkbox", { name: /Take a snapshot first/ }).check();
  await d.getByRole("button", { name: "Restart application" }).click();
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
  const t = await token(page);
  const snaps = (
    await (
      await request.get("/wei/1.0/environments/blog/machines/store/snapshots", {
        headers: { Authorization: `Bearer ${t}` },
      })
    ).json()
  ).metadata as { name: string }[];
  expect(snaps.map((s) => s.name).filter((n) => /^wei-pre-restart-\d{8}T\d{6}Z$/.test(n))).toHaveLength(1);
  expect((await calls(request)).filter((c) => c.what === "restart-app")).toHaveLength(1);
});

test("a restart that fails shows the operation's error and the log, rolls nothing back, keeps it pending, and can be tried again", async ({
  page,
  app,
  request,
}) => {
  await pend(request, ["databases"], "store", { fail_restart: FAILURE, restart_ms: 400 });
  await app.login(STORE);
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(text(page)).toHaveText(/^The application did not come back: nothing listens on port 5432/, {
    timeout: 15_000,
  });
  await expect(page.getByTestId("restart-more")).toContainText(
    "Nothing was rolled back, and the restart stays pending until one works.",
  );
  await expect(text(page)).not.toContainText("did not come back: the application");
  // pending stays: the badge, and a button to try again
  await expect(page.getByTestId("restart-pending-badge")).toBeVisible();
  await expect(banner(page).getByRole("button", { name: "Restart again" })).toBeVisible();
  await scan(page, "failed restart");
  // the service's state is the daemon's word, and says failed
  await expect(page.getByTestId("service-state")).toHaveText("failed");
  // the log link leads to the operation, which failed with the same text
  await banner(page).getByRole("link", { name: "View log" }).click();
  await expect(page).toHaveURL(/\/activity\/[0-9a-f-]+$/);
  await expect(
    page.locator("#main").getByRole("alert").filter({ hasText: "nothing listens on port 5432" }),
  ).toBeVisible();
  await page.goBack();
  // the failure is cleared by the person (or the box), and the next restart works
  await say(request, { fail_restart: false });
  await banner(page).getByRole("button", { name: "Restart again" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.getByTestId("service-state")).toHaveText("ready");
});

test("an error of the box that is hostile or very long stays text and stays in the banner", async ({
  page,
  app,
  request,
}) => {
  const hostile = `<img src=x onerror=alert(1)> ‮evil ${"unbroken".repeat(80)}`;
  await pend(request, ["<b>x</b>", "a".repeat(200)], "store", { fail_restart: hostile, restart_ms: 100 });
  await app.login(STORE);
  await expect(text(page)).toContainText("<b>x</b>");
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(text(page)).toContainText("The application did not come back", { timeout: 15_000 });
  await expect(banner(page).locator("img, b")).toHaveCount(0);
  await expect(text(page)).toContainText("<img src=x onerror=alert(1)>");
  await everywhere(page, "hostile failed banner");
});

test("a snapshot that is refused stops the restart and says so", async ({ page, app, request, allow }) => {
  allow.console.push(/409/); // the refusal is the point
  await pend(request, ["log_level"]);
  await app.login(STORE);
  // the name is taken, as another window might have done it a second ago: the refusal comes from the daemon
  await page.route("**/machines/store/snapshots/wei-pre-restart-*", (r) =>
    r.fulfill({
      status: 409,
      contentType: "application/json",
      body: JSON.stringify({
        type: "error",
        error: "Snapshot wei-pre-restart-x already exists. Replace it to overwrite.",
        error_code: 409,
      }),
    }),
  );
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  const d = dialog(page);
  await d.getByRole("checkbox", { name: /Take a snapshot first/ }).check();
  await d.getByRole("button", { name: "Restart application" }).click();
  await expect(d.getByRole("alert")).toContainText("already exists");
  expect((await calls(request)).filter((c) => c.what === "restart-app")).toHaveLength(0);
  await expect(banner(page)).toBeVisible();
});

test("the button is off, with the reason, for a machine that isn't running, and the page leaves the restart alone when it comes up", async ({
  page,
  app,
  request,
}) => {
  // "site" is halted; its box declares a launcher
  await pend(request, ["log_level"], "site");
  const bodies: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().includes("/wei/1.0/")) bodies.push(`${r.url()} ${r.postData() ?? ""}`);
  });
  await app.login("/environments/blog/machines/site");
  const b = banner(page).getByRole("button", { name: "Restart application" });
  await expect(b).toHaveAttribute("aria-disabled", "true");
  await expect(b).toHaveAttribute("title", "The machine isn't running.");
  await page.getByRole("button", { name: /: actions for site/ }).click();
  await page.getByRole("menuitem", { name: "Up", exact: true }).click();
  await expect(page.getByRole("button", { name: /Running: actions for site/ })).toBeVisible({ timeout: 15_000 });
  // up never restarts: nothing restart_app was sent, the restart is still pending, and now it can be asked for
  expect(bodies.filter((x) => x.includes("restart_app"))).toEqual([]);
  expect(bodies.some((x) => x.includes(":up"))).toBe(true);
  await expect(text(page)).toHaveText(/log_level changed/);
  await expect(banner(page).getByRole("button", { name: "Restart application" })).not.toHaveAttribute(
    "aria-disabled",
    "true",
  );
});

test("another window shows the banner, the restart and its end without a reload", async ({
  page,
  app,
  request,
  context,
}) => {
  await app.login(STORE);
  const other = await context.newPage();
  await other.goto(`${STORE}#login=dev`);
  await expect(other.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  await expect(banner(page)).toHaveCount(0);
  await expect(banner(other)).toHaveCount(0);
  await pend(request, ["log_level"], "store", { restart_ms: 6000 });
  await expect(text(page)).toHaveText(/log_level changed/);
  await expect(text(other)).toHaveText(/log_level changed/);
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(text(other)).toHaveText("Restarting the application...");
  await expect(banner(other)).toHaveCount(0, { timeout: 15_000 });
  await expect(banner(page)).toHaveCount(0);
  // and a restart by anyone else (a person at the command line) clears it too
  await pend(request, ["databases"]);
  await expect(text(other)).toHaveText(/databases changed/);
  await pend(request, null);
  await expect(banner(other)).toHaveCount(0);
  await expect(banner(page)).toHaveCount(0);
  await other.close();
});

test("the mock refuses what the daemon refuses: a halted machine, a box with no launcher, an agent that is too old, reload with restart_app", async ({
  page,
  app,
  request,
}) => {
  await app.login(STORE);
  const t = await token(page);
  const h = { Authorization: `Bearer ${t}` };
  const restart = (m: string) =>
    request.post(`/wei/1.0/environments/blog/machines/${m}/:restart-app`, { headers: h, data: {} });
  let r = await restart("site");
  expect(r.status()).toBe(409);
  expect((await r.json()).metadata.fields[0].pointer).toBe("/machine/lifecycle/launcher");
  await say(request, { lifecycle: { launcher: null } });
  r = await restart("store");
  expect(r.status()).toBe(409);
  expect((await r.json()).metadata.fields[0].pointer).toBe("/machine/lifecycle/launcher");
  await say(request, { lifecycle: { supported: false } });
  r = await restart("store");
  expect(r.status()).toBe(409);
  expect((await r.json()).error).toContain("too old");
  r = await request.post("/wei/1.0/environments/blog/:reload", { headers: h, data: { restart_app: true } });
  expect(r.status()).toBe(400);
  expect((await r.json()).metadata.fields[0].pointer).toBe("/restart_app");
  r = await request.post("/wei/1.0/environments/blog/:up", { headers: h, data: { restart_app: "yes" } });
  expect(r.status()).toBe(400);
  // up with restart_app: true restarts what is pending (the mock clears it)
  await say(request, { lifecycle: { pending: ["log_level"] } });
  r = await request.post("/wei/1.0/environments/blog/:up", {
    headers: h,
    data: { machines: ["store"], restart_app: true },
  });
  expect(r.status()).toBe(202);
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
});

test("the Parameters card of a service: the box's parameters and what a change needs, and no password", async ({
  page,
  app,
  request,
}) => {
  await app.login(STORE);
  const card = page.getByTestId("parameters-pane");
  await expect(card.getByRole("heading", { level: 2, name: "Parameters" })).toBeVisible();
  const rows = card.getByTestId("param-row");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toContainText("database");
  await expect(rows.nth(0)).toContainText("Database");
  await expect(rows.nth(0)).toContainText("app");
  await expect(rows.nth(0).getByTestId("param-apply")).toHaveText("fixed when the machine is made");
  await scan(page, "parameters card");
  // the service's password is held by the mock (a made-up one), and is nowhere on the page
  const held = (await (await request.get("/__mock/volumes/secrets")).json()).secrets["blog/db-credentials"];
  expect(held.password).toBeTruthy();
  expect(await page.content()).not.toContain(held.password);
  // a machine with no parameters has no card, and one that gets them shows them at once
  await app.login("/environments/shop/machines/web");
  await expect(page.getByTestId("parameters-pane")).toHaveCount(0);
  await say(request, { parameters: [{ name: "zone", title: "Zone", value: "east", apply: "refuse" }] }, "web", "shop");
  await expect(page.getByTestId("parameters-pane").getByTestId("param-row")).toHaveCount(1);
  await say(request, { parameters: null }, "web", "shop");
  await expect(page.getByTestId("parameters-pane")).toHaveCount(0);
});

test("a valkey-like box: one parameter of each kind, the pending one marked, a certificate folded and opened, then a restart settles it", async ({
  page,
  app,
  request,
}) => {
  await request.post("/__mock/new-machine", { data: { env: "blog", name: "cache", preset: "cache" } });
  await say(request, { lifecycle: { pending: ["databases"] } }, "cache");
  await app.login(CACHE);
  const card = page.getByTestId("parameters-pane");
  const apply = (n: string) => card.locator(`[data-param="${n}"]`).getByTestId("param-apply");
  await expect(apply("zone")).toHaveText("fixed when the machine is made");
  await expect(apply("log_level")).toHaveText("applied at once");
  await expect(apply("maxmemory")).toHaveText("applied by the box's configure step");
  await expect(apply("databases")).toHaveText("applied after restart"); // pending
  await expect(apply("databases")).toHaveClass(/warn/);
  await expect(apply("tls_chain")).toHaveText("applied after a restart"); // needs a restart, but nothing waits
  await expect(text(page)).toHaveText("databases changed. The application needs a restart to use it.");
  // the certificate has several lines: one until it is opened
  const cert = card.locator('[data-param="tls_chain"]');
  await expect(cert.getByTestId("param-text")).toHaveText("-----BEGIN CERTIFICATE-----");
  await cert.getByRole("button", { name: "Show all of tls_chain" }).click();
  await expect(cert.getByTestId("param-text")).toContainText("-----END CERTIFICATE-----");
  await expect(cert.getByRole("button", { name: "Show less of tls_chain" })).toHaveAttribute("aria-expanded", "true");
  await scan(page, "cache parameters");
  // a restart settles what waited, and the card says "a restart" for it again
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
  await expect(apply("databases")).toHaveText("applied after a restart");
  // the opened certificate stayed open through all the state that came
  await expect(cert.getByRole("button", { name: "Show less of tls_chain" })).toBeVisible();
});

test("the words of a box that is hostile stay text, and the card keeps its layout at every width, in both themes", async ({
  page,
  app,
  request,
}) => {
  await request.post("/__mock/new-machine", { data: { env: "blog", name: "cache", preset: "cache" } });
  await say(
    request,
    {
      lifecycle: { pending: ["databases", "<img src=x onerror=alert(1)>", `${"n".repeat(300)}`] },
      parameters: [
        {
          name: "markup",
          title: "<b>bold</b> ‮evil",
          value: "<img src=x onerror=alert(1)><script>alert(2)</script>",
          apply: "restart",
        },
        {
          name: "unbroken",
          title: "A very long title ".repeat(10),
          value: "A".repeat(1024),
          truncated: true,
          apply: "none",
        },
        { name: "controls", value: "a\u0000b\u001b]0;pwned\u0007c‮d", apply: "configure" },
        { name: "rtl", value: "‮abc‬ ‏‎ def", apply: "refuse" },
        { name: "lines", value: `${"line of the certificate ".repeat(8)}\n`.repeat(30), apply: "restart" },
        { name: "empty", value: "", apply: "restart" },
        { name: "unknown_apply", value: "x", apply: "someday" },
      ],
    },
    "cache",
  );
  await app.login(CACHE);
  const card = page.getByTestId("parameters-pane");
  await expect(card.getByTestId("param-row")).toHaveCount(7);
  await expect(card.locator("img, script, b")).toHaveCount(0);
  await expect(page.locator("main img, main script")).toHaveCount(0);
  await expect(card.locator('[data-param="empty"]')).toContainText("(empty)");
  await expect(card.locator('[data-param="unbroken"]').getByTestId("param-cut")).toHaveText("(cut)");
  await expect(card.locator('[data-param="unknown_apply"]')).toContainText("unknown (someday)");
  expect(await card.innerText()).not.toMatch(/[‮\u0000\u001b\u0007]/);
  // the page did not run what the box sent
  expect(await page.evaluate(() => (window as unknown as { pwned?: number }).pwned)).toBeUndefined();
  await everywhere(page, "hostile parameters");
  // opened, the long values are in the card and the layout still holds
  for (const n of ["unbroken", "lines"])
    await card
      .locator(`[data-param="${n}"]`)
      .getByRole("button", { name: `Show all of ${n}` })
      .click();
  await everywhere(page, "hostile parameters, opened");
});

test("axe and layout: the banner, its dialog, the restarting banner and the parameters in both themes at 360, 390, 768 and 1280", async ({
  page,
  app,
  request,
}) => {
  test.setTimeout(180_000);
  await request.post("/__mock/new-machine", { data: { env: "blog", name: "cache", preset: "cache" } });
  await say(request, { lifecycle: { pending: ["databases", "log_level"] }, restart_ms: 40_000 }, "cache");
  await app.login(CACHE);
  await expect(text(page)).toBeVisible();
  await everywhere(page, "banner");
  // the dialog
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await expect(dialog(page)).toBeVisible();
  await everywhere(page, "restart dialog");
  await dialog(page)
    .getByRole("checkbox", { name: /Take a snapshot first/ })
    .check();
  await everywhere(page, "restart dialog, snapshot first");
  await page.keyboard.press("Escape");
  await expect(dialog(page)).toHaveCount(0);
  // restarting (the mock takes its time: 40 s of mock time)
  await banner(page).getByRole("button", { name: "Restart application" }).click();
  await dialog(page).getByRole("button", { name: "Restart application" }).click();
  await expect(text(page)).toHaveText("Restarting the application...");
  await everywhere(page, "restarting");
  // the other tabs show the same banner without moving the tab bar
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.getByRole("tab", { name: "Settings" }).click();
  await expect(text(page)).toHaveText("Restarting the application...");
  await scan(page, "settings tab with the banner");
  // cancel the restart so that the test leaves nothing running
  const t = await token(page);
  const ops = (
    await (await request.get("/wei/1.0/operations?limit=5", { headers: { Authorization: `Bearer ${t}` } })).json()
  ).metadata as {
    id: string;
    action: string;
    status: string;
  }[];
  for (const o of ops.filter((x) => x.action === "app_restart" && x.status === "running"))
    await request.delete(`/wei/1.0/operations/${o.id}`, { headers: { Authorization: `Bearer ${t}` } });
});

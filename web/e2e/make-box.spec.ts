import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// A box from a machine that is running (docs/web-ui.md, .agents/docs/design/box-from-environment.md): "Make a box..." on the environment's page
// and "Package as a box..." on the machine's. Against the mock (web/mock/server.mjs: `:package`, web/mock/plugins.mjs: the plugins of an environment).
const bar = (page: Page) => page.getByRole("group", { name: "Environment actions" });
const enableCerts = (page: Page) => page.request.post("/__mock/plugins/enable", { data: { env: "shop" } });
/** The body of the next request to :package, as the page sent it. */
const packageBody = (page: Page) =>
  page.waitForRequest((r) => r.url().endsWith("/:package") && r.method() === "POST").then((r) => r.postDataJSON());

test.beforeEach(async ({ app }) => app.reset());

async function openMakeBox(page: Page) {
  await bar(page).getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Make a box..." }).click();
  return page.getByRole("dialog", { name: "Make a box" });
}

test("Make a box: choose the machine, say the copy is crash-consistent, tick the plugins that are on, copy it while it runs", async ({
  page,
  app,
}) => {
  await app.login("/");
  await enableCerts(page);
  await page.goto("/environments/shop");
  const d = await openMakeBox(page);
  await expect(d.getByLabel("Machine", { exact: true })).toHaveValue("web");
  await expect(d).toContainText("crash-consistent");
  await expect(d.getByRole("radio", { name: /Copy it while it runs/ })).toBeChecked();
  await expect(d.getByRole("checkbox", { name: /Certificate manager/ })).toBeChecked();
  await scan(page, "make a box dialog, a machine that runs");
  await d.getByLabel("Box name").fill("team/web");
  const sent = packageBody(page);
  await d.getByRole("button", { name: "Make the box" }).click();
  expect(await sent).toEqual({ box: "team/web", live: true, suggested_plugins: ["certs"] });
  await expect(page.getByRole("link", { name: "View log" }).first()).toBeVisible();
});

test("Make a box: Stop it first asks for a clean copy, and the plugins can be unticked", async ({ page, app }) => {
  await app.login("/");
  await enableCerts(page);
  await page.goto("/environments/shop");
  const d = await openMakeBox(page);
  await d.getByRole("radio", { name: /Stop it first/ }).check();
  await d.getByRole("checkbox", { name: /Certificate manager/ }).uncheck();
  await d.getByLabel("Box name").fill("team/clean");
  const sent = packageBody(page);
  await d.getByRole("button", { name: "Make the box" }).click();
  expect(await sent).toEqual({ box: "team/clean", stop_first: true, suggested_plugins: [] });
});

test("Make a box: a halted machine has no question about running, and one machine is not a choice", async ({
  page,
  app,
}) => {
  await app.login("/");
  await page.request.post("/__mock/new-environment", {
    data: { name: "scratch", machines: ["only"], state: "poweroff", launched_from: "images:debian/13/cloud" },
  });
  await page.goto("/environments/scratch");
  const d = await openMakeBox(page);
  await expect(d.getByRole("combobox")).toHaveCount(0);
  await expect(d.getByTestId("make-box-machine")).toContainText("only");
  await expect(d).not.toContainText("The machine is running");
  await scan(page, "make a box dialog, a halted machine");
  await d.getByLabel("Box name").fill("team/site");
  const sent = packageBody(page);
  await d.getByRole("button", { name: "Make the box" }).click();
  const body = await sent;
  expect(body.box).toBe("team/site");
  expect(body.live).toBeUndefined();
  expect(body.stop_first).toBeUndefined();
});

test("Package as a box on a running machine asks the same, and stopping first halts the machine", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await page
    .getByRole("region", { name: "Other actions" })
    .getByRole("button", { name: "Package as a box..." })
    .click();
  const d = page.getByRole("dialog", { name: "Package as a box" });
  await expect(d).toContainText("crash-consistent");
  await scan(page, "package dialog, a machine that runs");
  await d.getByRole("radio", { name: /Stop it first/ }).check();
  await d.getByLabel("Box name").fill("team/web");
  const sent = packageBody(page);
  await d.getByRole("button", { name: "Package" }).click();
  expect((await sent).stop_first).toBe(true);
});

test("Make a box fits a phone", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await app.login("/");
  await enableCerts(page);
  await page.goto("/environments/shop");
  await bar(page).getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Make a box..." }).click();
  const d = page.getByRole("dialog", { name: "Make a box" });
  await expect(d).toBeVisible();
  await scan(page, "make a box dialog at 360px");
  const over = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
  expect(over).toBe(false);
});

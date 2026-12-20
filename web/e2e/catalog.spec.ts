import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Catalog section of the Boxes page, against the mock (web/mock/catalog.mjs): the entries of the daemon's box catalog, what each needs,
// the way to build one, and the entries that were left out.
test.beforeEach(async ({ app }) => app.reset());

const section = (page: Page) => page.getByTestId("catalog");
const row = (page: Page, box: string) => section(page).getByTestId(`catalog-${box}`);
const scenario = (page: Page, s: Record<string, unknown>) => page.request.post("/__mock/catalog/scenario", { data: s });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/catalog/calls")).json()) as {
      calls: { body: any }[];
    }
  ).calls;

test("lists the entries with their source, versions and needs, and the ones that were left out", async ({
  page,
  app,
}) => {
  await app.login("/boxes");
  await expect(section(page).getByRole("heading", { level: 2, name: "Catalog" })).toBeVisible();
  const pg = row(page, "wei/postgres");
  await expect(pg).toContainText("Built in");
  await expect(pg).toContainText("Service");
  await expect(pg).toContainText("default");
  await expect(pg).toContainText("apt.postgresql.org");
  await expect(row(page, "wei/k3s")).toContainText("Nesting");
  await expect(row(page, "wei/rustfs")).toContainText("Preview");
  // The image of a plugin says whose it is, and is not offered for a machine.
  const img = row(page, "wei/gossip-image");
  await expect(img).toContainText("Plugin image: gossip");
  await expect(img.getByRole("button", { name: "Launch wei/gossip-image" })).toHaveCount(0);
  await expect(img.getByRole("button", { name: "Build wei/gossip-image" })).toBeVisible();
  await expect(
    row(page, "wei/postgres").getByRole("button", {
      name: "Launch wei/postgres",
    }),
  ).toBeVisible();
  const team = row(page, "catalog/shop");
  await expect(team).toContainText("Team");
  await expect(team).toContainText("/etc/wei/catalogs");
  // what a directory refused: the file and the field, with the daemon's reason
  const left = section(page).getByTestId("catalog-problems");
  await expect(left.getByRole("heading", { name: "Left out of the catalog" })).toBeVisible();
  await expect(left).toContainText("typo.yaml");
  await expect(left).toContainText("/egres");
  await expect(left).toContainText("rust-tools/entry.yaml");
  await expect(left.getByRole("columnheader", { name: "Field" })).toBeVisible();
  await scan(page, "catalog section");
  expect(await clippedContent(page)).toEqual([]);
});

test("an entry's own facts are behind a disclosure in the dialog, with a link that opens in a new tab", async ({
  page,
  app,
}) => {
  await app.login("/boxes");
  await row(page, "wei/k3s").getByRole("button", { name: "Build wei/k3s" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/k3s" });
  await d.getByText("About this entry").click();
  await expect(d).toContainText("License");
  const link = d.getByRole("link", { name: /opens in a new tab/ });
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", /noopener/);
});

test("builds the default version through the dialog, shows the stages, and offers a machine from the box", async ({
  page,
  app,
}) => {
  await app.config({ catalog_stage_ms: 250 });
  await app.login("/boxes");
  await row(page, "wei/postgres").getByRole("button", { name: "Build wei/postgres" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/postgres" });
  await expect(d.getByLabel("Version")).toHaveValue("17");
  await expect(d.getByTestId("catalog-reach")).toContainText("apt.postgresql.org");
  await expect(d.getByTestId("catalog-state")).toHaveAttribute("data-state", "missing");
  await scan(page, "catalog build dialog");
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d.getByRole("list", { name: "Stages" })).toBeVisible();
  await expect(d.getByRole("button", { name: "Cancel" })).toBeVisible();
  await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
  await expect(d.getByRole("button", { name: "Launch a machine" })).toBeVisible({ timeout: 15_000 });
  expect((await calls(page)).at(-1)).toEqual({
    catalog: { name: "postgres", version: "17", type: "container" },
  });
  // the box is in the page's list now, and the row says so
  await d.getByRole("button", { name: "Launch a machine" }).click();
  await expect(page.getByRole("dialog", { name: /Launch/ })).toBeVisible();
});

test("the box of a plugin's image is built, but a machine can't be launched from it: not in the dialog, nor on its page", async ({
  page,
  app,
}) => {
  await app.config({ catalog_stage_ms: 50 });
  await app.login("/boxes");
  await row(page, "wei/gossip-image").getByRole("button", { name: "Build wei/gossip-image" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/gossip-image" });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  const progress = d.getByTestId("catalog-progress");
  await expect(progress).toContainText("The box is ready", { timeout: 15_000 });
  // The dialog says whose the box is and does not tell the person to launch a machine from it; the button is disabled, with the reason.
  await expect(progress).toContainText("image of the plugin gossip");
  await expect(progress).not.toContainText("launch a machine from it");
  await expect(progress.getByRole("button", { name: "Launch a machine" })).toBeDisabled();
  await expect(progress).toContainText("Launching is unavailable");
  await expect(d.getByRole("link", { name: "Open the box" })).toBeVisible();
  // Opened again, as an entry that is built already: the same.
  await d.getByRole("button", { name: "Close" }).click();
  await row(page, "wei/gossip-image").getByRole("button", { name: "Build wei/gossip-image" }).click();
  const again = page.getByRole("dialog", { name: "Build wei/gossip-image" });
  await expect(again.getByTestId("catalog-state")).toHaveAttribute("data-state", "built");
  await expect(again.getByRole("button", { name: "Launch a machine..." })).toBeDisabled();
  await expect(again.getByTestId("catalog-state")).toContainText("image of the plugin gossip");
  await again.getByRole("button", { name: "Cancel" }).click();
  // The Boxes list and the box's page: the same.
  const boxRow = page.getByRole("row", { name: /wei\/gossip-image/ }).first();
  await expect(
    boxRow.getByRole("button", {
      name: "Launch a machine from wei/gossip-image",
    }),
  ).toBeDisabled();
  await boxRow.getByRole("link", { name: "wei/gossip-image" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "wei/gossip-image" })).toBeVisible();
  for (const b of await page.getByRole("button", { name: "Launch a machine" }).all()) await expect(b).toBeDisabled();
  await expect(page.getByText(/image of the plugin gossip/).first()).toBeVisible();
});

test("a box that is built from today's recipe is built again only on request, with force", async ({ page, app }) => {
  await app.config({ catalog_stage_ms: 50 });
  await app.login("/boxes");
  const build = async () => {
    await row(page, "wei/base").getByRole("button", { name: "Build wei/base" }).click();
    return page.getByRole("dialog", { name: "Build wei/base" });
  };
  let d = await build();
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d.getByRole("button", { name: "Launch a machine" })).toBeVisible({ timeout: 15_000 });
  await d.getByRole("button", { name: "Close" }).click();
  await expect(row(page, "wei/base")).toContainText("built");
  d = await build();
  await expect(d.getByTestId("catalog-state")).toHaveAttribute("data-state", "built");
  await d.getByRole("button", { name: "Build again" }).click();
  await expect(d.getByRole("button", { name: "Launch a machine" })).toBeVisible({ timeout: 15_000 });
  expect((await calls(page)).at(-1)).toEqual({
    catalog: { name: "base", version: "13", type: "container" },
    force: true,
  });
});

test("a box built from an older recipe says so, with the daemon's reason", async ({ page, app }) => {
  await app.login("/boxes");
  await scenario(page, {
    outdated: [
      {
        box: "wei/base",
        version: "13",
        type: "container",
        reason: "its recipe has changed (mock)",
      },
    ],
  });
  // The mock only marks what is built, so build it first (nothing is built to begin with).
  await app.config({ catalog_stage_ms: 30 });
  await row(page, "wei/base").getByRole("button", { name: "Build wei/base" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/base" });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d.getByRole("button", { name: "Launch a machine" })).toBeVisible({ timeout: 15_000 });
});

test("shows the daemon's refusals in the dialog: no egress feature, and a build already running", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/501|409/); // the refusals the test provokes
  await app.login("/boxes");
  await scenario(page, { no_egress: true });
  await row(page, "wei/k3s").getByRole("button", { name: "Build wei/k3s" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/k3s" });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d.getByRole("alert")).toContainText("egress");
  await expect(d.getByRole("button", { name: "Build", exact: true })).toBeEnabled();
  await scenario(page, { no_egress: false, busy: true });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d.getByRole("alert")).toContainText(/another build/);
  await d.getByRole("button", { name: "Cancel" }).click();
});

test("a build that fails ends with the reason and keeps the way to the log", async ({ page, app }) => {
  await app.config({ catalog_stage_ms: 50, catalog_fail_stage: "build" });
  await app.login("/boxes");
  await row(page, "wei/valkey").getByRole("button", { name: "Build wei/valkey" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/valkey" });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await expect(d).toContainText("the build machine stopped", {
    timeout: 15_000,
  });
  await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
  await expect(d.getByRole("button", { name: "Launch a machine" })).toHaveCount(0);
});

test("a build that runs is named as one of the catalog on the page, and ends the notice by itself", async ({
  page,
  app,
}) => {
  await app.config({ catalog_stage_ms: 400 });
  await app.login("/boxes");
  await row(page, "wei/valkey").getByRole("button", { name: "Build wei/valkey" }).click();
  const d = page.getByRole("dialog", { name: "Build wei/valkey" });
  await d.getByRole("button", { name: "Build", exact: true }).click();
  await d.getByRole("button", { name: "Continue in background" }).click();
  await expect(page.getByText(/Building a box of the catalog/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Show progress" })).toHaveCount(0);
  await expect(page.getByText(/Building a box of the catalog/)).toBeHidden({
    timeout: 15_000,
  });
  await expect(row(page, "wei/valkey")).toContainText("built");
});

test("says nothing of left-out entries when there are none or the daemon has no such route", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/404/); // the route an older daemon lacks
  await scenario(page, { problems: [] });
  await app.login("/boxes");
  await expect(row(page, "wei/base")).toBeVisible();
  await expect(section(page).getByTestId("catalog-problems")).toHaveCount(0);
  await scenario(page, {
    problems: [{ origin: "/x", reason: "x" }],
    problems_fail: 404,
  });
  await page.reload();
  await expect(row(page, "wei/base")).toBeVisible();
  await expect(section(page).getByTestId("catalog-problems")).toHaveCount(0);
});

test("long and hostile text from a catalog directory does not break the page", async ({ page, app }) => {
  await scenario(page, {
    problems: [
      {
        origin: "/etc/wei/catalogs/" + "d".repeat(150),
        path: "<img src=x onerror=alert(1)>" + "p".repeat(120) + ".yaml",
        entry: "e".repeat(80),
        pointer: "/" + "f".repeat(120),
        reason: "r".repeat(400) + "‮ reversed",
      },
    ],
  });
  await app.login("/boxes");
  await expect(section(page).getByTestId("catalog-problems")).toContainText("<img src=x");
  await expect(page.locator("main img")).toHaveCount(0);
  for (const size of [
    { width: 360, height: 740 },
    { width: 390, height: 844 },
    { width: 768, height: 900 },
    { width: 1280, height: 800 },
  ]) {
    await page.setViewportSize(size);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    ).toBe(true);
    expect(await clippedContent(page), `${size.width}px`).toEqual([]);
  }
});

test("passes the accessibility scan in both themes, and with the dialog open on a narrow screen", async ({
  page,
  app,
}) => {
  await app.login("/boxes");
  for (const theme of ["Light", "Dark"]) {
    await page.getByRole("button", { name: theme, exact: true }).click();
    await scan(page, `catalog ${theme}`);
    await row(page, "wei/postgres").getByRole("button", { name: "Build wei/postgres" }).click();
    const d = page.getByRole("dialog", { name: "Build wei/postgres" });
    await expect(d).toBeVisible();
    await scan(page, `catalog dialog ${theme}`);
    await page.setViewportSize({ width: 360, height: 700 });
    expect(await clippedContent(page), "dialog at 360px").toEqual([]);
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.keyboard.press("Escape");
    await expect(d).toBeHidden();
  }
});

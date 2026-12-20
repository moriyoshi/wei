import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { DEBIAN_BOX } from "./pages";

// Pictures of the sidebar, the theme switcher and the box page, for looking at (not an assertion about pixels).
const DIR = process.env.SHOTS_DIR ?? "test-results/shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));

const API = "/wei/1.0";
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const post = async (page: Page, path: string, data: object = {}) =>
  page.request.post(`${API}${path}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });

for (const theme of ["light", "dark"] as const) {
  test(`pictures of the sidebar and the theme switcher, ${theme}`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await app.reset();
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await page.setViewportSize({ width: 1280, height: 800 });
    await app.login("/environments/shop");
    await expect(page.getByRole("complementary", { name: "Sidebar" })).toBeVisible();
    await page.waitForTimeout(300);
    await page.screenshot({
      path: join(DIR, `sidebar-shown-environment-${theme}.png`),
    });
    await page.getByRole("group", { name: "Theme" }).screenshot({ path: join(DIR, `theme-switcher-${theme}.png`) });
    // at twice the text size, to see that it still fits
    await page.addStyleTag({ content: "html { font-size: 200% !important }" });
    await page.getByRole("group", { name: "Theme" }).scrollIntoViewIfNeeded();
    await page
      .getByRole("group", { name: "Theme" })
      .screenshot({ path: join(DIR, `theme-switcher-200pc-${theme}.png`) });
    await page.reload();
    await page.addStyleTag({ content: "html { font-size: 100% !important }" });
    await page.getByRole("button", { name: "Hide sidebar" }).click();
    await page.waitForTimeout(300);
    await page.screenshot({
      path: join(DIR, `sidebar-hidden-environment-${theme}.png`),
    });
    await page.getByRole("button", { name: "Show sidebar" }).click();

    await page.goto("/environments/shop/machines/web/screen");
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
    await page.waitForTimeout(600);
    await page.screenshot({
      path: join(DIR, `sidebar-shown-screen-${theme}.png`),
    });
    await page.getByRole("button", { name: "Hide sidebar" }).click();
    await page.waitForTimeout(1200);
    await page.screenshot({
      path: join(DIR, `sidebar-hidden-screen-${theme}.png`),
    });
    await page.getByRole("button", { name: "Show sidebar" }).click();
  });

  for (const size of [
    { name: "1280", width: 1280, height: 800 },
    { name: "390", width: 390, height: 844 },
  ]) {
    test(`pictures of the box page, ${theme} ${size.name}`, async ({ page, app }) => {
      test.setTimeout(90_000);
      await app.reset();
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await page.setViewportSize({ width: size.width, height: size.height });
      await app.login(`/boxes/${DEBIAN_BOX}`);
      await post(page, "/environments/shop/:halt", { machines: ["db"] });
      await post(page, "/environments/shop/:suspend", { machines: ["worker"] }); // runner is busy from the start
      const table = page.getByRole("table", { name: "Machines from this box" });
      await expect(table.getByRole("row", { name: /^worker/ })).toContainText("Suspended", { timeout: 15_000 });
      await expect(table.getByRole("row", { name: /^runner/ }).locator(".busy-line")).toBeVisible();
      await page.waitForTimeout(300);
      await page.screenshot({
        path: join(DIR, `box-machines-${theme}-${size.name}.png`),
        fullPage: size.name === "390",
      });
      await table.getByRole("row", { name: /^web/ }).getByRole("button", { name: "Stop web" }).hover();
      await page.waitForTimeout(500);
      await page.screenshot({
        path: join(DIR, `box-machines-tooltip-${theme}-${size.name}.png`),
        fullPage: size.name === "390",
      });

      await page.goto("/boxes");
      await page.getByRole("button", { name: "Add box" }).first().click();
      await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
      const d = page.getByRole("dialog", { name: "Add a box" });
      await d.getByLabel("Name").fill("images:alpine/3.20");
      await d.getByRole("button", { name: "Add box" }).click();
      await expect(d.getByText("The box was added. Nothing is running yet.")).toBeVisible({ timeout: 20_000 });
      await d.getByRole("button", { name: "Close" }).first().click();
      await page.goto("/boxes");
      await page.getByRole("link", { name: "images:alpine/3.20" }).click();
      await expect(page.getByText("No machine was created from this box yet.")).toBeVisible();
      await page.waitForTimeout(300);
      await page.screenshot({
        path: join(DIR, `box-empty-${theme}-${size.name}.png`),
        fullPage: size.name === "390",
      });
    });
  }
}

// The terminal and the screen across the whole window, with the sidebar shown and hidden.
for (const theme of ["light", "dark"] as const) {
  for (const width of [1280, 1920]) {
    test(`pictures of the wide terminal and screen, ${theme} ${width}`, async ({ page, app }) => {
      test.setTimeout(120_000);
      await app.reset();
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await page.setViewportSize({
        width,
        height: width === 1280 ? 800 : 1080,
      });
      await app.login("/environments/shop/machines/web/terminal");
      await expect(page.getByText("Connected", { exact: true })).toBeVisible();
      await page.getByLabel("Terminal input").focus();
      await page.keyboard.type("echo the terminal uses the whole width of the window");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(400);
      await page.screenshot({
        path: join(DIR, `wide-terminal-shown-${theme}-${width}.png`),
      });
      await page.getByRole("button", { name: "Hide sidebar" }).click();
      await page.waitForTimeout(700);
      await page.screenshot({
        path: join(DIR, `wide-terminal-hidden-${theme}-${width}.png`),
      });
      await page.getByRole("button", { name: "Show sidebar" }).click();
      await page.getByRole("tab", { name: "Screen" }).click();
      await page.getByRole("button", { name: "Open the desktop" }).click();
      await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
      await page.waitForTimeout(800);
      await page.screenshot({
        path: join(DIR, `wide-screen-shown-${theme}-${width}.png`),
      });
      await page.getByRole("button", { name: "Hide sidebar" }).click();
      await page.waitForTimeout(1500);
      await page.screenshot({
        path: join(DIR, `wide-screen-hidden-${theme}-${width}.png`),
      });
    });
  }
}

// The Screen and Terminal tabs fitted to the window, as the window shows them (not the whole page), with windows open in the strip.
for (const theme of ["light", "dark"] as const) {
  for (const [width, height] of [
    [1280, 800],
    [1920, 1080],
  ] as const) {
    test(`pictures of the fitted terminal and screen, ${theme} ${width}x${height}`, async ({ page, app }) => {
      test.setTimeout(120_000);
      await app.reset();
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await page.setViewportSize({ width, height });
      const token = async () => page.evaluate(() => sessionStorage.getItem("wei.session")!);
      await app.login("/environments/shop/machines/web/terminal");
      await expect(page.getByText("Connected", { exact: true })).toBeVisible();
      await page.getByLabel("Terminal input").focus();
      await page.keyboard.type("ls -l /etc | head");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(500);
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `fit-${name}-${theme}-${width}x${height}.png`),
        });
      await shot("terminal-shown");
      await page.getByRole("button", { name: "Hide sidebar" }).click();
      await page.waitForTimeout(700);
      await shot("terminal-hidden");
      await page.getByRole("button", { name: "Show sidebar" }).click();
      await page.getByRole("tab", { name: "Screen" }).click();
      await page.getByRole("button", { name: "Open the desktop" }).click();
      await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
      for (const app of ["firefox.desktop", "foot.desktop"]) {
        await page.request.post("/wei/1.0/environments/shop/machines/web/desktop/:launch", {
          headers: { Authorization: `Bearer ${await token()}` },
          data: { app },
        });
      }
      await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2, {
        timeout: 10_000,
      });
      await page.waitForTimeout(1000);
      await shot("screen-shown");
      await page.getByRole("button", { name: "Hide sidebar" }).click();
      await page.waitForTimeout(1500);
      await shot("screen-hidden");
    });
  }
}

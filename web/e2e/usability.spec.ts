import { test, expect, stateMenu } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

test("narrow window: sidebar becomes a drawer that closes with Escape and returns focus", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await app.login();
  await expect(page.getByRole("navigation", { name: "Main" })).toBeHidden();
  const open = page.getByRole("button", { name: "Open navigation" });
  await open.click();
  await page.getByRole("link", { name: "Boxes" }).click();
  await expect(page).toHaveURL(/\/boxes$/);
  await expect(page.getByRole("dialog")).toBeHidden();
  await open.click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(open).toBeFocused();
  // No horizontal scrolling at 360px, on any of the main pages.
  for (const path of [
    "/",
    "/boxes",
    "/activity",
    "/environments/shop",
    "/environments/shop/machines/web",
    "/environments/shop/machines/web/snapshots",
  ]) {
    await page.goto(path);
    await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(over, `horizontal overflow on ${path}`).toBeLessThanOrEqual(0);
  }
});

test("wide window: sidebar is shown and marks the current page", async ({ page, app }) => {
  await app.login("/boxes");
  const nav = page.getByRole("navigation", { name: "Main" });
  await expect(nav).toBeVisible();
  await expect(nav.getByRole("link", { name: "Boxes" })).toHaveAttribute("aria-current", "page");
});

test("keyboard: skip link, menu with arrow keys and Escape, dialog traps focus and restores it", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await page.keyboard.press("Tab");
  const skip = page.getByRole("link", { name: "Skip to content" });
  await expect(skip).toBeFocused();
  await expect(skip).toBeVisible();
  const more = stateMenu(page);
  await more.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menu")).toBeVisible();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).toBeHidden();
  await expect(more).toBeFocused();
  const prov = page.getByRole("button", { name: "More" });
  await prov.focus();
  await page.keyboard.press("Enter");
  await page.getByRole("menuitem", { name: "Provision" }).press("Enter");
  const d = page.getByRole("dialog", { name: "Provision" });
  await expect(d).toBeVisible();
  await expect(d.locator(":focus")).toHaveCount(1); // focus moves into the dialog by itself
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press("Tab");
    const where = await page.evaluate(() => {
      const a = document.activeElement as HTMLElement;
      return `${a.tagName} ${a.className} ${!!a.closest('[role="dialog"]')}`;
    });
    expect(where, `after Tab ${i + 1}`).toMatch(/true$/);
  }
  await page.keyboard.press("Escape");
  await expect(d).toBeHidden();
  await expect(prov).toBeFocused();
});

test("focus is visible on interactive elements", async ({ page, app }) => {
  await app.login("/boxes");
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  const outline = await page.evaluate(() => {
    const el = document.activeElement as HTMLElement;
    const cs = getComputedStyle(el);
    return { w: parseFloat(cs.outlineWidth), style: cs.outlineStyle, shadow: cs.boxShadow };
  });
  expect((outline.style !== "none" && outline.w >= 2) || outline.shadow !== "none").toBe(true);
});

test("theme can be set by hand and is remembered", async ({ page, app }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await app.login("/");
  await page.getByRole("group", { name: "Theme" }).first().getByRole("button", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await page.evaluate(() => Object.keys(localStorage))).not.toContain("wei.session");
});

test("logout clears the session and shows the login screen", async ({ page, app }) => {
  await app.login("/boxes");
  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page.getByRole("heading", { name: "You're logged out" })).toBeVisible();
  expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  expect(await page.evaluate(() => document.cookie)).toBe("");
});

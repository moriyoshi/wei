import { test, expect } from "./fixtures";
import type { Page } from "@playwright/test";

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web";
const TABS = ["", "/terminal", "/screen", "/snapshots", "/configuration"];
const crumbsTop = (page: Page) => page.locator("nav.crumbs").evaluate((e) => e.getBoundingClientRect().top);

// The room between the top edge and the breadcrumbs is the same on every tab, the terminal's and the screen's included.
for (const size of [
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
]) {
  for (const sidebar of ["shown", "hidden"] as const) {
    if (sidebar === "hidden" && size.width < 1024) continue; // under 1024px the sidebar is a drawer
    test(`breadcrumbs sit at the same top offset on all tabs at ${size.width}px, sidebar ${sidebar}`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize(size);
      await app.login(WEB);
      if (sidebar === "hidden") await page.getByRole("button", { name: "Hide sidebar" }).click();
      const tops: Record<string, number> = {};
      for (const t of TABS) {
        await page.goto(WEB + t);
        await expect(page.locator("nav.crumbs")).toBeVisible();
        await expect(page.getByRole("tab", { name: "Overview" })).toBeVisible();
        tops[t || "/overview"] = await crumbsTop(page);
      }
      const first = tops["/overview"]!;
      for (const [t, v] of Object.entries(tops)) expect(v!, `tab ${t}: ${JSON.stringify(tops)}`).toBeCloseTo(first, 1);
    });
  }
}

// Usage and Log were tabs: their old addresses lead to the Overview, scrolled to the section.
for (const [old, id] of [
  ["usage", "usage"],
  ["log", "log"],
] as const) {
  for (const size of [
    { width: 1280, height: 800 },
    { width: 390, height: 844 },
  ]) {
    test(`/${old} redirects to the overview's #${id} section at ${size.width}px`, async ({ page, app }) => {
      await page.setViewportSize(size);
      await app.login(`${WEB}/${old}`);
      await expect(page).toHaveURL(new RegExp(`/machines/web#${id}$`));
      await expect(page.getByRole("tab", { name: "Overview" })).toHaveAttribute("aria-selected", "true");
      await expect(page.getByRole("tab", { name: "Usage" })).toHaveCount(0);
      await expect(page.getByRole("tab", { name: "Log", exact: true })).toHaveCount(0);
      const section = page.locator(`#${id}`);
      await expect(section).toBeInViewport();
      // the Log is last and short: the page cannot scroll it to the top, but it is in view
      if (id === "usage")
        await expect.poll(async () => section.evaluate((e) => e.getBoundingClientRect().top)).toBeLessThan(200);
    });
  }
}

test("the Overview shows its sections in order: status, usage, log", async ({ page, app }) => {
  await app.login(WEB);
  const tops = await page.evaluate(() =>
    ["ov-status", "usage", "log"].map((id) => document.getElementById(id)!.getBoundingClientRect().top + scrollY),
  );
  expect(tops[0]!).toBeLessThan(tops[1]!);
  expect(tops[1]!).toBeLessThan(tops[2]!);
});

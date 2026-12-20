import { test, expect } from "./fixtures";
import type { Page } from "@playwright/test";

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web";
const TABS = ["", "/terminal", "/screen", "/snapshots", "/settings"];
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

// Usage was a tab: its old address leads to the Overview, scrolled to the section.
for (const [old, id] of [["usage", "usage"]] as const) {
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
      const section = page.locator(`#${id}`);
      await expect(section).toBeInViewport();
      await expect.poll(async () => section.evaluate((e) => e.getBoundingClientRect().top)).toBeLessThan(200);
    });
  }
}

// Tailnet, SSH agent and Introspection were sections of the Overview: an old address that names one leads to its place in Settings.
for (const id of ["tailnet", "ssh-agent", "introspection"]) {
  for (const size of [
    { width: 1280, height: 800 },
    { width: 390, height: 844 },
  ]) {
    test(`the overview's #${id} address leads to the Settings tab's section at ${size.width}px`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize(size);
      await app.login("/");
      await page.goto(`${WEB}#${id}`);
      await expect(page).toHaveURL(new RegExp(`/machines/web/settings#${id}$`));
      await expect(page.getByRole("tab", { name: "Settings" })).toHaveAttribute("aria-selected", "true");
      const section = page.locator(`#${id}`);
      await expect(section).toBeInViewport();
      await expect.poll(async () => section.evaluate((e) => e.getBoundingClientRect().top)).toBeLessThan(200);
    });
  }
}

test("the Overview has no Tailnet, SSH agent or Introspection section, and the Settings tab has just the three, live", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/500 \(Internal Server Error\)/); // the spec that cannot be had is the point
  await app.login(WEB);
  for (const id of ["tailnet", "ssh-agent", "introspection"]) await expect(page.locator(`#${id}`)).toHaveCount(0);
  await page.getByRole("tab", { name: "Settings" }).click();
  const tops = await page.evaluate(() =>
    ["tailnet", "ssh-agent", "introspection"].map(
      (id) => document.getElementById(id)!.getBoundingClientRect().top + scrollY,
    ),
  );
  expect([...tops].sort((a, b) => a - b)).toEqual(tops);
  // the spec is not here: it is in the Overview
  await expect(page.locator("#cfg-spec")).toHaveCount(0);
  await expect(page.locator("#cfg-main")).toHaveCount(0);
  // the settings do not wait for the spec: they are there while it loads, and when it cannot be had
  await page.route("**/environments/shop/spec", (r) => r.fulfill({ status: 500, body: "{}" }));
  await page.reload();
  await expect(page.locator("#tailnet")).toBeVisible();
  await expect(page.locator("#ssh-agent")).toBeVisible();
  await expect(page.locator("#introspection")).toBeVisible();
});

// The Configuration tab became Settings, and its spec moved to the Overview: old addresses lead to the new places.
test("the old Configuration tab address leads to Settings, with its hash, and a spec section's to the Overview", async ({
  page,
  app,
}) => {
  await app.login("/");
  await page.goto(`${WEB}/configuration`);
  await expect(page).toHaveURL(/\/machines\/web\/settings$/);
  await expect(page.getByRole("tab", { name: "Settings" })).toHaveAttribute("aria-selected", "true");
  await page.goto(`${WEB}/configuration#ssh-agent`);
  await expect(page).toHaveURL(/\/machines\/web\/settings#ssh-agent$/);
  await expect(page.locator("#ssh-agent")).toBeInViewport();
  for (const [from, to] of [
    ["cfg-env", "cfg-env"],
    ["cfg-prov", "cfg-prov"],
    ["cfg-fold", "ov-folders"],
  ] as const) {
    await page.goto(`${WEB}/configuration#${from}`);
    await expect(page).toHaveURL(new RegExp(`/machines/web#${to}$`));
    await expect(page.getByRole("tab", { name: "Overview" })).toHaveAttribute("aria-selected", "true");
    await expect(page.locator(`#${to}`)).toBeInViewport();
  }
});

test("the Overview shows its sections in order: status, usage, spec", async ({ page, app }) => {
  await app.login(WEB);
  const tops = await page.evaluate(() =>
    ["ov-status", "usage", "cfg-spec"].map((id) => document.getElementById(id)!.getBoundingClientRect().top + scrollY),
  );
  expect(tops[0]!).toBeLessThan(tops[1]!);
  expect(tops[1]!).toBeLessThan(tops[2]!);
});

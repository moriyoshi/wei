import { test, expect, act, stateMenu } from "./fixtures";
import type { Page } from "@playwright/test";

test.beforeEach(async ({ app }) => app.reset());

const TABS = ["", "/logs", "/telemetry", "/terminal", "/screen", "/snapshots", "/configuration"];
const box = async (page: Page, loc: ReturnType<Page["locator"]>) => {
  const b = (await loc.boundingBox())!;
  return [b.x, b.y, b.width, b.height].map((n) => Math.round(n * 2) / 2);
};

// One header on every tab: the tab bar and the action bar do not move when the tab changes.
for (const size of [
  { width: 1280, height: 800 },
  { width: 1024, height: 768 },
  { width: 700, height: 800 },
]) {
  for (const url of ["/environments/shop/machines/web", "/environments/lab/machines/runner"]) {
    test(`the header, tab bar and state menu are in the same place on every tab at ${size.width}px (${url.split("/").pop()})`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize(size);
      await app.login(url);
      const seen: Record<string, number[][]> = {};
      for (const t of TABS) {
        await page.goto(url + t);
        await expect(page.getByRole("tab", { name: "Overview" })).toBeVisible();
        const halt = stateMenu(page);
        await expect(halt).toBeVisible();
        seen[t || "/overview"] = [await box(page, page.locator(".tabs")), await box(page, halt)];
      }
      const first = seen["/overview"]!;
      for (const [t, v] of Object.entries(seen)) expect(v, `tab ${t}`).toEqual(first);
    });
  }
}

// The title row holds the state menu and the More button, the busy state showing or not.
for (const width of [1280, 1024]) {
  for (const url of ["/environments/shop/machines/web", "/environments/lab/machines/runner"]) {
    test(`no action button has a row of its own at ${width}px (${url.split("/").pop()})`, async ({ page, app }) => {
      await page.setViewportSize({ width, height: 800 });
      await app.login(url);
      for (const t of ["", "/terminal"]) {
        await page.goto(url + t);
        const group = page.getByRole("group", { name: "Machine actions" });
        await expect(group).toBeVisible();
        const title = await page.locator("h1").boundingBox();
        const btns = await group.getByRole("button").evaluateAll((els) =>
          els.map((e) => {
            const r = e.getBoundingClientRect();
            return r.top + r.height / 2;
          }),
        );
        expect(Math.max(...btns) - Math.min(...btns), `buttons on one line: ${btns}`).toBeLessThan(6);
        const head = await page.locator(".page-head").boundingBox();
        expect(btns[0]!, "the bar starts within the head's height").toBeLessThan(head!.y + head!.height);
        expect(title!.y).toBeLessThan(btns[0]! + 40);
      }
    });
  }
}

test("the header has no Up, Reload or Halt button: a state menu, and a More menu with Provision, Package as a box and Destroy", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  const group = page.getByRole("group", { name: "Machine actions" });
  for (const n of ["Up", "Reload", "Halt", "Resume", "Suspend", "Provision", "Destroy..."])
    await expect(group.getByRole("button", { name: n, exact: true })).toHaveCount(0);
  await expect(stateMenu(page)).toHaveAccessibleName("Running: actions for web");
  await group.getByRole("button", { name: "More" }).click();
  const names = (await page.getByRole("menuitem").allInnerTexts()).map((t) => t.split("\n")[0]!.trim());
  expect(names).toEqual(["Provision", "Package as a box...", "Destroy..."]);
  await expect(page.getByRole("menuitem", { name: "Package as a box..." })).toHaveAttribute("aria-disabled", "true"); // off while the machine runs, with its reason
  await page.keyboard.press("Escape");
  await group.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Destroy..." }).click();
  await expect(page.getByRole("dialog", { name: "Destroy web?" })).toBeVisible();
});

test("the state menu: the actions with their reasons, then the options; Provision, Package and Destroy are in More", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await stateMenu(page).click();
  const items = page.getByRole("menuitem");
  const names = (await items.allInnerTexts()).map((t) => t.split("\n")[0]!.trim());
  expect(names).toEqual([
    "Up",
    "Resume",
    "Halt",
    "Reload",
    "Up with options...",
    "Reload with options...",
    "Suspend",
    "Force stop...",
  ]);
  await expect(page.getByRole("menuitem", { name: /^Up(?! with)/ })).toContainText(/Already running/); // off, with its reason
  await expect(page.getByRole("menuitem", { name: /^Up(?! with)/ })).toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).not.toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("menuitem", { name: /Provision|Package|Destroy/ })).toHaveCount(0);
  // an item that opens a dialog
  await page.getByRole("menuitem", { name: "Force stop..." }).click();
  await expect(page.getByRole("dialog", { name: "Force stop?" })).toBeVisible();
  await page.keyboard.press("Escape");
  await stateMenu(page).click();
  await page.getByRole("menuitem", { name: "Reload with options..." }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
});

test("while an operation runs the state menu starts with View log and Cancel", async ({ page, app }) => {
  await app.login("/environments/lab/machines/runner");
  await expect(stateMenu(page)).toHaveAccessibleName(/running: actions for runner$/);
  await stateMenu(page).click();
  const names = (await page.getByRole("menuitem").allInnerTexts()).map((t) => t.split("\n")[0]!.trim());
  expect(names.slice(0, 2)).toEqual(["View log", "Cancel"]);
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  await expect(stateMenu(page)).toBeFocused();
  await act(page, "View log");
  await expect(page).toHaveURL(/\/activity\//);
  await page.goBack();
  await act(page, "Cancel");
  await expect(page.getByText(/Cancelling/)).toBeVisible();
  await expect(stateMenu(page)).not.toHaveAccessibleName(/running:/, { timeout: 15_000 });
});

// Opening the state menu must not move the header (its portal is mounted beside the trigger, and the wrapper takes no room).
for (const url of ["/environments/shop/machines/web", "/environments/lab/machines/runner"]) {
  test(`opening the state menu does not move the header (${url.split("/").pop()})`, async ({ page, app }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await app.login(url);
    const trigger = stateMenu(page);
    const prov = page.getByRole("button", { name: "More" });
    await expect(trigger).toBeVisible();
    const before = [await box(page, trigger), await box(page, prov), await box(page, page.locator(".page-head"))];
    await trigger.click();
    await expect(page.getByRole("menu")).toBeVisible();
    expect([await box(page, trigger), await box(page, prov), await box(page, page.locator(".page-head"))]).toEqual(
      before,
    );
    const m = (await page.getByRole("menu").boundingBox())!;
    expect(m.x).toBeGreaterThanOrEqual(0);
    expect(m.x + m.width).toBeLessThanOrEqual(1280);
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
  });
}

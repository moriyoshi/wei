import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// Pictures of the Usage tab, for looking at (not an assertion about pixels): usage-<scene>-<theme>-<size>.png in SHOTS_DIR.
const DIR = process.env.SHOTS_DIR ?? "test-results/shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
const USAGE = "/environments/shop/machines/web/usage";
const scenario = (page: Page, name: string, machine = "web", env = "shop") =>
  page.request.post("/__mock/metrics/scenario", {
    data: { env, machine, scenario: name },
  });
const chart = (page: Page, id: string) => page.locator(`[data-chart="${id}"]`);

for (const theme of ["light", "dark"] as const) {
  test(`pictures of the usage tab, ${theme}`, async ({ page, app, allow }) => {
    test.setTimeout(150_000);
    allow.console.push(/401/); // the page of the last scene asks once more after the mock was reset
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    // a new page each time: the same address with a login fragment would not load again, and would show the last scene
    const fresh = async (path: string) => {
      await page.goto("about:blank");
      await app.login(path);
    };
    const shot = (name: string) => page.screenshot({ path: join(DIR, `usage-${name}-${theme}.png`) });
    const settle = async () => {
      await expect(chart(page, "cpu").locator("path.usage-line, circle.usage-dot").first()).toBeAttached();
      await page.waitForTimeout(250);
    };

    // a laptop's window
    await page.setViewportSize({ width: 1280, height: 720 });
    await app.reset();
    await fresh(USAGE);
    await settle();
    await shot("normal-1280x720");
    const hit = (await chart(page, "network").locator(".usage-hit").boundingBox())!;
    await page.mouse.move(hit.x + hit.width * 0.62, hit.y + hit.height / 2);
    await expect(chart(page, "network").getByTestId("usage-tip")).toBeVisible();
    await shot("crosshair-1280x720");
    await page.mouse.move(0, 0);

    await page.setViewportSize({ width: 1280, height: 1000 });
    await page.getByRole("button", { name: "24 hours" }).click();
    await expect(chart(page, "cpu").locator(".usage-band").first()).toBeVisible();
    await page.waitForTimeout(250);
    await shot("24h-1280");
    await chart(page, "cpu").getByRole("button", { name: "Table" }).click();
    await page.waitForTimeout(150);
    await shot("table-24h-1280");

    await app.reset();
    await scenario(page, "restart");
    await fresh(USAGE);
    await settle();
    await page.getByTestId("usage-events").getByRole("button").nth(1).hover();
    await expect(page.getByTestId("usage-mark-tip")).toBeVisible();
    await shot("restart-1280");

    for (const name of ["fresh", "nodisk", "paused", "nearlimit"]) {
      await app.reset();
      await scenario(page, name);
      await fresh(USAGE);
      await page.waitForTimeout(400);
      await expect(page.locator(".usage-body")).toBeVisible();
      await expect(chart(page, "cpu")).toBeVisible();
      await shot(`${name}-1280`);
    }

    await app.reset();
    await fresh("/environments/blog/machines/site/usage");
    await expect(page.getByTestId("usage-empty")).toBeVisible();
    await shot("stopped-1280");

    await app.reset();
    await fresh("/environments/shop");
    await expect(page.getByTestId("usage-chart-cpu").first().locator(".uchart-value")).toBeVisible();
    await shot("environment-1280");

    await page.setViewportSize({ width: 390, height: 844 });
    await app.reset();
    await scenario(page, "restart");
    await fresh(USAGE);
    await settle();
    await shot("restart-390");
    await page.evaluate(() => window.scrollTo(0, 600));
    await shot("restart-390-lower");
  });
}

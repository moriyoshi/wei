import { readFileSync } from "node:fs";
import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

async function openProvisionOnly(page: import("@playwright/test").Page, name: string) {
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Provision" }).click();
  const d = page.getByRole("dialog", { name: "Provision" });
  await d.getByLabel(name).check();
  await d.getByRole("button", { name: "Provision" }).click();
  await page.locator("#log").scrollIntoViewIfNeeded();
}

test.describe("operation log", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(() => {
      (window as any).__clip = [];
      const real = navigator.clipboard?.writeText?.bind(navigator.clipboard);
      if (real) navigator.clipboard.writeText = (t: string) => ((window as any).__clip.push(t), real(t));
    });
  });

  test("hostile output is only ever text: no HTML, links, clipboard writes or screen clearing", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web");
    await openProvisionOnly(page, "hostile");
    await expect.poll(() => app.termText(), { timeout: 20_000 }).toContain("OK provision succeeded");
    const text = await app.termText();
    expect(text).toContain('<img src=x onerror="window.__pwned=1">');
    expect(text).toContain("<script>window.__pwned=1</script>");
    expect(text).toContain("Click for your invoice");
    expect(text).toContain("Running provisioner hostile"); // the screen clear didn't wipe earlier lines
    expect(text).toContain("screen clear attempted");
    expect(text).not.toContain("pwned\n"); // the OSC 0 title isn't shown as text either
    expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
    expect(await page.evaluate(() => (window as any).__clip)).toEqual([]);
    expect(await page.locator(".logbox a, .logbox img, .logbox script").count()).toBe(0);
    expect(await page.locator("main img").count()).toBe(0);
  });

  test("UTF-8 characters split across events survive", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web");
    await openProvisionOnly(page, "utf8");
    await expect.poll(() => app.termText(), { timeout: 20_000 }).toContain("héllo wörld ✓ 日本語 🎉 done");
  });

  test("a very long log: follows, stops following on scroll up, resumes, copies and downloads", async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await app.login("/environments/shop/machines/web");
    await openProvisionOnly(page, "long-log");
    await expect.poll(() => app.termText(), { timeout: 30_000 }).toContain("OK provision succeeded");
    await expect(page.getByText("The view keeps the last 20,000 lines.")).toBeVisible();
    expect(await app.termText()).toContain("line 30000");
    // Scroll up: following stops and the jump button appears.
    await page.locator(".logbox").hover();
    await page.mouse.wheel(0, -4000);
    await expect(page.getByRole("button", { name: "Jump to latest" })).toBeHidden(); // finished logs don't offer it
    expect(await app.termText()).not.toContain("OK provision succeeded");
    const download = page.waitForEvent("download");
    await page.getByRole("button", { name: "Download" }).click();
    const file = readFileSync(await (await download).path());
    const lines = file.toString("utf8").split("\n");
    expect(lines.filter((l) => l.includes("package-")).length).toBe(30000);
    expect(lines.some((l) => l.includes("line 30000"))).toBe(true);
    await page.getByRole("button", { name: "Copy text" }).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("line 30000");
  });

  test("following stops when the user scrolls up during a live operation", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web");
    await openProvisionOnly(page, "chatty");
    await expect.poll(async () => /chatty line \d{3,}/.test(await app.termText())).toBe(true);
    await page.locator(".logbox").hover();
    await page.mouse.wheel(0, -3000);
    await expect(page.getByText(/Paused while you read/)).toBeVisible();
    await page.getByRole("button", { name: "Jump to latest" }).click();
    await expect(page.getByText(/Following live output/)).toBeVisible();
    await expect.poll(() => app.termText(), { timeout: 30_000 }).toContain("OK provision succeeded");
  });

  test("an operation with several machines is grouped, labelled and filterable", async ({ page, app }) => {
    await app.login("/environments/shop");
    await page.getByRole("button", { name: "More" }).click();
    await page.getByRole("menuitem", { name: /Provision \(/ }).click();
    const d = page.getByRole("dialog", { name: "Provision" });
    await d.getByRole("button", { name: "Provision" }).click();
    await page.getByRole("link", { name: "View log" }).first().click();
    await expect.poll(() => app.termText(), { timeout: 30_000 }).toContain("failed");
    const text = await app.termText();
    expect(text).toMatch(/web\s+\| .*Running provisioner/);
    expect(text).toMatch(/worker\s+! .*relation "users" does not exist/); // stderr in the gutter
    await page.getByRole("button", { name: "web", exact: true }).click();
    await expect
      .poll(async () => {
        const t = await app.termText();
        return t.includes("Running provisioner") && !t.includes("relation");
      })
      .toBe(true);
    await page.getByRole("button", { name: "All", exact: true }).click();
    await expect.poll(() => app.termText()).toContain("worker");
  });
});

test("HTML in machine names, errors, box descriptions and ports is shown as text", async ({ page, app }) => {
  await app.reset("evil");
  await app.login();
  const bad = '<img src=x onerror="window.__pwned=1">';
  await expect(page.getByText(bad).first()).toBeVisible();
  await expect(page.getByText("<script>window.__pwned=1</script>").first()).toBeVisible();
  expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
  expect(await page.locator("main img, main script, main b").count()).toBe(0);
  expect(await page.locator('a[href^="javascript:"]').count()).toBe(0);
  // The port with a hostile host is not a link; the udp one isn't either.
  await expect(page.getByText("javascript:alert(1)//:8081")).toBeVisible();
  const hrefs = await page.locator('main a[target="_blank"]').evaluateAll((a) => a.map((x) => x.getAttribute("href")));
  expect(hrefs.length).toBeGreaterThan(0); // shop's real links are still there
  expect(hrefs.every((h) => /^http:\/\/127\.0\.0\.1:\d+\/$/.test(h!))).toBe(true);
  // Detail page for the hostile machine, reached through the link.
  await page.getByRole("link", { name: /^<b onmouseover/ }).click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("<b onmouseover");
  expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
  await page.goto("/boxes");
  await expect(page.getByText('<img src=x onerror="window.__pwned=1"> description')).toBeVisible();
  await expect(page.getByText("<script>window.__pwned=1</script>").first()).toBeVisible();
  expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
  expect(await page.locator("main img, main script").count()).toBe(0);
});

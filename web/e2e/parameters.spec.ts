import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Parameters group of the launch dialog, and "Launch" on a catalog entry that is not built yet (web/mock/catalog.mjs: catalog/licensed has a
// required licence key, an optional team with a default, and some certificates of several lines).
test.beforeEach(async ({ app }) => {
  await app.reset();
  await app.config({ catalog_stage_ms: 20 });
});

const row = (page: Page) => page.getByTestId("catalog-catalog/licensed");
const KEY = "QJZX-MRTV-KWHB-DNPC";

/** Builds catalog/licensed through the API, as the Build button does, and waits for the box. */
async function build(page: Page) {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  const r = await page.request.post("/wei/1.0/boxes/:create", {
    headers,
    data: { catalog: { name: "catalog/licensed", version: "3", type: "container" } },
  });
  const id = (await r.json()).metadata.id as string;
  await expect
    .poll(async () => (await (await page.request.get(`/wei/1.0/operations/${id}`, { headers })).json()).metadata.status)
    .toBe("succeeded");
}

test("Launch on an entry that is not built builds it, then opens the launch dialog with the Parameters group", async ({
  page,
  app,
}) => {
  await app.login("/boxes");
  await row(page).getByRole("button", { name: "Launch catalog/licensed" }).click();
  const b = page.getByRole("dialog", { name: "Build catalog/licensed, then launch" });
  await expect(b).toContainText("It is built first");
  await b.getByRole("button", { name: "Build and launch" }).click();
  // The build's dialog is replaced by the launch dialog, which has the parameters of the box.
  const d = page.getByRole("dialog", { name: "Launch a machine from catalog/licensed" });
  await expect(d).toBeVisible({ timeout: 15_000 });
  const g = d.getByTestId("launch-parameters");
  await expect(g.getByLabel(/Licence key/)).toBeVisible(); // open, because one is required
  await expect(g.getByLabel(/CA certificates/)).toHaveJSProperty("tagName", "TEXTAREA");
  await expect(g.getByLabel(/Team/)).toHaveJSProperty("tagName", "INPUT");
  await expect(g.getByLabel(/Password/)).toHaveCount(0);
  const go = d.getByRole("button", { name: "Launch", exact: true });
  await expect(go).toBeDisabled();
  await expect(g.getByTestId("launch-parameters-wait")).toContainText("Licence key");
  // a wrong key is told when the field is left, without repeating it
  await g.getByLabel(/Licence key/).fill("not-a-key");
  await g.getByLabel(/Licence key/).blur();
  await expect(g).toContainText("This doesn't match");
  await expect(g.locator(".field-error")).not.toContainText("not-a-key");
  await expect(go).toBeDisabled();
  await g.getByLabel(/Licence key/).fill(KEY);
  await expect(go).toBeEnabled();
  await d.getByLabel("Name", { exact: true }).fill("licensed-one");
  await go.click();
  await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
});

test("a build that fails stays in its dialog and opens no launch dialog", async ({ page, app }) => {
  await app.config({ catalog_fail_stage: "build" });
  await app.login("/boxes");
  await row(page).getByRole("button", { name: "Launch catalog/licensed" }).click();
  const b = page.getByRole("dialog", { name: "Build catalog/licensed, then launch" });
  await b.getByRole("button", { name: "Build and launch" }).click();
  await expect(b).toContainText("Building the box failed", { timeout: 15_000 });
  await expect(page.getByRole("dialog", { name: /Launch a machine from/ })).toHaveCount(0);
});

test("Launch on a built entry opens the launch dialog at once", async ({ page, app }) => {
  await app.login("/boxes");
  await build(page);
  await row(page).getByRole("button", { name: "Launch catalog/licensed" }).click();
  await expect(page.getByRole("dialog", { name: "Launch a machine from catalog/licensed" })).toBeVisible();
});

test("the catalog's facts list the parameters and say how to give them", async ({ page, app }) => {
  await app.login("/boxes");
  await row(page).getByRole("button", { name: "Build catalog/licensed" }).click();
  const d = page.getByRole("dialog", { name: "Build catalog/licensed" });
  await d.getByText("About this entry").click();
  const list = d.getByTestId("catalog-parameters");
  await expect(list).toContainText("license_key");
  await expect(list).toContainText("(required)");
  await expect(list).toContainText("(default platform)");
  await expect(list).toContainText("(made by the daemon, never shown)");
  await expect(d).toContainText('i.parameter "NAME", "VALUE"');
  await expect(d).not.toContainText("i.service_option");
});

// Both themes at the four widths, with what the box's author wrote made hostile and very long: it wraps, nothing sticks out, axe is clean,
// and none of it is run as markup.
for (const theme of ["light", "dark"] as const) {
  for (const size of [
    { width: 360, height: 740 },
    { width: 390, height: 844 },
    { width: 768, height: 900 },
    { width: 1280, height: 800 },
  ]) {
    test(`the Parameters group is sound in the ${theme} theme at ${size.width}px, with hostile and long text`, async ({
      page,
      app,
    }) => {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await page.setViewportSize(size);
      await page.request.post("/__mock/catalog/scenario", { data: { hostile: true } });
      await app.login("/boxes");
      await build(page);
      await row(page).getByRole("button", { name: "Launch catalog/licensed" }).click();
      const d = page.getByRole("dialog", { name: "Launch a machine from catalog/licensed" });
      const g = d.getByTestId("launch-parameters");
      await expect(g.getByLabel(/evil/).first()).toBeVisible();
      await expect(g).toContainText("<script>window.__pwned=1</script>");
      await scan(page, `launch parameters, ${theme} ${size.width}`);
      expect(await clippedContent(page)).toEqual([]);
      // with an error shown at a field, and a very long answer typed
      const key = g.locator("input").first();
      await key.fill("x".repeat(60));
      await key.blur();
      await expect(g.locator(".field-error").first()).toBeVisible();
      await scan(page, `launch parameters with errors, ${theme} ${size.width}`);
      expect(await clippedContent(page)).toEqual([]);
      expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
      expect(await page.locator("dialog img, [role='dialog'] img").count()).toBe(0);
    });
  }
}

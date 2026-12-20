import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

const iso = (text = "FAKE-WINDOWS-ISO", name = "SERVER_EVAL.iso") => ({
  name,
  mimeType: "application/x-iso9660-image",
  buffer: Buffer.from(text.padEnd(4096, "x")),
});
const dialog = (page: import("@playwright/test").Page) => page.getByRole("dialog", { name: "Create a Windows box" });

test("a dropped Windows ISO is read, its terms must be ticked, and the build shows its stages", async ({
  page,
  app,
}) => {
  await app.config({ win_stage_ms: 400 });
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  const d = dialog(page);
  await expect(d.getByTestId("drop-area")).toBeVisible();
  await d.getByLabel("Windows installation ISO").setInputFiles(iso());
  await expect(d.getByText("Windows Server 2025", { exact: false }).first()).toBeVisible();
  await d.getByLabel("Edition").selectOption({ index: 1 });
  const go = d.getByRole("button", { name: "Create the box" });
  await expect(d.getByTestId("licence-text")).toBeVisible();
  await expect(go).toBeDisabled();
  await d.getByRole("checkbox", { name: /I have read these terms/ }).check();
  await expect(go).toBeEnabled();
  // The drivers and the ISO: nothing is downloaded and nothing is kept unless the person asks.
  const fetch = d.getByRole("checkbox", { name: /drivers/i });
  const keep = d.getByRole("checkbox", { name: /keep the ISO/i });
  await expect(fetch).not.toBeChecked();
  await expect(keep).not.toBeChecked();
  await fetch.check();
  await keep.check();
  await go.click();
  await expect(d.getByRole("list", { name: "Stages" })).toBeVisible();
  await expect(d.getByRole("button", { name: "Cancel" })).toBeVisible();
  await expect(d.getByText(/The box was created/)).toBeVisible({
    timeout: 15000,
  });
  await d.getByRole("button", { name: "Close" }).click();
  await expect(page.getByText(/evaluation, until/)).toBeVisible();
});

test("the drivers' download must be agreed to when this computer has none", async ({ page, app, allow }) => {
  allow.console.push(/400/); // the refusal is a 400 on purpose
  await app.config({ win_stage_ms: 200, win_needs_drivers: true });
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  const d = dialog(page);
  await d.getByLabel("Windows installation ISO").setInputFiles(iso());
  await d.getByLabel("Edition").selectOption({ index: 1 });
  await d.getByRole("checkbox", { name: /I have read these terms/ }).check();
  await d.getByRole("button", { name: "Create the box" }).click();
  await expect(d.getByText(/tick the box to download them/)).toBeVisible();
  await d.getByRole("checkbox", { name: /drivers/i }).check();
  await d.getByRole("button", { name: "Create the box" }).click();
  await expect(d.getByText(/The box was created/)).toBeVisible({
    timeout: 15000,
  });
});

test("a file that is not a Windows ISO is refused with the reason", async ({ page, app, allow }) => {
  allow.console.push(/422/); // the refusal is a 422 on purpose
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  const d = dialog(page);
  await d.getByLabel("Windows installation ISO").setInputFiles(iso("hello", "notes.iso"));
  await expect(d.getByRole("alert", { name: "This file can't be used" })).toBeVisible();
  await expect(d.getByRole("button", { name: "Choose another file" })).toBeVisible();
});

for (const theme of ["light", "dark"] as const) {
  test(`the form is readable in the ${theme} theme`, async ({ page, app }) => {
    await page.emulateMedia({ colorScheme: theme });
    await app.login("/boxes");
    await page.getByRole("button", { name: "Add box" }).first().click();
    await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
    const d = dialog(page);
    await d.getByLabel("Windows installation ISO").setInputFiles(iso());
    await d.getByLabel("Edition").selectOption({ index: 1 });
    const box = await d.getByTestId("licence-text").boundingBox();
    expect(box!.height).toBeLessThan(300); // scrolls instead of growing
    const colours = await d.getByTestId("licence-text").evaluate((e) => {
      const s = getComputedStyle(e);
      return [s.color, s.backgroundColor];
    });
    expect(colours[0]).not.toBe(colours[1]);
  });
}

test("Add box is a menu: an image or a box from a URL, or a Windows box", async ({ page, app }) => {
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  const items = page.getByRole("menuitem");
  await expect(items).toHaveText(["Add an image or a box from a URL...", "Create a Windows box..."]);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "Create a Windows box" })).toHaveCount(0);
});

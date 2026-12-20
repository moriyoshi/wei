import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// "Add a machine..." on the environment's page: one more machine in an environment that a launch made (docs/web-ui.md). The environment of a
// Vagrantfile takes its machines from the file, so the button is there, off, and says so.
const launched = (page: Page, machines: string[] = ["scratch"]) =>
  page.request.post("/__mock/new-environment", {
    data: { name: "scratch", machines, state: "running", launched_from: "images:debian/13/cloud" },
  });
const bar = (page: Page) => page.getByRole("group", { name: "Environment actions" });

test.beforeEach(async ({ app }) => app.reset());

test("adds a machine: the box it was launched from, a free name, progress, then the machine's terminal", async ({
  page,
  app,
}) => {
  await app.login("/");
  await launched(page);
  await page.goto("/environments/scratch");
  await bar(page).getByRole("button", { name: "Add a machine..." }).click();
  const d = page.getByRole("dialog", { name: "Add a machine to scratch" });
  await expect(d.getByLabel("Box")).toContainText("images:debian/13/cloud");
  await expect(d.getByLabel("Name")).toHaveValue("debian-13-cloud");
  await scan(page, "add a machine dialog");
  await d.getByText("More options").click();
  await d.getByLabel("CPUs").fill("2");
  await d.getByRole("button", { name: "Add machine" }).click();
  await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
  await scan(page, "add a machine in progress");
  await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
  await scan(page, "add a machine ready");
  await d.getByRole("button", { name: "Close" }).click();
  // Both machines are in the environment now.
  await expect(page.getByRole("link", { name: "debian-13-cloud", exact: true }).first()).toBeVisible();
  await expect(page.getByRole("link", { name: "scratch", exact: true }).first()).toBeVisible();
});

test("refuses a name that the environment has, at the field, before asking", async ({ page, app }) => {
  await app.login("/");
  await launched(page);
  await page.goto("/environments/scratch");
  await bar(page).getByRole("button", { name: "Add a machine..." }).click();
  const d = page.getByRole("dialog", { name: "Add a machine to scratch" });
  await d.getByLabel("Name").fill("scratch");
  await d.getByRole("button", { name: "Add machine" }).click();
  await expect(d.getByText(/has a machine called scratch already/)).toBeVisible();
  await expect(d.getByLabel("Name")).toHaveAttribute("aria-invalid", "true");
  await scan(page, "add a machine with an error");
});

test("a machine that fails to start stays, and the dialog says how to go on", async ({ page, app }) => {
  await app.login("/");
  await launched(page);
  await page.goto("/environments/scratch");
  await bar(page).getByRole("button", { name: "Add a machine..." }).click();
  const d = page.getByRole("dialog", { name: "Add a machine to scratch" });
  await d.getByLabel("Name").fill("fail-second");
  await d.getByRole("button", { name: "Add machine" }).click();
  await expect(d.getByTestId("add-machine-failed")).toContainText("stays in the environment", { timeout: 20_000 });
  await scan(page, "add a machine failed");
  await d.getByRole("link", { name: "Machine page" }).click();
  await expect(page).toHaveURL(/\/environments\/scratch\/machines\/fail-second$/);
});

test("the button is off for an environment of a Vagrantfile, with the reason beside it", async ({ page, app }) => {
  await app.login("/environments/shop");
  const b = bar(page).getByRole("button", { name: "Add a machine..." });
  await expect(b).toHaveAttribute("aria-disabled", "true");
  await expect(bar(page)).toContainText(
    "Its machines come from its Vagrantfile. Add the machine there and run wei up.",
  );
  await b.focus();
  await expect(b).toBeFocused();
  // Playwright waits for an aria-disabled button to be enabled, so the press is forced: it must do nothing.
  await b.click({ force: true });
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await scan(page, "add a machine off");
});

test("the actions still fit at 360 px", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 780 });
  await app.login("/");
  await launched(page);
  await page.goto("/environments/scratch");
  await expect(bar(page).getByRole("button", { name: "Add a machine..." })).toBeVisible();
  const over = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
  expect(over).toBe(false);
});

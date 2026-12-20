import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The Jobs tab of the environment page against the mock (web/mock/jobs.mjs): the tab is there while the job queue plugin is on; it lists the running and
// the waiting jobs, and a person takes a waiting job first or before another, or cancels one.
const post = (page: Page, path: string, data: Record<string, unknown> = {}) => page.request.post(path, { data });
const calls = async (page: Page) =>
  ((await (await page.request.get("/__mock/jobs/calls")).json()) as { calls: { path: string; body: any }[] }).calls;
const JOBS = [
  { id: "0123abcd", machine: "web", name: "e2e suite", slot: "heavy", state: "running", memory_mib: 8192 },
  { id: "89abcdef", machine: "db", name: "make test", slot: "heavy", waited_seconds: 61 },
  { id: "fedcba98", machine: "web", name: "lint‮", slot: "heavy", waited_seconds: 20 },
  { id: "1357bdf0", machine: "cache", name: "go vet", slot: "light", waited_seconds: 5 },
];
const on = async (page: Page, jobs = JOBS) => {
  await post(page, "/__mock/plugins/scenario", { jobs: true });
  await post(page, "/__mock/plugins/enable", { env: "shop", name: "jobs" });
  await post(page, "/__mock/jobs/seed", { env: "shop", jobs });
};

test.beforeEach(async ({ app }) => app.reset());

test.describe("the Jobs tab", () => {
  test("is not there while the plugin is off, and its address leads to the first tab", async ({ page, app }) => {
    await app.login("/environments/shop");
    await expect(page.getByRole("tab", { name: "Plugins" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Jobs" })).toHaveCount(0);
    await page.goto("/environments/shop/jobs");
    await expect(page).toHaveURL(/\/environments\/shop$/);
  });

  test("lists the running and the waiting jobs with their slots and memory, cleaned of what a machine could hide in a name", async ({
    page,
    app,
  }) => {
    await on(page);
    await app.login("/environments/shop");
    await page.getByRole("tab", { name: "Jobs" }).click();
    await expect(page).toHaveURL(/\/environments\/shop\/jobs$/);
    await expect(page.getByRole("heading", { level: 2, name: "Jobs" })).toBeVisible();
    const rows = page.getByTestId("job-row");
    await expect(rows).toHaveCount(4);
    await expect(rows.first()).toContainText("Running");
    await expect(rows.first()).toContainText("e2e suite");
    await expect(page.locator('[data-job="89abcdef"]')).toContainText("Waiting, number 1");
    await expect(page.locator('[data-job="fedcba98"]')).toContainText("Waiting, number 2");
    await expect(page.locator('[data-job="1357bdf0"]')).toContainText("Waiting, number 1");
    await expect(page.getByTestId("jobs-summary")).toContainText("heavy 1 of 1 slot in use");
    await expect(page.getByTestId("jobs-memory")).toContainText("of 12 GiB held");
    expect(await page.getByTestId("jobs-queue").innerText()).not.toContain("‮");
    await expect(page.getByText("It is cooperative")).toBeVisible();
    await scan(page, "environment Jobs tab");
  });

  test("shows an empty queue in words", async ({ page, app }) => {
    await on(page, []);
    await app.login("/environments/shop/jobs");
    await expect(page.getByText("No job runs or waits")).toBeVisible();
    await scan(page, "environment Jobs tab, empty");
  });

  test("moves a waiting job first and says so, and the first in line has nothing to move", async ({ page, app }) => {
    await on(page);
    await app.login("/environments/shop/jobs");
    const second = page.locator('[data-job="fedcba98"]');
    await expect(page.locator('[data-job="89abcdef"]').getByTestId("job-first")).toBeDisabled();
    await second.getByRole("button", { name: /^First/ }).click();
    await expect(second).toContainText("Waiting, number 1");
    await expect(second).toContainText("moved by a person");
    await expect(page.getByTestId("jobs-said")).toContainText("moved: now number 1 in the heavy queue");
    expect((await calls(page)).at(-1)).toMatchObject({ path: "/v1/move", body: { id: "fedcba98", first: true } });
  });

  test("moves a job up before the one above it", async ({ page, app }) => {
    await on(page);
    await app.login("/environments/shop/jobs");
    const second = page.locator('[data-job="fedcba98"]');
    await second.getByRole("button", { name: /^Up/ }).click();
    await expect(second).toContainText("Waiting, number 1");
    expect((await calls(page)).at(-1)).toMatchObject({
      path: "/v1/move",
      body: { id: "fedcba98", before: "89abcdef" },
    });
  });

  test("cancels a waiting job after asking, and a running job says what happens", async ({ page, app }) => {
    await on(page);
    await app.login("/environments/shop/jobs");
    await page
      .locator('[data-job="89abcdef"]')
      .getByRole("button", { name: /^Cancel/ })
      .click();
    const d = page.getByRole("dialog");
    await expect(d).toContainText("waits in the heavy queue");
    await scan(page, "cancel a job dialog");
    await d.getByRole("button", { name: "Keep it" }).click();
    await expect(d).toHaveCount(0);
    await expect(page.getByTestId("job-row")).toHaveCount(4);
    await page
      .locator('[data-job="0123abcd"]')
      .getByRole("button", { name: /^Cancel/ })
      .click();
    await expect(d).toContainText("is running");
    await d.getByRole("button", { name: "Cancel the job" }).click();
    await expect(d).toHaveCount(0);
    await expect(page.locator('[data-job="0123abcd"]')).toHaveCount(0);
    expect((await calls(page)).at(-1)).toMatchObject({ path: "/v1/cancel", body: { id: "0123abcd" } });
    await expect(page.getByTestId("jobs-said")).toContainText("cancelled");
  });

  test("shows the plugin's refusal with its field when the job ended meanwhile", async ({ page, app }) => {
    await on(page);
    await app.login("/environments/shop/jobs");
    await expect(page.getByTestId("job-row")).toHaveCount(4);
    await post(page, "/__mock/jobs/seed", { env: "shop", jobs: JOBS.slice(2) });
    await page
      .locator('[data-job="89abcdef"]')
      .getByRole("button", { name: /^Cancel/ })
      .click();
    await page.getByRole("dialog").getByRole("button", { name: "Cancel the job" }).click();
    await expect(page.getByRole("dialog")).toContainText("/id: no such job");
  });
});

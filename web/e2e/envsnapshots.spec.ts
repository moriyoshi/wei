import type { APIRequestContext, Page } from "@playwright/test";
import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

const API = "/wei/1.0";
const headers = async (page: Page) => ({
  Authorization: `Bearer ${await page.evaluate(() => sessionStorage.getItem("wei.session"))}`,
});
const row = (page: Page, name: string) => page.getByRole("row").filter({ has: page.getByText(name, { exact: true }) });

/** Runs an API call as another client would, and waits for the operation to end. */
async function elsewhere(
  page: Page,
  request: APIRequestContext,
  method: "put" | "post" | "delete",
  path: string,
  data?: object,
) {
  const h = await headers(page);
  const r = await request[method](`${API}${path}`, { headers: h, data });
  expect(r.status()).toBe(202);
  const id = (await r.json()).metadata.id as string;
  await expect
    .poll(async () => (await (await request.get(`${API}/operations/${id}`, { headers: h })).json()).metadata.status)
    .not.toBe("running");
  return id;
}

test("lists snapshots with their machines and marks the incomplete one", async ({ page, app }) => {
  await app.login("/environments/shop/snapshots");
  const partial = row(page, "before-migration");
  await expect(partial).toContainText("web and db");
  await expect(partial).toContainText("Incomplete");
  await expect(partial).toContainText("Not on worker");
  await expect(row(page, "baseline")).not.toContainText("Incomplete");
  await expect(page.getByText("holds files, not running programs")).toBeVisible();
});

test("save pauses by default, covers every machine and shows up when the operation ends", async ({
  page,
  app,
  request,
}) => {
  await app.login("/environments/shop/snapshots");
  await expect(page.getByLabel("Pause machines while saving, so they all show the same moment")).toBeChecked();
  const lists: string[] = [];
  page.on("request", (r) => r.url().endsWith("/environments/shop/snapshots") && lists.push(r.url()));
  await page.getByLabel("Name", { exact: true }).fill("e2e-all");
  await page.getByRole("button", { name: "Save snapshot" }).click();
  await expect(page.getByText("Saving snapshot e2e-all started.")).toBeVisible();
  await expect(row(page, "e2e-all")).toContainText("web, db and worker");
  await expect(row(page, "e2e-all")).not.toContainText("Incomplete");
  // The list was fetched once after the operation, and is not polled.
  const n = lists.length;
  await page.waitForTimeout(2500);
  expect(lists.length).toBe(n);
  // The log shows the work per machine, including the pause.
  const id = (
    await (
      await request.get(`${API}/operations?environment=shop`, {
        headers: await headers(page),
      })
    ).json()
  ).metadata.find((o: { action: string }) => o.action === "snapshot_save").id;
  await page.goto(`/activity/${id}`);
  await expect.poll(() => app.termText()).toContain("Pausing");
  await expect.poll(() => app.termText()).toContain("Saving snapshot e2e-all");
  // Every line shows once, also the one that revealed the second machine.
  const lines = (await app.termText()).split("\n").filter((l) => l.includes("Pausing"));
  expect(lines.map((l) => l.split("|")[0]!.trim())).toEqual(["web", "db", "worker"]);
  // And the labels line up, although the longest name arrives last.
  const columns = (await app.termText())
    .split("\n")
    .filter((l) => l.includes(" | "))
    .map((l) => l.indexOf(" | "));
  expect(new Set(columns).size).toBe(1);
});

test("replacing a snapshot needs the replace box and keeps one entry", async ({ page, app }) => {
  await app.login("/environments/shop/snapshots");
  await page.getByLabel("Name", { exact: true }).fill("before-migration");
  const save = page.getByRole("button", { name: "Save snapshot" });
  await expect(save).toBeDisabled();
  await page.getByLabel(/Replace it/).check();
  await save.click();
  await expect(row(page, "before-migration")).toContainText("web, db and worker");
  await expect(row(page, "before-migration")).not.toContainText("Incomplete");
  await expect(page.getByRole("row").filter({ hasText: "before-migration" })).toHaveCount(1);
});

test("restoring an incomplete set names who is left alone and sends the machines", async ({ page, app }) => {
  await app.login("/environments/shop/snapshots");
  await page.getByRole("button", { name: "Restore before-migration" }).click();
  const d = page.getByRole("dialog", { name: "Restore before-migration?" });
  await expect(d).toContainText("web and db");
  await expect(d).toContainText("Changes made since then are lost");
  await expect(d).toContainText("Shared folders aren't rolled back");
  await expect(d).toContainText("worker has no snapshot with this name and is left as it is");
  const sent = page.waitForRequest((r) => r.url().endsWith("/snapshots/before-migration/:restore"));
  await d.getByRole("button", { name: "Restore" }).click();
  expect((await sent).postDataJSON()).toEqual({
    machines: ["web", "db"],
    start: true,
  });
  await expect(page.getByText("Restore of before-migration started.")).toBeVisible();
  await expect(d).toBeHidden();
});

test("delete asks first, names the machines, and removes the row", async ({ page, app }) => {
  await app.login("/environments/shop/snapshots");
  await page.getByRole("button", { name: "Delete before-migration" }).click();
  const d = page.getByRole("dialog", { name: "Delete before-migration?" });
  await expect(d).toContainText("from web and db");
  await d.getByRole("button", { name: "Delete snapshot" }).click();
  await expect(row(page, "before-migration")).toBeHidden();
  await expect(row(page, "baseline")).toBeVisible();
});

test("saving is off with a reason while a machine is busy, then comes back", async ({ page, app, request }) => {
  await app.login("/environments/lab/snapshots");
  await expect(page.getByText(/Saving is unavailable: runner is busy with another operation/)).toBeVisible();
  await expect(page.getByLabel("Name", { exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Save snapshot" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Delete seed" })).toBeEnabled();
  await page
    .getByText(/Saving is unavailable/)
    .getByRole("link", { name: "View log" })
    .click();
  await expect(page).toHaveURL(/\/activity\//);
  // End it from outside, as another client would.
  const h = await headers(page);
  const id = page.url().split("/").pop()!;
  await request.delete(`${API}/operations/${id}`, { headers: h });
  await page.goto("/environments/lab/snapshots");
  await expect(page.getByLabel("Name", { exact: true })).toBeEnabled({
    timeout: 20_000,
  });
});

test("saving is off with a reason when no machine exists", async ({ page, app, request }) => {
  await app.login("/environments/blog/snapshots");
  await elsewhere(page, request, "post", "/environments/blog/:destroy", {
    machines: ["site", "store"],
  });
  await expect(page.getByText(/Saving is unavailable: No machine exists yet/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Save snapshot" })).toBeDisabled();
});

test("a failed save leaves nothing behind and the log says which machine failed", async ({ page, app, request }) => {
  await app.login("/environments/lab/snapshots");
  const h = await headers(page);
  const running = (await (await request.get(`${API}/operations`, { headers: h })).json()).metadata.find(
    (o: { status: string }) => o.status === "running",
  );
  await request.delete(`${API}/operations/${running.id}`, { headers: h });
  await expect(page.getByLabel("Name", { exact: true })).toBeEnabled({
    timeout: 20_000,
  });
  await page.getByLabel("Name", { exact: true }).fill("doomed");
  await page.getByRole("button", { name: "Save snapshot" }).click();
  await expect(page.getByText("Saving snapshot doomed started.")).toBeVisible();
  await page.locator(".toast", { hasText: "doomed" }).getByRole("link", { name: "View log" }).click();
  await expect.poll(() => app.termText(), { timeout: 20_000 }).toContain("Removing the new snapshot doomed");
  await expect(page.getByText("Failed").first()).toBeVisible();
  await page.goBack();
  await expect(row(page, "seed")).toBeVisible();
  await expect(row(page, "doomed")).toBeHidden();
});

test("lists refresh on every tab when an operation started elsewhere ends", async ({ page, app, request }) => {
  await app.login("/environments/blog/machines/site/snapshots");
  await expect(page.getByRole("cell", { name: "clean", exact: true })).toBeVisible();
  await elsewhere(page, request, "put", "/environments/blog/snapshots/from-elsewhere", { force: false, pause: true });
  // The machine tab learns about the environment-wide save without a reload.
  await expect(page.getByRole("cell", { name: "from-elsewhere", exact: true })).toBeVisible();
  await page.getByRole("link", { name: "blog" }).first().click();
  await page.getByRole("tab", { name: "Snapshots" }).click();
  await expect(row(page, "from-elsewhere")).toBeVisible();
  await elsewhere(page, request, "delete", "/environments/blog/snapshots/from-elsewhere");
  await expect(row(page, "from-elsewhere")).toBeHidden();
});

test("a machine-level save shows on the environment page", async ({ page, app, request }) => {
  await app.login("/environments/blog/snapshots");
  await expect(row(page, "clean")).toBeVisible();
  await elsewhere(page, request, "put", "/environments/blog/machines/site/snapshots/solo", { force: false });
  await expect(row(page, "solo")).toBeVisible();
});

test("the daemon's refusals match the contract", async ({ page, app, request }) => {
  await app.login("/environments/shop/snapshots");
  const h = await headers(page);
  const put = (name: string, data: object) =>
    request.put(`${API}/environments/shop/snapshots/${name}`, {
      headers: h,
      data,
    });
  const taken = await put("baseline", {});
  expect(taken.status()).toBe(409);
  expect((await taken.json()).error).toContain("web, db, worker");
  expect((await put("fresh", { machines: ["nope"] })).status()).toBe(409);
  expect((await put("fresh", { colour: "red" })).status()).toBe(400);
  expect((await put("bad name", {})).status()).toBe(400);
  const reserved = await put("provision-tmp-x", {});
  expect(reserved.status()).toBe(400);
  expect(JSON.stringify((await reserved.json()).metadata)).toContain("reserved");
  const restore = await request.post(`${API}/environments/shop/snapshots/before-migration/:restore`, {
    headers: h,
    data: {},
  });
  expect(restore.status()).toBe(409);
  expect((await restore.json()).error).toContain("worker");
  const none = await request.post(`${API}/environments/shop/snapshots/before-migration/:restore`, {
    headers: h,
    data: { machines: ["web"] },
  });
  expect(none.status()).toBe(202);
});

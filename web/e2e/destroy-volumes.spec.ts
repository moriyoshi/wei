import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The Destroy dialog says which volumes go with the last machine of the environment (docs/volumes.md): the person's, not a plugin's data,
// and only when no created machine is left.
const api = async (page: Page, path: string, data: unknown) => {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  return page.request.fetch(`/wei/1.0${path}`, {
    method: "POST",
    data,
    headers: { Authorization: `Bearer ${token}` },
  });
};
const scratch = (page: Page, machines: string[], launched_from?: string) =>
  page.request.post("/__mock/new-environment", {
    data: { name: "scratch", machines, state: "poweroff", launched_from },
  });
const addVolume = (page: Page, name: string) =>
  api(page, "/environments/scratch/volumes", { name, size_bytes: 2 ** 30 });
const destroyAll = async (page: Page) => {
  await page.goto("/environments/scratch");
  await page.getByRole("group", { name: "Environment actions" }).getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /^Destroy all/ }).click();
  return page.getByRole("dialog");
};
const destroyOne = async (page: Page, machine: string) => {
  await page.goto(`/environments/scratch/machines/${machine}`);
  await page.getByRole("button", { name: "Destroy..." }).click();
  return page.getByRole("dialog", { name: `Destroy ${machine}?` });
};

test.beforeEach(async ({ app }) => app.reset());

test("destroying the last machine names the volumes that go with it", async ({ page, app }) => {
  await app.login("/");
  await scratch(page, ["web", "db"]);
  await addVolume(page, "data");
  await addVolume(page, "cache");
  const d = await destroyAll(page);
  const note = d.getByTestId("destroy-volumes");
  await expect(note).toContainText("No machine of the environment will be left");
  await expect(note).toContainText("data");
  await expect(note).toContainText("cache");
  await expect(note).toContainText("are deleted too");
  await scan(page, "destroy dialog that deletes volumes");
});

test("a single machine that is the only one left is the last machine too", async ({ page, app }) => {
  await app.login("/");
  await scratch(page, ["web"]);
  await addVolume(page, "data");
  const d = await destroyOne(page, "web");
  await expect(d.getByTestId("destroy-volumes")).toContainText("its volume data is deleted too");
});

test("with another machine staying, nothing is said about volumes", async ({ page, app }) => {
  await app.login("/");
  await scratch(page, ["web", "db"]);
  await addVolume(page, "data");
  const d = await destroyOne(page, "web");
  await expect(d).toBeVisible();
  await expect(d.getByTestId("destroy-volumes")).toHaveCount(0);
});

test("an environment with no volume says nothing, and neither does one with only a plugin's data", async ({
  page,
  app,
}) => {
  await app.login("/");
  await scratch(page, ["web"]);
  let d = await destroyOne(page, "web");
  await expect(d).toBeVisible();
  await expect(d.getByTestId("destroy-volumes")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.request.post("/__mock/plugins/enable", { data: { env: "scratch" } });
  d = await destroyOne(page, "web");
  await expect(d).toBeVisible();
  // The plugin's data is the only volume, and it is not the person's. As proof that the list is in and read: a volume made now
  // (the stream feeds the list) is said, and the plugin's data still is not.
  await expect(d.getByTestId("destroy-volumes")).toHaveCount(0);
  await addVolume(page, "data");
  await expect(d.getByTestId("destroy-volumes")).toContainText("data");
  await expect(d.getByTestId("destroy-volumes")).not.toContainText("wei-plugin");
});

// A launched environment is forgotten with its last machine, unless a plugin is on in it or has data in it: it stays until it is removed.
test("a launched environment with a plugin says it stays, until it is removed", async ({ page, app }) => {
  await app.login("/");
  await scratch(page, ["web"], "debian");
  let d = await destroyOne(page, "web");
  await expect(d).toBeVisible();
  await expect(d.getByTestId("destroy-stays")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.request.post("/__mock/plugins/enable", { data: { env: "scratch" } });
  d = await destroyOne(page, "web");
  await expect(d.getByTestId("destroy-stays")).toContainText("The environment stays");
  await expect(d.getByTestId("destroy-stays")).toContainText("until you remove it");
  await scan(page, "destroy dialog of a launched environment with a plugin");
});

test("an ordinary environment with a plugin says nothing of staying: it always does", async ({ page, app }) => {
  await app.login("/");
  await scratch(page, ["web"]);
  await page.request.post("/__mock/plugins/enable", { data: { env: "scratch" } });
  const d = await destroyOne(page, "web");
  await expect(d).toBeVisible();
  await expect(d.getByTestId("destroy-stays")).toHaveCount(0);
});

import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// "Remove environment..." on the environment page: allowed once every machine is gone, and the person says what becomes of the volumes
// (kept under the environment's name, or deleted); kept volumes are listed on the Overview page, against the mock (web/mock/volumes.mjs).
const api = async (page: Page, method: string, path: string, data?: unknown) => {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  return page.request.fetch(`/wei/1.0${path}`, { method, data, headers: { Authorization: `Bearer ${token}` } });
};
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/volumes/calls")).json()) as {
      calls: { method: string; path: string; query?: any }[];
    }
  ).calls.filter((c) => c.method === "DELETE" && /^\/environments\/[^/]+$/.test(c.path));
const scratch = (page: Page, name = "scratch", machines = ["web", "db"]) =>
  page.request.post("/__mock/new-environment", { data: { name, machines } });
const openMenu = async (page: Page) => {
  await page.getByRole("group", { name: "Environment actions" }).getByRole("button", { name: "More" }).click();
};
const item = (page: Page) => page.getByRole("menuitem", { name: /^Remove environment/ });

test.beforeEach(async ({ app }) => app.reset());

test.describe("Remove environment...", () => {
  test("is off while a machine exists, and says which", async ({ page, app }) => {
    await app.login("/environments/shop");
    await openMenu(page);
    await expect(item(page)).toHaveAttribute("aria-disabled", "true");
    await expect(item(page)).toContainText(/machines? still exists?/);
    await expect(item(page)).toContainText("Destroy");
    await page.keyboard.press("Escape");
    // a click on it does nothing
    await openMenu(page);
    await item(page).click({ force: true });
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect(await calls(page)).toEqual([]);
  });

  test("removes an environment with no machine created and no volume, and the list forgets it", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await scratch(page);
    await page.goto("/environments/scratch");
    await openMenu(page);
    await expect(item(page)).not.toHaveAttribute("aria-disabled", "true");
    await item(page).click();
    const d = page.getByRole("dialog", { name: "Remove the environment scratch?" });
    await expect(d).toContainText("Its egress rules, SSH-agent policy and introspection grants are forgotten with it");
    await expect(d.getByTestId("remove-env-volumes")).toHaveCount(0);
    await d.getByRole("button", { name: "Remove the environment" }).click();
    await expect(d).toBeHidden();
    await expect(page).toHaveURL(/\/$/);
    await expect(page.getByText("Environment scratch removed")).toBeVisible();
    await expect(page.getByRole("link", { name: "scratch" })).toHaveCount(0);
    const c = await calls(page);
    expect(c).toMatchObject([{ path: "/environments/scratch", query: { volumes: "" } }]);
  });

  test("lists the volumes and wants a choice; keeping them leaves them listed and deletable", async ({
    page,
    app,
    allow,
  }) => {
    // (the page asks for the environment's egress rules once more as the environment goes, and is told there is none)
    allow.console.push(/404/);
    await app.login("/");
    await scratch(page);
    await api(page, "POST", "/environments/scratch/volumes", { name: "data", size_bytes: 2 * 2 ** 30 });
    await api(page, "POST", "/environments/scratch/volumes", {
      name: "app",
      kind: "config",
      files: [{ key: "a.yml", content: "a: 1\n" }],
    });
    await api(page, "POST", "/environments/scratch/volumes", { name: "tok", kind: "secret" });
    await page.goto("/environments/scratch");
    await openMenu(page);
    await item(page).click();
    const d = page.getByRole("dialog", { name: "Remove the environment scratch?" });
    const list = d.getByTestId("remove-env-volumes");
    await expect(list).toContainText("data (shared, 2.0 GiB)");
    await expect(list).toContainText("app (config, 1 file)");
    await expect(list).toContainText("tok (secret, 0 files)");
    const go = d.getByRole("button", { name: "Remove the environment" });
    // no choice is made for the person
    await expect(d.getByTestId("remove-env-keep")).not.toBeChecked();
    await expect(d.getByTestId("remove-env-delete")).not.toBeChecked();
    await expect(go).toBeDisabled();
    await d.getByTestId("remove-env-keep").check();
    await expect(go).toBeEnabled();
    await go.click();
    await expect(d).toBeHidden();
    expect(await calls(page)).toMatchObject([{ path: "/environments/scratch", query: { volumes: "keep" } }]);
    // the Overview lists what was kept, under the environment's name
    await expect(page).toHaveURL(/\/$/);
    const kept = page.getByTestId("kept-volumes");
    await expect(kept).toContainText("Kept volumes");
    await expect(kept.getByTestId("kept-scratch-data")).toContainText("shared, 2.0 GiB");
    await expect(kept.getByTestId("kept-scratch-app")).toContainText("config, 1 file");
    await scan(page, "overview with kept volumes");
    // the environment's own page says it is gone, and has the volumes
    await page.goto("/environments/scratch");
    await expect(page.getByText("That environment doesn't exist")).toBeVisible();
    await expect(page.getByTestId("kept-scratch-tok")).toBeVisible();
    // the API lists them, and nothing else is allowed on them
    const l = await api(page, "GET", "/environments/scratch/volumes");
    expect(l.status()).toBe(200);
    expect(((await l.json()).metadata as any[]).every((v) => v.kept === true)).toBe(true);
    expect((await api(page, "POST", "/environments/scratch/volumes", { name: "more" })).status()).toBe(404);
    // delete one
    await page
      .getByTestId("kept-scratch-tok")
      .getByRole("button", { name: /^Delete/ })
      .click();
    const del = page.getByRole("dialog", { name: "Delete the kept volume tok?" });
    await del.getByLabel(/^Type/).fill("tok");
    await del.getByRole("button", { name: "Delete the volume" }).click();
    await expect(page.getByTestId("kept-scratch-tok")).toHaveCount(0);
    await expect(page.getByTestId("kept-scratch-data")).toBeVisible();
  });

  test("deleting them asks for the environment's name first", async ({ page, app }) => {
    await app.login("/");
    await scratch(page);
    await api(page, "POST", "/environments/scratch/volumes", { name: "data" });
    await page.goto("/environments/scratch");
    await openMenu(page);
    await item(page).click();
    const d = page.getByRole("dialog", { name: "Remove the environment scratch?" });
    await d.getByTestId("remove-env-delete").check();
    const go = d.getByRole("button", { name: "Remove and delete the volumes" });
    await expect(go).toBeDisabled();
    await d.getByLabel(/^Type/).fill("scratc");
    await expect(go).toBeDisabled();
    await d.getByLabel(/^Type/).fill("scratch");
    await go.click();
    await expect(d).toBeHidden();
    expect(await calls(page)).toMatchObject([{ query: { volumes: "delete" } }]);
    await expect(page.getByTestId("kept-volumes")).toHaveCount(0);
    expect((await api(page, "GET", "/environments/scratch/volumes")).status()).toBe(404);
  });

  test("the daemon refuses a missing choice naming volumes, and the dialog shows it", async ({ page, app, allow }) => {
    allow.console.push(/400/);
    await app.login("/");
    await scratch(page);
    await api(page, "POST", "/environments/scratch/volumes", { name: "data" });
    const r = await api(page, "DELETE", "/environments/scratch");
    expect(r.status()).toBe(400);
    expect(JSON.stringify(await r.json())).toContain("/volumes");
    const r2 = await api(page, "DELETE", "/environments/scratch?volumes=maybe");
    expect(r2.status()).toBe(400);
    expect((await api(page, "GET", "/environments/scratch")).status()).toBe(200);
  });

  // The data of a plugin is not the person's (the owner, 2026-12-27): the dialog says it goes with the environment and offers no way to keep it.
  const enablePlugin = (page: Page, env: string) => page.request.post("/__mock/plugins/enable", { data: { env } });
  const pluginNote = (d: ReturnType<Page["getByRole"]>) => d.getByTestId("remove-env-plugins");

  test("a plugin's data is said, not asked about: with nothing else there is no question, and it is deleted", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/404/);
    await app.login("/");
    await scratch(page);
    await enablePlugin(page, "scratch");
    expect(
      ((await (await api(page, "GET", "/environments/scratch/volumes")).json()).metadata as any[]).map((v) => v.name),
    ).toEqual(["wei-plugin-certs"]);
    await page.goto("/environments/scratch");
    await openMenu(page);
    await item(page).click();
    const d = page.getByRole("dialog", { name: "Remove the environment scratch?" });
    await expect(pluginNote(d)).toContainText("The data of the plugin certs is deleted with the environment");
    await expect(pluginNote(d)).toContainText("it is not yours to keep");
    await expect(d.getByTestId("remove-env-volumes")).toHaveCount(0);
    await expect(d.getByTestId("remove-env-keep")).toHaveCount(0);
    await scan(page, "remove environment dialog with a plugin's data");
    await d.getByRole("button", { name: "Remove the environment" }).click();
    await expect(d).toBeHidden();
    expect(await calls(page)).toMatchObject([{ path: "/environments/scratch", query: { volumes: "" } }]);
    await expect(page.getByText("Environment scratch removed")).toBeVisible();
    await expect(page.getByTestId("kept-volumes")).toHaveCount(0);
    expect((await api(page, "GET", "/environments/scratch/volumes")).status()).toBe(404);
  });

  test("next to the person's volumes the question is about theirs; keeping them deletes the plugin's data", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/404/);
    await app.login("/");
    await scratch(page);
    await api(page, "POST", "/environments/scratch/volumes", { name: "data", size_bytes: 2 * 2 ** 30 });
    await enablePlugin(page, "scratch");
    await page.goto("/environments/scratch");
    await openMenu(page);
    await item(page).click();
    const d = page.getByRole("dialog", { name: "Remove the environment scratch?" });
    const list = d.getByTestId("remove-env-volumes");
    await expect(list).toContainText("data (shared, 2.0 GiB)");
    await expect(list).not.toContainText("wei-plugin-certs");
    await expect(d.getByText("What becomes of its 1 volume?")).toBeVisible();
    await expect(pluginNote(d)).toContainText("plugin certs");
    await d.getByTestId("remove-env-keep").check();
    await d.getByRole("button", { name: "Remove the environment" }).click();
    await expect(d).toBeHidden();
    expect(await calls(page)).toMatchObject([{ query: { volumes: "keep" } }]);
    const kept = page.getByTestId("kept-volumes");
    await expect(kept.getByTestId("kept-scratch-data")).toBeVisible();
    await expect(kept.getByTestId("kept-scratch-wei-plugin-certs")).toHaveCount(0);
    const l = await api(page, "GET", "/environments/scratch/volumes");
    expect(((await l.json()).metadata as any[]).map((v) => v.name)).toEqual(["data"]);
  });

  test("the daemon refuses a keep that has nothing of the person's to keep, naming volumes and the plugin", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/");
    await scratch(page);
    await enablePlugin(page, "scratch");
    const r = await api(page, "DELETE", "/environments/scratch?volumes=keep");
    expect(r.status()).toBe(400);
    const text = JSON.stringify(await r.json());
    expect(text).toContain("/volumes");
    expect(text).toContain("certs");
    expect((await api(page, "GET", "/environments/scratch")).status()).toBe(200);
    expect((await api(page, "GET", "/environments/scratch/volumes")).status()).toBe(200);
  });

  test("axe finds nothing in both themes, and the dialog fits phones, with long names", async ({ page, app }) => {
    await app.login("/");
    const long = "e".repeat(63);
    await scratch(page, long);
    await api(page, "POST", `/environments/${long}/volumes`, { name: "v".repeat(63) });
    await api(page, "POST", `/environments/${long}/volumes`, { name: "w".repeat(63), kind: "config" });
    await page.goto(`/environments/${long}`);
    await openMenu(page);
    await item(page).click();
    const d = page.getByRole("dialog");
    await expect(d).toBeVisible();
    await d.getByTestId("remove-env-delete").check();
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `remove environment dialog, ${theme}`);
    }
    for (const size of [
      { width: 360, height: 740 },
      { width: 390, height: 844 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
    }
  });
});

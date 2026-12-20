import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The launch dialog turns plugins on in the environment it makes (against the mock: web/mock/plugins.mjs, and its launch route). A collapsed
// Plugins section lists what ships with the daemon; ticking a plugin shows its permissions in words, and the button then says Accept and launch.
const control = (page: Page, name: string, data: Record<string, unknown> = {}) =>
  page.request.post(`/__mock/plugins/${name}`, { data });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/plugins/calls")).json()) as {
      calls: { method: string; path: string; body?: any; launch?: boolean }[];
    }
  ).calls;
const BOX = "Launch a machine from images:debian/13/cloud";

async function openLaunch(page: Page) {
  await page.getByRole("button", { name: "Launch a machine from images:debian/13/cloud" }).click();
  const d = page.getByRole("dialog", { name: BOX });
  await expect(d.getByLabel("Name", { exact: true })).toHaveValue("debian-13-cloud");
  return d;
}

test.beforeEach(async ({ app }) => app.reset());

test.describe("the plugins of a launch", () => {
  test("is collapsed, shows a plugin's permissions when it is ticked, and turns it on before the machine starts", async ({
    page,
    app,
  }) => {
    await app.login("/boxes");
    const d = await openLaunch(page);
    const section = d.getByTestId("launch-plugins");
    await expect(section).toBeVisible();
    await expect(section.getByTestId("launch-plugins-list")).toBeHidden();
    await expect(d.getByRole("button", { name: "Launch", exact: true })).toBeVisible();
    await section.getByText("Plugins", { exact: true }).click();
    const tick = section.getByRole("checkbox", { name: /Certificate manager/ });
    await expect(tick).not.toBeChecked();
    await expect(section.getByTestId("plugin-permission")).toHaveCount(0);
    await tick.check();
    // What it may do, in words, and what launching now means.
    await expect(section.getByTestId("plugin-permission")).toHaveCount(6);
    await expect(section.getByTestId("plugin-permissions")).toContainText("HTTPS inspection uses it");
    await expect(section).toContainText("Reaches nothing on the network");
    await expect(section.getByTestId("launch-plugins-accept-note")).toContainText("accepts the permissions");
    await expect(d.getByRole("button", { name: "Launch", exact: true })).toHaveCount(0);
    await scan(page, "launch dialog with a plugin ticked");
    await d.getByRole("button", { name: "Accept and launch" }).click();
    await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
    await expect(d.getByTestId("launch-plugins-on")).toContainText(
      "Plugins turned on in the environment: Certificate manager",
    );
    // The call was the enable call's, with the hash that was shown, made by the launch.
    const c = (await calls(page)).filter((x) => x.method === "PUT");
    expect(c).toHaveLength(1);
    expect(c[0]!.path).toBe("/environments/debian-13-cloud/plugins/certs");
    expect(c[0]!.launch).toBe(true);
    expect(c[0]!.body.accept).toMatch(/^[0-9a-f]{64}$/);
    // The plugin is on in the new environment: its tab says so.
    await page.goto("/environments/debian-13-cloud/plugins");
    await expect(page.getByTestId("plugin-certs").getByTestId("plugin-state")).toHaveText("Running");
  });

  test("launches a machine with no plugin when none is ticked", async ({ page, app }) => {
    await app.login("/boxes");
    const d = await openLaunch(page);
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
    await expect(d.getByTestId("launch-plugins-on")).toHaveCount(0);
    expect((await calls(page)).filter((x) => x.method === "PUT")).toHaveLength(0);
  });

  test("offers certs for gossip, and does not turn it on by itself", async ({ page, app }) => {
    await control(page, "scenario", { gossip: true });
    await app.login("/boxes");
    const d = await openLaunch(page);
    const section = d.getByTestId("launch-plugins");
    await section.getByText("Plugins", { exact: true }).click();
    await section.getByRole("checkbox", { name: /Gossip/ }).check();
    await expect(section.getByTestId("launch-plugin-requires-certs")).toContainText(
      "Gossip gets its HTTPS certificate",
    );
    await expect(section.getByRole("checkbox", { name: /Certificate manager/ })).not.toBeChecked();
    await scan(page, "launch dialog offering certs");
    await section.getByTestId("launch-plugin-requires-certs-tick").click();
    await expect(section.getByRole("checkbox", { name: /Certificate manager/ })).toBeChecked();
    await expect(section.getByTestId("launch-plugin-certs-manifest")).toBeVisible();
    await d.getByRole("button", { name: "Accept and launch" }).click();
    await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
    const c = (await calls(page)).filter((x) => x.method === "PUT").map((x) => x.path);
    expect(c).toEqual(["/environments/debian-13-cloud/plugins/certs", "/environments/debian-13-cloud/plugins/gossip"]);
  });

  test("shows a refusal at the plugin it names, and no machine is made", async ({ page, app, allow }) => {
    allow.console.push(/400/);
    await app.login("/boxes");
    const d = await openLaunch(page);
    const section = d.getByTestId("launch-plugins");
    await section.getByText("Plugins", { exact: true }).click();
    await section.getByRole("checkbox", { name: /Certificate manager/ }).check();
    // The plugin was updated while the dialog was open: the hash that was shown is not its manifest's any more.
    await control(page, "scenario", { hash: "f".repeat(64) });
    await d.getByRole("button", { name: "Accept and launch" }).click();
    const tick = section.getByRole("checkbox", { name: /Certificate manager/ });
    await expect(tick).toHaveAttribute("aria-invalid", "true");
    await expect(section).toContainText("it changed since it was shown");
    await expect(d.getByRole("button", { name: "Accept and launch" })).toBeEnabled();
    expect((await calls(page)).filter((x) => x.method === "PUT")).toHaveLength(0);
    await page.goto("/");
    await expect(page.getByRole("region", { name: "debian-13-cloud" })).toHaveCount(0);
  });

  test("says why when the page is plain http at another address, and launches nothing", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/403/);
    await app.login("/boxes");
    const d = await openLaunch(page);
    const section = d.getByTestId("launch-plugins");
    await section.getByText("Plugins", { exact: true }).click();
    await section.getByRole("checkbox", { name: /Certificate manager/ }).check();
    await control(page, "scenario", { insecure: true });
    await d.getByRole("button", { name: "Accept and launch" }).click();
    await expect(d.getByRole("alert")).toContainText("plain http");
    await page.goto("/");
    await expect(page.getByRole("region", { name: "debian-13-cloud" })).toHaveCount(0);
  });

  test("has no Plugins section where the daemon has no plugin service", async ({ page, app, allow }) => {
    allow.console.push(/409/);
    await control(page, "scenario", { enabled: false });
    await app.login("/boxes");
    const d = await openLaunch(page);
    await expect(d.getByRole("button", { name: "Launch", exact: true })).toBeVisible();
    await expect(d.getByTestId("launch-plugins")).toHaveCount(0);
  });
});

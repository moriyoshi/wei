import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The Tailnet page and a machine's Tailnet section, against the mock (web/mock/tailnet.mjs). The auth key is write-only: the
// sentinel below is sent once and then looked for in the whole page, every request the mock saw, and its trace.
const SENTINEL = "tskey-auth-kSENTINELx-abcdefghijklmnop";
const scenario = (page: Page, data: Record<string, unknown>) => page.request.post("/__mock/tailnet/scenario", { data });

test.beforeEach(async ({ app }) => app.reset());

test("the sidebar has a Tailnet page; with the feature off it says how to turn it on", async ({ page, app }) => {
  await scenario(page, { configured: false });
  await app.login("/");
  await page.getByRole("link", { name: "Tailnet" }).first().click();
  await expect(page).toHaveURL(/\/tailnet$/);
  await expect(page.getByRole("heading", { name: "Tailnet", level: 1 })).toBeVisible();
  await expect(page.getByTestId("service-state")).toContainText("Off");
  await expect(page.getByText("nothing of Tailscale runs or listens")).toBeVisible();
  await expect(page.getByRole("button", { name: "Turn on" })).toBeEnabled();
});

test("the switch turns the feature on, says what it waits for, and turns it off after a question that says what happens", async ({
  page,
  app,
}) => {
  await scenario(page, { configured: false });
  await app.login("/tailnet");
  await page.getByRole("button", { name: "Turn on" }).click();
  // on, with no key yet: it says so
  await expect(page.getByTestId("service-state")).toContainText("On, waiting for a key");
  await expect(page.getByRole("button", { name: "Set the key" })).toBeVisible();
  await page.getByRole("button", { name: "Set the key" }).click();
  await page.getByLabel("Auth key", { exact: true }).fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByTestId("service-state")).toContainText("Running");
  // off asks first, and says what happens
  await page.getByRole("button", { name: "Turn off" }).click();
  const dlg = page.getByRole("dialog", { name: "Turn Tailscale off?" });
  await expect(dlg).toContainText("go offline");
  await expect(dlg).toContainText("keys are kept");
  await dlg.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByTestId("service-state")).toContainText("Running");
  await page.getByRole("button", { name: "Turn off" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Turn off" }).click();
  await expect(page.getByTestId("service-state")).toContainText("Off");
  const calls = (await (await page.request.get("/__mock/tailnet/calls")).json()).calls as {
    method: string;
    switch?: boolean;
  }[];
  expect(calls.filter((c) => "switch" in c).map((c) => c.switch)).toEqual([true, false]);
});

test("a service that failed to start shows the reason from systemd", async ({ page, app }) => {
  await scenario(page, {
    configured: true,
    connected: false,
    service_error: "Unit wei-tailscale.service not found.",
  });
  await app.login("/tailnet");
  await expect(page.getByTestId("service-state")).toContainText("Failed to start");
  await expect(page.getByTestId("service-detail")).toContainText("not found");
});

test("when the configuration file settles it the switch is disabled and says why", async ({ page, app }) => {
  await scenario(page, { configured: false, locked: "off" });
  await app.login("/tailnet");
  await expect(page.getByRole("button", { name: "Turn on" })).toBeDisabled();
  await expect(page.getByText("tailscale.enabled: false")).toBeVisible();
  await scenario(page, { configured: true, locked: "on" });
  await expect(page.getByRole("button", { name: "Turn off" })).toBeDisabled();
  await expect(page.getByText("tailscale.enabled: true")).toBeVisible();
});

test("a refusal of the switch (plain http) is shown, and the state does not change", async ({ page, app, allow }) => {
  allow.console.push(/status of 403/);
  await scenario(page, { configured: false, switch_error: "insecure" });
  await app.login("/tailnet");
  await page.getByRole("button", { name: "Turn on" }).click();
  await expect(page.getByRole("alert", { name: "Error", exact: true })).toContainText("plain http");
  await expect(page.getByTestId("service-state")).toContainText("Off");
});

test("the host key: set, replaced and removed; it is never shown, kept or sent anywhere else", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/status of 400/); // the refusal of a key of another form is on purpose
  await app.login("/tailnet");
  await expect(page.getByTestId("key-status")).toContainText("None kept");
  await page.getByRole("button", { name: "Set the key" }).click();
  const field = page.getByLabel("Auth key", { exact: true });
  await expect(field).toHaveAttribute("type", "password");
  await expect(field).toHaveAttribute("autocomplete", "off");
  // a key of another form: refused, naming the field, the field is empty again
  await field.fill("not-a-key");
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("alert")).toContainText("auth key");
  await expect(field).toHaveValue("");
  await field.fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByTestId("key-status")).toContainText("Kept");
  expect(await page.content()).not.toContain(SENTINEL);
  expect(
    await page.evaluate(() => JSON.stringify([...Object.entries(localStorage), ...Object.entries(sessionStorage)])),
  ).not.toContain(SENTINEL);
  const calls = (await (await page.request.get("/__mock/tailnet/calls")).json()).calls as {
    method: string;
    keyLength?: number;
  }[];
  expect(calls.filter((c) => c.method === "PUT").map((c) => c.keyLength)).toEqual([9, SENTINEL.length]);
  const trace = ((await (await page.request.get("/__mock/trace")).json()).lines as string[]).join("\n");
  expect(trace).not.toContain(SENTINEL);
  // replace, then remove with a confirmation
  await page.getByRole("button", { name: "Replace the key" }).click();
  await expect(page.getByRole("dialog", { name: "Replace the auth key" })).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  await page.getByRole("button", { name: "Remove the key" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove the key" }).click();
  await expect(page.getByTestId("key-status")).toContainText("None kept");
});

test("a key that the daemon refuses over plain http or too often is explained, and the field is empty", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/status of (403|429)/);
  await app.login("/tailnet");
  await scenario(page, { key_error: "insecure" });
  await page.getByRole("button", { name: "Set the key" }).click();
  await page.getByLabel("Auth key", { exact: true }).fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("alert")).toContainText("plain http");
  await expect(page.getByLabel("Auth key", { exact: true })).toHaveValue("");
  await scenario(page, { key_error: "many" });
  await page.getByLabel("Auth key", { exact: true }).fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("alert")).toContainText("Too many attempts");
  expect(await page.content()).not.toContain(SENTINEL);
});

const key = (page: Page, on = true) => scenario(page, { host_key: on });
const sw = (page: Page) => page.locator("#tailnet").getByRole("switch", { name: /Put this machine on the tailnet/ });

test("a machine's Tailnet pane has the switch of the Logs tab: on joins with the settings, shows the device, and off asks first", async ({
  page,
  app,
}) => {
  await key(page);
  await app.login("/environments/shop/machines/web/settings");
  const sec = page.locator("#tailnet");
  await expect(sw(page)).toHaveAttribute("aria-checked", "false");
  await expect(sec.getByTestId("tailnet-origin")).toHaveText("Not set by anyone");
  // the settings are there before it is on; SSH says plainly what it lets in
  await sec.getByLabel(/Tailscale SSH on port 22/).check();
  await expect(sec.getByRole("note")).toContainText("no password or key is asked");
  await sw(page).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "true");
  await expect(sec.getByTestId("tailnet-state")).toContainText("On the tailnet");
  await expect(sec.getByTestId("tailnet-origin")).toContainText("Set by a person");
  await expect(sec).toContainText("web-shop");
  await expect(sec).toContainText("100.64.0.");
  // The device's full tailnet name, with a button that copies it.
  await expect(sec.getByTestId("machine-tailnet-name")).toHaveText(/^web-shop\.[a-z0-9.-]+$/);
  await expect(sec.getByRole("button", { name: "Copy the machine's tailnet name" })).toBeVisible();
  await expect(sec.getByLabel(/Tailscale SSH on port 22/)).toBeChecked();
  // changing a setting of a member is saved with its own button, and needs no rejoin
  await expect(sec.getByRole("button", { name: "Save settings" })).toBeDisabled();
  await sec.getByLabel(/Only answer/).check();
  await sec.getByRole("button", { name: "Save settings" }).click();
  await expect(sec.getByRole("button", { name: "Save settings" })).toBeDisabled();
  const calls = (await (await page.request.get("/__mock/tailnet/calls")).json()).calls as {
    method: string;
    machine?: string;
    body?: Record<string, boolean>;
  }[];
  expect(
    calls.filter((c) => c.machine === "web" && c.method === "PUT").map((c) => [c.body?.incoming_only, c.body?.ssh]),
  ).toEqual([
    [false, true],
    [true, true],
  ]);
  await page.goto("/tailnet");
  await expect(page.getByTestId("tailnet-name")).toHaveText("tail1234.ts.net");
  await expect(page.getByRole("row", { name: /shop \/ web/ })).toContainText("On the tailnet");
  // the pane's switch turns it off after a question that says what happens to the device and the keys
  await page.goto("/environments/shop/machines/web/settings");
  await sw(page).click();
  const dlg = page.getByRole("dialog", { name: "Take web off the tailnet?" });
  await expect(dlg).toContainText("logged out");
  await expect(dlg).toContainText("keys on the host are deleted");
  await dlg.getByRole("button", { name: "Cancel" }).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "true");
  await sw(page).click();
  await page.getByRole("dialog").getByRole("button", { name: "Take it off" }).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "false");
});

test("a machine whose key was refused says so, without a key in the message", async ({ page, app }) => {
  await key(page);
  await scenario(page, { join: "error" });
  await app.login("/environments/shop/machines/web/settings");
  const sec = page.locator("#tailnet");
  await sw(page).click();
  await expect(sec.getByTestId("tailnet-state")).toContainText("expired");
  expect(await sec.textContent()).not.toMatch(/tskey-/);
});

test("the switch is disabled with the reason and a way out: feature off, locked, no key, machine not made", async ({
  page,
  app,
}) => {
  await scenario(page, { configured: false });
  await app.login("/environments/shop/machines/web/settings");
  const sec = page.locator("#tailnet");
  await expect(sw(page)).toBeDisabled();
  await expect(sec.getByTestId("tailnet-blocked")).toContainText("isn't turned on");
  await expect(sec.getByTestId("tailnet-blocked").getByRole("link", { name: "Tailnet" })).toHaveAttribute(
    "href",
    "/tailnet",
  );
  await scenario(page, { configured: false, locked: "off" });
  await expect(sec.getByTestId("tailnet-blocked")).toContainText("tailscale.enabled: false");
  // on, but no key
  await scenario(page, { configured: true, locked: "" });
  await expect(sec.getByTestId("tailnet-blocked")).toContainText("no auth key");
  await expect(sec.getByTestId("tailnet-blocked").getByRole("link", { name: "its page" })).toBeVisible();
  await expect(sw(page)).toBeDisabled();
  await key(page);
  await expect(sw(page)).toBeEnabled();
  await expect(sec.getByTestId("tailnet-blocked")).toHaveCount(0);
});

test("an environment's own key: set from its page, shown on the Tailnet page, used by its machines; removed with a confirmation", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop");
  const panel = page.locator("#tailnet");
  await expect(panel.getByTestId("env-key-status")).toContainText("None of its own");
  await panel.getByRole("button", { name: "Set a key for this environment" }).click();
  const field = page.getByLabel("Auth key", { exact: true });
  await expect(field).toHaveAttribute("type", "password");
  await page.getByLabel(/key is ephemeral/).check();
  await field.fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(panel.getByTestId("env-key-status")).toContainText("Kept");
  await expect(panel.getByTestId("env-key-status")).toContainText("ephemeral");
  expect(await page.content()).not.toContain(SENTINEL);
  const calls = (await (await page.request.get("/__mock/tailnet/calls")).json()).calls as {
    method: string;
    env?: string;
    keyLength?: number;
    ephemeral?: boolean;
  }[];
  expect(calls.filter((c) => c.method === "PUT")).toEqual([
    { method: "PUT", env: "shop", keyLength: SENTINEL.length, ephemeral: true },
  ]);
  // a machine of the environment joins with that key, and says so
  await page.goto("/environments/shop/machines/web/settings");
  const sec = page.locator("#tailnet");
  await sw(page).click();
  await expect(sec.getByTestId("tailnet-state")).toContainText("On the tailnet");
  await expect(sec.getByTestId("machine-key")).toHaveText("the environment's key");
  await expect(sec.getByTestId("machine-tailnet")).toHaveText("tail1234.ts.net");
  // the Tailnet page lists the environment and the key the machine used
  await page.goto("/tailnet");
  await expect(page.getByRole("row", { name: /shop/ }).first()).toContainText("Kept");
  await expect(page.getByRole("row", { name: /shop \/ web/ })).toContainText("the environment's key");
  // removing it asks first
  await page.getByRole("button", { name: "Remove the key of shop" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove the key" }).click();
  await expect(page.getByTestId("no-env-keys")).toBeVisible();
  expect(await page.content()).not.toContain(SENTINEL);
});

test("an environment's key needs the host program, and an expired key names whose it is", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/status of 503/);
  await scenario(page, { connected: false });
  await app.login("/environments/shop");
  const panel = page.locator("#tailnet");
  await panel.getByRole("button", { name: "Set a key for this environment" }).click();
  await page.getByLabel("Auth key", { exact: true }).fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("alert")).toContainText("host program");
  await expect(page.getByLabel("Auth key", { exact: true })).toHaveValue("");
  expect(await page.content()).not.toContain(SENTINEL);
  await page.getByRole("button", { name: "Cancel" }).click();
  // a join that the network refuses says which key it was
  await scenario(page, { connected: true, join: "error" });
  await page.goto("/environments/shop/machines/web/settings");
  await key(page);
  const sec = page.locator("#tailnet");
  await sw(page).click();
  await expect(sec.getByTestId("tailnet-state")).toContainText("host-wide auth key");
  expect(await sec.textContent()).not.toMatch(/tskey-/);
});

test("a key can be given to an environment from the Tailnet page", async ({ page, app }) => {
  await app.login("/tailnet");
  await page.getByLabel("Environment to give a key").selectOption("shop");
  await page.getByRole("button", { name: "Set a key" }).click();
  await expect(page.getByRole("dialog")).toContainText("The machines of shop join with this key");
  await page.getByLabel("Auth key", { exact: true }).fill(SENTINEL);
  await page.getByRole("button", { name: "Keep the key" }).click();
  await expect(page.getByRole("row", { name: /shop Kept/ })).toBeVisible();
});

test("an environment puts every machine on the tailnet with one set of settings, says which could not be done, and offers machines added later", async ({
  page,
  app,
}) => {
  await key(page);
  await app.login("/environments/lab");
  const panel = page.getByTestId("env-members");
  await expect(panel.getByTestId("env-default")).toContainText("do not join by themselves");
  await panel.getByLabel(/Tailscale SSH on port 22/).check();
  await panel.getByLabel(/Also machines added later/).check();
  await panel.getByRole("button", { name: "Put every machine on the tailnet" }).click();
  const results = panel.getByTestId("env-members-results");
  await expect(results.getByRole("listitem").filter({ hasText: "Joining" }).first()).toBeVisible();
  const failed = results.getByRole("listitem").filter({ hasText: "Not done" });
  await expect(failed).toContainText("build");
  await expect(failed).toContainText("has not been made yet");
  await expect(panel.getByTestId("env-default")).toContainText("Tailscale SSH on port 22");
  const calls = (await (await page.request.get("/__mock/tailnet/calls")).json()).calls as {
    bulk?: boolean;
    body?: { settings: { ssh: boolean }; include_future: boolean };
  }[];
  expect(calls.filter((c) => c.bulk).map((c) => [c.body?.settings.ssh, c.body?.include_future])).toEqual([
    [true, true],
  ]);
  // the Tailnet page lists the default; the machines are members
  await page.goto("/tailnet");
  await expect(page.getByTestId("env-defaults")).toContainText("lab");
  await page.goBack();
  // turning the default off leaves the machines; taking every machine off asks first and ends it too
  await panel.getByRole("button", { name: "Turn this off" }).click();
  await expect(panel.getByTestId("env-default")).toContainText("do not join by themselves");
  await expect(panel.getByTestId("env-members-count")).not.toContainText("0 of");
  await panel.getByRole("button", { name: "Take every machine off" }).click();
  const dlg = page.getByRole("dialog");
  await expect(dlg).toContainText("logged out");
  await dlg.getByRole("button", { name: "Take them all off" }).click();
  await expect(panel.getByTestId("env-members-count")).toContainText("0 of");
});

test("the environment's bulk switch is disabled without a key, and says where to set one", async ({ page, app }) => {
  await app.login("/environments/lab");
  const panel = page.getByTestId("env-members");
  await expect(panel.getByRole("button", { name: "Put every machine on the tailnet" })).toBeDisabled();
  await expect(panel.getByTestId("env-members-blocked")).toContainText("no auth key");
});

test("the machine's Overview reads out whether it is on the tailnet, and its Settings link leads to the section in Settings", async ({
  page,
  app,
}) => {
  await key(page);
  await app.login("/environments/shop/machines/web");
  const row = page.getByTestId("ov-tailnet");
  await expect(row).toContainText("Off");
  // a read-out only: no switch on the Overview
  await expect(page.getByRole("switch")).toHaveCount(0);
  await row.getByRole("link", { name: "Tailnet settings" }).click();
  await expect(page).toHaveURL(/\/machines\/web\/settings#tailnet$/);
  await expect(page.locator("#tailnet")).toBeInViewport();
  await sw(page).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "true");
  await page.getByRole("tab", { name: "Overview" }).click();
  await expect(row).toContainText("On");
  await expect(row).toContainText("On the tailnet");
  // another machine is not on it
  await app.login("/environments/shop/machines/db");
  await expect(page.getByTestId("ov-tailnet")).toContainText("Off");
});

test("the Overview's tailnet row follows the state stream: another window takes the machine off", async ({
  page,
  app,
}) => {
  await key(page);
  await app.login("/environments/shop/machines/web/settings");
  await sw(page).click();
  await expect(sw(page)).toHaveAttribute("aria-checked", "true");
  await page.getByRole("tab", { name: "Overview" }).click();
  const row = page.getByTestId("ov-tailnet");
  await expect(row).toContainText("On the tailnet");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const r = await page.request.delete("/wei/1.0/environments/shop/machines/web/tailnet", {
    headers: { Authorization: `Bearer ${token}` },
  });
  expect(r.ok()).toBe(true);
  await expect(row).not.toContainText("On the tailnet");
  await expect(row).toContainText("Off");
});

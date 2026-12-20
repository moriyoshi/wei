import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The machines' own certificates: what the Certificates section of the environment's Network tab says about grants, what a Vagrantfile asks
// for, the policy, a person's issue and the revoking, and the Certificates card of the machine's Settings tab, against the mock
// (web/mock/certs.mjs). A person answers everything here; a key that the plugin made is shown once and is nowhere else.
const post = (page: Page, path: string, data: Record<string, unknown> = {}) => page.request.post(path, { data });
const enable = (page: Page) => post(page, "/__mock/plugins/enable", { env: "shop" });
const certCalls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/certs/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const section = (page: Page) => page.getByTestId("env-certs");

test.beforeEach(async ({ app }) => app.reset());

test.describe("the machines' own certificates", () => {
  test("a Vagrantfile's request waits for a person, who grants it; the grant is listed and can be revoked", async ({
    page,
    app,
  }) => {
    await enable(page);
    await post(page, "/__mock/certs/propose", {
      env: "shop",
      machine: "web",
      names: ["api"],
    });
    await app.login("/environments/shop/network");
    const card = section(page).getByTestId("certs-proposal");
    await expect(card).toContainText("asks for certificates for its own names and api");
    await expect(card).toContainText("Nothing is granted until you say so");
    await expect(section(page).getByTestId("certs-grant")).toHaveCount(0);
    await scan(page, "certificates, a proposal");
    await card.getByRole("button", { name: "Grant certificates to web" }).click();
    await expect(section(page).getByTestId("certs-proposal")).toHaveCount(0);
    const row = section(page).getByTestId("certs-grant");
    await expect(row).toHaveCount(1);
    await expect(row.getByTestId("certs-grant-names")).toHaveText("web.shop.wei.internal, api.shop.wei.internal");
    await expect(row).toContainText("adopted from the Vagrantfile");
    // revoke: asked first, and Cancel changes nothing
    await row.getByRole("button", { name: "Revoke the grant of web" }).click();
    const d = page.getByRole("dialog", { name: "Take the grant away?" });
    await expect(d).toContainText("every certificate it holds is revoked");
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(section(page).getByTestId("certs-grant")).toHaveCount(1);
    await row.getByRole("button", { name: "Revoke the grant of web" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Revoke the grant" }).click();
    await expect(section(page).getByTestId("certs-grant")).toHaveCount(0);
    expect((await certCalls(page)).map((c) => [c.method, c.path.split("/certs/")[1]])).toEqual([
      ["POST", "grants/web/adopt"],
      ["DELETE", "grants/web"],
    ]);
  });

  test("a request that arrives while the page is open is a card in the tray of requests from machines; Grant answers it there", async ({
    page,
    app,
  }) => {
    await enable(page);
    await app.login("/environments/shop");
    await expect(page.getByTestId("requests-tray")).toHaveCount(0);
    await post(page, "/__mock/certs/propose", { env: "shop", machine: "web", names: ["api"] });
    const tray = page.getByTestId("requests-tray");
    await expect(tray).toBeVisible();
    const card = tray.getByTestId("cert-grant-card");
    await expect(card).toContainText("web");
    await expect(card).toContainText("asks for certificates for its own names and api");
    await expect(card).toContainText("Nothing is granted until you say so");
    await expect(page.getByTestId("requests-announcer")).toContainText(
      "asks for certificates for its own names and api",
    );
    await scan(page, "a certificates request in the tray");
    await card.getByRole("button", { name: "Grant certificates to web" }).click();
    await expect(card).toHaveCount(0);
    await expect(tray).toHaveCount(0);
    expect((await certCalls(page)).map((c) => [c.method, c.path.split("/certs/")[1]])).toContainEqual([
      "POST",
      "grants/web/adopt",
    ]);
    await page.goto("/environments/shop/network");
    await expect(section(page).getByTestId("certs-grant-names")).toHaveText(
      "web.shop.wei.internal, api.shop.wei.internal",
    );
  });

  test("in the tray a request with a problem can only be declined, and declining takes it out of the tray and the shield", async ({
    page,
    app,
  }) => {
    await enable(page);
    await app.login("/environments/shop");
    await post(page, "/__mock/certs/propose", {
      env: "shop",
      machine: "db",
      names: ["www.example.com"],
      problem: "www.example.com is not in the zone shop.wei.internal",
    });
    const tray = page.getByTestId("requests-tray");
    const card = tray.getByTestId("cert-grant-card");
    await expect(card.getByTestId("cert-grant-problem")).toContainText("not in the zone");
    await expect(card.getByRole("button", { name: /Grant certificates/ })).toBeDisabled();
    await expect(page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first()).toBeVisible();
    await card.getByRole("button", { name: "Decline for db" }).click();
    await expect(card).toHaveCount(0);
    expect((await certCalls(page)).map((c) => [c.method, c.path.split("/certs/")[1]])).toContainEqual([
      "POST",
      "grants/db/decline",
    ]);
  });

  test("while the certificate manager is off nothing is asked of it for the tray", async ({ page, app }) => {
    await post(page, "/__mock/certs/propose", { env: "shop", machine: "web", names: [] });
    await app.login("/environments/shop");
    await expect(page.getByTestId("requests-tray")).toHaveCount(0);
    expect(await certCalls(page)).toEqual([]);
  });

  test("declining keeps the request from coming back as a question", async ({ page, app }) => {
    await enable(page);
    await post(page, "/__mock/certs/propose", {
      env: "shop",
      machine: "db",
      names: [],
    });
    await app.login("/environments/shop/network");
    const card = section(page).getByTestId("certs-proposal");
    await card.getByRole("button", { name: "Decline for db" }).click();
    await expect(card).toContainText("Declined");
    await expect(card.getByRole("button", { name: /Decline for db/ })).toHaveCount(0);
    await expect(section(page).getByTestId("certs-grant")).toHaveCount(0);
  });

  test("a grant is made by hand; a wildcard and a name outside the zone are refused naming the field, and so is a name another machine holds", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400|409/);
    await enable(page);
    await app.login("/environments/shop/network");
    await expect(section(page).getByTestId("certs-grants")).toContainText("No machine may hold certificates yet.");
    await section(page).getByTestId("certs-grant-open").click();
    const d = page.getByRole("dialog", {
      name: "Let a machine hold certificates",
    });
    await d.getByRole("button", { name: "Grant" }).click();
    await expect(d).toContainText("Give the machine's name.");
    await d.getByRole("textbox", { name: "Machine" }).fill("web");
    await d.getByLabel("More names (optional)").fill("*.shop.wei.internal");
    await d.getByRole("button", { name: "Grant" }).click();
    await expect(d).toContainText("has a wildcard");
    expect(await certCalls(page)).toHaveLength(0);
    // the daemon's own refusal, with its field
    await d.getByLabel("More names (optional)").fill("api.example.org");
    await d.getByRole("button", { name: "Grant" }).click();
    await expect(d).toContainText("outside the zone shop.wei.internal");
    await scan(page, "grant dialog, refused");
    await d.getByLabel("More names (optional)").fill("api, admin.shop.wei.internal");
    await d.getByRole("button", { name: "Grant" }).click();
    await expect(d).toBeHidden();
    await expect(section(page).getByTestId("certs-grant-names")).toHaveText(
      "web.shop.wei.internal, admin.shop.wei.internal, api.shop.wei.internal",
    );
    // another machine asks for a name that is taken
    await section(page).getByTestId("certs-grant-open").click();
    const e = page.getByRole("dialog", {
      name: "Let a machine hold certificates",
    });
    await e.getByRole("textbox", { name: "Machine" }).fill("db");
    await e.getByLabel("More names (optional)").fill("api");
    await e.getByRole("button", { name: "Grant" }).click();
    await expect(e).toContainText("api.shop.wei.internal is held by web");
    await expect(e).toContainText("Take the name from the other machine first");
  });

  test("the policy: days, 1 to 90, are said at the field", async ({ page, app }) => {
    await enable(page);
    await app.login("/environments/shop/network");
    await expect(section(page).getByTestId("certs-policy")).toContainText("A certificate lasts 7 days");
    await section(page).getByTestId("certs-policy-open").click();
    const d = page.getByRole("dialog", {
      name: "How long a certificate lasts",
    });
    await d.getByLabel("Days").fill("120");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toContainText("1 to 90 days.");
    expect(await certCalls(page)).toHaveLength(0);
    await d.getByLabel("Days").fill("30");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toBeHidden();
    await expect(section(page).getByTestId("certs-policy")).toContainText("A certificate lasts 30 days");
  });

  test("a person's issue without a request shows the key once and keeps it nowhere; the certificate can then be revoked", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400|409/);
    await enable(page);
    await post(page, "/__mock/certs/propose", {
      env: "shop",
      machine: "web",
      names: [],
    });
    await app.login("/environments/shop/network");
    await section(page).getByRole("button", { name: "Grant certificates to web" }).click();
    await section(page).getByTestId("certs-issue-open").click();
    const d = page.getByRole("dialog", {
      name: "Issue a certificate for a machine",
    });
    await d
      .getByLabel("Certificate request (PEM, optional)")
      .fill("-----BEGIN PRIVATE KEY-----\nxx\n-----END PRIVATE KEY-----");
    await d.getByRole("textbox", { name: "Machine" }).fill("web");
    await d.getByRole("button", { name: "Issue" }).click();
    await expect(d).toContainText("Never paste a key");
    await d.getByLabel("Certificate request (PEM, optional)").fill("");
    await d.getByLabel("Names (optional)").fill("elsewhere.shop.wei.internal");
    await d.getByRole("button", { name: "Issue" }).click();
    await expect(d).toContainText("is not a name of web");
    await d.getByLabel("Names (optional)").fill("");
    await d.getByRole("button", { name: "Issue" }).click();
    const r = d.getByTestId("certs-issued-result");
    await expect(r).toContainText("web.shop.wei.internal");
    await expect(d.getByTestId("certs-issued-key-warning")).toContainText("shown once");
    const [dl] = await Promise.all([page.waitForEvent("download"), d.getByTestId("certs-issued-key-save").click()]);
    expect(dl.suggestedFilename()).toBe("web-key.pem");
    expect(await (await import("node:fs/promises")).readFile((await dl.path())!, "utf8")).toContain("PRIVATE KEY");
    await scan(page, "a certificate issued, key shown");
    await d.getByTestId("certs-issued-done").click();
    await expect(d).toBeHidden();
    // the key is nowhere on the page, and the list shows the certificate without it
    await expect(page.locator("body")).not.toContainText("PRIVATE KEY");
    const row = section(page).getByTestId("certs-internal-row");
    await expect(row).toHaveCount(1);
    await expect(row).toContainText("web.shop.wei.internal");
    await expect(row).toContainText("Live");
    // reopening the dialog starts empty
    await section(page).getByTestId("certs-issue-open").click();
    await expect(page.getByRole("dialog").getByTestId("certs-issued-result")).toHaveCount(0);
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    await row.getByRole("button", { name: /Revoke the certificate/ }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Revoke", exact: true }).click();
    await expect(row).toContainText("Revoked");
    await expect(row.getByRole("button", { name: /Revoke the certificate/ })).toHaveCount(0);
    for (const c of await certCalls(page)) expect(JSON.stringify(c)).not.toContain("PRIVATE");
  });

  test("the machine's Settings tab shows whether it may hold certificates, and the ones it holds", async ({
    page,
    app,
  }) => {
    await enable(page);
    await app.login("/environments/shop/machines/web/settings");
    const card = page.getByTestId("machine-certs");
    await expect(card.getByTestId("machine-certs-grant")).toContainText("may not hold certificates yet");
    await expect(card.getByRole("link", { name: /Certificates section/ })).toBeVisible();
    await post(page, "/__mock/certs/propose", {
      env: "shop",
      machine: "web",
      names: ["api"],
    });
    await post(page, "/__mock/certs/internal", { env: "shop", machine: "web" });
    const put = await page.request.put("/wei/1.0/environments/shop/certs/grants/web", {
      data: { names: ["api"] },
      headers: { Authorization: `Bearer ${await token(page)}` },
    });
    expect(put.status(), await put.text()).toBe(200);
    await page.reload();
    await expect(card.getByTestId("machine-certs-grant")).toContainText("web.shop.wei.internal, api.shop.wei.internal");
    await expect(card.getByTestId("machine-certs-list")).toContainText("web.shop.wei.internal");
    await expect(card.getByTestId("machine-certs-list")).toContainText("Live");
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `machine certificates, ${theme}`);
    }
  });

  test("with the plugin off the machine page says so", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await expect(page.getByTestId("machine-certs-off")).toContainText("certs plugin is off");
  });
});

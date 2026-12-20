import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The client certificates of the environment's Certificates section (import, list, remove), and the picker of the rule that looks inside
// HTTPS, against the mocks (web/mock/certs.mjs, egress.mjs). The key is write-only: typed or read from a file into one request, and in no
// answer, no page, no storage and no other request afterwards.
const KEY = "TUFER0VfVVBfU0VDUkVUX0tFWV9NQVRFUklBTA";
const CERT = "-----BEGIN CERTIFICATE-----\nTU9DSw==\n-----END CERTIFICATE-----\n";
const KEYPEM = `-----BEGIN PRIVATE KEY-----\n${KEY}\n-----END PRIVATE KEY-----\n`;
const post = (page: Page, path: string, data: Record<string, unknown> = {}) => page.request.post(path, { data });
const enable = (page: Page) => post(page, "/__mock/plugins/enable", { env: "shop" });
const section = (page: Page) => page.getByTestId("env-certs");
const card = (page: Page) => section(page).getByTestId("certs-clients");
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/certs/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const openImport = async (page: Page) => {
  await section(page).getByRole("button", { name: "Import a certificate..." }).click();
  const d = page.getByRole("dialog", { name: "Import a client certificate" });
  await expect(d).toBeVisible();
  return d;
};
const files = async (d: ReturnType<Page["getByRole"]>, cert = CERT, key = KEYPEM) => {
  await d.getByTestId("certs-client-cert-file").setInputFiles({
    name: "cert.pem",
    mimeType: "text/plain",
    buffer: Buffer.from(cert),
  });
  await d.getByTestId("certs-client-key-file").setInputFiles({
    name: "key.pem",
    mimeType: "text/plain",
    buffer: Buffer.from(key),
  });
};
const watch = (page: Page) => {
  const sent: { method: string; url: string; body: string }[] = [];
  const heard: { url: string; body: string }[] = [];
  page.on("request", (r) => sent.push({ method: r.method(), url: r.url(), body: r.postData() ?? "" }));
  page.on("response", (r) => {
    void r
      .text()
      .then((body) => heard.push({ url: r.url(), body }))
      .catch(() => {});
  });
  return { sent, heard };
};
/** Where a key may be, apart from the request that sets it: the page, its inputs, the browser's storage, the title. */
const everywhere = (page: Page) =>
  page.evaluate(() => {
    const inputs = [...document.querySelectorAll("input, textarea, select")].map((e) => (e as HTMLInputElement).value);
    const attrs = [...document.querySelectorAll("*")].flatMap((e) => [...e.attributes].map((a) => a.value));
    return JSON.stringify({
      html: document.documentElement.outerHTML,
      text: document.body.innerText,
      inputs,
      attrs,
      title: document.title,
      local: { ...localStorage },
      session: { ...sessionStorage },
      cookie: document.cookie,
    });
  });
const importOne = (page: Page, name: string, extra: Record<string, unknown> = {}) =>
  post(page, "/__mock/certs/client", { env: "shop", name, ...extra });

test.beforeEach(async ({ app }) => app.reset());

test.describe("client certificates", () => {
  test("the card is empty to begin with, and says what happens to a server that asks", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    await expect(
      section(page).getByRole("heading", {
        level: 3,
        name: "Client certificates",
      }),
    ).toBeVisible();
    await expect(card(page)).toContainText("No client certificate is imported");
    await scan(page, "client certificates, empty");
  });

  test("imports a certificate and its key from files; the key is sent once and is nowhere after", async ({
    page,
    app,
  }) => {
    await enable(page);
    await app.login("/environments/shop/network");
    const w = watch(page);
    const d = await openImport(page);
    await d.getByLabel("Name").fill("corp-api");
    await files(d);
    // the key's box shows dots, not text
    await expect(d.getByLabel(/Private key/)).toHaveCSS("-webkit-text-security", "disc");
    await scan(page, "import a client certificate dialog");
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toBeHidden();
    const row = card(page).getByTestId("certs-client");
    await expect(row).toHaveCount(1);
    await expect(row).toContainText("corp-api");
    await expect(row).toContainText("CN=corp-api,O=Corp");
    await expect(row).toContainText("ecdsa P-256");
    await expect(row.getByTestId("certs-client-rules")).toContainText("No rule");
    await expect(row).toContainText("Not since the daemon started");
    await expect(card(page)).toContainText("never shown");
    // the daemon holds the key; nothing else does
    expect(
      (
        (await (await page.request.get("/__mock/certs/clientkeys")).json()) as {
          keys: string[];
        }
      ).keys,
    ).toHaveLength(1);
    await page.waitForTimeout(400);
    expect(await everywhere(page), "the page, its inputs, storage or title").not.toContain(KEY);
    expect(
      w.sent
        .filter((r) => r.body.includes(KEY) || r.url.includes(KEY))
        .map((r) => `${r.method} ${new URL(r.url).pathname}`),
      "requests that carry it",
    ).toEqual(["POST /wei/1.0/environments/shop/certs/client"]);
    expect(
      w.heard.filter((r) => r.body.includes(KEY)).map((r) => r.url),
      "answers that have it",
    ).toEqual([]);
    expect(JSON.stringify(await calls(page))).not.toContain(KEY);
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `client certificates, one, ${theme}`);
    }
  });

  test("what is plainly wrong is said at the field before any request; what the daemon refuses is said at its field, and the key is cleared", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await enable(page);
    await app.login("/environments/shop/network");
    const d = await openImport(page);
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("A name has letters");
    await d.getByLabel("Name").fill("../x");
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("A name has letters");
    await d.getByLabel("Name").fill("corp");
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("Choose or paste the certificate");
    await d.getByLabel("Certificate (PEM)").fill(KEYPEM);
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("That is a private key");
    await d.getByLabel("Certificate (PEM)").fill(CERT);
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("Choose or paste the private key");
    await d
      .getByLabel(/Private key/)
      .fill("-----BEGIN ENCRYPTED PRIVATE KEY-----\nxx\n-----END ENCRYPTED PRIVATE KEY-----");
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("encrypted with a passphrase");
    await d.getByLabel(/Private key/).fill(CERT);
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d).toContainText("That is a certificate");
    expect(await calls(page)).toHaveLength(0);
    // the daemon says the key does not match the certificate: at the key's box; the key is gone from the form
    await d.getByLabel(/Private key/).fill(`-----BEGIN PRIVATE KEY-----\nMISMATCH${KEY}\n-----END PRIVATE KEY-----`);
    await d.getByRole("button", { name: "Import" }).click();
    await expect(d.getByRole("button", { name: "Import" })).toBeEnabled();
    await expect(d).toContainText("does not match the certificate");
    await expect(d.getByLabel(/Private key/)).toHaveValue("");
    expect(await everywhere(page)).not.toContain(KEY);
    await scan(page, "import refused by the daemon");
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(card(page).getByTestId("certs-client")).toHaveCount(0);
  });

  test("one that ends within 14 days is a warning, and one that has ended says so", async ({ page, app }) => {
    await enable(page);
    await importOne(page, "fresh", { days: 300 });
    await importOne(page, "soon", { days: 5 });
    await importOne(page, "gone", { days: -2 });
    await app.login("/environments/shop/network");
    const warn = section(page).getByTestId("certs-client-soon");
    await expect(warn).toContainText("soon");
    await expect(warn).toContainText("ends within 14 days");
    await expect(warn).toContainText("gone");
    await expect(warn).toContainText("has ended");
    await expect(warn).not.toContainText("fresh");
    await expect(card(page).locator('[data-name="soon"]')).toContainText("Ends soon");
    await expect(card(page).locator('[data-name="gone"]')).toContainText("Ended");
    await expect(card(page).locator('[data-name="fresh"]')).not.toContainText("Ends soon");
    await scan(page, "client certificates ending soon");
  });

  test("a certificate that a rule names is removed only after asking, naming the rule, and the rule stays", async ({
    page,
    app,
  }) => {
    await enable(page);
    await importOne(page, "corp");
    await post(page, "/__mock/egress/rule", {
      env: "shop",
      rule: {
        host: "mtls.example.com",
        ports: [443],
        inspect: true,
        client_cert: "corp",
      },
    });
    await app.login("/environments/shop/network");
    const row = card(page).locator('[data-name="corp"]');
    await expect(row.getByTestId("certs-client-rules")).toContainText("mtls.example.com");
    await row.getByRole("button", { name: "Remove the client certificate corp" }).click();
    const c = page.getByRole("dialog", {
      name: "Remove this client certificate?",
    });
    await expect(c).toContainText("mtls.example.com");
    await expect(c).toContainText("refused until a certificate of that name is imported again");
    await c.getByRole("button", { name: "Cancel" }).click();
    await expect(row).toHaveCount(1);
    await row.getByRole("button", { name: "Remove the client certificate corp" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Remove" }).click();
    await expect(card(page).getByTestId("certs-client")).toHaveCount(0);
    const del = (await calls(page)).filter((x) => x.method === "DELETE");
    expect(del.map((x) => x.path)).toEqual(["/environments/shop/certs/client/corp"]);
    // the rule keeps the name and says it is not imported
    const rule = page.getByTestId("net-rule").filter({ hasText: "mtls.example.com" });
    await expect(rule.getByTestId("net-rule-client-cert")).toContainText("corp");
    await expect(rule.getByTestId("net-rule-client-cert")).toContainText("Not imported");
    await scan(page, "a rule that names a certificate that is not imported");
  });

  test("the certificate is downloaded without a key", async ({ page, app }) => {
    await enable(page);
    await importOne(page, "corp", { certificate: CERT });
    await app.login("/environments/shop/network");
    const [dl] = await Promise.all([
      page.waitForEvent("download"),
      card(page)
        .getByRole("button", { name: /Download.*corp/ })
        .click(),
    ]);
    expect(dl.suggestedFilename()).toBe("corp.pem");
    const text = await (await import("node:fs/promises")).readFile((await dl.path())!, "utf8");
    expect(text).toContain("BEGIN CERTIFICATE");
    expect(text).not.toContain("PRIVATE");
  });
});

test.describe("the picker of a rule that looks inside HTTPS", () => {
  const openAdd = async (page: Page) => {
    await page.getByTestId("env-network").getByRole("button", { name: "Add a rule..." }).click();
    const d = page.getByRole("dialog", { name: "Add a rule" });
    await expect(d).toBeVisible();
    const o = d.locator("details.disclosure");
    if ((await o.getAttribute("open")) === null) await o.locator("summary").click();
    return d;
  };

  test("is there only while the rule looks inside HTTPS; the certificate is named in the rule, and the rule says so", async ({
    page,
    app,
  }) => {
    await enable(page);
    await importOne(page, "corp");
    await importOne(page, "other");
    await app.login("/environments/shop/network");
    const d = await openAdd(page);
    await d.getByLabel("Destination").fill("mtls.example.com:443");
    await expect(d.getByLabel("Client certificate")).toHaveCount(0);
    await d.getByLabel("Look inside HTTPS").check();
    const pick = d.getByLabel("Client certificate");
    await expect(pick).toBeVisible();
    await expect(pick.locator("option")).toHaveText(["None", "corp", "other"]);
    await expect(d).toContainText("only when the server asks");
    await scan(page, "rule form with the client certificate picker");
    await pick.selectOption("corp");
    await d.getByRole("button", { name: "Add rule" }).click();
    await expect(d).toBeHidden();
    const rule = page.getByTestId("net-rule").filter({ hasText: "mtls.example.com" });
    await expect(rule.getByTestId("net-rule-client-cert")).toContainText("corp");
    await expect(rule.getByTestId("net-rule-client-cert")).not.toContainText("Not imported");
    // the certificate's row names the rule
    await expect(card(page).locator('[data-name="corp"]').getByTestId("certs-client-rules")).toContainText(
      "mtls.example.com",
    );
    // editing keeps it; turning inspection off drops it
    await rule.getByRole("button", { name: /Edit/ }).click();
    const e = page.getByRole("dialog", { name: "Edit the rule" });
    await expect(e.getByLabel("Client certificate")).toHaveValue("corp");
    await e.getByLabel("Look inside HTTPS").uncheck();
    await expect(e.getByLabel("Client certificate")).toHaveCount(0);
  });

  test("with none imported it says where to import one; a name that is not imported is refused at the field", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await enable(page);
    await app.login("/environments/shop/network");
    const d = await openAdd(page);
    await d.getByLabel("Destination").fill("mtls.example.com:443");
    await d.getByLabel("Look inside HTTPS").check();
    await expect(d).toContainText("None is imported yet");
    // another administrator removed it between the page's list and the request
    await importOne(page, "corp");
    await page.reload();
    const e = await openAdd(page);
    await e.getByLabel("Destination").fill("mtls.example.com:443");
    await e.getByLabel("Look inside HTTPS").check();
    await expect(e.getByLabel("Client certificate").locator("option")).toHaveText(["None", "corp"]);
    await e.getByLabel("Client certificate").selectOption("corp");
    await post(page, "/__mock/certs/client-remove", {
      env: "shop",
      name: "corp",
    });
    await expect(e.getByLabel("Client certificate")).toHaveValue("corp");
    await e.getByRole("button", { name: "Add rule" }).click();
    await expect(e).toContainText("import it first");
    await expect(e.getByLabel("Client certificate")).toHaveAttribute("aria-invalid", "true");
  });

  test("a rule of a Vagrantfile that names a certificate that is not imported is kept and marked, until the certificate is imported", async ({
    page,
    app,
  }) => {
    await enable(page);
    await post(page, "/__mock/egress/rule", {
      env: "shop",
      source: "spec",
      rule: {
        host: "later.example.com",
        ports: [443],
        inspect: true,
        client_cert: "later",
      },
    });
    await app.login("/environments/shop/network");
    const rule = page.getByTestId("net-rule").filter({ hasText: "later.example.com" });
    await expect(rule.getByTestId("net-rule-client-cert")).toContainText("later");
    await expect(rule.getByTestId("net-rule-client-cert")).toContainText("Not imported");
    await importOne(page, "later");
    await expect(rule.getByTestId("net-rule-client-cert")).not.toContainText("Not imported");
  });
});

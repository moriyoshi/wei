import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { readFileSync, truncateSync, writeFileSync } from "node:fs";
import { test, expect, type Page } from "@playwright/test";

// The pictures of docs/images/web-ui, made against the mock (web/mock) with its fictional data. Run by `make docs-screenshots`;
// the files land in SHOTS_DIR (default .docs-shots) and the make target optimises them into docs/images/web-ui.
const DIR = process.env.SHOTS_DIR ?? ".docs-shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
test.beforeEach(async ({ request }) => {
  await request.post("/__mock/reset", {
    data: { scenario: "docs", test: "docs-screenshots" },
  });
});

async function login(page: Page, path = "/") {
  await page.goto(`${path}#login=dev`);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
}
const h1 = (page: Page, name: string | RegExp) => page.getByRole("heading", { level: 1, name }).waitFor();
/** Something for Activity and the Operations tab to show: provision the web machine and save a snapshot, as a person would. */
async function history(page: Page) {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  const wait = async (r: import("@playwright/test").APIResponse) => {
    const id = (await r.json()).metadata.id as string;
    for (let i = 0; i < 100; i++) {
      const op = (await (await page.request.get(`/wei/1.0/operations/${id}`, { headers })).json()).metadata;
      if (op.status !== "running") return;
      await page.waitForTimeout(200);
    }
    throw new Error("an operation did not end");
  };
  await wait(
    await page.request.post("/wei/1.0/environments/shop/:provision", {
      headers,
      data: { machines: ["web"] },
    }),
  );
  await wait(
    await page.request.put("/wei/1.0/environments/shop/snapshots/nightly", {
      headers,
      data: { force: true },
    }),
  );
}
/** A section of the page by itself. */
async function section(page: Page, selector: string, name: string) {
  const el = page.locator(selector);
  await el.scrollIntoViewIfNeeded();
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(500);
  await el.screenshot({
    path: join(DIR, `${name}.png`),
    animations: "disabled",
    caret: "hide",
  });
}
/** Fonts, charts and the last paint: a picture is taken once the page has been still for a moment. */
async function shot(
  page: Page,
  name: string,
  opts: {
    fullPage?: boolean;
    clip?: { x: number; y: number; width: number; height: number };
  } = {},
) {
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  await page.screenshot({
    path: join(DIR, `${name}.png`),
    animations: "disabled",
    caret: "hide",
    ...opts,
  });
}

// What a guest draws, for the Screen pictures: two small pages of HTML (e2e-docs/pictures) rendered at twice the size, so that
// the scripted guest can scale them to whatever the page asks for. Neutral, made here, no logos.
test("the guest's pictures", async ({ browser }) => {
  const ctx = await browser.newContext({
    viewport: { width: 1000, height: 590 },
    deviceScaleFactor: 2,
  });
  const page = await ctx.newPage();
  mkdirSync(join(DIR, "pictures"), { recursive: true });
  for (const name of ["desktop", "console"]) {
    await page.setContent(readFileSync(join("e2e-docs", "pictures", `${name}.html`), "utf8"));
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: join(DIR, "pictures", `${name}.png`) });
  }
  await ctx.close();
});

const AGENT = (name: string) => ({
  picture: join(DIR, "pictures", `${name}.png`),
});
const ctl = (page: Page, path: string, data: object) => page.request.post(`/__mock/screen/${path}`, { data });

test("sign-in", async ({ page }) => {
  await page.goto("/");
  await h1(page, "Sign in to continue");
  await shot(page, "sign-in", {
    clip: { x: 340, y: 180, width: 600, height: 440 },
  });
});

test("the overview and an environment", async ({ page }) => {
  await login(page);
  await h1(page, "Overview");
  await page.getByRole("link", { name: "runner", exact: true }).waitFor();
  await page.getByTestId("usage-spark").first().and(page.locator("[data-ready]")).waitFor();
  // the Host section is first: the picture of the Overview starts at the environments, the Host has its own picture below
  await page
    .getByRole("heading", { level: 2, name: "Environments" })
    .evaluate((h) => h.scrollIntoView({ block: "start" }));
  await shot(page, "overview");
  await page.getByRole("heading", { level: 2, name: /^Host/ }).scrollIntoViewIfNeeded();
  await page.getByRole("heading", { name: "Guest agents" }).waitFor();
  await section(page, "#host", "overview-host");
  await page.evaluate(() => scrollTo(0, 0));
  await history(page);
  await page.goto("/environments/shop/snapshots");
  await h1(page, "shop");
  await page.getByRole("button", { name: "Restore baseline" }).waitFor();
  await shot(page, "environment");
});

test("a machine", async ({ page }) => {
  await login(page, "/environments/shop/machines/web");
  await history(page);
  await page.reload();
  await page.getByText("Provisioners").first().waitFor();
  await page.getByTestId("usage-readout").first().waitFor();
  await page.setViewportSize({ width: 1280, height: 740 });
  await shot(page, "machine-overview");
  await page.setViewportSize({ width: 1280, height: 1900 });
  await page.waitForTimeout(300);
  await section(page, "#usage", "machine-usage");
  await page.goto("/environments/shop/machines/web/operations");
  await page
    .getByRole("link", { name: /^Log of / })
    .first()
    .waitFor();
  await page.setViewportSize({ width: 1280, height: 800 });
  await section(page, 'section[aria-labelledby="ops-h"]', "machine-operations");
});

test("the tailnet pane of a machine", async ({ page }) => {
  await page.request.post("/__mock/tailnet/scenario", {
    data: { host_key: true },
  });
  await login(page, "/environments/shop/machines/web/settings");
  const sw = page.locator("#tailnet").getByRole("switch", { name: /Put this machine on the tailnet/ });
  await page
    .locator("#tailnet")
    .getByLabel(/Tailscale SSH on port 22/)
    .check();
  await sw.click();
  await expect(page.getByTestId("tailnet-state").first()).toContainText("On the tailnet");
  await page.setViewportSize({ width: 1280, height: 900 });
  await section(page, "#tailnet", "machine-tailnet");
});

test("network access: the tray, and the Network tab of an environment (the tailnet and the network access)", async ({
  page,
}) => {
  await page.request.post("/__mock/tailnet/scenario", {
    data: { host_key: true },
  });
  await page.setViewportSize({ width: 1280, height: 900 });
  await login(page, "/environments/shop/network");
  await h1(page, "shop");
  // the Tailnet section: every machine put on the tailnet, with the box for machines added later
  const panel = page.getByTestId("env-members");
  await panel.getByLabel(/Also machines added later/).check();
  await panel.getByRole("button", { name: "Put every machine on the tailnet" }).click();
  await panel.getByTestId("env-members-results").waitFor();
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  // A rule that looks inside HTTPS needs the certificate manager (the certs plugin) to be on in the environment.
  await page.request.post("/__mock/plugins/enable", { data: { env: "shop" } });
  // A rule that looks inside HTTPS and adds a header (the value is typed once and never shown), so that the table and the CA have something to show.
  await page.request.post("/wei/1.0/environments/shop/egress/rules", {
    headers,
    data: {
      host: "registry.example.com",
      ports: [443],
      inspect: true,
      methods: ["GET", "HEAD"],
      path_prefixes: ["/v2/"],
      credentials: [{ header: "Authorization", value: "Bearer docs-picture-only" }],
    },
  });
  await page.request.post("/__mock/egress/raise", {
    data: {
      machines: ["web", "db"],
      destination: "registry.npmjs.org",
      port: 443,
      attempts: 3,
      first_ago: 12,
    },
  });
  await page.request.post("/__mock/egress/raise", {
    data: {
      machines: ["web"],
      destination: "pool.ntp.org",
      port: 123,
      proto: "udp",
      program: { name: "chronyd", pid: 311, user: "root" },
    },
  });
  await page.getByTestId("egress-card").first().waitFor();
  await page.getByTestId("net-ca").waitFor();
  await section(page, '[data-testid="egress-tray"]', "egress-tray");
  await page.getByRole("button", { name: "Collapse" }).click();
  // The toast of "Put every machine on the tailnet" (bottom right) would lie over the last row of the picture: it is dismissed.
  const dismiss = page.getByRole("button", { name: "Dismiss" });
  while ((await dismiss.count()) > 0) await dismiss.first().click();
  await expect(page.locator(".toast")).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 2000 });
  await section(page, ".env-tabs", "environment-network");
});

test("the volumes of an environment", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1400 });
  await login(page, "/environments/shop/volumes");
  await h1(page, "shop");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  await page.request.post("/wei/1.0/environments/shop/volumes", {
    headers,
    data: {
      name: "cache",
      members: [{ machine: "web" }, { machine: "db", path: "/srv/cache", access: "ro", mount: "on_demand" }],
    },
  });
  await page.request.post("/wei/1.0/environments/shop/volumes", {
    headers,
    data: {
      name: "app",
      kind: "config",
      members: [{ machine: "web", path: "/srv/app" }],
      files: [
        { key: "app.yml", content: "listen: 8080\n" },
        { key: "limits.conf", content: "max_open_files = 1024\n" },
      ],
    },
  });
  // Snapshots made some time ago, and one of the config volume's.
  for (const [volume, name, ago] of [
    ["cache", "before-upgrade", 86400 * 3],
    ["cache", "clean", 3600 * 5],
    ["app", "info-level", 1800],
  ] as const) {
    await page.request.post("/__mock/volumes/snapshot", {
      data: { env: "shop", volume, name, ago_seconds: ago },
    });
  }
  await page.reload();
  await h1(page, "shop");
  await page.getByTestId("volume-app").getByTestId("vol-files").waitFor();
  await page.getByTestId("volume-cache").getByTestId("vol-snaps").waitFor();
  await section(page, '[data-testid="env-volumes"]', "environment-volumes");
  await section(page, '[data-testid="volume-cache"]', "volume-snapshots");
});

test("the volumes: the cap, a request from a machine, the Remove environment dialog and kept volumes", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 1200 });
  await login(page, "/environments/shop/volumes");
  await h1(page, "shop");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  const post = (path: string, data: unknown) => page.request.post(`/wei/1.0${path}`, { headers, data });
  await post("/environments/shop/volumes", {
    name: "cache",
    size_bytes: 1.5 * 2 ** 30,
    members: [{ machine: "web" }],
  });
  await post("/environments/shop/volumes", {
    name: "app",
    kind: "config",
    files: [{ key: "app.yml", content: "listen: 8080\n" }],
  });
  await page.request.post("/__mock/volumes/scenario", {
    data: { ask_nonmembers: true, max_total_bytes: 4 * 2 ** 30 },
  });
  // A snapshot of the shared volume counts at its size, and the meter marks that part.
  await page.request.post("/__mock/volumes/snapshot", {
    data: { env: "shop", volume: "cache", name: "clean", ago_seconds: 3600 * 5 },
  });
  await page.reload();
  await h1(page, "shop");
  await section(page, '[data-testid="vol-cap"]', "volumes-cap");

  // An environment that is not created, with volumes: the dialog that asks what becomes of them; then the kept ones on the Overview.
  await page.request.post("/__mock/new-environment", {
    data: { name: "scratch", machines: ["web", "db"] },
  });
  await post("/environments/scratch/volumes", {
    name: "data",
    size_bytes: 2 * 2 ** 30,
  });
  await post("/environments/scratch/volumes", {
    name: "app",
    kind: "config",
    files: [{ key: "a.yml", content: "a: 1\n" }],
  });
  await post("/environments/scratch/volumes", { name: "tok", kind: "secret" });
  await page.goto("/environments/scratch");
  await h1(page, "scratch");
  await page.getByRole("group", { name: "Environment actions" }).getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /^Remove environment/ }).click();
  const dialog = page.getByRole("dialog", {
    name: "Remove the environment scratch?",
  });
  await dialog.getByTestId("remove-env-keep").check();
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(300);
  await dialog.screenshot({
    path: join(DIR, "environment-remove.png"),
    animations: "disabled",
    caret: "hide",
  });
  await dialog.getByRole("button", { name: "Remove the environment" }).click();
  await expect(dialog).toBeHidden();
  await page.getByTestId("kept-volumes").waitFor();
  const dismiss = page.getByRole("button", { name: "Dismiss" });
  while ((await dismiss.count()) > 0) await dismiss.first().click();
  await section(page, '[data-testid="kept-volumes"]', "volumes-kept");

  // A program in db asks for the volume it is not a member of.
  await page.request.post("/__mock/volumes/ask", {
    data: {
      env: "shop",
      machine: "db",
      volume: "cache",
      path: "/srv/cache",
      program: { name: "pg_dump", pid: 4242, user: "postgres" },
    },
  });
  await page.getByTestId("volume-ask-card").first().waitFor();
  await page.waitForTimeout(300);
  await section(page, '[data-testid="requests-tray"]', "volume-request");
});

test("requests from machines", async ({ page }) => {
  await login(page, "/");
  await page.request.post("/__mock/ssh-agent/raise", {
    data: {
      machine: "web",
      user: "git",
      host_names: ["github.com"],
      attempts: 2,
      first_ago: 9,
    },
  });
  await page.request.post("/__mock/introspection/propose", {
    data: {
      env: "shop",
      machine: "db",
      requests: [
        { tool: "observe", scope: "self" },
        { tool: "screen_screenshot", scope: "environment" },
      ],
    },
  });
  await page.getByTestId("ssh-card").first().waitFor();
  await page.getByTestId("proposal-card").first().waitFor();
  await page.setViewportSize({ width: 1280, height: 1200 });
  await page.waitForTimeout(300);
  await section(page, '[data-testid="requests-tray"]', "requests-tray");
});

test("a machine's SSH agent and introspection", async ({ page }) => {
  await login(page, "/environments/shop/machines/db/settings");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  await page.request.post("/__mock/ssh-agent/raise", {
    data: { machine: "db", host_names: ["github.com"] },
  });
  await page
    .getByTestId("ssh-card")
    .first()
    .getByRole("button", { name: /^Allow for/ })
    .click();
  await page.request.post("/__mock/introspection/propose", {
    data: {
      env: "shop",
      machine: "db",
      requests: [
        { tool: "observe", scope: "self" },
        { tool: "usage_get", scope: "machines", machines: ["web"] },
      ],
    },
  });
  await page.request.post("/wei/1.0/environments/shop/machines/db/introspection/proposals", {
    headers,
    data: {
      decision: "adopt",
      id: (await (await page.request.get("/wei/1.0/environments/shop/machines/db/introspection", { headers })).json())
        .metadata.proposals[0].id,
    },
  });
  await page.getByTestId("introspection-proposal").first().waitFor();
  await page.setViewportSize({ width: 1280, height: 1900 });
  await page.waitForTimeout(300);
  await section(page, "#ssh-agent", "machine-ssh-agent");
  await section(page, "#introspection", "machine-introspection");
});

test("the terminal", async ({ page }) => {
  await login(page, "/environments/shop/machines/web/terminal");
  await page.getByText("Connected").waitFor();
  await page.getByText("Welcome to web").waitFor();
  await shot(page, "machine-terminal");
});

test("snapshots", async ({ page }) => {
  await login(page, "/environments/blog/machines/site/snapshots");
  await page.getByRole("button", { name: "Restore clean" }).waitFor();
  await shot(page, "machine-snapshots");
});

test("boxes", async ({ page }) => {
  await login(page, "/boxes");
  await page.getByText("team/static-site").waitFor();
  await shot(page, "boxes");
});

// The Catalog section of the Boxes page (docs/catalog.md): the entries, what each needs, which are built here, and what was left out.
test("the catalog of ready-made boxes", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1400 });
  await login(page, "/boxes");
  await page.getByTestId("catalog-wei/postgres").waitFor();
  await page.getByTestId("catalog-problems").waitFor();
  await section(page, '[data-testid="catalog"]', "boxes-catalog");
});

// The Parameters group of the launch dialog (docs/catalog.md, docs/web-ui.md): a box that asks for a licence key, a team and some certificates.
// The box is built first, through the API, as a person would with the catalog's Build button.
test("the launch dialog's Parameters group", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await login(page, "/boxes");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const headers = { Authorization: `Bearer ${token}` };
  const built = await page.request.post("/wei/1.0/boxes/:create", {
    headers,
    data: {
      catalog: { name: "catalog/licensed", version: "3", type: "container" },
    },
  });
  const id = (await built.json()).metadata.id as string;
  for (let i = 0; i < 100; i++) {
    const op = (await (await page.request.get(`/wei/1.0/operations/${id}`, { headers })).json()).metadata;
    if (op.status !== "running") break;
    await page.waitForTimeout(200);
  }
  await page.reload();
  await page.getByTestId("catalog-catalog/licensed").getByRole("button", { name: "Launch catalog/licensed" }).click();
  const d = page.getByRole("dialog", {
    name: "Launch a machine from catalog/licensed",
  });
  await d.getByLabel(/Licence key/).fill("QJZX-MRTV-KWHB-DNPC");
  await d.getByLabel(/CA certificates/).fill("-----BEGIN CERTIFICATE-----\nMIIB...\n-----END CERTIFICATE-----");
  await page.keyboard.press("Tab");
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  await d.screenshot({
    path: join(DIR, "launch-parameters.png"),
    animations: "disabled",
    caret: "hide",
  });
});

// The application inside a machine (docs/web-ui.md): a valkey-like box whose "databases" setting was changed and waits for a restart (the
// banner under the machine's header, its confirmation) and the Parameters card with what a change of each parameter needs.
// The Plugins group of the launch dialog (docs/plugins.md, docs/web-ui.md): the certificate manager ticked, with what it may do in words and
// the button that says what launching means.
test("the launch dialog's Plugins group", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 2000 });
  await login(page, "/boxes");
  await page.getByRole("button", { name: "Launch a machine from images:debian/13/cloud" }).click();
  const d = page.getByRole("dialog", {
    name: "Launch a machine from images:debian/13/cloud",
  });
  await d.getByText("Plugins", { exact: true }).click();
  await d.getByRole("checkbox", { name: /Certificate manager/ }).check();
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  await d.screenshot({
    path: join(DIR, "launch-plugins.png"),
    animations: "disabled",
    caret: "hide",
  });
});

test("the restart banner, its confirmation and the Parameters card", async ({ page, request }) => {
  await request.post("/__mock/new-machine", {
    data: { env: "blog", name: "cache", preset: "cache" },
  });
  await request.post("/__mock/lifecycle", {
    data: {
      env: "blog",
      machine: "cache",
      lifecycle: { pending: ["databases"] },
    },
  });
  await page.setViewportSize({ width: 1280, height: 900 });
  await login(page, "/environments/blog/machines/cache");
  await page.getByTestId("restart-banner").waitFor();
  await page.getByTestId("parameters-pane").getByTestId("param-row").first().waitFor();
  await section(page, ".machine-top", "machine-restart-pending");
  await section(page, '[data-testid="parameters-pane"]', "machine-parameters");
  await page.getByTestId("restart-banner").getByRole("button", { name: "Restart application" }).click();
  const d = page.getByRole("dialog", { name: "Restart the application" });
  await d.getByRole("checkbox", { name: /Take a snapshot first/ }).waitFor();
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  await d.screenshot({
    path: join(DIR, "machine-restart.png"),
    animations: "disabled",
    caret: "hide",
  });
});

// The USB devices of a machine (docs/usb.md): what the web machine of shop has (a serial adapter) and the window to attach another.
test("the USB devices of a machine", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await login(page, "/environments/shop/machines/web/settings");
  await page
    .getByTestId("machine-usb")
    .getByTestId(/^usb-10c4-ea60-/)
    .waitFor();
  await page
    .getByTestId("machine-usb")
    .getByTestId(/^usb-10c4-ea60-/)
    .getByText("Yes")
    .waitFor();
  await section(page, '[data-testid="machine-usb"]', "machine-usb");
  // The window, with a device another machine has, a hub and a keyboard that can't be given, and one that can.
  await page.request.post("/__mock/usb/hold", {
    data: { id: "2-1", environment: "shop", machine: "db" },
  });
  await page.getByTestId("machine-usb").getByRole("button", { name: "Attach a device..." }).click();
  const d = page.getByRole("dialog", { name: "Attach a USB device to web" });
  await d.getByTestId("usb-device-1-4").waitFor();
  await d.getByTestId("usb-device-1-4").getByRole("radio").check();
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  await d.screenshot({
    path: join(DIR, "machine-usb-attach.png"),
    animations: "disabled",
    caret: "hide",
  });
});

// The Telemetry tab (docs/telemetry.md): the switch with how to send, the traces, one trace as a waterfall, a metric as a chart.
const tel = (page: Page, scenario: string, n?: number) =>
  page.request.post("/__mock/telemetry/scenario", {
    data: { env: "shop", machine: "web", scenario, ...(n ? { n } : {}) },
  });
test("telemetry", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await login(page, "/environments/shop/machines/web/telemetry");
  await page.getByRole("switch", { name: "Take this machine's telemetry" }).waitFor();
  await page
    .getByRole("group", {
      name: "Export these in the machine, where the application starts",
    })
    .waitFor();
  await shot(page, "telemetry-setup");
  await tel(page, "data", 120);
  await page.goto("/environments/shop/machines/web/telemetry");
  await page.getByRole("table", { name: "Traces, newest first" }).waitFor();
  await page.setViewportSize({ width: 1280, height: 820 });
  await shot(page, "telemetry-traces");
  // the third trace has an error: its waterfall, with a span open
  const id = `7ace${(2 + 100000).toString(16).padStart(6, "0")}0123456789abcdef012345`;
  await page.goto(`/environments/shop/machines/web/telemetry?trace=${id}`);
  await page.getByTestId("waterfall").waitFor();
  await page
    .getByTestId("waterfall")
    .getByRole("button", { name: /^pg\.exec/ })
    .click();
  await page.getByTestId("span-details").waitFor();
  await page.setViewportSize({ width: 1280, height: 860 });
  await shot(page, "telemetry-trace");
  await page.goto("/environments/shop/machines/web/telemetry?view=metrics&metric=http.server.request.duration");
  await page.getByTestId("metric-chart").waitFor();
  await page.setViewportSize({ width: 1280, height: 860 });
  await page.getByTestId("metric-chart").locator("g[data-series]").first().waitFor();
  await shot(page, "telemetry-metrics");
});

test("activity, AI clients", async ({ page, request }) => {
  await login(page, "/activity");
  await history(page);
  await page.reload();
  await h1(page, "Activity");
  await page.getByRole("link", { name: "Log" }).first().waitFor();
  await shot(page, "activity");
  await request.post("/__mock/ai/session", { data: {} });
  await request.post("/__mock/ai/screen", { data: {} });
  await page.setViewportSize({ width: 1280, height: 1000 });
  await page.goto("/ai");
  await page.getByRole("table", { name: "Terminals held by AI clients" }).waitFor();
  await page.getByRole("table", { name: "MCP tokens" }).waitFor();
  await shot(page, "ai-clients");
});

test("a desktop", async ({ page }) => {
  await ctl(page, "agent", AGENT("desktop"));
  await login(page, "/environments/shop/machines/web/screen");
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await page.locator(".screen-status-row").getByText("Keys go to the machine now").waitFor({ timeout: 20_000 });
  await ctl(page, "window", {
    env: "shop",
    machine: "web",
    title: "Terminal",
    app_id: "foot",
    app: "foot.desktop",
  });
  await ctl(page, "window", {
    env: "shop",
    machine: "web",
    title: "notes.txt",
    app_id: "gedit",
    app: "gedit.desktop",
  });
  await page.getByText("notes.txt").first().waitFor();
  await shot(page, "screen-desktop");
  await page.getByRole("button", { name: "Apps" }).click();
  await page.getByRole("dialog").waitFor();
  await page.getByRole("dialog").getByRole("searchbox").or(page.getByLabel("Search apps")).first().fill("te");
  await page.waitForTimeout(600);
  await shot(page, "screen-apps");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Run a command" }).click();
  await page.getByRole("dialog").waitFor();
  await page.getByRole("textbox", { name: "Command" }).fill('foot -T "my terminal"');
  await shot(page, "screen-run");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: /^Keyboard layout/ }).click();
  await page.getByRole("dialog").waitFor();
  await page.getByLabel("Search layouts").fill("german");
  await page.waitForTimeout(600);
  await shot(page, "screen-layout");
});

test("a console", async ({ page }) => {
  await ctl(page, "agent", AGENT("console"));
  await login(page, "/environments/lab/machines/vm1/screen");
  await page.getByText("Which screen").waitFor();
  await shot(page, "screen-chooser");
  await page.getByRole("button", { name: "Open the console" }).click();
  await page.locator(".screen-status-row").getByText("Keys go to the machine now").waitFor({ timeout: 20_000 });
  await shot(page, "screen-console");
  await ctl(page, "close", {
    env: "lab",
    machine: "vm1",
    reason: "the console was taken over by another viewer",
  });
  await page.getByRole("button", { name: "Reconnect" }).waitFor();
  await shot(page, "screen-taken-over");
});

test("a console in use elsewhere", async ({ page }) => {
  await ctl(page, "hold-console", { env: "lab", machine: "vm1" });
  await login(page, "/environments/lab/machines/vm1/screen");
  await page.getByRole("button", { name: "Open the console" }).click();
  await page.getByRole("button", { name: "Take over the console" }).waitFor();
  await shot(page, "screen-in-use");
});

// The Windows box from an ISO (docs/windows-box-from-iso.md). The mock reads no disc: a file that starts with FAKE-WINDOWS-ISO is one.
const FILE = "windows-server-2025-eval.iso";
const iso = (size = 4096, name = FILE, head = "FAKE-WINDOWS-ISO") => ({
  name,
  mimeType: "application/x-iso9660-image",
  buffer: Buffer.from(head.padEnd(size, "x")),
});
/** A sparse file, so that nothing big is held in memory: the head says "Windows", the rest is zeros. */
function bigIso(size: number): string {
  const path = join(DIR, "pictures", FILE);
  writeFileSync(path, "FAKE-WINDOWS-ISO");
  truncateSync(path, size);
  return path;
}
const winDialog = (page: Page) => page.getByRole("dialog", { name: "Create a Windows box" });
const config = (page: Page, data: object) => page.request.post("/__mock/config", { data });

async function winShot(page: Page, name: string) {
  // the dialog by itself, on the dimmed page, as a person sees it
  await shot(page, name);
}

test("a Windows box from an ISO", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await config(page, { win_docs: true });
  await login(page, "/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  const d = winDialog(page);
  await d.getByTestId("drop-area").waitFor();
  await winShot(page, "windows-box-drop");

  // an upload caught half way: 2 pieces of 16 MiB of 80 MiB are in
  await config(page, { win_piece_ms: 300, win_hold_pieces: 2 });
  await d.getByLabel("Windows installation ISO").setInputFiles(bigIso(80 * 1024 * 1024));
  await d.getByText(/Sending/).waitFor();
  await d.getByText(/32\.0 MiB of 80\.0 MiB|32 MiB of 80 MiB/).waitFor({ timeout: 30_000 });
  await winShot(page, "windows-box-upload");
  await d.getByRole("button", { name: "Cancel upload" }).click();
  await config(page, { win_piece_ms: 0, win_hold_pieces: null });

  // the disc is read: edition, name, options and the terms
  await page.reload();
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  await d.getByLabel("Windows installation ISO").setInputFiles(iso());
  await d.getByLabel("Edition").waitFor();
  await d.getByLabel("Edition").selectOption({ index: 1 });
  await d.getByRole("checkbox", { name: /drivers/i }).check();
  await d.getByRole("checkbox", { name: /keep the ISO/i }).check();
  await d.getByLabel("Box name").fill("winserver-2025");
  await d.getByTestId("licence-text").waitFor();
  await winShot(page, "windows-box-form");
  await d.getByRole("checkbox", { name: /I have read these terms/ }).check();
  await winShot(page, "windows-box-accepted");

  // the build, caught in its install stage, and then finished
  await config(page, { win_stage_ms: 400, win_hold_stage: "install" });
  await d.getByRole("button", { name: "Create the box" }).click();
  await d.getByRole("list", { name: "Stages" }).waitFor();
  await d.getByRole("button", { name: "Cancel" }).waitFor();
  await page.waitForTimeout(1500);
  await winShot(page, "windows-box-building");
  await config(page, { win_hold_stage: "" });
  await d.getByText(/The box was created/).waitFor({ timeout: 20_000 });
  await winShot(page, "windows-box-done");
  await d.getByRole("button", { name: "Close" }).click();
  await page.getByText(/evaluation, until/).waitFor();
  await shot(page, "windows-box-listed");
});

test("a file that is not a Windows ISO", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1000 });
  await config(page, { win_docs: true });
  await login(page, "/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Create a Windows box..." }).click();
  const d = winDialog(page);
  await d.getByLabel("Windows installation ISO").setInputFiles(iso(4096, "notes.iso", "hello"));
  await d.getByRole("alert", { name: "This file can't be used" }).waitFor();
  await winShot(page, "windows-box-refused");
});

test("a desktop from before an update, and a desktop an AI client holds", async ({ page }) => {
  await ctl(page, "agent", AGENT("desktop"));
  await login(page, "/environments/shop/machines/web/screen");
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await page.locator(".screen-status-row").getByText("Keys go to the machine now").waitFor({ timeout: 20_000 });
  await ctl(page, "outdated", { env: "shop", machine: "web" });
  await page.reload();
  await page.getByRole("group", { name: "The desktop is out of date" }).waitFor();
  await shot(page, "screen-outdated");
  await ctl(page, "outdated", { env: "shop", machine: "web", outdated: false });
  await ctl(page, "window", {
    env: "shop",
    machine: "web",
    title: "Terminal",
    app_id: "foot",
    app: "foot.desktop",
  });
  await ctl(page, "window", {
    env: "shop",
    machine: "web",
    title: "notes.txt",
    app_id: "gedit",
    app: "gedit.desktop",
  });
  await page.request.post("/__mock/ai/screen", {
    data: { client: "Claude Code", kind: "desktop" },
  });
  await page.reload();
  await page
    .getByText(/You're watching/)
    .first()
    .waitFor({ timeout: 20_000 });
  await page.getByText("Watching", { exact: true }).waitFor();
  await shot(page, "screen-watching");
});

test("the plugins of an environment", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1400 });
  await login(page, "/environments/shop/plugins");
  await h1(page, "shop");
  const card = page.getByTestId("plugin-certs");
  await card.getByRole("button", { name: /Turn on/ }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
  await expect(card.getByTestId("plugin-state")).toHaveText("Running");
  const dismiss = page.getByRole("button", { name: "Dismiss" });
  while ((await dismiss.count()) > 0) await dismiss.first().click();
  await expect(page.locator(".toast")).toHaveCount(0);
  await section(page, ".env-tabs", "environment-plugins");
});

/** Gossip on in `shop`: a remote with rules, the machines' branches, and pushes of every kind. */
async function gossipOn(page: Page) {
  const post = (path: string, data: Record<string, unknown>) => page.request.post(path, { data });
  await post("/__mock/plugins/scenario", { gossip: true });
  await post("/__mock/plugins/enable", { env: "shop", name: "gossip" });
  await post("/__mock/gossip/seed", {
    env: "shop",
    remotes: [
      {
        name: "origin",
        url: "https://git.example.org/team/shop.git",
        credential: { kind: "basic", user: "ci", set: true },
        fetch: { enabled: true, every_seconds: 3600 },
        committer: { name: "Dev Team", email: "dev@example.org" },
        push: [
          { machine: "web", to: "wei/*", action: "allow", sign: "resign" },
          { to: "main", action: "ask", sign: "resign", override: "allowed" },
        ],
        last_fetch: { at: new Date(Date.now() - 20 * 60_000).toISOString(), ok: true, refs: 14, by: "daemon" },
      },
    ],
    pushes: [
      {
        remote: "origin",
        machine: "web",
        ref: "refs/heads/feature",
        to: "wei/feature",
        state: "pushed",
        over: {
          pushed: "9f2c4e1a7b3d5c6e8f0a1b2c3d4e5f6071829304",
          signed: 2,
          ended_at: new Date(Date.now() - 3600_000).toISOString(),
        },
      },
    ],
  });
}
const PUSH_WITH_FLAGS = {
  env: "shop",
  remote: "origin",
  machine: "db",
  ref: "refs/heads/feature",
  to: "main",
  override: true,
  protected: true,
  preview: {
    commits: 3,
    files: 7,
    bytes: 18_432,
    list: [
      {
        commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
        author: "db agent",
        subject: "Add the migration for orders",
      },
      { commit: "0f1e2d3c4b5a69788796a5b4c3d2e1f001234567", author: "db agent", subject: "Index the orders table" },
      {
        commit: "5a6b7c8d9e0f1a2b3c4d5e6f708192a3b4c5d6e7",
        author: "db agent",
        subject: "Keep the deploy key for the backup job",
      },
    ],
    flags: [
      { kind: "private-key", file: "backup/deploy_ed25519" },
      { kind: "token", file: "config/ci.yml" },
    ],
  },
};

test("the Gossip tab of an environment", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1500 });
  await gossipOn(page);
  await login(page, "/environments/shop/gossip");
  await h1(page, "shop");
  await page.getByTestId("gossip-remote-row").waitFor();
  await page.getByTestId("gossip-push-row").first().waitFor();
  const dismiss = page.getByRole("button", { name: "Dismiss" });
  while ((await dismiss.count()) > 0) await dismiss.first().click();
  await expect(page.locator(".toast")).toHaveCount(0);
  await section(page, ".env-tabs", "environment-gossip");
});

test("the card of a push that waits, in the tray", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1100 });
  await gossipOn(page);
  await login(page, "/environments/shop");
  await h1(page, "shop");
  await page.request.post("/__mock/gossip/push", { data: PUSH_WITH_FLAGS });
  const card = page.getByTestId("gossip-push-card");
  await card.waitFor();
  await page.getByTestId("gossip-push-commits").locator("summary").click();
  // The tray scrolls inside its own height (70% of the window); the picture shows the whole card with its two buttons.
  await page.addStyleTag({ content: ".req-tray { max-height: none !important; }" });
  await section(page, '[data-testid="requests-tray"]', "gossip-push-card");
});

test("the card of a Vagrantfile's request for certificates, in the tray", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.request.post("/__mock/plugins/enable", { data: { env: "shop" } });
  await login(page, "/environments/shop");
  await h1(page, "shop");
  await page.request.post("/__mock/certs/propose", { data: { env: "shop", machine: "web", names: ["api"] } });
  await page.getByTestId("cert-grant-card").waitFor();
  await section(page, '[data-testid="requests-tray"]', "certs-request-card");
});

import { createHash } from "node:crypto";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Plugins tab of the environment page, against the mock (web/mock/plugins.mjs): one plugin ships (certs), off to begin with. A person
// turns it on after reading its manifest (the page says the manifest's hash back), sees how it stands, and turns it off keeping or deleting
// its data.
const control = (page: Page, name: string, data: Record<string, unknown> = {}) =>
  page.request.post(`/__mock/plugins/${name}`, { data });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/plugins/calls")).json()) as {
      calls: { method: string; path: string; body?: any; query?: Record<string, string>; size?: number }[];
    }
  ).calls;
const card = (page: Page) => page.getByTestId("plugin-certs");

test.beforeEach(async ({ app }) => app.reset());

test.describe("the Plugins tab", () => {
  test("lists the plugin that ships, off, with nothing running", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await expect(page.getByRole("heading", { level: 2, name: "Plugins" })).toBeVisible();
    await expect(card(page).getByRole("heading", { name: "Certificate manager" })).toBeVisible();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");
    await expect(card(page).getByTestId("plugin-links")).toHaveCount(0);
    await expect(card(page).getByRole("button", { name: /Turn on/ })).toBeVisible();
    await scan(page, "environment Plugins tab, off");
  });

  test("turning it on shows the manifest first and sends the hash of what was shown", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    const d = page.getByRole("dialog", {
      name: "Turn on Certificate manager?",
    });
    await expect(d).toContainText("no network card");
    await expect(d).toContainText("Reaches nothing on the network");
    await expect(d).toContainText("plugin-certs");
    await expect(d.getByTestId("plugin-endpoint")).toHaveCount(3);
    await expect(d.getByTestId("plugin-endpoint").nth(1)).toContainText("GET, PUT /v1/data, for people");
    await expect(d).toContainText("May ask the daemon for: machines.list");
    // The permissions it requires, in plain words, and what accepting means.
    await expect(d.getByTestId("plugin-permission")).toHaveCount(6);
    await expect(d.getByTestId("plugin-permission").first()).toContainText("which machines the environment has");
    await expect(d.getByTestId("plugin-permissions")).toContainText("HTTPS inspection uses it");
    await expect(d.getByTestId("plugin-accept-note")).toContainText("accepts the permissions above");
    await scan(page, "turn on dialog");
    await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(d).toBeHidden();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Running");
    await expect(card(page).getByTestId("plugin-links")).toContainText("web (connected)");
    await expect(card(page).getByTestId("plugin-data")).toContainText("plugin-certs");
    const c = (await calls(page)).filter((x) => x.method === "PUT");
    expect(c).toHaveLength(1);
    expect(c[0]!.body.enabled).toBe(true);
    expect(c[0]!.body.accept).toMatch(/^[0-9a-f]{64}$/);
    await scan(page, "environment Plugins tab, running");
  });

  test("a manifest that changed since it was shown is refused, naming the field", async ({ page, app, allow }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/plugins");
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    await control(page, "scenario", { hash: "f".repeat(64) });
    const d = page.getByRole("dialog");
    await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(d.getByRole("alert")).toContainText("/accept");
    await expect(d).toBeVisible();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");
  });

  test("shows a plugin that is down or failed, with the reason", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Running");
    await control(page, "state", {
      env: "shop",
      state: "error",
      reason: "it failed to start 5 times in a row",
      restarts: 5,
    });
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Failed");
    await expect(card(page).getByTestId("plugin-reason")).toContainText("failed to start 5 times");
    await expect(card(page).getByTestId("plugin-restarts")).toHaveText("5");
    await control(page, "state", {
      env: "shop",
      state: "stopped",
      reason: "no machine of the environment is running",
    });
    await expect(card(page).getByTestId("plugin-state")).toContainText("Waiting for a running machine");
    await scan(page, "environment Plugins tab, stopped");
  });

  test("turning it off keeps the data; deleting it is a choice of its own", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Running");

    await card(page)
      .getByRole("button", { name: /Turn off/ })
      .click();
    const d = page.getByRole("dialog", {
      name: "Turn off Certificate manager?",
    });
    await expect(d).toContainText("Its data stays");
    await d.getByRole("button", { name: "Turn off", exact: true }).click();
    await expect(d).toBeHidden();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");
    await expect(card(page).getByTestId("plugin-data")).toContainText("plugin-certs");

    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await card(page)
      .getByRole("button", { name: /Turn off/ })
      .click();
    const d2 = page.getByRole("dialog", {
      name: "Turn off Certificate manager?",
    });
    await d2.getByRole("checkbox", { name: /delete its data/ }).check();
    await d2.getByRole("button", { name: "Turn off and delete the data" }).click();
    await expect(d2).toBeHidden();
    await expect(card(page).getByTestId("plugin-data")).toHaveCount(0);
    const puts = (await calls(page)).filter((x) => x.method === "PUT").map((x) => x.body);
    expect(puts.map((b) => [b.enabled, !!b.delete_data])).toEqual([
      [true, false],
      [false, false],
      [true, false],
      [false, true],
    ]);
  });

  test("an address of plain http of another computer is refused, and the page says why", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/403/);
    await app.login("/environments/shop/plugins");
    await control(page, "scenario", { insecure: true });
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    const d = page.getByRole("dialog");
    await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(d.getByRole("alert")).toContainText("plain http");
  });

  test("a daemon without the plugin service says so", async ({ page, app, allow }) => {
    allow.console.push(/409/);
    await control(page, "scenario", { enabled: false });
    await app.login("/environments/shop/plugins");
    await expect(page.getByRole("status", { name: "Plugins" })).toContainText("no plugin service");
  });

  test("what the plugin says of its health is shown, with the changes, and it can be asked for again", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/plugins");
    await card(page)
      .getByRole("button", { name: /Turn on/ })
      .click();
    await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
    const h = card(page).getByTestId("plugin-health");
    await expect(h.getByTestId("plugin-health-state")).toHaveText("Healthy");
    await expect(h.getByTestId("plugin-check")).toHaveCount(6);
    await expect(h.getByTestId("plugin-check").first()).toContainText("root");
    await expect(h.getByTestId("plugin-check").first()).toContainText("1825 days");
    await scan(page, "environment Plugins tab, healthy");

    await control(page, "health", {
      env: "shop",
      state: "degraded",
      checks: [
        {
          name: "root",
          state: "ok",
          detail: "valid",
          value: 1825,
          unit: "days",
        },
        {
          name: "issuer",
          state: "degraded",
          detail: "expires soon",
          value: 5,
          unit: "days",
        },
        {
          name: "evil",
          state: "failing",
          detail: "text\u202e with a control character",
        },
      ],
      history: [
        { at: "2026-12-26T10:00:00Z", to: "ok" },
        {
          at: "2026-12-26T10:05:00Z",
          check: "issuer",
          from: "ok",
          to: "degraded",
          detail: "expires soon",
        },
      ],
    });
    await expect(h.getByTestId("plugin-health-state")).toHaveText("Degraded");
    const issuer = h.getByTestId("plugin-check").nth(1);
    await expect(issuer).toHaveAttribute("data-state", "degraded");
    await expect(issuer).toContainText("expires soon - 5 days");
    await expect(h.getByTestId("plugin-check").nth(2)).not.toContainText("\u202e");
    await h.getByText("Recent changes (2)").click();
    await expect(h.getByTestId("plugin-health-history")).toContainText("issuer: ok to degraded");
    await scan(page, "environment Plugins tab, degraded");

    await h.getByRole("button", { name: /Check now/ }).click();
    await expect.poll(async () => (await calls(page)).filter((x) => x.path.endsWith("/:probe")).length).toBe(1);

    // Not running: the last answer, said to be old, and nothing to ask.
    await control(page, "state", {
      env: "shop",
      state: "stopped",
      reason: "no machine of the environment is running",
    });
    await expect(h.getByTestId("plugin-health-stale")).toContainText("last answer");
    await expect(h.getByRole("button", { name: /Check now/ })).toBeDisabled();
  });

  test("a new manifest that asks for more is shown, and accepting it again sends the hash", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await control(page, "enable", { env: "shop" });
    await control(page, "review", {
      env: "shop",
      unaccepted: ["feature:egress-inspection"],
    });
    const r = card(page).getByTestId("plugin-review");
    await expect(r).toContainText("permissions you did not accept");
    await expect(r).toContainText("feature:egress-inspection");
    await scan(page, "environment Plugins tab, permissions to review");
    await r.getByRole("button", { name: /Review the permissions/ }).click();
    const d = page.getByRole("dialog", { name: "Review Certificate manager" });
    await expect(d.getByTestId("plugin-accept-note")).toContainText("Accepting the permissions above");
    await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(d).toBeHidden();
    await expect(card(page).getByTestId("plugin-review")).toHaveCount(0);
    const put = (await calls(page)).filter((x) => x.method === "PUT").at(-1)!;
    expect(put.body).toMatchObject({ enabled: true });
    expect(put.body.accept).toMatch(/^[0-9a-f]{64}$/);
  });

  test("a box that was built again is shown, and the person accepts the new fingerprint by name", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/plugins");
    await control(page, "enable", { env: "shop" });
    const old = "a".repeat(64);
    const fresh = "e".repeat(64);
    await control(page, "image", {
      env: "shop",
      state: "needs_review",
      fingerprint: fresh,
      accepted: old,
    });
    const n = card(page).getByTestId("plugin-image-review-notice");
    await expect(n).toContainText("built again");
    await expect(card(page).getByTestId("plugin-image")).toContainText("waiting for you");
    await scan(page, "environment Plugins tab, box to review");
    await n.getByRole("button", { name: /Look at the box/ }).click();
    const d = page.getByRole("dialog", { name: "Review Certificate manager" });
    await expect(d.getByTestId("plugin-image-review")).toContainText("eeeeeeeeeeee");
    await expect(d.getByTestId("plugin-image-review")).toContainText("aaaaaaaaaaaa");
    await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(d).toBeHidden();
    await expect(card(page).getByTestId("plugin-image-review-notice")).toHaveCount(0);
    await expect(card(page).getByTestId("plugin-image")).toContainText("meets the requirements");
    const put = (await calls(page)).filter((x) => x.method === "PUT").at(-1)!;
    expect(put.body).toMatchObject({ enabled: true, accept_image: fresh });
  });

  test("a plugin that a Vagrantfile lists is proposed: off, with a way to decline, and in the tray", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/plugins");
    await expect(page.getByTestId("plugin-proposal")).toHaveCount(0);
    await control(page, "proposal", { env: "shop" });
    const n = card(page).getByTestId("plugin-proposal");
    await expect(n).toContainText("lists this plugin");
    await expect(n).toContainText("nothing turns on by itself");
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");

    // The tray of requests counts it and says so once.
    const shield = page.getByRole("button", {
      name: /Requests from machines: 1 waiting/,
    });
    await expect(shield).toBeVisible();
    const tray = page.getByTestId("requests-tray");
    await expect(tray).toBeVisible();
    await expect(page.getByTestId("requests-announcer")).toContainText("lists the plugin Certificate manager");
    const pc = tray.getByTestId("plugin-proposal-card");
    await expect(pc).toContainText("It is off, and it stays off until you turn it on");
    await scan(page, "requests tray, a plugin that a Vagrantfile lists");

    // Review (from the card): turning it on from the tab answers it.
    await n.getByRole("button", { name: /Review and turn on/ }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Accept and turn on", exact: true }).click();
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Running");
    await expect(page.getByTestId("plugin-proposal-card")).toHaveCount(0);
    await expect(card(page).getByTestId("plugin-proposal")).toHaveCount(0);
  });

  test("declining a proposal keeps the plugin off and says it was declined", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await control(page, "proposal", { env: "shop" });
    await card(page)
      .getByTestId("plugin-proposal")
      .getByRole("button", { name: /Decline/ })
      .click();
    await expect(card(page).getByTestId("plugin-declined")).toContainText("You declined this plugin");
    await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");
    await expect(page.getByTestId("plugin-proposal-card")).toHaveCount(0);
    expect((await calls(page)).filter((x) => x.path.endsWith("/:decline"))).toHaveLength(1);

    // From the tray: a second environment's proposal.
    await control(page, "proposal", { env: "shop", listed: false });
    await control(page, "proposal", { env: "shop" });
    const pc = page.getByTestId("plugin-proposal-card");
    await expect(pc).toBeVisible();
    await pc.getByRole("button", { name: /Decline/ }).click();
    await expect(pc).toHaveCount(0);
    await expect(card(page).getByTestId("plugin-declined")).toBeVisible();
  });

  test.describe("Gossip needs certs", () => {
    const gossipCard = (page: Page) => page.getByTestId("plugin-gossip");
    const open = async (page: Page, app: { login: (p: string) => Promise<unknown> }) => {
      await control(page, "scenario", { gossip: true });
      await app.login("/environments/shop/plugins");
      await gossipCard(page)
        .getByRole("button", { name: /Turn on/ })
        .click();
      return page.getByRole("dialog", { name: "Turn on Gossip?" });
    };
    const puts = async (page: Page) => (await calls(page)).filter((x) => x.method === "PUT");

    test("the dialog offers certs, whose own manifest is accepted apart, and the offer goes away", async ({
      page,
      app,
    }) => {
      const d = await open(page, app);
      const offer = d.getByTestId("plugin-requires-certs");
      await expect(offer).toContainText("Gossip gets its HTTPS certificate from Certificate manager");
      await expect(offer).toContainText("certificate pending");
      await scan(page, "turn on gossip, with the offer to turn on certs");
      // Showing the offer turned nothing on.
      expect(await puts(page)).toHaveLength(0);
      await offer.getByRole("button", { name: "Turn on certs too" }).click();
      const second = page.getByRole("dialog", {
        name: "Turn on Certificate manager?",
      });
      await expect(second).toBeVisible();
      await expect(second.getByTestId("plugin-permission")).toHaveCount(6);
      await scan(page, "turn on certs, from the dialog of gossip");
      await second.getByRole("button", { name: "Accept and turn on", exact: true }).click();
      await expect(second).toHaveCount(0);
      // certs is on, with certs' own hash; gossip is not, and its dialog is still there without the offer.
      const c = await puts(page);
      expect(c).toHaveLength(1);
      expect(c[0]!.path).toMatch(/\/plugins\/certs$/);
      expect(c[0]!.body.accept).toMatch(/^4b4aa3/);
      await expect(d).toBeVisible();
      await expect(d.getByTestId("plugin-requires-certs")).toHaveCount(0);
      await expect(gossipCard(page).getByTestId("plugin-state")).toHaveText("Off");
      await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
      await expect(d).toBeHidden();
      await expect(gossipCard(page).getByTestId("plugin-state")).toHaveText("Running");
      const all = await puts(page);
      expect(all).toHaveLength(2);
      expect(all[1]!.path).toMatch(/\/plugins\/gossip$/);
      expect(all[1]!.body.accept).toMatch(/^9c1e5d/);
    });

    test("Gossip can be turned on without certs", async ({ page, app }) => {
      const d = await open(page, app);
      await expect(d.getByTestId("plugin-requires-certs")).toBeVisible();
      await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
      await expect(d).toBeHidden();
      await expect(gossipCard(page).getByTestId("plugin-state")).toHaveText("Running");
      const c = await puts(page);
      expect(c).toHaveLength(1);
      expect(c[0]!.path).toMatch(/\/plugins\/gossip$/);
      await expect(card(page).getByTestId("plugin-state")).toHaveText("Off");
    });

    test("no offer when certs is already on", async ({ page, app }) => {
      await control(page, "enable", { env: "shop" });
      const d = await open(page, app);
      await expect(d).toBeVisible();
      await expect(d.getByTestId("plugin-requires-certs")).toHaveCount(0);
    });
  });
});

// ---- Third-party packages ---------------------------------------------------------------------------------------------------------------------
// A package is a `.weiplugin` file; the mock makes one up from the body (JSON {fixture}), see web/mock/plugins.mjs. Nothing a package says is
// markup: its words are text in a frame that says whose they are.
test.describe("third-party plugin packages", () => {
  const file = (fixture: string, name = `${fixture}.weiplugin`) => ({
    name,
    mimeType: "application/octet-stream",
    buffer: Buffer.from(JSON.stringify({ fixture })),
  });
  const addDialog = (page: Page) => page.getByRole("dialog", { name: "Add a plugin" });
  const accept = (d: ReturnType<Page["getByRole"]>) =>
    d.getByRole("button", { name: "Accept and turn on", exact: true });
  /** Chooses a package in the Add dialog and sends it; the review opens. */
  async function add(page: Page, fixture: string) {
    await page.getByTestId("plugin-add").click();
    const d = addDialog(page);
    await d.getByTestId("plugin-file").setInputFiles(file(fixture));
    await expect(d.getByTestId("plugin-file-name")).toContainText(`${fixture}.weiplugin`);
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
  }
  const posts = async (page: Page) =>
    (await calls(page)).filter((x) => x.method === "POST" && x.path === "/plugin-packages");
  /** Elements that a package's text would have made if it were markup; there are none in a page that shows it as text. */
  const made = (page: Page) =>
    page.evaluate(
      () =>
        document.querySelectorAll(
          'img[src="x"], iframe, svg[onload], [onerror], [onload], a[href*="evil"], main script, [role="dialog"] script',
        ).length + ((window as any).__pwned ? 1 : 0),
    );

  test("adding a package opens its review, and nothing is on until it is accepted", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await expect(page.getByTestId("plugin-add")).toBeEnabled();
    await expect(card(page).getByTestId("plugin-source")).toHaveText("Built in");
    await add(page, "normal");
    const d = page.getByRole("dialog", { name: "Review pgbackup" });
    await expect(d).toBeVisible();
    await expect(d.getByRole("heading", { level: 3 })).toHaveText([
      "Where it comes from",
      "What it is",
      "What it may do",
      "Limits",
      "What the daemon says",
    ]);
    await expect(d.getByRole("group", { name: "Machines" })).toBeVisible();
    const origin = d.getByTestId("review-origin");
    await expect(origin.getByTestId("review-digest")).toContainText(/^sha256:[0-9a-f]{64}$/);
    await expect(origin.getByTestId("review-version")).toContainText("1.2.0");
    await expect(origin.getByTestId("review-publisher")).toHaveText("Acme Ltd (claimed)");
    await expect(origin.getByTestId("plugin-third-party")).toHaveText("Third-party");
    const frame = d.getByTestId("review-publisher-text");
    await expect(frame).toContainText("Written by the publisher");
    await expect(frame).toContainText("Postgres backup");
    await d.getByTestId("review-readme").locator("summary").click();
    await expect(d.getByTestId("review-readme-text")).toContainText("Runs pg_dump");
    await expect(d.getByTestId("review-permission")).toHaveCount(2);
    await expect(d.getByTestId("limit-memory")).toHaveText("128 MiB of memory");
    await expect(d.getByTestId("review-sentence").first()).toContainText("no network card");
    // nothing was on yet, and nothing is on until the person accepts: the card is off and the upload was one POST with the file
    expect((await posts(page)).map((x) => x.size)).toEqual([JSON.stringify({ fixture: "normal" }).length]);
    expect((await calls(page)).filter((x) => x.method === "PUT")).toHaveLength(0);
    await expect(page.getByTestId("plugin-pgbackup").getByTestId("plugin-state")).toHaveText("Off");

    // the machines are not preselected, and the button waits for an answer
    await expect(d.getByTestId("machines-all")).not.toBeChecked();
    await expect(d.getByTestId("machines-only")).not.toBeChecked();
    await expect(accept(d)).toBeDisabled();
    await scan(page, "review of a package");
    await d.getByTestId("machines-only").check();
    await expect(accept(d)).toBeDisabled();
    await d.getByTestId("machine-web").check();
    await d.getByTestId("machine-db").check();
    await d.getByTestId("machine-db").uncheck();
    await expect(accept(d)).toBeEnabled();
    await accept(d).click();
    await expect(d).toBeHidden();
    const c = page.getByTestId("plugin-pgbackup");
    await expect(c.getByTestId("plugin-state")).toHaveText("Running");
    await expect(c.getByTestId("plugin-scope")).toHaveText("web");
    await expect(c.getByTestId("plugin-source")).toContainText("Third-party");
    await expect(c.getByTestId("plugin-source")).toContainText("Acme Ltd (claimed)");
    await expect(c.getByTestId("plugin-source")).toContainText(/sha256:[0-9a-f]{8}$/);
    const put = (await calls(page)).filter((x) => x.method === "PUT").at(-1)!;
    expect(put.path).toBe("/environments/shop/plugins/pgbackup");
    expect(put.body).toMatchObject({ enabled: true, machines: { all: false, names: ["web"] } });
    expect(put.body.accept).toMatch(/^[0-9a-f]{64}$/);
    expect(put.body.package).toMatch(/^[0-9a-f]{64}$/);
    await scan(page, "environment Plugins tab, a package on");
  });

  test("the soft disk limit of a package on a pool that can't enforce one: what was counted, how it is watched, and the plugin that was stopped", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/plugins");
    await add(page, "quiet");
    const d = page.getByRole("dialog", { name: "Review tidy" });
    await accept(d).click();
    const c = page.getByTestId("plugin-tidy");
    await expect(c.getByTestId("plugin-state")).toHaveText("Running");
    await expect(c.getByTestId("plugin-disk")).toHaveCount(0);
    const counted = new Date().toISOString();
    const disk = {
      watch: "watching",
      limit_bytes: 553648128,
      used_bytes: 6291456,
      guess_bytes: 7340032,
      counted_at: counted,
      count_ms: 4,
      counts: 3,
      entries: 20,
      dirs: 2,
      watches: 12,
      folders: [
        { name: "root", used_bytes: 5242880, limit_bytes: 536870912 },
        { name: "data", used_bytes: 1048576, limit_bytes: 16777216 },
      ],
    };
    await control(page, "disk", { env: "shop", name: "tidy", disk });
    const v = c.getByTestId("plugin-disk");
    await expect(v.getByTestId("plugin-disk-badge")).toHaveText("Soft limit");
    await expect(v.getByTestId("plugin-disk-headline")).toHaveText("6.0 MiB of 528 MiB at the last count");
    await expect(v.getByTestId("plugin-disk-count")).toContainText("the count took 4 ms and read 2 directories");
    await expect(v.getByTestId("plugin-disk-count")).toContainText("Best guess now: 7.0 MiB");
    await expect(v.getByTestId("plugin-disk-folder")).toHaveText([
      "root disk: 5.0 MiB of 512 MiB",
      "data: 1.0 MiB of 16.0 MiB",
    ]);
    await expect(v.getByTestId("plugin-disk-watch")).toHaveText(
      "Watching changes (12 directories): a count reads only what changed.",
    );
    await expect(v.getByTestId("plugin-disk-over")).toHaveCount(0);
    await scan(page, "a package's soft disk limit, watched");
    // No watches: the daemon's own sentence is text, and every count reads everything.
    await control(page, "disk", {
      env: "shop",
      name: "tidy",
      disk: {
        ...disk,
        watch: "unwatched",
        note: "the plugin has more directories than its budget of <b>4096</b> watches",
        watches: 0,
        incomplete: true,
        incomplete_why: "the count ran out of its time budget",
      },
    });
    await expect(v.getByTestId("plugin-disk-watch")).toContainText(
      "Not watching changes: the plugin has more directories than its budget of <b>4096</b> watches. Every count reads everything.",
    );
    await expect(v.getByTestId("plugin-disk-incomplete")).toContainText("ran out of its time budget");
    expect(await made(page), "elements made from the disk note").toBe(0);
    // Over its limit: stopped, said by how much.
    await control(page, "state", {
      env: "shop",
      name: "tidy",
      state: "error",
      reason: 'over its disk limit: its volume "data" holds 40.0 MiB',
    });
    await control(page, "disk", {
      env: "shop",
      name: "tidy",
      disk: {
        ...disk,
        used_bytes: 46137344,
        over: { folder: "data", used_bytes: 41943040, limit_bytes: 16777216, over_bytes: 25165824 },
      },
    });
    await expect(c.getByTestId("plugin-state")).toHaveText("Failed");
    await expect(c.getByTestId("plugin-reason")).toContainText("over its disk limit");
    await expect(v.getByTestId("plugin-disk-badge")).toHaveText("Soft limit");
    await expect(v.getByTestId("plugin-disk-over")).toContainText(
      "data holds 40.0 MiB, 24.0 MiB more than its limit of 16.0 MiB. The plugin was stopped and its data kept.",
    );
    await scan(page, "a package's soft disk limit, over");
    // The daemon can't see the pool's folders: no limit is kept, and it says so.
    await control(page, "state", { env: "shop", name: "tidy", state: "running" });
    await control(page, "disk", {
      env: "shop",
      name: "tidy",
      disk: { watch: "unavailable", note: "the folder is not here", limit_bytes: 0, folders: [] },
    });
    await expect(v.getByTestId("plugin-disk-badge")).toHaveText("No limit kept");
    await expect(v.getByTestId("plugin-disk-headline")).toHaveText("The limit is not kept: the folder is not here");
    await expect(v.getByTestId("plugin-disk-folders")).toHaveCount(0);
    await scan(page, "a package's soft disk limit, not kept");
  });

  test("a plugin that serves no machine has no machines part and turns on with one click", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await add(page, "quiet");
    const d = page.getByRole("dialog", { name: "Review tidy" });
    await expect(d.getByTestId("review-machines")).toHaveCount(0);
    await expect(accept(d)).toBeEnabled();
    await accept(d).click();
    await expect(page.getByTestId("plugin-tidy").getByTestId("plugin-state")).toHaveText("Running");
    const put = (await calls(page)).filter((x) => x.method === "PUT").at(-1)!;
    expect(put.body.machines).toBeUndefined();
  });

  test("an elevated plugin waits for a box that names it, and its permission is listed first", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/plugins");
    await add(page, "elevated");
    const d = page.getByRole("dialog", { name: "Review watcher" });
    await expect(d.getByTestId("review-permission").first()).toHaveAttribute("data-class", "elevated");
    await expect(d.getByTestId("review-permission").first().getByTestId("review-elevated-tag")).toHaveText("elevated");
    await d.getByTestId("machines-all").check();
    // the machines are answered, and the button is still off: the box is not ticked
    await expect(accept(d)).toBeDisabled();
    const box = d.getByRole("checkbox", { name: /^I understand that watcher is elevated: / });
    await expect(box).not.toBeChecked();
    await scan(page, "review of an elevated package");
    await box.check();
    await expect(accept(d)).toBeEnabled();
    await box.uncheck();
    await expect(accept(d)).toBeDisabled();
    await box.check();
    await accept(d).click();
    await expect(d).toBeHidden();
    await expect(page.getByTestId("plugin-watcher").getByTestId("plugin-state")).toHaveText("Running");
    await expect(page.getByTestId("plugin-watcher").getByTestId("plugin-scope")).toHaveText(
      "All machines of the environment",
    );
  });

  test("a package full of tags, scripts and direction changes is text everywhere, in a frame that says whose it is", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    // stored first: its row in the list of packages (and the list's own words) are text too
    await control(page, "package", { fixture: "hostile" });
    await app.login("/environments/shop/plugins");
    const list = page.getByTestId("plugin-packages");
    await expect(list.getByTestId("package-row")).toContainText("<b>Acme</b>\ufffd Ltd (claimed)");
    expect(await made(page), "elements made from a package's text (list)").toBe(0);
    expect(await list.textContent()).not.toMatch(/[\u202e\u2066\u2069]/);
    expect(await clippedContent(page), "the list of packages with hostile text, 360 px").toEqual([]);
    // the same bytes again are the same package: the review opens
    await add(page, "hostile");
    const d = page.getByRole("dialog", { name: "Review evil" });
    const frame = d.getByTestId("review-publisher-text");
    await expect(frame).toContainText("Written by the publisher");
    await expect(frame).toContainText('<img src=x onerror="window.__pwned=1">Backup <b>pro</b>');
    await expect(frame).toContainText("<script>window.__pwned=2</script>");
    await expect(d.getByTestId("review-publisher")).toHaveText("<b>Acme</b>\ufffd Ltd (claimed)");
    await d.getByTestId("review-readme").locator("summary").click();
    await expect(d.getByTestId("review-readme-text")).toContainText('<iframe src="//evil.example"></iframe>');
    expect(await d.textContent()).not.toMatch(/[\u202e\u2066\u2069\u0007]/);
    expect(await made(page), "elements made from a package's text (review)").toBe(0);
    expect(await d.locator("a").count()).toBe(0);
    await accept(d).click();
    await expect(d).toBeHidden();
    const c = page.getByTestId("plugin-evil");
    await expect(c.getByTestId("plugin-publisher-text")).toContainText("<script>window.__pwned=2</script>");
    await expect(c.getByRole("heading", { name: "evil" })).toBeVisible();
    expect(await c.textContent()).not.toMatch(/[\u202e\u2066\u2069]/);
    expect(await made(page), "elements made from a package's text (card)").toBe(0);
    await expect(c.getByTestId("plugin-source")).toContainText("<b>Acme</b>\ufffd Ltd (claimed)");
    expect(await clippedContent(page), "the Plugins tab with hostile text, 360 px").toEqual([]);
  });

  test("shows the daemon's refusal of a file with the field it names, and keeps the dialog", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/plugins");
    await add(page, "refused");
    const d = addDialog(page);
    const alert = d.getByRole("alert");
    await expect(alert).toContainText("/permissions/1");
    await expect(alert).toContainText("serves-agents is not allowed");
    await expect(d).toBeVisible();
    await scan(page, "add dialog with a refusal");
  });

  test("a digest that does not match and a name that is taken are refused, each at its own field", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/plugins");
    await page.getByTestId("plugin-add").click();
    const d = addDialog(page);
    await d.getByTestId("plugin-file").setInputFiles(file("normal"));
    await d.getByText("Advanced").click();
    // a digest that is not one is said at once, and nothing is sent
    await d.getByTestId("plugin-sha").fill("abc");
    await expect(d.getByTestId("plugin-sha-error")).toContainText("64 hexadecimal digits");
    await expect(d.getByRole("button", { name: "Add plugin", exact: true })).toBeDisabled();
    await d.getByTestId("plugin-sha").fill("0".repeat(64));
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
    await expect(d.getByTestId("plugin-sha-error")).toContainText("hashes to");
    await expect(d.getByRole("alert")).toContainText("/sha256");
    await expect(d.getByTestId("plugin-sha")).toHaveAttribute("aria-invalid", "true");
    await d.getByTestId("plugin-sha").fill("");
    await d.getByTestId("plugin-as").fill("certs");
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
    await expect(d.getByTestId("plugin-as-error")).toContainText("ships with the daemon");
    await expect(d.getByRole("alert")).toContainText("/as");
    await scan(page, "add dialog with field refusals");
    // the right digest and a free name go through
    const body = Buffer.from(JSON.stringify({ fixture: "normal" }));
    const { createHash } = await import("node:crypto");
    await d.getByTestId("plugin-sha").fill(createHash("sha256").update(body).digest("hex"));
    await d.getByTestId("plugin-as").fill("mybackup");
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Review mybackup" })).toBeVisible();
    expect((await posts(page)).at(-1)).toMatchObject({ query: { as: "mybackup" } });
  });

  test("a file that is not a package, and one over the limit, are said before anything is sent", async ({
    page,
    app,
  }) => {
    await control(page, "scenario", { max_package_mib: 1 });
    await app.login("/environments/shop/plugins");
    await page.getByTestId("plugin-add").click();
    const d = addDialog(page);
    await d
      .getByTestId("plugin-file")
      .setInputFiles({ name: "x.tar", mimeType: "application/x-tar", buffer: Buffer.from("x") });
    await expect(d.getByTestId("plugin-file-error")).toContainText("not a .weiplugin file");
    await expect(d.getByRole("button", { name: "Add plugin", exact: true })).toBeDisabled();
    await d.getByTestId("plugin-file").setInputFiles({
      name: "big.weiplugin",
      mimeType: "application/octet-stream",
      buffer: Buffer.alloc(1024 * 1024 + 1),
    });
    await expect(d.getByTestId("plugin-file-error")).toContainText("takes at most 1.0 MiB");
    await expect(d.getByRole("button", { name: "Add plugin", exact: true })).toBeDisabled();
    expect(await posts(page)).toHaveLength(0);
  });

  test("a package that is stored and on nowhere is in the Packages list, with Review and Uninstall", async ({
    page,
    app,
  }) => {
    await control(page, "package", { fixture: "normal" });
    await app.login("/environments/shop/plugins");
    const list = page.getByTestId("plugin-packages");
    await expect(list.getByRole("heading", { name: "Packages" })).toBeVisible();
    const row = list.getByTestId("package-row");
    await expect(row.getByTestId("plugin-third-party")).toHaveText("Third-party");
    await expect(row.getByTestId("plugin-publisher")).toHaveText("Acme Ltd (claimed)");
    await scan(page, "environment Plugins tab, a package stored");
    await row.getByRole("button", { name: /Review and turn on/ }).click();
    const d = page.getByRole("dialog", { name: "Review pgbackup" });
    await d.getByTestId("machines-all").check();
    await accept(d).click();
    await expect(page.getByTestId("plugin-pgbackup").getByTestId("plugin-state")).toHaveText("Running");
    // it is on now: it leaves the list of packages that are on nowhere
    await expect(page.getByTestId("plugin-packages")).toHaveCount(0);
  });

  test("a card of a package that is staged and off offers Review and turn on", async ({ page, app }) => {
    await control(page, "package", { fixture: "quiet" });
    await app.login("/environments/shop/plugins");
    const c = page.getByTestId("plugin-tidy");
    await expect(c.getByTestId("plugin-state")).toHaveText("Off");
    await c.getByRole("button", { name: /Review and turn on/ }).click();
    const d = page.getByRole("dialog", { name: "Review tidy" });
    await expect(d.getByTestId("review-size")).toBeVisible();
    await accept(d).click();
    await expect(c.getByTestId("plugin-state")).toHaveText("Running");
  });

  test("uninstalling: a plugin that is on is refused naming the environment; off, its data is kept unless the person says", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/409/);
    await control(page, "package", { fixture: "normal" });
    await app.login("/environments/shop/plugins");
    const c = page.getByTestId("plugin-pgbackup");
    await c.getByRole("button", { name: /Review and turn on/ }).click();
    await page.getByRole("dialog", { name: "Review pgbackup" }).getByTestId("machines-all").check();
    await accept(page.getByRole("dialog", { name: "Review pgbackup" })).click();
    await expect(c.getByTestId("plugin-state")).toHaveText("Running");

    await c.getByRole("button", { name: /Uninstall/ }).click();
    const u = page.getByRole("dialog", { name: "Uninstall pgbackup?" });
    await expect(u.getByTestId("uninstall-in-use")).toContainText("on in shop");
    await expect(u.getByTestId("uninstall-keep")).toBeChecked();
    await u.getByRole("button", { name: "Uninstall", exact: true }).click();
    await expect(u.getByRole("alert")).toContainText("turned on in shop");
    await expect(u).toBeVisible();
    await expect(c).toBeVisible();
    await scan(page, "uninstall refused, in use");
    await u.getByRole("button", { name: "Cancel" }).click();

    // off, then uninstalled with its data kept: the volume stays, and the card is gone
    await c.getByRole("button", { name: /Turn off/ }).click();
    await page
      .getByRole("dialog", { name: "Turn off pgbackup?" })
      .getByRole("button", { name: "Turn off", exact: true })
      .click();
    await expect(c.getByTestId("plugin-state")).toHaveText("Off");
    await c.getByRole("button", { name: /Uninstall/ }).click();
    await expect(u.getByTestId("uninstall-in-use")).toHaveCount(0);
    await scan(page, "uninstall dialog");
    await u.getByRole("button", { name: "Uninstall", exact: true }).click();
    await expect(u).toBeHidden();
    await expect(c).toHaveCount(0);
    const del = (await calls(page)).filter((x) => x.method === "DELETE").at(-1)!;
    expect(del.query).toEqual({});
    await page.goto("/environments/shop/volumes");
    await expect(page.getByTestId("volume-wei-plugin-pgbackup")).toBeVisible();
  });

  test("uninstalling with its data deleted removes the volume", async ({ page, app }) => {
    await control(page, "package", { fixture: "quiet" });
    await app.login("/environments/shop/plugins");
    const c = page.getByTestId("plugin-tidy");
    await c.getByRole("button", { name: /Review and turn on/ }).click();
    await accept(page.getByRole("dialog", { name: "Review tidy" })).click();
    await expect(c.getByTestId("plugin-state")).toHaveText("Running");
    await c.getByRole("button", { name: /Turn off/ }).click();
    await page
      .getByRole("dialog", { name: "Turn off tidy?" })
      .getByRole("button", { name: "Turn off", exact: true })
      .click();
    await c.getByRole("button", { name: /Uninstall/ }).click();
    const u = page.getByRole("dialog", { name: "Uninstall tidy?" });
    await u.getByTestId("uninstall-delete").check();
    await u.getByRole("button", { name: "Uninstall and delete the data" }).click();
    await expect(u).toBeHidden();
    const del = (await calls(page)).filter((x) => x.method === "DELETE").at(-1)!;
    expect(del.query).toEqual({ delete_data: "true" });
    await page.goto("/environments/shop/volumes");
    await expect(page.getByRole("heading", { level: 2, name: "Volumes" })).toBeAttached();
    await expect(page.getByTestId("volume-wei-plugin-tidy")).toHaveCount(0);
  });

  test("with third-party plugins off, Add is off and says why, and what is installed is still listed", async ({
    page,
    app,
  }) => {
    await control(page, "package", { fixture: "normal" });
    await control(page, "scenario", { third_party: "off" });
    await app.login("/environments/shop/plugins");
    const add = page.getByTestId("plugin-add");
    await expect(add).toBeDisabled();
    await expect(page.getByText(/plugins\.third_party\.mode is off/)).toBeVisible();
    await expect(page.getByTestId("plugin-pgbackup")).toBeVisible();
    await scan(page, "environment Plugins tab, third-party plugins off");
  });

  test("every place that names the plugin says where it comes from", async ({ page, app }) => {
    await control(page, "package", { fixture: "normal" });
    await control(page, "enable", { env: "shop", name: "pgbackup" });
    await page.request.post("/__mock/changes", {
      data: { entries: [{ kind: "plugin", action: "enable", subject: "pgbackup", environment: "shop", by: "person" }] },
    });
    await app.login("/environments/shop/plugins");
    const walk = async (where: string) => {
      const refs = page.locator('[data-plugin-ref="pgbackup"], [data-testid="plugin-pgbackup"]');
      await expect(refs.first(), where).toBeVisible();
      for (const r of await refs.all()) {
        await expect(r.getByTestId("plugin-source"), `${where}: a place that names pgbackup`).toContainText(
          "Third-party",
        );
        await expect(r.getByTestId("plugin-source")).toContainText("Acme Ltd (claimed)");
        await expect(r.getByTestId("plugin-source")).toContainText(/sha256:[0-9a-f]{8}/);
      }
    };
    await walk("Plugins tab");
    await page.goto("/environments/shop/volumes");
    await walk("Volumes tab");
    await page.goto("/environments/shop/activity");
    await expect(page.getByTestId("change").filter({ hasText: "pgbackup" })).toBeVisible();
    await walk("environment Activity tab");
    await page.goto("/activity");
    await expect(page.getByTestId("change").filter({ hasText: "pgbackup" })).toBeVisible();
    await walk("Activity page");
    await scan(page, "Activity page with a third-party plugin");
  });
});

// Updates, rollback, settings and the proposals of a package by digest (T2). The package is `pgbackup` (the "normal" fixture, version 1.2.0 as it
// is); a version of it is the same fixture with a body that overrides what differs (see the top of web/mock/plugins.mjs).
test.describe("a new version of a third-party plugin, its settings and its proposals", () => {
  type Doc = Record<string, unknown>;
  const ELEVATED_PERM = {
    id: "callback:machines.list",
    kind: "callback",
    summary: "Asks the daemon which machines the environment has and whether each is running.",
    class: "elevated",
  };
  const SETTINGS = [
    {
      name: "workers",
      title: "Workers",
      description: "How many dumps run at once.",
      type: "int",
      default: "2",
      min: 1,
      max: 8,
    },
    { name: "mode", title: "Mode", type: "enum", default: "safe", values: ["safe", "fast"] },
    { name: "verbose", title: "Verbose log", type: "bool", default: "false" },
    { name: "label", title: "Label", type: "string", default: "", max_length: 10 },
  ];
  const c = (page: Page) => page.getByTestId("plugin-pgbackup");
  const stored = async (page: Page, doc: Doc = {}): Promise<string> =>
    ((await (await control(page, "package", { fixture: "normal", ...doc })).json()) as { digest: string }).digest;
  /** The old version runs (for all machines), as after a person turned it on. */
  const running = async (page: Page, doc: Doc = {}) => {
    const digest = await stored(page, doc);
    await control(page, "enable", {
      env: "shop",
      name: "pgbackup",
      package: digest,
      machines: { all: true, names: [] },
    });
    return digest;
  };
  const staged = async (page: Page, doc: Doc) => {
    const digest = await stored(page, doc);
    await control(page, "stage", { env: "shop", name: "pgbackup", digest });
    return digest;
  };
  const updateCalls = async (page: Page) => (await calls(page)).filter((x) => x.path.endsWith("/:update"));
  const accept = (page: Page) => c(page).getByTestId("update-accept");
  const version = (page: Page) => c(page).getByTestId("plugin-version");

  test("an update that asks for more waits: the old version runs, the lines are marked, the name is typed", async ({
    page,
    app,
  }) => {
    await running(page);
    const next = await staged(page, { version: "1.3.0", extra: [ELEVATED_PERM] });
    await app.login("/environments/shop/plugins");
    await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
    await expect(version(page)).toHaveText("1.2.0");
    const u = c(page).getByTestId("plugin-update");
    await expect(u.getByRole("heading", { name: "Update available" })).toBeVisible();
    await expect(u.getByTestId("plugin-update-widens")).toBeVisible();
    await expect(u.getByTestId("plugin-update-elevated")).toBeVisible();
    await expect(u.getByTestId("update-running")).toContainText("1.2.0");
    await expect(u.getByTestId("update-next")).toContainText("1.3.0");
    await expect(u.getByTestId("update-next")).toContainText("Acme Ltd (claimed)");
    await expect(u.getByTestId("update-keeps")).toContainText("keeps running");
    // the widening line is first, and says so in words (not by colour alone)
    const first = u.getByTestId("update-diff-line").first();
    await expect(first).toHaveAttribute("data-widens", "true");
    await expect(first).toHaveAttribute("data-field", "/permissions/callback:machines.list");
    await expect(first.getByTestId("update-diff-more")).toHaveText("More access");
    await expect(first.getByTestId("update-diff-elevated")).toHaveText("Elevated");
    await expect(u.getByTestId("update-diff-line").last()).toHaveAttribute("data-widens", "false");
    await expect(u.getByTestId("update-diff-line").last().getByTestId("update-diff-more")).toHaveCount(0);
    // the running plugin's own permissions notice is for a manifest that changed by itself: the update is its own review
    await expect(c(page).getByTestId("plugin-review")).toHaveCount(0);
    await scan(page, "a plugin with an update that asks for more");
    // Accept waits for the name; nothing is sent until then
    await expect(accept(page)).toBeDisabled();
    await expect(accept(page)).toHaveAccessibleDescription(/Type the plugin's name, pgbackup, first/);
    await u.getByTestId("update-typed-name").fill("pgbacku");
    await expect(accept(page)).toBeDisabled();
    await accept(page).click({ force: true });
    expect(await updateCalls(page)).toHaveLength(0);
    await u.getByTestId("update-typed-name").fill("pgbackup");
    await expect(accept(page)).toBeEnabled();
    await accept(page).click();
    await expect(c(page).getByTestId("plugin-update")).toHaveCount(0);
    await expect(version(page)).toHaveText("1.3.0");
    await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
    // the data is kept: its volume is still the card's note, and the toast says so
    await expect(c(page).getByTestId("plugin-data")).toContainText("wei-plugin-pgbackup");
    await expect(page.getByText(/is now version 1\.3\.0\. Its data was kept/)).toBeVisible();
    const sent = (await updateCalls(page)).at(-1)!;
    expect(sent.body).toMatchObject({ package: next });
    expect(sent.body.accept).toMatch(/^[0-9a-f]{64}$/);
    expect(sent.body.allow_downgrade).toBeUndefined();
    await expect(c(page).getByTestId("plugin-rollback")).toHaveText(/Roll back to version 1\.2\.0/);
    await scan(page, "a plugin after its update");
  });

  test("an update that only keeps or narrows needs no name, and can be discarded", async ({ page, app }) => {
    await running(page);
    await staged(page, { version: "1.2.1" });
    await app.login("/environments/shop/plugins");
    const u = c(page).getByTestId("plugin-update");
    await expect(u.getByTestId("plugin-update-widens")).toHaveCount(0);
    await expect(u.getByTestId("update-typed")).toHaveCount(0);
    await expect(u.getByTestId("update-blocked")).toHaveCount(0);
    await expect(u).toContainText("No change in what it may do.");
    await expect(accept(page)).toBeEnabled();
    await u.getByTestId("update-discard").click();
    await expect(c(page).getByTestId("plugin-update")).toHaveCount(0);
    await expect(version(page)).toHaveText("1.2.0");
    expect((await calls(page)).filter((x) => x.path.endsWith("/:discard-update"))).toHaveLength(1);
    // staged again, and accepted with one click
    await staged(page, { version: "1.2.1" });
    await expect(accept(page)).toBeEnabled();
    await accept(page).click();
    await expect(version(page)).toHaveText("1.2.1");
  });

  test("a lower version and another publisher each need their box before Accept is on", async ({ page, app }) => {
    await running(page, { version: "1.2.0" });
    await staged(page, { version: "1.1.0", publisher: "Other Co" });
    await app.login("/environments/shop/plugins");
    const u = c(page).getByTestId("plugin-update");
    const down = u.getByRole("checkbox", { name: /I mean to go to a lower version/ });
    const pub = u.getByRole("checkbox", { name: /I accept another publisher's claim/ });
    await expect(down).not.toBeChecked();
    await expect(u.getByTestId("update-block-allow_downgrade")).toContainText("lower version than the 1.2.0");
    await expect(u.getByTestId("update-block-allow_publisher_change")).toContainText("Other Co");
    await expect(u.getByTestId("update-diff-line").first()).toHaveAttribute("data-widens", "true");
    await scan(page, "an update with a lower version and another publisher");
    await expect(accept(page)).toBeDisabled();
    await down.check();
    await expect(accept(page)).toBeDisabled();
    await pub.check();
    await expect(accept(page)).toBeEnabled();
    await pub.uncheck();
    await expect(accept(page)).toBeDisabled();
    await pub.check();
    await accept(page).click();
    await expect(version(page)).toHaveText("1.1.0");
    const sent = (await updateCalls(page)).at(-1)!;
    expect(sent.body).toMatchObject({ allow_downgrade: true, allow_publisher_change: true });
    await expect(c(page).getByTestId("plugin-publisher")).toHaveText("Other Co (claimed)");
  });

  test("another file staged in place of the update is another update: what was ticked is forgotten", async ({
    page,
    app,
  }) => {
    await running(page);
    await staged(page, { version: "1.1.0" });
    await app.login("/environments/shop/plugins");
    const u = c(page).getByTestId("plugin-update");
    await u.getByRole("checkbox", { name: /lower version/ }).check();
    await expect(accept(page)).toBeEnabled();
    await staged(page, { version: "1.0.0" });
    await expect(u.getByTestId("update-next")).toContainText("1.0.0");
    await expect(u.getByRole("checkbox", { name: /lower version/ })).not.toBeChecked();
    await expect(accept(page)).toBeDisabled();
  });

  test("the text of a publisher's version, publisher and summary is text and nothing else", async ({ page, app }) => {
    await running(page);
    await staged(page, { version: "1.3.0", publisher: "<b>Evil</b>\u202e Ltd" });
    await app.login("/environments/shop/plugins");
    const u = c(page).getByTestId("plugin-update");
    await expect(u.getByTestId("update-block-allow_publisher_change")).toContainText("<b>Evil</b>\ufffd Ltd");
    await expect(u.getByTestId("update-next")).toContainText("<b>Evil</b>\ufffd Ltd (claimed)");
    expect(await u.locator("b, a, img, script").count()).toBe(0);
    expect(await u.textContent()).not.toMatch(/[\u202e\u2066\u2069]/);
  });

  test("an update that serves machines asks which, as the review of the package does", async ({ page, app }) => {
    // `tidy` serves no machine; its new version does
    const old = await stored(page, { fixture: "quiet" });
    await control(page, "enable", { env: "shop", name: "tidy", package: old });
    const digest = await stored(page, { fixture: "quiet", version: "0.4.0", serves: true });
    await control(page, "stage", { env: "shop", name: "tidy", digest });
    await app.login("/environments/shop/plugins");
    const t = page.getByTestId("plugin-tidy");
    const u = t.getByTestId("plugin-update");
    await expect(u.getByTestId("update-machines")).toBeVisible();
    await expect(t.getByTestId("update-accept")).toBeDisabled();
    await u.getByTestId("machines-all").check();
    await t.getByTestId("update-accept").click();
    await expect(t.getByTestId("plugin-scope")).toHaveText("All machines of the environment");
    expect((await updateCalls(page)).at(-1)!.body.machines).toEqual({ all: true, names: [] });
  });

  test("a new file of the name that is on offers the update, stages it and shows its review in the card", async ({
    page,
    app,
  }) => {
    await running(page);
    await app.login("/environments/shop/plugins");
    await page.getByTestId("plugin-add").click();
    const d = page.getByRole("dialog", { name: "Add a plugin" });
    await d.getByTestId("plugin-file").setInputFiles({
      name: "pgbackup-1.3.0.weiplugin",
      mimeType: "application/octet-stream",
      buffer: Buffer.from(JSON.stringify({ fixture: "normal", version: "1.3.0", memory_mib: 256 })),
    });
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
    const offer = page.getByRole("dialog", { name: "Update pgbackup?" });
    await expect(offer.getByTestId("update-offer")).toContainText("shop runs version 1.2.0");
    await scan(page, "the offer to update");
    await offer.getByRole("button", { name: "Update shop to this version" }).click();
    await expect(offer).toBeHidden();
    // nothing runs differently: staged only
    expect((await updateCalls(page)).at(-1)!.body).toEqual({ package: expect.stringMatching(/^[0-9a-f]{64}$/) });
    await expect(version(page)).toHaveText("1.2.0");
    const u = c(page).getByTestId("plugin-update");
    await expect(u.getByTestId("update-next")).toContainText("1.3.0");
    // a bigger limit widens
    await expect(u.getByTestId("update-diff-line").first()).toHaveAttribute("data-field", "/limits/memory_mib");
    await expect(u.getByTestId("update-diff-line").first().getByTestId("update-diff-more")).toBeVisible();
    // both versions are in the list of packages, with where each is on
    const rows = page.getByTestId("plugin-packages").getByTestId("package-row");
    await expect(rows).toHaveCount(2);
    await expect(rows.and(page.locator('[data-version="1.2.0"]')).getByTestId("package-on-in")).toHaveText("shop");
    await expect(rows.and(page.locator('[data-version="1.3.0"]')).getByTestId("package-on-in")).toHaveText("Nowhere");
  });

  test("the list of packages shows each version, and a version that is not on offers the update", async ({
    page,
    app,
  }) => {
    await running(page);
    await stored(page, { version: "1.3.0" });
    await app.login("/environments/shop/plugins");
    const list = page.getByTestId("plugin-packages");
    const rows = list.getByTestId("package-row");
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0).getByTestId("package-version")).toContainText("1.2.0");
    await expect(rows.nth(1).getByTestId("package-version")).toContainText("1.3.0");
    await expect(rows.nth(0).getByTestId("package-on-in")).toHaveText("shop");
    // the one that runs has no way to be turned on again; the other offers an update
    await expect(rows.nth(0).getByRole("button", { name: /Review and turn on|Update shop/ })).toHaveCount(0);
    await expect(rows.nth(1).getByRole("button", { name: /Review and turn on/ })).toHaveCount(0);
    await scan(page, "the packages of a name with two versions");
    await rows.nth(1).getByTestId("package-update").click();
    await page
      .getByRole("dialog", { name: "Update pgbackup?" })
      .getByRole("button", { name: /Update shop to this version/ })
      .click();
    await expect(c(page).getByTestId("plugin-update")).toBeVisible();
  });

  test("rolling back asks first, says the data is not rolled back, and goes to the version before", async ({
    page,
    app,
  }) => {
    await running(page);
    await staged(page, { version: "1.2.1" });
    await app.login("/environments/shop/plugins");
    await expect(c(page).getByTestId("plugin-rollback")).toHaveCount(0);
    await accept(page).click();
    await expect(version(page)).toHaveText("1.2.1");
    await c(page).getByTestId("plugin-rollback").click();
    const d = page.getByRole("dialog", { name: "Roll back pgbackup to version 1.2.0?" });
    await expect(d.getByTestId("rollback-words")).toContainText("Its data is not rolled back");
    await expect(d.getByTestId("rollback-words")).toContainText("no new review");
    await scan(page, "the rollback dialog");
    await d.getByRole("button", { name: "Cancel" }).click();
    expect((await calls(page)).filter((x) => x.path.endsWith("/:rollback"))).toHaveLength(0);
    await c(page).getByTestId("plugin-rollback").click();
    await d.getByRole("button", { name: "Roll back", exact: true }).click();
    await expect(d).toBeHidden();
    await expect(version(page)).toHaveText("1.2.0");
    await expect(c(page).getByTestId("plugin-rollback")).toHaveCount(0);
    await expect(page.getByText(/is back at version 1\.2\.0\. Its data was not rolled back/)).toBeVisible();
    // the update it came from can be had again, with its diff
    await staged(page, { version: "1.2.1" });
    await expect(c(page).getByTestId("plugin-update")).toBeVisible();
  });

  test("settings: a value out of bounds is refused by the daemon on its field, a good one is saved", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await running(page, { settings: SETTINGS });
    await app.login("/environments/shop/plugins");
    const f = c(page).getByTestId("plugin-settings");
    await expect(f.getByRole("heading", { name: "Settings" })).toBeVisible();
    // each type has its own control, with its title as the label, the description as help and the default said
    const workers = f.getByRole("spinbutton", { name: "Workers" });
    await expect(workers).toHaveValue("2");
    await expect(workers).toHaveAttribute("min", "1");
    await expect(workers).toHaveAttribute("max", "8");
    await expect(f.getByTestId("setting-field-workers")).toContainText("How many dumps run at once.");
    await expect(f.getByTestId("setting-field-workers")).toContainText("Default: 2.");
    await expect(f.getByRole("combobox", { name: "Mode" })).toHaveValue("safe");
    await expect(f.getByRole("checkbox", { name: "Verbose log" })).not.toBeChecked();
    await expect(f.getByRole("textbox", { name: "Label" })).toHaveAttribute("maxlength", "10");
    await expect(f.getByTestId("settings-restart-note")).toContainText("restarts the plugin");
    await expect(f.getByTestId("settings-reset")).toBeDisabled();
    await scan(page, "a plugin's settings");
    // out of bounds: the web UI's early word is on the field as the person types
    await workers.fill("99");
    await expect(f.getByTestId("setting-workers-error")).toHaveAttribute("data-source", "early");
    await expect(workers).toHaveAttribute("aria-invalid", "true");
    // and the daemon's own refusal replaces it when saving (the daemon is the authority)
    await f.getByTestId("settings-save").click();
    const err = f.getByTestId("setting-workers-error");
    await expect(err).toHaveAttribute("data-source", "daemon");
    await expect(err).toContainText("workers is 99, and the setting takes 1 to 8");
    await expect(workers).toHaveAttribute("aria-invalid", "true");
    await expect(workers).toHaveAccessibleDescription(/workers is 99/);
    await expect(f.getByTestId("setting-mode-error")).toHaveCount(0);
    await expect(f.getByTestId("settings-refused")).toBeVisible();
    await scan(page, "a plugin's settings, one refused");
    const put = (await calls(page)).filter((x) => x.method === "PUT" && x.path.endsWith("/settings"));
    expect(put.at(-1)!.body).toEqual({ config: { workers: "99" } });
    // a good value: saved, the field is clean, and the card shows what the daemon holds
    await workers.fill("4");
    await f.getByRole("combobox", { name: "Mode" }).selectOption("fast");
    await f.getByRole("checkbox", { name: "Verbose log" }).check();
    await f.getByRole("textbox", { name: "Label" }).fill("nightly");
    await f.getByTestId("settings-save").click();
    await expect(page.getByText(/settings saved; the plugin restarts/)).toBeVisible();
    await expect(f.getByTestId("setting-workers-error")).toHaveCount(0);
    await expect(f.getByTestId("settings-refused")).toHaveCount(0);
    expect((await calls(page)).filter((x) => x.method === "PUT" && x.path.endsWith("/settings")).at(-1)!.body).toEqual({
      config: { workers: "4", mode: "fast", verbose: "true", label: "nightly" },
    });
    await page.reload();
    const g = c(page).getByTestId("plugin-settings");
    await expect(g.getByRole("spinbutton", { name: "Workers" })).toHaveValue("4");
    await expect(g.getByRole("combobox", { name: "Mode" })).toHaveValue("fast");
    await expect(g.getByRole("checkbox", { name: "Verbose log" })).toBeChecked();
    // back to the defaults: an empty config, and every field shows its default
    await g.getByTestId("settings-reset").click();
    await expect(page.getByText(/settings are back at their defaults/)).toBeVisible();
    await expect(g.getByRole("spinbutton", { name: "Workers" })).toHaveValue("2");
    await expect(g.getByRole("combobox", { name: "Mode" })).toHaveValue("safe");
    await expect(g.getByTestId("settings-reset")).toBeDisabled();
    expect((await calls(page)).filter((x) => x.method === "PUT" && x.path.endsWith("/settings")).at(-1)!.body).toEqual({
      config: {},
    });
  });

  test("a plugin that declares no setting has no form", async ({ page, app }) => {
    const old = await stored(page, { fixture: "quiet" });
    await control(page, "enable", { env: "shop", name: "tidy", package: old });
    await app.login("/environments/shop/plugins");
    await expect(page.getByTestId("plugin-tidy").getByTestId("plugin-state")).toHaveText("Running");
    await expect(page.getByTestId("plugin-tidy").getByTestId("plugin-settings")).toHaveCount(0);
  });

  test("the publisher's words in a setting are text and nothing else", async ({ page, app }) => {
    await running(page, {
      settings: [
        {
          name: "x",
          title: "<i>Title</i>",
          description: "<script>window.__pwned=1</script>",
          type: "bool",
          default: "true",
        },
      ],
    });
    await app.login("/environments/shop/plugins");
    const f = c(page).getByTestId("plugin-settings");
    await expect(f.getByRole("checkbox", { name: "<i>Title</i>" })).toBeChecked();
    await expect(f).toContainText("<script>window.__pwned=1</script>");
    expect(await f.locator("i, script").count()).toBe(0);
    expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
  });

  test.describe("a Vagrantfile that pins a package by its digest", () => {
    const SHA = "a".repeat(64);
    const URL = "https://acme.example/pgbackup-1.2.0.weiplugin";
    const pin = (page: Page, sha256: string, url: string = URL) =>
      control(page, "proposal", { env: "shop", name: "pgbackup", package: { sha256, ...(url ? { url } : {}) } });

    test("missing: the digest and the address are shown as text, nothing is offered but Decline, and Decline works", async ({
      page,
      app,
    }) => {
      await app.login("/environments/shop/plugins");
      await pin(page, SHA);
      const n = c(page).getByTestId("plugin-proposal");
      await expect(n.getByTestId("proposal-package")).toHaveAttribute("data-state", "missing");
      await expect(n.getByTestId("proposal-package-state")).toHaveText("Package not installed");
      await expect(n.getByTestId("proposal-package-digest")).toHaveText(`sha256:${SHA}`);
      await expect(n.getByTestId("proposal-package-url")).toHaveText(URL);
      await expect(n.getByTestId("proposal-package-words")).toContainText("Nothing is fetched");
      await expect(n.getByTestId("proposal-package-words")).toContainText("Packages tab");
      // plain text: no link, nothing to review, nothing to uninstall
      expect(await c(page).locator("a").count()).toBe(0);
      await expect(c(page).getByRole("button", { name: /Review and turn on/ })).toHaveCount(0);
      await expect(c(page).getByTestId("plugin-uninstall")).toHaveCount(0);
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Off");
      await scan(page, "a proposal whose package is missing");
      await n.getByRole("button", { name: /Decline/ }).click();
      await expect(c(page)).toHaveCount(0);
      expect((await calls(page)).filter((x) => x.path.endsWith("/:decline"))).toHaveLength(1);
    });

    test("ready: the package is installed and can be reviewed and turned on; Decline works too", async ({
      page,
      app,
    }) => {
      const digest = await stored(page);
      await app.login("/environments/shop/plugins");
      await pin(page, digest, "");
      const n = c(page).getByTestId("plugin-proposal");
      await expect(n.getByTestId("proposal-package")).toHaveAttribute("data-state", "ready");
      await expect(n.getByTestId("proposal-package-state")).toHaveText("Package installed");
      await expect(n.getByTestId("proposal-package-url")).toHaveCount(0);
      await expect(n.getByRole("button", { name: /Review and turn on/ })).toBeVisible();
      await scan(page, "a proposal whose package is installed");
      await n.getByRole("button", { name: /Decline/ }).click();
      await expect(c(page).getByTestId("plugin-declined")).toBeVisible();
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Off");
    });

    test("ready: reviewing and turning on sends the pinned digest", async ({ page, app }) => {
      const digest = await stored(page);
      await app.login("/environments/shop/plugins");
      await pin(page, digest);
      await c(page)
        .getByTestId("plugin-proposal")
        .getByRole("button", { name: /Review and turn on/ })
        .click();
      const d = page.getByRole("dialog", { name: "Review pgbackup" });
      await d.getByTestId("machines-all").check();
      await d.getByRole("button", { name: "Accept and turn on", exact: true }).click();
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
      await expect(c(page).getByTestId("plugin-proposal")).toHaveCount(0);
      await expect(c(page).getByTestId("plugin-other-build")).toHaveCount(0);
    });

    test("other build: the plugin is on from another file; nothing changes until the person acts, and Decline works", async ({
      page,
      app,
    }) => {
      await running(page);
      await app.login("/environments/shop/plugins");
      await pin(page, SHA);
      const n = c(page).getByTestId("plugin-other-build");
      await expect(n.getByTestId("proposal-package")).toHaveAttribute("data-state", "other_build");
      await expect(n.getByTestId("proposal-package-state")).toHaveText("On from another build");
      await expect(n.getByTestId("proposal-package-words")).toContainText("Nothing changes until you act");
      await expect(n.getByTestId("proposal-package-digest")).toHaveText(`sha256:${SHA}`);
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
      await expect(version(page)).toHaveText("1.2.0");
      await scan(page, "a plugin on from another build than the Vagrantfile pins");
      await n.getByRole("button", { name: /Decline/ }).click();
      await expect(c(page).getByTestId("plugin-other-build")).toHaveCount(0);
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
      expect((await calls(page)).filter((x) => x.path.endsWith("/:decline"))).toHaveLength(1);
    });

    // The tray card says what is true of the proposal in each state, not that "it is off" for all of them.
    const tray = (page: Page) => page.getByTestId("requests-tray").getByTestId("plugin-proposal-card");

    test("tray, missing: the card says the package is not installed, that where to get it is the project's business, and how to install it", async ({
      page,
      app,
    }) => {
      await app.login("/environments/shop/plugins");
      await pin(page, SHA);
      const pc = tray(page);
      await expect(pc).toBeVisible();
      await expect(pc).toContainText("pins a package that is not installed on this computer");
      await expect(pc).not.toContainText("lists this plugin");
      await expect(pc.getByTestId("plugin-proposal-next")).toContainText("Nothing is fetched");
      await expect(pc.getByTestId("plugin-proposal-next")).toContainText("project's business");
      await expect(pc.getByTestId("plugin-proposal-next")).toContainText("wei plugin install FILE");
      await expect(pc.getByTestId("plugin-proposal-next")).toContainText("Add plugin");
      await expect(pc.getByTestId("plugin-proposal-pin")).toHaveAttribute("data-state", "missing");
      await expect(pc.getByTestId("plugin-proposal-pin")).toContainText(`sha256:${SHA.slice(0, 12)}`);
      await expect(pc.getByTestId("plugin-proposal-url")).toHaveText(URL);
      // the address is the project's words: text, not a link; nothing offers to review what is not there
      await expect(pc.getByRole("link", { name: /Review what it requires/ })).toHaveCount(0);
      await expect(pc.getByRole("link", { name: /Open the Plugins tab/ })).toHaveAttribute(
        "href",
        "/environments/shop/plugins",
      );
      expect(await pc.locator("a").count()).toBe(1);
      await expect(page.getByTestId("requests-announcer")).toContainText("not installed");
      await scan(page, "requests tray, a pinned package that is not installed");
    });

    test("tray, ready: the card says the package is installed and can be reviewed and turned on", async ({
      page,
      app,
    }) => {
      const digest = await stored(page);
      await app.login("/environments/shop/plugins");
      await pin(page, digest, "");
      const pc = tray(page);
      await expect(pc).toBeVisible();
      await expect(pc).toContainText("pins a package that is installed");
      await expect(pc).toContainText("stays off until you turn it on");
      await expect(pc.getByTestId("plugin-proposal-pin")).toHaveAttribute("data-state", "ready");
      await expect(pc.getByTestId("plugin-proposal-url")).toHaveCount(0);
      await expect(pc.getByRole("link", { name: /Review what it requires/ })).toBeVisible();
      await scan(page, "requests tray, a pinned package that is installed");
    });

    test("tray, other build: the card says the plugin is on from another build, nothing changes by itself, and does not say it is off", async ({
      page,
      app,
    }) => {
      await running(page);
      await app.login("/environments/shop/plugins");
      await pin(page, SHA);
      const pc = tray(page);
      await expect(pc).toBeVisible();
      await expect(pc).toContainText("pins another build of this plugin than the one that is on");
      await expect(pc).toContainText("Nothing changes by itself");
      await expect(pc).not.toContainText("It is off");
      await expect(pc.getByTestId("plugin-proposal-next")).toContainText("pinned digest");
      await expect(pc.getByTestId("plugin-proposal-pin")).toHaveAttribute("data-state", "other_build");
      await expect(pc.getByRole("link", { name: /Review what it requires/ })).toHaveCount(0);
      await scan(page, "requests tray, a plugin on from another build");
      await pc.getByRole("button", { name: /Decline/ }).click();
      await expect(pc).toHaveCount(0);
      await expect(c(page).getByTestId("plugin-state")).toHaveText("Running");
    });

    test("the publisher's words in the pin's address are text in the tray too", async ({ page, app }) => {
      await app.login("/environments/shop/plugins");
      await pin(page, SHA, "https://acme.example/<img src=x onerror=alert(1)>.weiplugin");
      const pc = tray(page);
      await expect(pc.getByTestId("plugin-proposal-url")).toContainText("<img src=x onerror=alert(1)>");
      expect(await pc.locator("img").count()).toBe(0);
    });
  });

  test("an update that drops settings names them (never the values) before it is accepted", async ({ page, app }) => {
    await running(page, { settings: SETTINGS });
    await app.login("/environments/shop/plugins");
    const f = c(page).getByTestId("plugin-settings");
    await f.getByRole("spinbutton", { name: "Workers" }).fill("8");
    await f.getByRole("combobox", { name: "Mode" }).selectOption("fast");
    await f.getByRole("textbox", { name: "Label" }).fill("s3cretvalu");
    await f.getByTestId("settings-save").click();
    await expect(page.getByText(/settings saved; the plugin restarts/)).toBeVisible();
    // 1.3.0 takes 1 to 4 workers (8 no longer fits), no longer declares mode, and still takes label (kept)
    await staged(page, {
      version: "1.3.0",
      settings: [
        { ...SETTINGS[0], max: 4 },
        { name: "label", title: "Label", type: "string", default: "", max_length: 10 },
      ],
    });
    const d = c(page).getByTestId("plugin-update").getByTestId("update-dropped-settings");
    await expect(d).toContainText("drops settings you set");
    await expect(d).toContainText("The values are not shown here");
    await expect(d.getByTestId("update-dropped-setting")).toHaveText(["mode", "workers"]);
    await expect(d).not.toContainText("s3cretvalu");
    await expect(d).not.toContainText("fast");
    await scan(page, "an update that drops settings");
    await accept(page).click();
    await expect(version(page)).toHaveText("1.3.0");
    await expect(c(page).getByTestId("plugin-update")).toHaveCount(0);
  });

  test("an update that drops no setting says nothing about settings", async ({ page, app }) => {
    await running(page, { settings: SETTINGS });
    await staged(page, { version: "1.3.0", settings: SETTINGS });
    await app.login("/environments/shop/plugins");
    await expect(c(page).getByTestId("plugin-update")).toBeVisible();
    await expect(c(page).getByTestId("update-dropped-settings")).toHaveCount(0);
  });
});

test.describe("who signed a package, the trust list and addresses", () => {
  const ACME_KEY = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAcmeAcmeAcmeAcmeAcmeAcmeAcmeAcmeAcmeAcmeAcm";
  const ACME_FPR = "SHA256:Zk2c9yH0m3QfR1b7nWJxv4oLdE8pTuA5sG6iXqYh1aU";
  const file = (doc: Record<string, unknown>) => ({
    name: `${doc.fixture}.weiplugin`,
    mimeType: "application/octet-stream",
    buffer: Buffer.from(JSON.stringify(doc)),
  });
  const addDialog = (page: Page) => page.getByRole("dialog", { name: "Add a plugin" });
  async function upload(page: Page, doc: Record<string, unknown>) {
    await page.getByTestId("plugin-add").click();
    const d = addDialog(page);
    await d.getByTestId("plugin-file").setInputFiles(file(doc));
    await d.getByRole("button", { name: "Add plugin", exact: true }).click();
  }
  async function trust(page: Page, name: string, key = ACME_KEY) {
    await page.getByTestId("trust-add").click();
    const d = page.getByRole("dialog", { name: "Trust a publisher's key" });
    await d.getByTestId("trust-name").fill(name);
    await d.getByTestId("trust-key").fill(key);
    await d.getByRole("button", { name: "Trust this key" }).click();
    await expect(d).toBeHidden();
  }

  test("a key nobody listed is shown as such, and trusting it names it everywhere", async ({ page, app, allow }) => {
    allow.console.push(/409/);
    await app.login("/environments/shop/plugins");
    await upload(page, { fixture: "normal", signer: "acme" });
    const d = page.getByRole("dialog", { name: "Review pgbackup" });
    const signer = d.getByTestId("review-signer");
    await expect(signer).toHaveAttribute("data-signature", "unknown");
    await expect(signer).toContainText("Signed by a key that is not on your trust list");
    await expect(signer.getByTestId("signer-key")).toHaveText(`ssh-ed25519 ${ACME_FPR}`);
    await expect(signer.getByTestId("signer-note")).toContainText("counts for no more than no signature");
    await scan(page, "review of a package signed by an unlisted key");
    await page.keyboard.press("Escape");
    await expect(d).toBeHidden();
    const row = page.getByTestId("package-row");
    await expect(row.getByTestId("plugin-signer")).toHaveText("signed by an unlisted key");

    await expect(page.getByTestId("trust-empty")).toBeVisible();
    await trust(page, "acme");
    await expect(page.getByTestId("trust-row")).toHaveCount(1);
    await expect(page.getByTestId("trust-row-name")).toHaveText("acme");
    await expect(page.getByTestId("trust-row-fingerprint")).toContainText(ACME_FPR);
    await expect(page.getByTestId("trust-row-comment")).toHaveText("acme release key");
    await scan(page, "the trust list");
    // the package that was staged is shown under the name, in the list and in its review
    await expect(row.getByTestId("plugin-signer")).toHaveText("signed by acme");
    await row.getByRole("button", { name: /Review and turn on/ }).click();
    const again = page.getByRole("dialog", { name: "Review pgbackup" }).getByTestId("review-signer");
    await expect(again).toHaveAttribute("data-signature", "trusted");
    await expect(again).toContainText("Signed by acme (a key on your trust list)");
    await expect(again.getByTestId("signer-comment")).toContainText("key comment: acme release key");
    await page.keyboard.press("Escape");

    // adding it again is refused naming the field; removing it makes the package an unlisted one again
    await page.getByTestId("trust-add").click();
    const t = page.getByRole("dialog", { name: "Trust a publisher's key" });
    await t.getByTestId("trust-name").fill("again");
    await t.getByTestId("trust-key").fill(ACME_KEY);
    await t.getByRole("button", { name: "Trust this key" }).click();
    await expect(t.getByTestId("trust-key-error")).toContainText("listed already");
    await page.keyboard.press("Escape");
    await page
      .getByTestId("trust-row")
      .getByRole("button", { name: /Remove/ })
      .click();
    await page
      .getByRole("dialog", { name: /Stop trusting acme/ })
      .getByRole("button", { name: "Stop trusting" })
      .click();
    await expect(page.getByTestId("trust-row")).toHaveCount(0);
    await expect(row.getByTestId("plugin-signer")).toHaveText("signed by an unlisted key");
  });

  test("a key that is not an Ed25519 public key line is told so before anything is sent", async ({ page, app }) => {
    await app.login("/environments/shop/plugins");
    await page.getByTestId("trust-add").click();
    const d = page.getByRole("dialog", { name: "Trust a publisher's key" });
    await d.getByTestId("trust-name").fill("x");
    await d.getByTestId("trust-key").fill("-----BEGIN PRIVATE KEY-----");
    await expect(d.getByTestId("trust-key-error")).toContainText("not an OpenSSH public key");
    await expect(d.getByRole("button", { name: "Trust this key" })).toBeDisabled();
    expect((await calls(page)).filter((x) => x.path === "/plugin-trust")).toHaveLength(0);
  });

  test("a daemon that takes only signed packages refuses the others, naming the signature", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/403/);
    await control(page, "scenario", { require_signature: true });
    await app.login("/environments/shop/plugins");
    await upload(page, { fixture: "normal" });
    await expect(addDialog(page).getByRole("alert")).toContainText("/plugin.sig");
    await page.keyboard.press("Escape");
    await upload(page, { fixture: "normal", signer: "acme" });
    await expect(addDialog(page).getByRole("alert")).toContainText("not on the trust list");
    await page.keyboard.press("Escape");
    await trust(page, "acme");
    await upload(page, { fixture: "normal", signer: "acme" });
    await expect(page.getByRole("dialog", { name: "Review pgbackup" })).toBeVisible();
  });

  test("an address is offered only when the daemon lists some, and the daemon fetches it by its digest", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/403/, /400/);
    await app.login("/environments/shop/plugins");
    await page.getByTestId("plugin-add").click();
    await expect(addDialog(page).getByTestId("plugin-from")).toHaveCount(0);
    await expect(addDialog(page).getByTestId("plugin-url")).toHaveCount(0);
    await page.keyboard.press("Escape");

    await control(page, "scenario", {
      sources: ["file", "url"],
      url_allow: ["https://plugins.example.com/**", "https://private.example.com/**"],
    });
    await page.reload();
    await page.getByTestId("plugin-add").click();
    const d = addDialog(page);
    await d.getByTestId("plugin-from-url").check();
    await expect(d.getByTestId("plugin-file")).toHaveCount(0);
    const send = d.getByRole("button", { name: "Add plugin", exact: true });
    await expect(send).toBeDisabled();
    await d.getByTestId("plugin-url").fill("http://plugins.example.com/normal.weiplugin");
    await expect(d.getByTestId("plugin-url-error")).toContainText("Only https");
    await d.getByTestId("plugin-url").fill("https://plugins.example.com/normal.weiplugin");
    await expect(send).toBeDisabled(); // the digest is needed for an address
    const digest = createHash("sha256")
      .update(JSON.stringify({ fixture: "normal" }))
      .digest("hex");
    await d.getByTestId("plugin-url-sha").fill(digest);
    await expect(send).toBeEnabled();
    await scan(page, "the Add dialog, from an address");
    // refused: an address that resolves to a private one, and a file that is not the one pinned
    await d.getByTestId("plugin-url").fill("https://private.example.com/normal.weiplugin");
    await send.click();
    await expect(d.getByTestId("plugin-url-error")).toContainText("private");
    await d.getByTestId("plugin-url").fill("https://plugins.example.com/normal.weiplugin");
    await d.getByTestId("plugin-url-sha").fill("0".repeat(64));
    await send.click();
    await expect(d.getByTestId("plugin-sha-error").first()).toBeVisible();
    await d.getByTestId("plugin-url-sha").fill(digest);
    await send.click();
    await expect(page.getByRole("dialog", { name: "Review pgbackup" })).toBeVisible();
    const fetched = (await calls(page)).filter((x) => x.path === "/plugin-packages/:fetch");
    expect(fetched.at(-1)!.body).toEqual({ url: "https://plugins.example.com/normal.weiplugin", sha256: digest });
    expect((await calls(page)).filter((x) => x.path === "/plugin-packages")).toHaveLength(0);
  });

  test("an update signed by another key is blocked, naming the signature, and says who signed each", async ({
    page,
    app,
  }) => {
    const stored = async (doc: Record<string, unknown>) =>
      ((await (await control(page, "package", doc)).json()) as { digest: string }).digest;
    const v1 = await stored({ fixture: "normal", signer: "acme" });
    await control(page, "enable", { env: "shop", name: "pgbackup", package: v1, machines: { all: true, names: [] } });
    const v2 = await stored({ fixture: "normal", version: "1.3.0", signer: "rival" });
    await control(page, "stage", { env: "shop", name: "pgbackup", digest: v2 });
    await app.login("/environments/shop/plugins");
    const u = page.getByTestId("plugin-pgbackup").getByTestId("plugin-update");
    await expect(u.getByTestId("update-running-signature")).toHaveAttribute("data-signature", "unknown");
    await expect(u.getByTestId("update-next-signature")).toHaveAttribute("data-signature", "unknown");
    await expect(u.getByTestId("update-running-signature")).toContainText("SHA256:Zk2c9yH0");
    await expect(u.getByTestId("update-next-signature")).toContainText("SHA256:Qw7eR3tY");
    await expect(u.getByTestId("update-blocked")).toContainText("I accept a package signed by another key, or by none");
    await expect(u.getByTestId("update-blocked")).toContainText("signed by the key SHA256:Qw7eR3tY");
    await expect(u.getByTestId("update-accept")).toBeDisabled();
    await u.getByTestId("update-block-allow_publisher_change").check();
    await expect(u.getByTestId("update-accept")).toBeEnabled();
    await scan(page, "an update signed by another key");
  });
});

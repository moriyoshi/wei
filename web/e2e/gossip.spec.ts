import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Gossip tab of the environment page and the push cards of the tray, against the mock (web/mock/gossip.mjs). The tab is there while the
// plugin is on; a person adds a remote, sets its credential, edits its rules, fetches it, asks for a push and answers the card.
const post = (page: Page, path: string, data: Record<string, unknown> = {}) => page.request.post(path, { data });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/gossip/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const REMOTE = {
  name: "origin",
  url: "https://git.example.org/team/shop.git",
  credential: { kind: "basic", user: "ci", set: true },
  fetch: { enabled: false },
  committer: { name: "Wei Bot", email: "bot@example.org" },
  push: [{ machine: "web", to: "wei/*", action: "allow", sign: "resign" }],
  last_fetch: { at: new Date(Date.now() - 600_000).toISOString(), ok: true, refs: 3, by: "daemon" },
};
const on = async (page: Page) => {
  await post(page, "/__mock/plugins/scenario", { gossip: true });
  await post(page, "/__mock/plugins/enable", { env: "shop", name: "gossip" });
};
const branch = (page: Page, machine: string) =>
  page.locator(`[data-testid="gossip-branch"][data-machine="${machine}"]`).filter({ hasText: "feature" });
const openTray = (page: Page) => page.getByRole("button", { name: /Requests from machines: \d+ waiting/ }).click();

test.beforeEach(async ({ app }) => app.reset());

test.describe("the Gossip tab", () => {
  test("is not there while the plugin is off, and its address leads to the first tab", async ({ page, app }) => {
    await app.login("/environments/shop");
    await expect(page.getByRole("tab", { name: "Plugins" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Gossip" })).toHaveCount(0);
    await page.goto("/environments/shop/gossip");
    await expect(page).toHaveURL(/\/environments\/shop$/);
  });

  test("shows the machines' branches, and their history and change", async ({ page, app }) => {
    await on(page);
    await app.login("/environments/shop");
    await page.getByRole("tab", { name: "Gossip" }).click();
    await expect(page).toHaveURL(/\/environments\/shop\/gossip$/);
    await expect(page.getByRole("heading", { level: 2, name: "Gossip" })).toBeVisible();
    await expect(page.getByTestId("gossip-leaf")).toHaveText("Certificate valid");
    const rows = page.getByTestId("gossip-branch");
    await expect(rows.first()).toBeVisible();
    await expect(page.getByTestId("gossip-branch").filter({ hasText: "web" }).first()).toContainText("Add the feature");
    await scan(page, "environment Gossip tab");
    await rows
      .first()
      .getByRole("button", { name: /History/ })
      .click();
    const d = page.getByRole("dialog");
    await expect(d.getByTestId("gossip-log-commit")).toHaveCount(2);
    await d.getByText("What the latest commit changes").click();
    await expect(d.getByTestId("gossip-diff")).toContainText("+// a line a machine added");
    await scan(page, "history dialog");
    await d.getByRole("button", { name: "Close" }).click();
    await expect(d).toHaveCount(0);
  });

  test("says the Git URLs the machines use, with the port setting", async ({ page, app }) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", { env: "shop", port: 9000 });
    await app.login("/environments/shop/gossip");
    const urls = page.getByTestId("gossip-urls");
    await expect(urls.getByTestId("gossip-url-fetch")).toHaveText("https://gossip.shop.wei.internal:9000/all.git");
    await expect(urls.getByTestId("gossip-url-push")).toHaveText("https://gossip.shop.wei.internal:9000/me.git");
    await expect(urls).toContainText("You have no Git URL");
    await expect(urls.getByRole("button", { name: "Copy the fetch URL" })).toBeVisible();
    await scan(page, "environment Gossip tab with the URLs");
  });

  test("adds a remote, refuses what the daemon refuses naming the field, and sets the credential without showing it", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 400/);
    await on(page);
    await app.login("/environments/shop/gossip");
    await expect(page.getByTestId("gossip-remotes")).toContainText("No remote yet");
    await page.getByTestId("gossip-remote-add").click();
    const d = page.getByRole("dialog", { name: "Add a remote" });
    await d.locator("#gr-add-name").fill("origin");
    await d.locator("#gr-add-url").fill("http://git.example.org/x.git");
    await d.getByRole("button", { name: "Add the remote" }).click();
    await expect(d).toContainText("is not https");
    await expect(d.locator("#gr-add-url")).toHaveAttribute("aria-invalid", "true");
    await d.locator("#gr-add-url").fill("https://git.example.org/team/shop.git");
    // A rule that lets a push go says how it is signed, before anything is asked of the daemon.
    await d.getByTestId("gossip-rule-add").click();
    await d.getByLabel("Then").selectOption("allow");
    await d.getByRole("button", { name: "Add the remote" }).click();
    await expect(d).toContainText("says how the commits are signed");
    await d.getByLabel("Sign", { exact: true }).selectOption("resign");
    await d.getByRole("button", { name: "Add the remote" }).click();
    await expect(d).toContainText("need the committer's name and address");
    await d.locator("#gr-add-cname").fill("Wei Bot");
    await d.locator("#gr-add-cemail").fill("bot@example.org");
    await d.getByRole("button", { name: "Add the remote" }).click();
    await expect(d).toHaveCount(0);
    const row = page.getByTestId("gossip-remote-row");
    await expect(row).toContainText("origin");
    await expect(row).toContainText("git.example.org");
    await expect(row.getByTestId("gossip-credential")).toContainText("None: a push needs one");
    await row.getByRole("button", { name: /Credential/ }).click();
    const c = page.getByRole("dialog", { name: "Credential of origin" });
    await c.getByLabel("User name").fill("ci");
    await c.getByLabel("Token or password").fill("s3cret-token-value");
    await scan(page, "credential dialog");
    await c.getByRole("button", { name: "Save the credential" }).click();
    await expect(c).toHaveCount(0);
    await expect(row.getByTestId("gossip-credential")).toContainText("A token for the user ci");
    // Nothing of the secret is on the page or in what the page was told.
    await expect(page.locator("body")).not.toContainText("s3cret-token-value");
    const made = await calls(page);
    const add = made.find(
      (x) => x.method === "POST" && x.path.endsWith("/gossip/remotes") && x.body.name === "origin" && x.body.committer,
    );
    expect(add!.body.push).toEqual([{ action: "allow", sign: "resign" }]);
    expect(JSON.stringify(made)).not.toContain("s3cret-token-value");
  });

  test("fetches a remote and says what a failure was", async ({ page, app }) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", { env: "shop", remotes: [REMOTE] });
    await app.login("/environments/shop/gossip");
    const row = page.getByTestId("gossip-remote-row");
    await expect(row.getByTestId("gossip-fetch-words")).toContainText("3 refs");
    await row.getByRole("button", { name: /Fetch/ }).click();
    await expect(row.getByTestId("gossip-fetch-words")).toContainText("4 refs");
    await post(page, "/__mock/gossip/scenario", { fetch_error: "the host refused the connection" });
    await row.getByRole("button", { name: /Fetch/ }).click();
    await expect(row.getByTestId("gossip-fetch-words")).toContainText("Failed");
    await expect(row.getByTestId("gossip-fetch-words")).toContainText("the host refused the connection");
  });

  test("edits the rules in order and tries a push against the saved ones", async ({ page, app }) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", { env: "shop", remotes: [REMOTE] });
    await app.login("/environments/shop/gossip");
    await page.getByRole("button", { name: /Edit.*origin/ }).click();
    const d = page.getByRole("dialog", { name: "Edit origin" });
    await expect(d.getByTestId("gossip-rule")).toHaveCount(1);
    await expect(d.getByTestId("gossip-rule").first()).toContainText("machine web to wei/*: lets it go, re-signed");
    await d.getByTestId("gossip-rule-add").click();
    await d.getByTestId("gossip-rule").nth(1).getByLabel("Machine", { exact: true }).fill("db");
    await d.getByTestId("gossip-rule").nth(1).getByLabel("Then").selectOption("deny");
    await d.getByRole("button", { name: "Move up rule 2" }).click();
    await expect(d.getByTestId("gossip-rule").first()).toContainText("machine db");
    await scan(page, "edit remote dialog");
    await d.getByText("Try a push against the saved rules").click();
    await d.getByLabel("Machine", { exact: true }).last().selectOption("web");
    await d.getByRole("button", { name: "Ask", exact: true }).click();
    await expect(d.getByTestId("gossip-policy-answer")).toContainText("It goes without asking");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toHaveCount(0);
    const put = (await calls(page)).find((x) => x.method === "PUT" && x.path.endsWith("/remotes/origin"));
    expect(put!.body.push.map((r: any) => r.machine)).toEqual(["db", "web"]);
  });

  test("a proposal of the Vagrantfile is applied only when the person accepts what they saw", async ({ page, app }) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", {
      env: "shop",
      proposals: [
        {
          name: "upstream",
          url: "https://git.example.org/team/shop.git",
          fetch: { enabled: true, every_seconds: 3600 },
          push: [{ action: "ask" }],
          digest: "d1gest-0001",
          change: "new",
          changes: ["a new remote"],
          state: "pending",
        },
      ],
    });
    await app.login("/environments/shop/gossip");
    const card = page.getByTestId("gossip-proposal");
    await expect(card).toContainText("Proposed by the Vagrantfile");
    await expect(card.getByTestId("gossip-proposal-url")).toHaveText("https://git.example.org/team/shop.git");
    await expect(card).toContainText("Nothing of it is in force");
    await scan(page, "proposal");
    await card.getByRole("button", { name: "Accept the remote" }).click();
    await expect(card).toHaveCount(0);
    await expect(page.getByTestId("gossip-remote-row")).toContainText("From the Vagrantfile");
    expect(
      (await calls(page)).some((x) => x.path.endsWith("/proposals/upstream") && x.body?.digest === "d1gest-0001"),
    ).toBe(true);
  });
});

test.describe("a push", () => {
  const seed = async (page: Page) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", { env: "shop", remotes: [{ ...REMOTE, push: [] }] });
  };

  test("is asked for from a branch, waits in the tray, and goes when the person approves", async ({ page, app }) => {
    await seed(page);
    await app.login("/environments/shop/gossip");
    const row = branch(page, "web");
    await row.getByRole("button", { name: /Push/ }).click();
    const d = page.getByRole("dialog", { name: /Push/ });
    await expect(d.getByLabel("Branch on the remote")).toHaveValue(/^wei\//);
    await d.getByLabel("Branch on the remote").fill("wei/feature");
    await d.getByRole("button", { name: "Ask to push" }).click();
    await expect(d).toHaveCount(0);
    // The record waits for a person: its card is in the tray.
    const tray = page.getByTestId("requests-tray");
    await expect(tray).toBeVisible();
    const card = tray.getByTestId("gossip-push-card");
    await expect(card).toContainText("would push");
    await expect(card).toContainText("wei/feature");
    await expect(card.getByTestId("gossip-push-size")).toContainText("2 commits");
    await expect(card.getByTestId("gossip-push-signing")).toContainText("Wei Bot");
    await expect(page.getByTestId("gossip-pushes")).toContainText("Waiting for you");
    expect(await clippedContent(page)).toEqual([]);
    await scan(page, "a push card in the tray");
    await card.getByRole("button", { name: /Approve/ }).click();
    await expect(card).toHaveCount(0);
    await expect(page.getByTestId("gossip-push-row").first()).toHaveAttribute("data-state", /running|pushed/);
    await expect(page.getByTestId("gossip-push-row").first()).toHaveAttribute("data-state", "pushed");
    await expect(page.getByTestId("gossip-push-row").first()).toContainText("signed");
    const decision = (await calls(page)).find((x) => x.path.endsWith("/decision"));
    expect(decision!.body).toEqual({ decision: "approve" });
  });

  test("a card that a machine raised shows the flags by file and kind, and declining sends nothing", async ({
    page,
    app,
  }) => {
    await seed(page);
    await post(page, "/__mock/gossip/push", {
      env: "shop",
      remote: "origin",
      machine: "db",
      ref: "refs/heads/db/secrets",
      to: "wei/db-secrets",
      force: true,
      protected: true,
      preview: {
        commits: 3,
        fast_forward: false,
        flags: [
          { kind: "private-key", file: "keys/deploy_ed25519" },
          { kind: "secret-file", file: ".env" },
        ],
      },
    });
    await app.login("/environments/shop");
    // What waited before the window opened does not open the tray: the shield counts it.
    const shield = page.getByRole("button", { name: "Requests from machines: 1 waiting" });
    await expect(shield).toBeVisible();
    await expect(page.getByTestId("requests-tray")).toHaveCount(0);
    await shield.click();
    const card = page.getByTestId("gossip-push-card");
    await expect(card).toBeVisible();
    await expect(card.getByTestId("gossip-push-flags")).toContainText("a private key in keys/deploy_ed25519");
    await expect(card.getByTestId("gossip-push-flags")).toContainText("a file that is usually secret in .env");
    await expect(card).toContainText("Force push");
    await expect(card).toContainText("Protected branch");
    await card.getByRole("button", { name: /Decline/ }).click();
    await expect(card).toHaveCount(0);
    expect((await calls(page)).find((x) => x.path.endsWith("/decision"))!.body).toEqual({ decision: "decline" });
  });

  test("a card that arrives while the page is open opens the tray and is announced once", async ({ page, app }) => {
    await seed(page);
    await app.login("/environments/shop");
    await expect(page.getByRole("button", { name: /Requests from machines/ })).toHaveCount(0);
    await post(page, "/__mock/gossip/push", {
      env: "shop",
      remote: "origin",
      machine: "web",
      ref: "refs/heads/feature",
      to: "wei/feature",
    });
    const card = page.getByTestId("requests-tray").getByTestId("gossip-push-card");
    await expect(card).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("requests-announcer")).toContainText(
      "web of shop would push refs/heads/feature to origin",
    );
    await expect(page.getByRole("button", { name: "Requests from machines: 1 waiting" })).toBeVisible();
  });

  test("a rule that refuses it says so at once, and nothing waits", async ({ page, app }) => {
    await on(page);
    await post(page, "/__mock/gossip/seed", {
      env: "shop",
      remotes: [{ ...REMOTE, push: [{ machine: "web", action: "deny" }] }],
    });
    await app.login("/environments/shop/gossip");
    await branch(page, "web").getByRole("button", { name: /Push/ }).click();
    const d = page.getByRole("dialog", { name: /Push/ });
    await d.getByRole("button", { name: "Ask to push" }).click();
    await expect(d.getByTestId("gossip-push-said")).toContainText("Refused by a rule");
    await d.getByRole("button", { name: "Close" }).click();
    await expect(page.getByTestId("gossip-push-card")).toHaveCount(0);
    await expect(page.getByTestId("gossip-push-row").first()).toHaveAttribute("data-state", "denied");
  });

  test("a push that fails says why, and the history keeps it", async ({ page, app }) => {
    await seed(page);
    await post(page, "/__mock/gossip/scenario", { push_error: "the remote refused the push" });
    await post(page, "/__mock/gossip/push", {
      env: "shop",
      remote: "origin",
      machine: "web",
      ref: "refs/heads/feature",
      to: "wei/feature",
    });
    await app.login("/environments/shop/gossip");
    await openTray(page);
    await page
      .getByTestId("gossip-push-card")
      .getByRole("button", { name: /Approve/ })
      .click();
    const row = page.getByTestId("gossip-push-row").first();
    await expect(row).toHaveAttribute("data-state", "failed");
    await expect(row).toContainText("the remote refused the push");
  });

  test("the card fits a narrow window", async ({ page, app }) => {
    await seed(page);
    await post(page, "/__mock/gossip/push", {
      env: "shop",
      remote: "origin",
      machine: "web",
      ref: "refs/heads/a-very-long-branch-name-that-goes-on-and-on/with/many/parts/and-more",
      to: "wei/a-very-long-branch-name-that-goes-on-and-on/with/many/parts/and-more",
      flags: [{ kind: "token", file: "some/very/deep/directory/structure/with/a/long/file-name.config.yaml" }],
    });
    await page.setViewportSize({ width: 360, height: 760 });
    await app.login("/environments/shop/gossip");
    await openTray(page);
    await expect(page.getByTestId("gossip-push-card")).toBeVisible();
    expect(await clippedContent(page)).toEqual([]);
    await scan(page, "gossip at a narrow width");
  });
});

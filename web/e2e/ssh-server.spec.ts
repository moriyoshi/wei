import { test, expect } from "./fixtures";

// The SSH pane follows the machine's `ssh` (the daemon's word on whether the guest has an SSH server), live.

test.beforeEach(async ({ app }) => app.reset());

const MACHINE = "/environments/shop/machines/web";
const say = (app: { request: import("@playwright/test").APIRequestContext }, ssh: object | null) =>
  app.request.post("/__mock/ssh", {
    data: { env: "shop", machine: "web", ssh },
  });

test("a machine with no SSH server says so, and shows the details when the server appears, by itself", async ({
  page,
  app,
}) => {
  await say(app, {
    server: false,
    state: "absent",
    watching: true,
    detail: "the guest has no SSH server (sshd is not installed)",
  });
  await app.login(MACHINE);
  const none = page.getByTestId("ssh-no-server");
  await expect(none).toHaveText("No SSH server in the machine yet. Install and start sshd; wei picks it up by itself.");
  await expect(page.getByRole("button", { name: "Download private key" })).toHaveCount(0);

  // sshd was installed and started in the machine: the page is told, and nobody reloads it
  await say(app, { server: true, state: "running", watching: true });
  await expect(none).toHaveCount(0);
  await expect(page.getByText("ssh -i shop-web.key -p")).toBeVisible();
});

test("a server that stopped is said to be stopped, and the details give way to it", async ({ page, app }) => {
  await app.login(MACHINE);
  await expect(page.getByText("ssh -i shop-web.key -p")).toBeVisible();
  await say(app, {
    server: false,
    state: "stopped",
    watching: true,
    detail: "installed but isn't running",
  });
  await expect(page.getByTestId("ssh-no-server")).toHaveText(
    "The SSH server in the machine isn't running. Start it; wei notices by itself.",
  );
  await expect(page.getByText("ssh -i shop-web.key -p")).toHaveCount(0);
});

test("a machine whose agent does not watch says to run Provision", async ({ page, app }) => {
  await say(app, {
    server: false,
    state: "absent",
    watching: false,
    detail: "no sshd",
  });
  await app.login(MACHINE);
  await expect(page.getByTestId("ssh-no-server")).toHaveText(
    "No SSH server in the machine. Install and start sshd, then run Provision to look for it.",
  );
});

// The private key is a secret: the details come without it, and it is asked for only when it is downloaded.

const sshPane = (page: import("@playwright/test").Page) => page.getByRole("region", { name: "SSH" });

test("the connection details show at once, each copy button has its own words, and no key is asked for", async ({
  page,
  app,
}) => {
  const asked: string[] = [];
  page.on("request", (r) => {
    if (/\/ssh-(config|key)$/.test(new URL(r.url()).pathname)) asked.push(new URL(r.url()).pathname.split("/").pop()!);
  });
  await app.login(MACHINE);
  const pane = sshPane(page);
  await expect(pane.getByText("ssh -i shop-web.key -p")).toBeVisible();
  await expect(pane.getByText("Host", { exact: true })).toBeVisible();
  await expect(pane.getByText("vagrant", { exact: true })).toBeVisible();
  await expect(pane.getByRole("button", { name: "Copy command" })).toHaveCount(1);
  await expect(pane.getByRole("button", { name: "Copy ssh config" })).toHaveCount(1);
  // what a person sees on the buttons tells them apart, and the accessible name holds the visible text
  await expect(pane.getByRole("button", { name: "Copy command" })).toContainText("Copy command");
  await expect(pane.getByRole("button", { name: "Copy ssh config" })).toContainText("Copy ssh config");
  await expect(pane.getByText("BEGIN OPENSSH PRIVATE KEY")).toHaveCount(0);
  expect(asked).toContain("ssh-config");
  expect(asked).not.toContain("ssh-key");
});

test("the key is requested only when it is downloaded, saved as a file, and kept nowhere", async ({ page, app }) => {
  const keyRequests: string[] = [];
  page.on("request", (r) => {
    if (r.url().endsWith("/ssh-key")) keyRequests.push(r.url());
  });
  await app.login(MACHINE);
  const pane = sshPane(page);
  await expect(pane.getByText("ssh -i shop-web.key -p")).toBeVisible();
  expect(keyRequests).toHaveLength(0);
  const saved = page.waitForEvent("download");
  await pane.getByRole("button", { name: "Download private key" }).click();
  const dl = await saved;
  expect(dl.suggestedFilename()).toBe("shop-web.key");
  const path = await dl.path();
  expect((await import("node:fs")).readFileSync(path, "utf8")).toContain("BEGIN OPENSSH PRIVATE KEY");
  expect(keyRequests).toHaveLength(1);
  // nothing of it stays in the page
  expect(await page.content()).not.toContain("bW9jayBrZXkgbm90IHJlYWw=");
  expect(
    await page.evaluate(
      () => JSON.stringify(Object.entries(localStorage)) + JSON.stringify(Object.entries(sessionStorage)),
    ),
  ).not.toContain("PRIVATE KEY");
});

test("a key that can't be fetched is said so beside the button", async ({ page, app, allow }) => {
  allow.console.push(/409/);
  await app.login(MACHINE);
  const pane = sshPane(page);
  await expect(pane.getByText("ssh -i shop-web.key -p")).toBeVisible();
  await page.route("**/ssh-key", (route) =>
    route.fulfill({
      status: 409,
      contentType: "application/json",
      body: JSON.stringify({
        type: "error",
        error: 'the SSH key of machine "web" is missing',
        error_code: 409,
      }),
    }),
  );
  await pane.getByRole("button", { name: "Download private key" }).click();
  await expect(pane.getByRole("alert")).toContainText("Couldn't get the private key.");
  await expect(pane.getByText("ssh -i shop-web.key -p")).toBeVisible();
});

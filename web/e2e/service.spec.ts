import type { APIRequestContext, Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The Service pane of the machine's Overview follows the machine's `service` (what the daemon knows of the service that a box of the
// catalog runs: how it stands, where to reach it, where its password is), live. The mock's machine "store" of "blog" is a PostgreSQL
// service whose password (a made-up one) is held by the mock's volume "db-credentials" only; the page must never have it.

test.beforeEach(async ({ app }) => app.reset());

const STORE = "/environments/blog/machines/store";
const PASSWORD = "MOCK-SERVICE-PASSWORD-9d3f";
const pane = (page: Page) => page.getByRole("region", { name: "Service" });
const say = (request: APIRequestContext, service: object | null, machine = "store", env = "blog") =>
  request.post("/__mock/service", { data: { env, machine, service } });
const service = (o: object = {}) => ({
  entry: "postgres",
  version: "17",
  state: "ready",
  watching: true,
  ports: [{ name: "postgres", port: 5432 }],
  connection: "postgres://app@store-1a2b3c4d.incus:5432/app",
  credentials: {
    volume: "db-credentials",
    path: "/mnt/volumes/db-credentials",
    keys: ["user", "password", "database", "host", "port", "url"],
  },
  ...o,
});

test("shows the service, its state, its ports and its connection string, and a password nowhere", async ({
  page,
  app,
  request,
}) => {
  await app.login(STORE);
  const p = pane(page);
  await expect(p.getByRole("heading", { level: 2, name: "Service" })).toBeVisible();
  await expect(p.getByTestId("service-entry")).toHaveText("postgres 17");
  await expect(p.getByTestId("service-state")).toHaveText("ready");
  await expect(p.getByTestId("service-state")).toHaveAttribute("data-state", "ready");
  await expect(p.getByTestId("service-ports")).toContainText("postgres on 5432");
  await expect(p.getByTestId("service-connection")).toHaveText("postgres://app@store-1a2b3c4d.incus:5432/app");
  await expect(p.getByTestId("service-credentials")).toContainText(
    "The password is in the volume db-credentials (at /mnt/volumes/db-credentials/password in this machine)",
  );
  await scan(page, "service pane");

  // the mock does hold a password (that is what makes this test mean something), and it is nowhere on the page or in its storage
  const held = (await (await request.get("/__mock/volumes/secrets")).json()).secrets["blog/db-credentials"];
  expect(held.password).toBe(PASSWORD);
  expect(await page.content()).not.toContain(PASSWORD);
  expect(await page.evaluate(() => document.body.innerText)).not.toContain(PASSWORD);
  expect(
    await page.evaluate(
      () => JSON.stringify(Object.entries(localStorage)) + JSON.stringify(Object.entries(sessionStorage)),
    ),
  ).not.toContain(PASSWORD);
});

test("the page asks for no file of the credentials volume, and nothing it is told has the password", async ({
  page,
  app,
}) => {
  const asked: string[] = [];
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (/\/volumes\/[^/]+\/files/.test(u.pathname)) asked.push(u.pathname);
  });
  const answers: string[] = [];
  page.on("response", async (r) => {
    if (r.url().includes("/wei/1.0/")) answers.push(await r.text().catch(() => ""));
  });
  await app.login(STORE);
  await expect(pane(page).getByTestId("service-state")).toHaveText("ready");
  await page.waitForTimeout(300);
  expect(asked).toEqual([]);
  expect(answers.join("\n")).not.toContain(PASSWORD);
});

test("the copy button says what it copies, and copies the connection string", async ({ page, app }) => {
  await app.login(STORE);
  const b = pane(page).getByRole("button", { name: "Copy connection string" });
  await expect(b).toHaveCount(1);
  await expect(b).toContainText("Copy connection string");
  await page.evaluate(() => navigator.clipboard.writeText("nothing"));
  await b.click();
  await expect(pane(page).getByRole("status")).toHaveText("Copied to clipboard");
  const text = await page.evaluate(() => navigator.clipboard.readText());
  expect(text).toBe("postgres://app@store-1a2b3c4d.incus:5432/app");
  expect(text).not.toContain(PASSWORD);
});

test("the volume's name leads to the Volumes tab of the environment, where the volume is", async ({ page, app }) => {
  await app.login(STORE);
  await pane(page).getByRole("link", { name: "db-credentials" }).click();
  await expect(page).toHaveURL(/\/environments\/blog\/volumes$/);
  await expect(page.getByRole("tab", { name: "Volumes", selected: true })).toBeVisible();
  const card = page.getByTestId("env-volumes").getByTestId("volume-db-credentials");
  await expect(card).toBeVisible();
  await expect(card.getByTestId("vol-kind")).toContainText("Secret");
  // the Volumes tab shows the password as set, never its value
  expect(await page.content()).not.toContain(PASSWORD);
});

test("a state change reaches the pane without a reload: starting, ready, then failed with its detail", async ({
  page,
  app,
  request,
}) => {
  await say(request, service({ state: "starting", detail: "the first boot is running" }));
  await app.login(STORE);
  const p = pane(page);
  await expect(p.getByTestId("service-state")).toHaveText("starting");
  await expect(p.getByTestId("service-detail")).toHaveText("the first boot is running");

  await say(request, service());
  await expect(p.getByTestId("service-state")).toHaveText("ready");
  await expect(p.getByTestId("service-detail")).toHaveCount(0);

  await say(
    request,
    service({
      state: "failed",
      detail: "the service stopped answering on port 5432",
    }),
  );
  await expect(p.getByTestId("service-state")).toHaveText("failed");
  await expect(p.getByTestId("service-state")).toHaveAttribute("data-state", "failed");
  await expect(p.getByTestId("service-detail")).toHaveText("the service stopped answering on port 5432");
  await scan(page, "service pane, failed");
});

test("an unknown state shows the daemon's detail", async ({ page, app, request }) => {
  await say(
    request,
    service({
      state: "unknown",
      watching: false,
      detail: "the agent in the machine is too old to say",
    }),
  );
  await app.login(STORE);
  const p = pane(page);
  await expect(p.getByTestId("service-state")).toHaveText("unknown");
  await expect(p.getByTestId("service-detail")).toHaveText("the agent in the machine is too old to say");
});

test("a service with no connection string or credentials shows neither, and one with several ports lists them", async ({
  page,
  app,
  request,
}) => {
  await say(
    request,
    service({
      entry: "nats",
      version: "2.10",
      connection: "",
      credentials: undefined,
      ports: [
        { name: "client", port: 4222 },
        { name: "monitor", port: 8222 },
      ],
    }),
  );
  await app.login(STORE);
  const p = pane(page);
  await expect(p.getByTestId("service-entry")).toHaveText("nats 2.10");
  await expect(p.getByTestId("service-ports")).toContainText("client on 4222");
  await expect(p.getByTestId("service-ports")).toContainText("monitor on 8222");
  await expect(p.getByTestId("service-connection")).toHaveCount(0);
  await expect(p.getByRole("button", { name: "Copy connection string" })).toHaveCount(0);
  await expect(p.getByTestId("service-credentials")).toHaveCount(0);
});

test("a machine without a service has no pane, and one that gets it, or loses it, follows by itself", async ({
  page,
  app,
  request,
}) => {
  await app.login("/environments/shop/machines/web");
  await expect(page.getByRole("region", { name: "SSH" })).toBeVisible();
  await expect(pane(page)).toHaveCount(0);
  await expect(page.getByRole("heading", { level: 2, name: "Service" })).toHaveCount(0);

  await say(request, service(), "web", "shop");
  await expect(pane(page).getByTestId("service-state")).toHaveText("ready");
  await say(request, null, "web", "shop");
  await expect(pane(page)).toHaveCount(0);
});

test("the change log has the service's changes, as Services", async ({ page, app, request }) => {
  await say(request, service({ state: "failed", detail: "first boot failed: exit 1" }));
  await app.login("/activity?kind=service");
  const rows = page.getByTestId("change");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText("Service failed");
  await expect(rows.first()).toContainText("Services");
  await expect(rows.first()).toContainText("store");
  await expect(rows.first()).toContainText("first boot failed: exit 1");
});

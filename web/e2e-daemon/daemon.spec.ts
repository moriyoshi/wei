import { act, expect, stateMenu, test } from "../e2e/fixtures";
import type { Page } from "@playwright/test";
import {
  FORWARD_DYNAMIC_URL,
  FORWARD_URL,
  IAP_URL,
  REWRITE_OPEN_URL,
  REWRITE_URL,
  TUNNEL_URL,
  UI_URL,
  api,
  freshPort,
  loginLink,
  seedEnvironment,
  uiCommand,
  uniqueName,
  waitFor,
} from "./daemon";
import { mcpConnect } from "./mcp";

// The browser resolves the names the tunnel tests use (a tunnel's public name, and one that is not listed) to this computer.
test.use({
  launchOptions: {
    args: [
      "--host-resolver-rules=MAP tunnel.test 127.0.0.1, MAP iap.test 127.0.0.1, MAP rw.test 127.0.0.1, MAP rwopen.test 127.0.0.1, MAP unlisted.test 127.0.0.1, MAP idp.test 127.0.0.1",
    ],
  },
});

async function signIn(page: Page, path = "/") {
  const link = await loginLink();
  const url = new URL(link);
  await page.goto(url.origin + path + url.hash);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
}

const card = (page: Page, env: string) => page.getByRole("region", { name: env });
const machineUrl = (env: string, m: string, tab = "") => `/environments/${env}/machines/${m}${tab ? "/" + tab : ""}`;

async function seedShop() {
  const env = uniqueName("shop");
  const web = freshPort();
  const pg = freshPort();
  await seedEnvironment(env, [
    {
      name: "web",
      ports: [
        [80, web],
        [5432, pg],
      ],
      provisioners: ["hello"],
    },
    { name: "db", autostart: false },
  ]);
  return { env, web, pg };
}

test("a login link signs in once, leaves no token behind and is spent afterwards", async ({ page, browser }) => {
  const link = await loginLink();
  const url = new URL(link);
  await page.goto(url.href);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  expect(page.url()).not.toContain("login=");
  expect(await page.evaluate(() => location.hash)).toBe("");
  expect(await page.evaluate(() => document.cookie)).toBe("");
  expect(await page.evaluate(() => Object.keys(localStorage))).toEqual([]);
  expect(await page.evaluate(() => sessionStorage.length)).toBe(1);

  const other = await browser.newContext();
  const p2 = await other.newPage();
  await p2.goto(url.href);
  await expect(p2.getByRole("heading", { name: "That login link didn't work" })).toBeVisible();
  await expect(p2.getByText("weid ui")).toBeVisible();
  await other.close();
});

test("up all leaves out machines that don't autostart, and state arrives live", async ({ page }) => {
  const { env } = await seedShop();
  await signIn(page, `/environments/${env}`);
  const webRow = page.locator(".mrow", { hasText: "web" });
  const db = page.locator(".mrow", { hasText: "db" });
  await expect(webRow.locator(".state")).toHaveText("Not created");
  // The environment's actions are in its state pull-down: "2 of 3 running" or the state, "environment actions for <env>".
  const envMenu = page.getByRole("button", {
    name: new RegExp(`: environment actions for ${env}$`),
  });
  await envMenu.click();
  await expect(page.getByRole("menuitem", { name: "Up all", exact: true })).not.toHaveAttribute(
    "aria-disabled",
    "true",
  );
  await expect(page.getByRole("menuitem", { name: /^Halt all/ })).toHaveAttribute("aria-disabled", "true");
  await page.getByRole("menuitem", { name: /Up with options/ }).click();
  const d = page.getByRole("dialog", { name: "Up with options" });
  await expect(d).toContainText("db");
  await expect(d).toContainText("start with the environment");
  await d.getByRole("button", { name: "Cancel" }).click();
  await envMenu.click();
  await page.getByRole("menuitem", { name: "Up all", exact: true }).click();
  await expect(webRow.locator(".state")).toHaveText("Running", {
    timeout: 15_000,
  });
  await expect(db.locator(".state")).toHaveText("Not created");
  await expect(page.getByText(/Up on .* finished|succeeded/i).first()).toBeVisible();
});

test("ports: a web port is a link to the reported host, a database port is copy-only", async ({ page, context }) => {
  const { env, web: webPort, pg } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web"));
  await expect(page.locator(".page-head .state")).toHaveText("Running", {
    timeout: 15_000,
  });
  const ports = page.getByRole("region", { name: "Ports" });
  const link = ports.getByRole("link", {
    name: new RegExp(`127\\.0\\.0\\.1:${webPort}`),
  });
  await expect(link).toHaveAttribute("href", `http://127.0.0.1:${webPort}/`);
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(ports.getByRole("link", { name: new RegExp(String(pg)) })).toHaveCount(0);
  await ports.getByRole("button", { name: `Copy 127.0.0.1:${pg}` }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(`127.0.0.1:${pg}`);
  void context;
});

test("machine page: overview, provisioner rerun, log, snapshots, halt and destroy", async ({ page }) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web"));
  await expect(page.locator(".page-head .state")).toHaveText("Running", {
    timeout: 15_000,
  });
  await expect(page.getByRole("button", { name: "Up", exact: true })).toHaveCount(0);

  // Provisioners
  const row = page.getByRole("row", { name: /hello/ });
  await expect(row).toContainText("succeeded");
  await row.getByRole("button", { name: "Run again: hello" }).click();
  await expect(page.getByText(/Provisioner hello/).first()).toBeVisible();

  // Log: a section of the Overview, below the usage
  await expect(page.getByRole("tab", { name: "Log", exact: true })).toHaveCount(0);
  await page.locator("#log").scrollIntoViewIfNeeded();
  await expect(page.locator("#log .xterm-rows").first()).toBeVisible();
  await expect(page.getByText(/Following|Finished|finished|Succeeded/).first()).toBeVisible();

  // Snapshots
  await page.getByRole("tab", { name: "Snapshots" }).click();
  await page.getByLabel("Name").fill("before-change");
  await page.getByRole("button", { name: "Save snapshot" }).click();
  const snap = page.getByRole("row", { name: /before-change/ });
  await expect(snap).toBeVisible({ timeout: 15_000 });
  await snap.getByRole("button", { name: "Restore before-change" }).click();
  const confirm = page.getByRole("dialog");
  await expect(confirm).toContainText("before-change");
  await expect(confirm).toContainText("web");
  await confirm.getByRole("button", { name: /^Restore/ }).click();
  await expect(page.locator(".page-head .state")).toHaveText("Running", {
    timeout: 15_000,
  });
  await page
    .getByRole("row", { name: /before-change/ })
    .getByRole("button", { name: "Delete before-change" })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: /^Delete/ })
    .click();
  await expect(page.getByRole("row", { name: /before-change/ })).toHaveCount(0, { timeout: 15_000 });

  // Halt, then destroy
  await page.getByRole("tab", { name: "Overview" }).click();
  await act(page, "Halt");
  await expect(page.locator(".page-head .state")).toHaveText("Stopped", {
    timeout: 15_000,
  });
  await stateMenu(page).click();
  await expect(page.getByRole("menuitem", { name: "Up", exact: true })).not.toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /^Destroy/ }).click();
  const d = page.getByRole("dialog");
  await expect(d).toContainText("web");
  await d.getByRole("button", { name: "Destroy" }).click();
  await expect(page.locator(".page-head .state")).toHaveText("Not created", {
    timeout: 15_000,
  });
});

test("terminal: connects through a ticket and echoes typing", async ({ page }) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web", "terminal"));
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await page.locator(".logbox").click();
  await page.keyboard.type("hello-daemon");
  await expect
    .poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes("hello-daemon"))
    .toBe(true);
});

test("terminal: a reload attaches to the same kept shell, which is ended by End session", async ({ page }) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web", "terminal"));
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await page.locator(".logbox").click();
  await page.keyboard.type("kept-through-a-reload");
  await expect
    .poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes("kept-through-a-reload"))
    .toBe(true);
  const listed = async () =>
    (await api("GET", `/environments/${env}/machines/web/web-terminals`)).body.metadata.terminals as {
      id: string;
      state: string;
    }[];
  const [first] = await listed();
  await page.reload();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  // the same shell, repainted with what was typed, and no second one
  await expect
    .poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes("kept-through-a-reload"))
    .toBe(true);
  expect((await listed()).map((t) => t.id)).toEqual([first!.id]);
  await expect(page.getByText(/kept on the machine for \d+ minutes after you leave this page, with/)).toBeVisible();
  await page.getByRole("button", { name: "End session", exact: true }).click();
  await expect(page.getByRole("status", { name: "Session ended" })).toContainText("ended by a person");
  expect(await listed()).toEqual([]);
});

test("boxes, activity and host pages show what the daemon reports", async ({ page }) => {
  await signIn(page, "/boxes");
  await expect(page.getByText("images:debian/13/cloud").first()).toBeVisible();
  await page.goto("/host");
  await expect(page.getByText("Fake Engine (no Incus)")).toBeVisible();
  await expect(page.getByText("ready", { exact: true })).toBeVisible();
  await page.goto("/activity");
  await expect(page.getByRole("heading", { level: 1, name: "Activity" })).toBeVisible();
});

test("a 409 from the daemon links to the operation in the way", async ({ page }) => {
  const { env } = await seedShop();
  await signIn(page, machineUrl(env, "web"));
  await expect(page.locator(".page-head .state")).toHaveText("Not created");
  // Start something slow enough to collide with: provision-less up is quick, so race two ups.
  const [a, b] = await Promise.all([
    api("POST", `/environments/${env}/:up`, {}),
    api("POST", `/environments/${env}/:up`, {}),
  ]);
  const statuses = [a.status, b.status].sort();
  test.skip(!statuses.includes(409), "the fake engine finished the first up before the second started");
  const conflict = [a, b].find((r) => r.status === 409)!;
  expect(conflict.body.metadata?.operation).toBeTruthy();
});

test("logging out ends the session on the daemon too", async ({ page, allow }) => {
  allow.console.push(/401/); // the request made on purpose with the ended session
  await signIn(page, "/boxes");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page.getByRole("heading", { name: "You're logged out" })).toBeVisible();
  const status = await page.evaluate(
    async (t) =>
      (
        await fetch("/wei/1.0/boxes", {
          headers: { Authorization: `Bearer ${t}` },
        })
      ).status,
    token,
  );
  expect(status).toBe(401);
});

test("environment snapshots: save on every machine, restore an incomplete set, delete", async ({ page }) => {
  const { env } = await seedShop();
  const up = await api("POST", `/environments/${env}/:up`, {
    machines: ["web", "db"],
  });
  expect(up.status).toBe(202);
  await signIn(page, `/environments/${env}`);
  await expect(page.locator(".mrow", { hasText: "db" }).locator(".state")).toHaveText("Running", { timeout: 20_000 });

  await expect(page.getByLabel("Pause machines while saving, so they all show the same moment")).toBeChecked();
  await page.getByLabel("Name", { exact: true }).fill("both");
  await page.getByRole("button", { name: "Save snapshot" }).click();
  const both = page.getByRole("row", { name: /^both/ });
  await expect(both).toContainText("web and db", { timeout: 20_000 });
  await expect(both).not.toContainText("Incomplete");

  // A name saved on one machine only, as the machine page does.
  const solo = await api("PUT", `/environments/${env}/machines/web/snapshots/solo`, { force: false });
  expect(solo.status).toBe(202);
  const partial = page.getByRole("row", { name: /^solo/ });
  await expect(partial).toContainText("Incomplete", { timeout: 20_000 });
  await expect(partial).toContainText("Not on db");

  await partial.getByRole("button", { name: "Restore solo" }).click();
  const d = page.getByRole("dialog", { name: "Restore solo?" });
  await expect(d).toContainText("db has no snapshot with this name");
  const sent = page.waitForRequest((r) => r.url().endsWith("/snapshots/solo/:restore"));
  await d.getByRole("button", { name: "Restore" }).click();
  expect((await sent).postDataJSON()).toEqual({
    machines: ["web"],
    start: true,
  });
  await expect(page.getByText("Restore of solo started.")).toBeVisible();
  await expect(page.locator(".mrow", { hasText: "web" }).locator(".state")).toHaveText("Running", { timeout: 20_000 });

  await both.getByRole("button", { name: "Delete both" }).click();
  await page.getByRole("dialog", { name: "Delete both?" }).getByRole("button", { name: "Delete snapshot" }).click();
  await expect(both).toBeHidden({ timeout: 20_000 });
  await expect(partial).toBeVisible();
});

// ---- Launching a machine from a box -----------------------------------------------------------

const row = (page: Page, name: string) =>
  page.getByRole("table", { name: "Machines from this box" }).getByRole("row", { name: new RegExp(`^${name}`) });
const typeInTerminal = async (page: Page, text: string) => {
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByLabel("Terminal input")).toBeFocused();
  await page.keyboard.type(text);
  await expect.poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes(text)).toBe(true);
};

test("add a box, launch a machine from its page, use it, stop, start and terminate it", async ({ page, context }) => {
  const boxName = `team/tool-${process.pid}-${Date.now() % 100000}`;
  const name = uniqueName("scratch");
  const hostPort = freshPort();

  // Add the box. The dialog says nothing is running yet and offers the next step.
  await signIn(page, "/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
  const add = page.getByRole("dialog", { name: "Add a box" });
  await add.getByLabel("Name", { exact: true }).fill(boxName);
  await add.getByRole("button", { name: "Add box" }).click();
  await expect(add.getByText("The box was added. Nothing is running yet.")).toBeVisible({ timeout: 15_000 });
  await expect(add.getByRole("button", { name: "Launch a machine" })).toBeEnabled();
  await add.getByRole("button", { name: "Close" }).click();

  // Its page, with no machines yet.
  await page.getByRole("link", { name: boxName }).click();
  await expect(page.getByRole("heading", { level: 1, name: boxName })).toBeVisible();
  await expect(page.getByText("No machine was created from this box yet.")).toBeVisible();

  // Launch with a forwarded port: progress, then the ready state.
  await page.getByRole("button", { name: "Launch a machine" }).first().click();
  const d = page.getByRole("dialog", {
    name: `Launch a machine from ${boxName}`,
  });
  await d.getByLabel("Name", { exact: true }).fill(name);
  await d.getByText("More options").click();
  await d.getByRole("button", { name: "Add a port" }).click();
  await d.getByLabel("Machine port").fill("80");
  await d.getByLabel("Host port").fill(String(hostPort));
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
  await expect(d.getByText(`${name} is ready`)).toBeVisible({
    timeout: 20_000,
  });
  await expect(d.getByRole("link", { name: `Open 127.0.0.1:${hostPort}` })).toHaveAttribute(
    "href",
    `http://127.0.0.1:${hostPort}/`,
  );
  await expect(d.getByRole("link", { name: "Machine page" })).toHaveAttribute("href", machineUrl(name, name));
  await d.getByRole("button", { name: "Close" }).click();

  // The daemon's view of it: an environment with no project, launched from the box.
  const env = await api("GET", `/environments/${name}`);
  expect(env.body.metadata).toMatchObject({ launched_from: boxName });
  expect(env.body.metadata.project_path).toBeUndefined();

  // Two other tabs on the environment and on the machine, which must notice it going away.
  const envTab = await context.newPage();
  await signIn(envTab, `/environments/${name}`);
  await expect(card(envTab, name)).toContainText(`Launched from ${boxName}`);
  const machineTab = await context.newPage();
  await signIn(machineTab, machineUrl(name, name));
  await expect(machineTab.locator(".page-head .state")).toHaveText("Running");
  await expect(machineTab.getByRole("region", { name: "Status" })).toContainText(boxName);

  // The terminal, from the box page and from the machine page.
  await expect(row(page, name)).toContainText("Running");
  // With one machine running it is the page's main action; the table has no links of its own to the terminal or screen.
  await expect(row(page, name).getByRole("link", { name: /Open (terminal|screen)/ })).toHaveCount(0);
  await page
    .locator(".page-head")
    .getByRole("link", { name: `Open terminal in ${name}` })
    .click();
  await expect(page).toHaveURL(new RegExp(`${machineUrl(name, name, "terminal")}$`));
  await typeInTerminal(page, "from-the-box-page");
  await page.goto(machineUrl(name, name));
  // The machine page has no Open terminal button: the Terminal tab is the way.
  await expect(page.locator(".page-head").getByRole("link", { name: /Open (terminal|screen)/ })).toHaveCount(0);
  await page.getByRole("tab", { name: "Terminal" }).click();
  await expect(page).toHaveURL(new RegExp(`${machineUrl(name, name, "terminal")}$`));
  await typeInTerminal(page, "from-the-machine-page");

  // Stop and start from the box page, with its icon buttons.
  await page.goto(`/boxes`);
  await page.getByRole("link", { name: boxName }).click();
  await row(page, name)
    .getByRole("button", { name: `Stop ${name}` })
    .click();
  await expect(row(page, name)).toContainText("Stopped", { timeout: 15_000 });
  await row(page, name)
    .getByRole("button", { name: `Start ${name}` })
    .click();
  await expect(row(page, name)).toContainText("Running", { timeout: 15_000 });
  await expect(row(page, name).getByRole("button", { name: `Stop ${name}` })).toBeVisible();

  // Terminate: the environment goes with the machine, and the open pages cope.
  await row(page, name)
    .getByRole("button", { name: `Terminate ${name}` })
    .click();
  const t = page.getByRole("dialog", { name: `Terminate ${name}?` });
  await expect(t).toContainText("same as Destroy");
  await expect(t).toContainText(`its environment ${name} goes away with it`);
  await t.getByRole("button", { name: "Terminate" }).click();
  await expect(row(page, name)).toHaveCount(0, { timeout: 15_000 });
  await expect(page.getByText("No machine was created from this box yet.")).toBeVisible();
  await expect(
    page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: new RegExp(`^${name}`) }),
  ).toHaveCount(0);
  await expect(envTab.getByRole("heading", { name: "That environment doesn't exist" })).toBeVisible({
    timeout: 15_000,
  });
  await expect(machineTab.getByRole("heading", { name: "That machine doesn't exist" })).toBeVisible({
    timeout: 15_000,
  });
  expect((await api("GET", `/environments/${name}`)).status).toBe(404);
  expect((await api("GET", "/environments")).body.metadata.map((e: { name: string }) => e.name)).not.toContain(name);
});

test("a name that is taken by the time the daemon sees it shows the daemon's 409 at the dialog", async ({
  page,
  allow,
}) => {
  allow.console.push(/409/);
  const boxName = `team/dup-${process.pid}-${Date.now() % 100000}`;
  const add = await api("POST", "/boxes", { name: boxName });
  await waitFor(
    "the box",
    async () => (await api("GET", `/operations/${add.body.metadata.id}`)).body.metadata.status !== "running",
  );
  const box = (await api("GET", "/boxes")).body.metadata.find((b: { name: string }) => b.name === boxName);
  const name = uniqueName("dup");

  await signIn(page, `/boxes/${box.id}`);
  await page.getByRole("button", { name: "Launch a machine" }).first().click();
  const d = page.getByRole("dialog", {
    name: `Launch a machine from ${boxName}`,
  });
  await d.getByLabel("Name", { exact: true }).fill(name);
  // Another client launches the same name between the dialog's check and its request.
  await page.route("**/:launch", async (route) => {
    await api("POST", `/boxes/${box.id}/:launch`, { name });
    await route.continue();
  });
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByRole("alert")).toContainText(`environment "${name}" already exists`);
  // Nothing was replaced: the other client's machine is the only one.
  expect((await api("GET", `/environments/${name}`)).status).toBe(200);
  await page.unroute("**/:launch");
  await d.getByLabel("Name", { exact: true }).fill(uniqueName("dup"));
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
});

test("a field error from the daemon appears at its field", async ({ page, allow }) => {
  allow.console.push(/400/);
  const boxName = `team/field-${process.pid}-${Date.now() % 100000}`;
  const add = await api("POST", "/boxes", { name: boxName });
  await waitFor(
    "the box",
    async () => (await api("GET", `/operations/${add.body.metadata.id}`)).body.metadata.status !== "running",
  );
  const box = (await api("GET", "/boxes")).body.metadata.find((b: { name: string }) => b.name === boxName);
  const uiPort = new URL(process.env.DAEMON_URL!).port;
  const name = uniqueName("field");

  await signIn(page, `/boxes/${box.id}`);
  await page.getByRole("button", { name: "Launch a machine" }).first().click();
  const d = page.getByRole("dialog", {
    name: `Launch a machine from ${boxName}`,
  });
  await d.getByLabel("Name", { exact: true }).fill(name);
  await d.getByText("More options").click();
  await d.getByRole("button", { name: "Add a port" }).click();
  await d.getByLabel("Machine port").fill("80");
  // The daemon keeps its own port for itself, which the dialog can't know.
  await d.getByLabel("Host port").fill(uiPort);
  await d.getByRole("button", { name: "Launch" }).click();
  const host = d.getByLabel("Host port");
  await expect(host).toHaveAttribute("aria-invalid", "true");
  await expect(host).toBeFocused();
  await expect(d.locator("#launch-host-0-error")).toHaveText(
    `port ${uiPort} is reserved for the web UI or the Incus API`,
  );
  // The daemon's own message repeats the field error, so the dialog doesn't show it a second time.
  await expect(d.getByRole("alert")).toHaveText("Some fields need another value. They are marked above.");
  expect((await api("GET", `/environments/${name}`)).status).toBe(404);
  // Fixed, it goes through.
  await host.fill(String(freshPort()));
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText(`${name} is ready`)).toBeVisible({
    timeout: 20_000,
  });
});

// ---- screens: the real daemon serving a container's desktop over a real SPICE connection ----------------

const screenStatus = (page: Page) => page.locator(".screen-status");

async function openDesktopOf(page: Page, env: string) {
  // A login link only changes the address's hash when the page is already there, which isn't a new page.
  await page.goto("about:blank");
  await signIn(page, machineUrl(env, "web", "screen"));
  const opened = page.waitForResponse(
    (r) => r.url().endsWith("/machines/web/screens") && r.request().method() === "POST",
  );
  await page.getByRole("button", { name: "Open the desktop" }).click();
  const id = ((await (await opened).json()) as { metadata: { id: string } }).metadata.id;
  try {
    await expect(screenStatus(page)).toContainText("Keys go to the machine now", { timeout: 30_000 });
    // Not a failure, but worth knowing: the viewer had to take the focus back after the browser dropped it.
    const log = await page
      .evaluate(() => ((window as unknown as { __screenFocusLog?: string[] }).__screenFocusLog ?? []).join("\n"))
      .catch(() => "");
    if (log.includes("taken back")) console.log(`the viewer took the focus back while opening:\n${log}`);
  } catch (e) {
    // Why the viewer did not get the keyboard focus, as it recorded it: it goes with the failure.
    const log = await page
      .evaluate(() => ((window as unknown as { __screenFocusLog?: string[] }).__screenFocusLog ?? []).join("\n"))
      .catch(() => "(no log)");
    const active = await page
      .evaluate(
        () => `${document.activeElement?.tagName}.${document.activeElement?.className} hasFocus=${document.hasFocus()}`,
      )
      .catch(() => "?");
    console.log(`the screen never got the keyboard focus. Active: ${active}\nFocus log:\n${log}`);
    throw e;
  }
  return id;
}

test("screens: a container's desktop opens through the daemon, with the viewer under the real CSP", async ({
  page,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  const wasm: { url: string; type: string | undefined }[] = [];
  page.on(
    "response",
    (r) => r.url().endsWith(".wasm") && wasm.push({ url: r.url(), type: r.headers()["content-type"] }),
  );
  await signIn(page, machineUrl(env, "web", "screen"));
  // The chooser says what the daemon says, and nothing heavy has been loaded.
  await expect(page.getByRole("radio", { name: /Console/ })).toBeDisabled();
  await expect(
    page.getByText("Not available: A container has no display of its own: open its desktop instead."),
  ).toBeVisible();
  expect(wasm).toEqual([]);

  const id = await openDesktopOf(page, env);
  expect(wasm).toHaveLength(1);
  expect(wasm[0]!.type).toBe("application/wasm");
  // A picture arrived: a screenshot is a PNG with more than one colour in it.
  const dl = page.waitForEvent("download");
  await page.getByRole("button", { name: "Screenshot" }).click();
  const png = (await import("node:fs")).readFileSync((await (await dl).path())!);
  expect([...png.subarray(0, 8)]).toEqual([137, 80, 78, 71, 13, 10, 26, 10]);
  expect(png.length).toBeGreaterThan(300);

  // The daemon lists the desktop as running, at the size it started with.
  const listed = await api("GET", `/environments/${env}/machines/web/screens`);
  const desktop = listed.body.metadata.screens.find((s: { kind: string }) => s.kind === "desktop");
  expect(desktop).toMatchObject({
    available: true,
    running: true,
    keymap: "us",
  });
  // With the desktop on, the page says programs can start from a terminal.
  // (the live screen is all picture; the terminal tab says it, where the commands are typed)
  await page.getByRole("tab", { name: "Terminal" }).click();
  await expect(page.locator(".desktop-hint:visible")).toContainText("Run this in it once");
  await page.getByRole("tab", { name: "Screen" }).click();

  // Apps come from the daemon; starting one is a daemon call that succeeds.
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  await expect(d.getByRole("listitem")).toHaveCount(2);
  await d.getByLabel("Search apps").fill("fire");
  await page.keyboard.press("Enter");
  await expect(page.getByText("Firefox opened a window.")).toBeVisible();
  await page.getByRole("button", { name: "Run a command" }).click();
  await page.getByRole("textbox", { name: "Command" }).fill('foot -T "a b"');
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.getByText("foot opened a window.")).toBeVisible();

  // The window switcher lists both through the daemon's long poll, raises one and closes the other.
  const wins = page
    .getByRole("region", { name: "Windows" })
    .getByRole("list", { name: "Open windows" })
    .getByRole("listitem");
  await expect(wins).toHaveCount(2);
  await wins.first().getByRole("button").first().click();
  await expect(wins.first().locator('button[aria-current="true"]')).toBeVisible();
  await wins
    .first()
    .getByRole("button", { name: /^Close / })
    .click();
  await expect(wins).toHaveCount(1);

  // The keyboard layout changes on the running desktop, which keeps its size, and the extra session it used is gone.
  const size = desktop.size;
  await page.getByRole("button", { name: /^Keyboard layout:/ }).click();
  const layoutDialog = page.getByRole("dialog", { name: "Keyboard layout" });
  await layoutDialog.getByRole("searchbox", { name: "Search layouts" }).fill("japanese");
  await layoutDialog
    .getByRole("list", { name: "Keyboard layouts" })
    .getByRole("button", { name: /^Japanese/ })
    .first()
    .click();
  await expect(page.getByText("The keyboard layout is now Japanese.")).toBeVisible();
  const after = (await api("GET", `/environments/${env}/machines/web/screens`)).body.metadata.screens.find(
    (s: { kind: string }) => s.kind === "desktop",
  );
  // (The fake engine doesn't apply a keymap to a desktop that runs, so only the size is checked: the point is that it isn't resized.)
  expect(after).toMatchObject({ running: true, size });
  expect((await api("DELETE", `/environments/${env}/machines/web/screens/${id}`)).status).toBe(200);
});

test("screens: leaving the screen, the tab or the page closes the session on the daemon", async ({ page }) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  const closed = async (id: string) =>
    (await api("DELETE", `/environments/${env}/machines/web/screens/${id}`)).status === 404;

  const a = await openDesktopOf(page, env);
  await page.reload(); // the page goes, and closes the session
  await waitFor("the session to end after the page was reloaded", () => closed(a));

  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(screenStatus(page)).toContainText("Keys go to the machine now", {
    timeout: 30_000,
  });
  const listed = async () =>
    (await api("GET", `/environments/${env}/machines/web/screens`)).body.metadata.screens.find(
      (s: { kind: string }) => s.kind === "desktop",
    );
  // The desktop itself keeps running when a screen of it closes.
  expect(await listed()).toMatchObject({ running: true });

  const b = await openDesktopOf(page, env);
  await page.getByRole("tab", { name: "Overview" }).click();
  // another tab of the machine keeps the screen (hidden): the session lives on (the mock suite checks that it is not deleted)
  await page.getByRole("navigation", { name: "Breadcrumb" }).getByRole("link", { name: env }).click();
  await waitFor("the session to end after leaving the machine's page", () => closed(b));

  const c = await openDesktopOf(page, env);
  await page.goto("about:blank");
  await waitFor("the session to end after leaving the page", () => closed(c));
  expect(await listed()).toMatchObject({ running: true });
});

test("screens: stopping the desktop, and a machine that stops, end the screen with the daemon's reasons", async ({
  page,
  allow,
}) => {
  allow.console.push(/409/);
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await openDesktopOf(page, env);
  await page.getByRole("button", { name: "Stop desktop" }).click();
  const d = page.getByRole("dialog", { name: "Stop the desktop?" });
  await expect(d).toContainText("every app running on it");
  await d.getByRole("button", { name: "Stop desktop" }).click();
  const ended = page.locator(".screen-tab").getByRole("alert");
  await expect(ended).toContainText("The desktop was closed.", {
    timeout: 20_000,
  });
  const after = (await api("GET", `/environments/${env}/machines/web/screens`)).body.metadata.screens.find(
    (s: { kind: string }) => s.kind === "desktop",
  );
  expect(after.running).toBeFalsy();

  await page.getByRole("button", { name: "Reconnect" }).click();
  await expect(screenStatus(page)).toContainText("Keys go to the machine now", {
    timeout: 30_000,
  });
  await api("POST", `/environments/${env}/:halt`, { machines: ["web"] });
  await expect(ended).toContainText("The desktop was closed.", {
    timeout: 20_000,
  });
  // The daemon's own words are shown after "The desktop was closed."
  expect((await ended.innerText()).replace("The desktop was closed.", "").trim().length).toBeGreaterThan(3);
  // With the machine stopped, the daemon's reason is on the page and nothing can be opened.
  await page.getByRole("button", { name: "Choose a screen" }).click();
  await expect(
    page.getByText(/Not available: The machine is not running: bring it up to open its desktop\./),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "No screen to open" })).toBeDisabled();
});

test("screens: the machine page has no Open screen link; the Screen tab is the way, on a running machine", async ({
  page,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web"));
  await expect(page.locator(".page-head").getByRole("link", { name: /Open (screen|terminal)/ })).toHaveCount(0);
  await page.getByRole("tab", { name: "Screen" }).click();
  await expect(page).toHaveURL(new RegExp(`${machineUrl(env, "web", "screen")}$`));
  await expect(page.getByRole("tab", { name: "Screen" })).toHaveAttribute("aria-selected", "true");
});

test("AI clients: a terminal and a screen that an MCP client holds are listed, marked, ended by a person and taken over", async ({
  page,
  allow,
}) => {
  allow.console.push(/409/);
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  // An AI client doesn't start a machine: it has to be running already.
  await waitFor(
    "web to run",
    async () =>
      (await api("GET", `/environments/${env}`)).body.metadata.machines.find((m: { name: string }) => m.name === "web")
        ?.state === "running",
  );
  const client = await mcpConnect("daemon-e2e-client");
  try {
    const term = await client.call("terminal_open", {
      environment: env,
      machine: "web",
    });
    expect(term.isError, term.text).toBe(false);
    const scr = await client.call("screen_open", {
      environment: env,
      machine: "web",
      kind: "desktop",
    });
    expect(scr.isError, scr.text).toBe(false);
    const handle = /scr_[0-9a-f]{16}/.exec(scr.text)?.[0] ?? "";
    expect(handle).not.toBe("");

    // The sidebar entry, and the mark on the machine, come from what the daemon lists.
    await signIn(page, "/");
    await expect(page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: /AI clients/ })).toBeVisible({
      timeout: 15_000,
    });
    await page.goto("about:blank");
    await signIn(page, `/environments/${env}`);
    const mark = page.locator(".mrow", { hasText: "web" }).getByRole("link", {
      name: /AI client at work in web: uid \d+ \(daemon-e2e-client\), 1 terminal and 1 screen/,
    });
    await expect(mark).toBeVisible({ timeout: 15_000 });

    await page.goto("about:blank");
    await signIn(page, "/ai");
    const screens = page
      .getByRole("table", { name: "Screens held by AI clients" })
      .locator("tbody tr")
      .filter({ hasText: env });
    await expect(screens).toHaveCount(1);
    await expect(screens).toContainText(/uid \d+ \(daemon-e2e-client\)/);
    await expect(screens).toContainText("Desktop");
    await expect(screens).toContainText("Open");
    await expect(
      page.getByRole("table", { name: "Terminals held by AI clients" }).locator("tbody tr").filter({ hasText: env }),
    ).toContainText("daemon-e2e-client");
    const listed = (await api("GET", "/mcp/screens")).body.metadata.screens.find(
      (x: { id: string }) => x.id === handle,
    );
    expect(listed).toMatchObject({
      environment: env,
      machine: "web",
      kind: "desktop",
      state: "open",
      client: expect.stringContaining("daemon-e2e-client"),
    });

    // A person ends it: the daemon says so, and the client's next call is told.
    await screens
      .getByRole("button", {
        name: /^End uid \d+ \(daemon-e2e-client\)'s desktop of web/,
      })
      .click();
    const d = page.getByRole("dialog", { name: "End this screen?" });
    await expect(d).toContainText("Nothing in the machine is stopped");
    await d.getByRole("button", { name: "End screen" }).click();
    await expect(screens).toContainText("Ended", { timeout: 15_000 });
    await expect(screens.getByRole("button")).toHaveCount(0);
    const after = await client.call("screen_list", {});
    expect(after.text).toMatch(/ended|closed/i);

    // Opened again, it is not taken by accident: the Screen tab says who has it, and taking over ends the client's use.
    const again = await client.call("screen_open", {
      environment: env,
      machine: "web",
      kind: "desktop",
    });
    expect(again.isError, again.text).toBe(false);
    const handle2 = /scr_[0-9a-f]{16}/.exec(again.text)?.[0] ?? "";
    await page.goto("about:blank");
    await signIn(page, machineUrl(env, "web", "screen"));
    // The tab shows what the client holds, read only, by itself; Take over ends the client's use.
    await expect(page.getByRole("status", { name: "Screen state" })).toContainText(
      /daemon-e2e-client.*is using this desktop\. You're watching\./,
      { timeout: 30_000 },
    );
    await expect(page.locator(".screen-tab").getByRole("alert")).toHaveCount(0);
    expect(
      (await api("GET", "/mcp/screens")).body.metadata.screens.find((x: { id: string }) => x.id === handle2),
    ).toMatchObject({ state: "open", watchers: 1 });
    await page.getByRole("button", { name: "Take over" }).click();
    await expect(screenStatus(page)).toContainText("Keys go to the machine now", { timeout: 30_000 });
    const taken = (await api("GET", "/mcp/screens")).body.metadata.screens.find(
      (x: { id: string }) => x.id === handle2,
    );
    expect(taken).toMatchObject({
      state: "ended",
      reason: expect.stringMatching(/took the desktop over/),
    });
    const told = await client.call("screen_list", {});
    expect(told.text).toMatch(/took/i);
  } finally {
    await client.close();
  }
});

test("screens: what an MCP client does in its desktop is watched read only through the daemon; its end and a take-over are told", async ({
  page,
  allow,
}) => {
  test.setTimeout(180_000);
  allow.console.push(/409|404/);
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await waitFor(
    "web to run",
    async () =>
      (await api("GET", `/environments/${env}`)).body.metadata.machines.find((m: { name: string }) => m.name === "web")
        ?.state === "running",
  );
  const client = await mcpConnect("daemon-e2e-watched");
  const watching = /daemon-e2e-watched.*is using this desktop\. You're watching\./;
  const status = (p: Page) => p.getByRole("status", { name: "Screen state" });
  try {
    const scr = await client.call("screen_open", {
      environment: env,
      machine: "web",
      kind: "desktop",
    });
    expect(scr.isError, scr.text).toBe(false);
    const handle = /scr_[0-9a-f]{16}/.exec(scr.text)?.[0] ?? "";
    expect(handle).not.toBe("");

    // The tab opens with the watch, by itself, through the daemon's own SPICE server.
    const posts: unknown[] = [];
    page.on(
      "request",
      (r) => r.method() === "POST" && r.url().endsWith("/machines/web/screens") && posts.push(r.postDataJSON()),
    );
    await page.goto("about:blank");
    await signIn(page, machineUrl(env, "web", "screen"));
    await expect(status(page)).toContainText(watching, { timeout: 30_000 });
    await expect(status(page)).toHaveAttribute("data-state", "connected", {
      timeout: 30_000,
    });
    expect(posts).toEqual([{ kind: "desktop", watch: true }]);
    await expect(page.getByRole("button", { name: "Take over" })).toBeVisible();
    for (const name of ["Type in the screen", "Apps", "Run a command", "Stop desktop"])
      await expect(page.getByRole("button", { name })).toHaveCount(0);
    // The daemon counts the watcher, and does not tell the client (the client's list shows no one).
    await waitFor(
      "the watcher is counted",
      async () =>
        (await api("GET", "/mcp/screens")).body.metadata.screens.find((x: { id: string }) => x.id === handle)
          ?.watchers === 1,
    );
    // A picture arrived.
    const dl = page.waitForEvent("download");
    await page.getByRole("button", { name: "Screenshot" }).click();
    const png = (await import("node:fs")).readFileSync((await (await dl).path())!);
    expect([...png.subarray(0, 8)]).toEqual([137, 80, 78, 71, 13, 10, 26, 10]);
    expect(png.length).toBeGreaterThan(300);

    // The client starts a program: the watcher's strip lists its window, with nothing to press.
    const appId = "org.mozilla.firefox"; // the fake menu's Firefox (the ids are in screen_apps)
    const launched = await client.call("screen_app_launch", {
      handle,
      app: appId,
    });
    expect(launched.isError, launched.text).toBe(false);
    const wins = page.getByRole("region", { name: "Windows" }).getByRole("list", { name: "Open windows" });
    await expect(wins.getByRole("listitem")).toHaveCount(1, {
      timeout: 20_000,
    });
    await expect(wins.getByRole("button")).toHaveCount(0);

    // What a watcher types reaches nothing, and the page stays what it was.
    await page.locator("canvas.screen-canvas").click({ position: { x: 40, y: 40 } });
    await page.keyboard.type("not for the machine");
    await expect(status(page)).toContainText(watching);

    // The client closes the screen: the watcher is told, in the daemon's words, and nothing opens by itself.
    const closed = await client.call("screen_close", { handle });
    expect(closed.isError, closed.text).toBe(false);
    await expect(page.getByText(/daemon-e2e-watched\) has finished with the desktop\./)).toBeVisible({
      timeout: 20_000,
    });
    await expect(page.locator(".screen-tab").getByRole("alert")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible();
    expect(posts).toHaveLength(1);

    // The person opens it, and works in it. The client then asks for it: a person who is not typing is not asked, so the screen
    // goes to the client, and the page goes on showing it, read only, with the daemon's own words.
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 30_000 });
    // A person who opened it, or typed, in the last 60 seconds is never taken from, whatever the client says: wait that out.
    await page.waitForTimeout(62_000);
    const again = await client.call("screen_open", {
      environment: env,
      machine: "web",
      kind: "desktop",
      take_over: true,
    });
    expect(again.isError, again.text).toBe(false);
    const handle2 = /scr_[0-9a-f]{16}/.exec(again.text)?.[0] ?? "";
    await expect(status(page)).toContainText(/daemon-e2e-watched\) took the desktop over\. You're watching\./, {
      timeout: 30_000,
    });
    await expect(page.getByText(/Screen closed|stopped working/)).toHaveCount(0);
    await expect(page.locator(".screen-tab").getByRole("alert")).toHaveCount(0);

    // Take over gets it back, and the client is told.
    await page.getByRole("button", { name: "Take over" }).click();
    await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 30_000 });
    const taken = (await api("GET", "/mcp/screens")).body.metadata.screens.find(
      (x: { id: string }) => x.id === handle2,
    );
    expect(taken).toMatchObject({
      state: "ended",
      reason: expect.stringMatching(/took the desktop over/),
    });
  } finally {
    await client.close();
  }
});

test("usage: the charts and the latest figures come from the daemon's metrics, only the new part is asked for, and a stopped machine says so", async ({
  page,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  const asked: string[] = [];
  page.on("request", (r) => {
    if (/\/metrics(\/trend)?(\?|$)/.test(r.url()))
      asked.push(new URL(r.url()).pathname.replace(/^.*\/wei\/1\.0/, "") + new URL(r.url()).search);
  });
  await signIn(page, `/environments/${env}`);
  // the list: the environment's trend (the last half hour of the machines that run, asked again every 15 seconds), and what the
  // machine used in the last sample
  const web = page.locator(".mrow", { hasText: "web" });
  await expect(web.getByTestId("usage-now")).toHaveText(/^\d\.\d\d processors, \d+ MiB memory$/, { timeout: 20_000 });
  expect(asked.filter((a) => a.startsWith(`/environments/${env}/metrics/trend?`)).length).toBeGreaterThanOrEqual(1);
  expect(asked.filter((a) => a === `/environments/${env}/metrics`)).toHaveLength(0);
  // the machine's tab: four charts with figures from the daemon
  await page.goto(machineUrl(env, "web"));
  await page.locator("#usage").scrollIntoViewIfNeeded();
  // a machine that has just come up has no figures until the daemon's next sample (15 seconds), and the page asks again then
  for (const t of ["Processors in use", "Memory", "Network", "Disk"])
    await expect(page.getByRole("heading", { name: t })).toBeVisible({
      timeout: 45_000,
    });
  await expect(
    page.locator('[data-chart="cpu"] path.usage-line, [data-chart="cpu"] circle.usage-dot').first(),
  ).toBeAttached({ timeout: 20_000 });
  await expect(page.locator('[data-chart="cpu"]').getByTestId("usage-readout")).toHaveText(
    /highest \d\.\d\d at \d{1,2}:\d\d(?:\s?[AP]M)?/,
  );
  const first = asked.filter((a) => a.includes(`/machines/web/metrics`));
  expect(first.length).toBeGreaterThanOrEqual(1);
  expect(first[0]).not.toContain("since=");
  // the daemon's `up` is an operation on this machine: its mark is on the charts (it may not be over when the first figures are
  // asked for: the mark comes with the next answer, within a sample)
  await expect(
    page
      .getByTestId("usage-events")
      .getByRole("button", { name: /^Up, finished/ })
      .first(),
  ).toBeVisible({ timeout: 30_000 });
  // the next request is for the new part only
  await expect
    .poll(() => asked.filter((a) => a.includes(`/machines/web/metrics`)).length, { timeout: 25_000 })
    .toBeGreaterThanOrEqual(2);
  for (const a of asked.filter((a) => a.includes(`/machines/web/metrics`)).slice(1)) expect(a).toContain("since=");
  // 24 hours is one request for the day, by the minute
  await page.getByRole("button", { name: "24 hours" }).click();
  await expect.poll(() => asked.some((a) => a.includes("step=60") && a.includes("since="))).toBe(true);
  // (a machine that has just come up has a few minutes of figures: the band of the highest values needs two steps of a minute)
  await expect(page.getByRole("button", { name: "24 hours" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByTestId("usage-stale")).toHaveCount(0, {
    timeout: 15_000,
  });
  await expect(page.locator('[data-chart="cpu"]').getByTestId("usage-readout")).toHaveText(/highest \d\.\d\d at /);
  // a machine that does not run has nothing to draw, and says why
  await page.goto(machineUrl(env, "db"));
  await page.locator("#usage").scrollIntoViewIfNeeded();
  await expect(page.locator("#usage")).toContainText(/hasn't been created yet|isn't running|is stopped/i, {
    timeout: 15_000,
  });
  await expect(page.locator(".usage-plot")).toHaveCount(0);
});

test("logs: off until a person switches them on; the lines the daemon kept are shown, filtered and deleted; destroy says what goes", async ({
  page,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web", "logs"));
  await expect(page.locator(".page-head .state")).toHaveText("Running", {
    timeout: 15_000,
  });
  const sw = page.getByRole("switch", { name: "Keep this machine's logs" });
  await expect(sw).toHaveAttribute("aria-checked", "false");
  await expect(page.getByRole("status", { name: "State of the logs" })).toContainText("Logs are off");
  await expect(page.getByRole("grid", { name: "Log lines" })).toHaveCount(0);
  // switching on: from now, and the page says whose choice it is
  await sw.click();
  await expect(sw).toHaveAttribute("aria-checked", "true");
  await expect(page.getByTestId("log-origin")).toHaveText("Set by a person");
  await expect(page.getByRole("status", { name: "State of the logs" })).toContainText(
    /Following the machine's journal|Catching up/,
  );
  const grid = page.getByRole("grid", { name: "Log lines" });
  await expect(grid.getByRole("row").first()).toContainText("Following began here");
  // what the machine writes now is kept: a provisioner prints lines in the fake machine's journal
  // the :up may still be running when the machine shows Running (409): ask again until the daemon takes it
  await waitFor(
    "the provision to be accepted",
    async () =>
      (
        await api("POST", `/environments/${env}/:provision`, {
          machines: ["web"],
        })
      ).status < 300,
    30_000,
  );
  await expect(grid.getByRole("row", { name: /provision/ }).first()).toBeVisible({ timeout: 20_000 });
  expect(await grid.getByRole("row").count()).toBeGreaterThan(1);
  // a line opens its details; a text that nothing says is "no line matches", with the way to clear it
  await grid
    .getByRole("row", { name: /provision/ })
    .first()
    .click();
  await expect(page.getByRole("dialog", { name: "Log line" })).toContainText("provision.service");
  await page.keyboard.press("Escape");
  await page.getByLabel("Text").fill("zzzz-nothing-says-this");
  await expect(page).toHaveURL(/q=zzzz/);
  await expect(page.getByText("No line matches these filters.")).toBeVisible();
  await page.getByRole("button", { name: "Clear filters", exact: true }).last().click();
  await expect(grid.getByRole("row").first()).toBeVisible();
  // settings: what is kept
  await page.getByRole("button", { name: "Settings" }).click();
  await expect(page.getByTestId("log-kept")).toContainText(/\d+ lines? (is|are) kept/);
  // the destroy dialog says how many lines go with the machine
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /Destroy/ }).click();
  await expect(page.getByRole("dialog", { name: "Destroy web?" }).getByTestId("destroy-logs")).toContainText(
    /\d+ lines? of its logs/,
  );
  await page.keyboard.press("Escape");
  // deleting the kept lines: the list goes, the switch stays
  await page.getByRole("button", { name: "Delete the kept lines" }).click();
  await page
    .getByRole("dialog", { name: "Delete the kept logs?" })
    .getByRole("button", { name: "Delete the lines" })
    .click();
  await expect(page.getByTestId("log-kept")).toHaveCount(0, {
    timeout: 10_000,
  });
  // a machine that was never switched on is off
  await page.goto(machineUrl(env, "db", "logs"));
  await expect(page.getByRole("switch", { name: "Keep this machine's logs" })).toHaveAttribute("aria-checked", "false");
});

test("telemetry: off until a person switches it on; then it listens, says nothing has arrived, shows how to send, and the lists are empty", async ({
  page,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  await signIn(page, machineUrl(env, "web", "telemetry"));
  await expect(page.locator(".page-head .state")).toHaveText("Running", {
    timeout: 15_000,
  });
  const sw = page.getByRole("switch", {
    name: "Take this machine's telemetry",
  });
  await expect(sw).toHaveAttribute("aria-checked", "false");
  await expect(page.getByRole("status", { name: "State of the telemetry" })).toContainText("Telemetry is off");
  await expect(
    page.getByRole("group", {
      name: "Export these in the machine, where the application starts",
    }),
  ).toContainText("OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318");
  await sw.click();
  await expect(sw).toHaveAttribute("aria-checked", "true");
  await expect(page.getByTestId("telemetry-origin")).toHaveText("Set by a person");
  await expect(page.getByRole("status", { name: "State of the telemetry" })).toContainText(
    /Listening on 127\.0\.0\.1:4318/,
  );
  await expect(page.getByRole("status", { name: "Traces" })).toContainText("No trace has arrived yet");
  await page.getByRole("button", { name: "Metrics", exact: true }).click();
  await expect(page.getByRole("status", { name: "Metrics" })).toContainText("No metric has arrived yet");
  // the choice is the daemon's: another page of it, and a machine that was never switched on
  await page.goto(machineUrl(env, "web", "telemetry"));
  await expect(page.getByRole("switch", { name: "Take this machine's telemetry" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await page.goto(machineUrl(env, "db", "telemetry"));
  await expect(page.getByRole("switch", { name: "Take this machine's telemetry" })).toHaveAttribute(
    "aria-checked",
    "false",
  );
  // forgetting the choice goes back to off
  await page.goto(machineUrl(env, "web", "telemetry"));
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "Forget this choice" }).click();
  await expect(page.getByRole("switch", { name: "Take this machine's telemetry" })).toHaveAttribute(
    "aria-checked",
    "false",
  );
  await expect(page.getByTestId("telemetry-origin")).toHaveText("Not set by anyone");
});

// --- Through another address (ui.public_urls) ---------------------------------------------------------------------------

test("a listed address: sign in through a forwarder on another port, open a terminal; the loopback link is bound to its own address", async ({
  page,
  browser,
}) => {
  const { env } = await seedShop();
  await api("POST", `/environments/${env}/:up`, {});
  // The daemon was started with ui.public_urls listing the forwarder: `ui --url` prints the link at it.
  const { stdout } = await uiCommand("--url", FORWARD_URL);
  const link = stdout.match(/https?:\/\/\S+#login=\S+/)![0];
  expect(new URL(link).origin).toBe(FORWARD_URL);
  await page.goto(link.replace("#login=", `environments/${env}/machines/web/terminal#login=`));
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  expect(new URL(page.url()).origin).toBe(FORWARD_URL);
  await page.locator(".logbox").click();
  await page.keyboard.type("through-the-forwarder");
  await expect
    .poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes("through-the-forwarder"))
    .toBe(true);

  // Without --url the link is at the first listed address, with the loopback one on the standard error.
  const plain = await uiCommand();
  expect(plain.stdout.startsWith(FORWARD_URL + "/#login=")).toBe(true);
  expect(plain.stderr).toContain("From this computer: " + UI_URL + "/#login=");

  // A link carries its address: the loopback link does not sign in at the forwarder's address, and is spent trying.
  const lb = (await uiCommand("--url", UI_URL)).stdout.match(/#login=\S+/)![0];
  const other = await browser.newContext();
  const p2 = await other.newPage();
  await p2.goto(FORWARD_URL + "/" + lb);
  await expect(
    p2.getByRole("heading", {
      name: "That login was made for another address",
    }),
  ).toBeVisible();
  await other.close();
  // An address that is not listed is refused outright.
  const bad = await uiCommand("--url", "http://localhost:1").catch((e) => e);
  expect(String(bad.stderr ?? bad)).toMatch(/not a public URL/);
});

test("an address added for a while: signs in, and ends with its sessions when removed", async ({ page, request }) => {
  expect((await request.get(FORWARD_DYNAMIC_URL + "/")).status()).toBe(403); // not accepted yet
  const added = await uiCommand("--public-url", FORWARD_DYNAMIC_URL, "--ttl", "10m");
  expect(added.stderr).toContain(`accepts ${FORWARD_DYNAMIC_URL} until`);
  const link = added.stdout.match(/https?:\/\/\S+#login=\S+/)![0];
  await page.goto(link);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  expect((await uiCommand("--list-public-urls")).stdout).toContain(`${FORWARD_DYNAMIC_URL}\truntime\texpires`);
  // Leave the page first: the cards ask for their trend every 15 seconds, and once the address is gone each answer is a 403 (the
  // address check, as intended), which would be a console error that the fixtures refuse.
  await page.goto("about:blank");
  await uiCommand("--remove-public-url", FORWARD_DYNAMIC_URL);
  expect((await request.get(FORWARD_DYNAMIC_URL + "/")).status()).toBe(403);
});

// --- Behind a tunnel or an identity-aware proxy ----------------------------------------------------------------------------
//
// The harness runs two forwarders (see `proxy()` in scripts/e2e-daemon.mjs): "tunnel", which authenticates the browser with a
// cookie of its own and answers `401 www-authenticate: tunnel` without it, as a private dev tunnel does; and "iap", which
// does the same with a `302` to an identity provider and refuses a request that carries an Authorization header it doesn't
// know. Both are in ui.public_urls. The daemon must sign in, call the API, open a terminal and a screen through them.

const PROXIES = {
  "a private tunnel": TUNNEL_URL,
  "an identity-aware proxy": IAP_URL,
  // What a dev tunnel does by default: the daemon sees `Host: localhost:PORT` and the browser's Origin.
  "a tunnel that rewrites Host to localhost": REWRITE_URL,
  "an anonymous tunnel that rewrites Host to localhost": REWRITE_OPEN_URL,
} as const;

async function signInThrough(page: Page, base: string, path = "/") {
  const { stdout } = await uiCommand("--url", base);
  const link = stdout.match(/https?:\/\/\S+#login=\S+/)![0];
  expect(new URL(link).origin).toBe(base);
  await page.goto("about:blank");
  await page.goto(link.replace("#login=", `${path.replace(/^\//, "")}#login=`));
}

for (const [name, base] of Object.entries(PROXIES)) {
  test(`behind ${name}: signs in, loads the data, opens a terminal and a screen`, async ({ page }) => {
    const { env } = await seedShop();
    await api("POST", `/environments/${env}/:up`, {});
    const calls: { url: string; headers: Record<string, string> }[] = [];
    page.on("request", (r) => r.url().includes("/wei/1.0/") && calls.push({ url: r.url(), headers: r.headers() }));

    await signInThrough(page, base, `environments/${env}/machines/web/terminal`);
    await expect(page.getByText("Connected", { exact: true })).toBeVisible({
      timeout: 15_000,
    });
    expect(new URL(page.url()).origin).toBe(base);
    await page.locator(".logbox").click();
    await page.keyboard.type("through-the-proxy");
    await expect
      .poll(async () => (await page.locator(".xterm-rows").first().innerText()).includes("through-the-proxy"))
      .toBe(true);

    // The data pages (a call per page, and the event stream).
    await page.goto(base + "/");
    await expect(page.getByRole("region", { name: env })).toBeVisible();

    // The token travels in the daemon's own header, never in Authorization, which a proxy reads as its credential.
    expect(calls.filter((c) => c.headers["x-wei-token"]).length).toBeGreaterThan(3);
    expect(calls.filter((c) => c.headers["authorization"])).toEqual([]);

    // A screen: its channel is a WebSocket through the proxy, with the proxy's cookie.
    await page.goto(base + machineUrl(env, "web", "screen"));
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(screenStatus(page)).toContainText("Keys go to the machine now", { timeout: 30_000 });
  });
}

test("behind an identity-aware proxy: its sign-in ending is said in words, and reloading returns to the session", async ({
  page,
}) => {
  await signInThrough(page, IAP_URL);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  await page.evaluate(() => fetch("/__proxy/expire"));
  // The next call is answered with a redirect to the identity provider.
  await page.getByRole("link", { name: "Boxes" }).first().click();
  await expect(
    page.getByRole("heading", {
      name: "The proxy in front of the daemon wants you to sign in again",
    }),
  ).toBeVisible();
  // Reloading goes through the proxy's sign-in; the daemon's session was kept.
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
});

test("behind a private tunnel: the tunnel's refusal is told from the daemon's", async ({ page, allow }) => {
  allow.console.push(/401|Failed to load resource/);
  await signInThrough(page, TUNNEL_URL);
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  await page.evaluate(() => fetch("/__proxy/expire"));
  await page.getByRole("link", { name: "Boxes" }).first().click();
  await expect(
    page.getByRole("heading", {
      name: "A proxy or tunnel in front of the daemon refused the request",
    }),
  ).toBeVisible();
  await expect(page.getByTestId("login-diagnostics")).toContainText("asked for: tunnel");
});

test("a link made for another address says so on the sign-in page, with the address the page is at", async ({
  page,
  allow,
}) => {
  allow.console.push(/401|Failed to load resource/);
  const lb = (await uiCommand("--url", UI_URL)).stdout.match(/#login=\S+/)![0];
  await page.goto("about:blank");
  await page.goto(TUNNEL_URL + "/" + lb);
  await expect(
    page.getByRole("heading", {
      name: "That login was made for another address",
    }),
  ).toBeVisible();
  await expect(page.getByTestId("login-diagnostics")).toContainText(TUNNEL_URL);
  await expect(page.getByTestId("login-diagnostics")).toContainText("the link was made for loopback");
});

test("a Host that is not accepted at all gets a page that says so, without listing what is accepted", async ({
  page,
  allow,
}) => {
  allow.console.push(/403|Failed to load resource/);
  const port = new URL(UI_URL).port;
  const resp = await page.goto(`http://unlisted.test:${port}/`);
  expect(resp?.status()).toBe(403);
  await expect(page.getByRole("heading", { name: "This address is not allowed" })).toBeVisible();
  await expect(page.locator("body")).toContainText(`unlisted.test:${port}`);
  await expect(page.locator("body")).toContainText("ui --public-url");
  const text = await page.locator("body").innerText();
  expect(text).not.toContain("tunnel.test");
  expect(text).not.toContain("iap.test");
});

test("volumes: Export is a browser download from a link with a token, under the real CSP; the link works once and is not the session", async ({
  page,
  allow,
}, testInfo) => {
  allow.console.push(/401/); // the link followed a second time, on purpose
  const { env } = await seedShop();
  const made = await api("POST", `/environments/${env}/volumes`, {
    name: "app",
    kind: "config",
    files: [{ key: "k", content: "v" }],
  });
  expect(made.status).toBe(200);
  await signIn(page, `/environments/${env}/volumes`);
  const row = page.getByTestId("volume-app");
  const [download] = await Promise.all([page.waitForEvent("download"), row.getByTestId("vol-export").click()]);
  expect(download.suggestedFilename()).toBe(`wei-volume-${env}-app.tar.gz`);
  const file = testInfo.outputPath("app.tar.gz");
  await download.saveAs(file);
  const { readFileSync } = await import("node:fs");
  const bytes = readFileSync(file);
  expect([bytes[0], bytes[1]]).toEqual([0x1f, 0x8b]); // gzip
  await expect(page.getByText("the download of")).toBeVisible();
  // The address that was followed has a token and no session; followed again it is spent.
  const url = new URL(download.url());
  expect(url.search).toMatch(/^\?token=[\w-]{40,}$/);
  const session = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  expect(download.url()).not.toContain(session);
  const again = await page.request.get(url.pathname + url.search);
  expect(again.status()).toBe(401);
  expect((await again.json()).metadata.code).toBe("export_token_invalid");
  // Nothing else is open to a token: not the session's API.
  const token = url.searchParams.get("token")!;
  expect((await page.request.get(`/wei/1.0/environments/${env}/volumes/app?token=${token}`)).status()).toBe(401);
});

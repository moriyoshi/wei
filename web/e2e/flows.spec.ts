import { test, expect, act, stateMenu } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

const machineUrl = (env: string, m: string, tab = "") => `/environments/${env}/machines/${m}${tab ? "/" + tab : ""}`;

test("environments page shows every project and machine with text states", async ({ page, app }) => {
  await app.login();
  for (const env of ["shop", "blog", "lab"]) await expect(page.getByRole("region", { name: env })).toBeVisible();
  const lab = page.getByRole("region", { name: "lab" });
  await expect(lab.getByText("Suspended")).toBeVisible();
  await expect(lab.getByText("Not created")).toBeVisible();
  await expect(lab.getByText("Error", { exact: true })).toBeVisible();
  await expect(lab.getByText("The instance failed to start: no space left on device.")).toBeVisible();
  await expect(lab.getByText("Not in the spec any more.")).toBeVisible();
  const shop = page.getByRole("region", { name: "shop" });
  await expect(shop.getByText("Spec changed. Reload to apply it.")).toBeVisible();
  await expect(shop.getByText("Outdated agent (0.3.9)")).toBeVisible();
  await expect(shop.getByText("Some steps run only from the CLI. This page skips them.")).toBeVisible();
  await expect(shop.locator("time").first()).toHaveAttribute("title", /20\d\d/);
});

test("empty state explains that the CLI creates environments", async ({ page, app }) => {
  await app.reset("empty");
  await app.login();
  await expect(page.getByRole("heading", { name: "No environments yet" })).toBeVisible();
  await expect(page.getByText("wei up")).toBeVisible();
  await expect(page.getByRole("link", { name: "Launch from a box" })).toHaveAttribute("href", "/boxes");
  await expect(page.locator("main")).not.toContainText("vagrant up");
});

test("up from a stopped machine: progress, state change and a finished log", async ({ page, app }) => {
  await app.login(machineUrl("blog", "site"));
  await expect(page.locator(".page-head .state", { hasText: "Stopped" })).toBeVisible();
  await act(page, "Up");
  await expect(page.getByText("Up on blog started.")).toBeVisible();
  await expect(page.locator(".page-head .state", { hasText: "Running" })).toBeVisible();
  await page.locator("#log").scrollIntoViewIfNeeded();
  await expect.poll(() => app.termText()).toContain("OK up succeeded");
  expect(await app.termText()).toContain("Starting");
});

test("halt, then resume flow through states", async ({ page, app }) => {
  await app.login(machineUrl("shop", "db"));
  await act(page, "Halt");
  await expect(stateMenu(page)).toContainText("Stopped");
  // A stopped machine offers Up, and Halt is in the menu with the reason it is off.
  await stateMenu(page).click();
  await expect(page.getByRole("menuitem", { name: "Up", exact: true })).not.toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("menuitem", { name: /^Halt$|^Halt / })).toContainText("It isn't running.");
});

test("destroy asks first and names what goes", async ({ page, app }) => {
  await app.login(machineUrl("blog", "site"));
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Destroy..." }).click();
  const dialog = page.getByRole("dialog", { name: "Destroy site?" });
  await expect(dialog).toContainText("blog-site");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
  await expect(stateMenu(page)).toContainText("Stopped");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Destroy..." }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Destroy" }).click();
  await expect(stateMenu(page)).toContainText("Not created");
});

test("environment-wide destroy lists machines and needs the name typed", async ({ page, app }) => {
  await app.login("/environments/shop");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /Destroy all/ }).click();
  const dialog = page.getByRole("dialog");
  for (const n of ["shop-web", "shop-db", "shop-worker"]) await expect(dialog).toContainText(n);
  const confirm = dialog.getByRole("button", { name: "Destroy" });
  await expect(confirm).toBeDisabled();
  await dialog.getByLabel(/Type/).fill("shop");
  await expect(confirm).toBeEnabled();
  await dialog.getByRole("button", { name: "Cancel" }).click();
});

test("busy machine: actions are off with the reason, and cancelling ends the operation", async ({ page, app }) => {
  await app.login(machineUrl("lab", "runner"));
  await stateMenu(page).click();
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("status").filter({ hasText: "Busy: provision is running." })).toBeVisible();
  await act(page, "Cancel");
  await expect(page.getByText(/Cancelling/)).toBeVisible();
  await stateMenu(page).click();
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).not.toHaveAttribute("aria-disabled", "true", {
    timeout: 15_000,
  });
  await page.keyboard.press("Escape");
  await page.goto("/activity");
  await expect(page.getByRole("table").locator(".badge", { hasText: "Cancelled" }).first()).toBeVisible();
});

test("a 409 links to the operation in the way", async ({ page, app, request, allow }) => {
  allow.console.push(/409/);
  await app.login(machineUrl("blog", "site"));
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session"));
  await app.config({ mute_events: true });
  const op = await request.post("/wei/1.0/environments/blog/:up", {
    headers: { Authorization: `Bearer ${token}` },
    data: {},
  });
  const id = (await op.json()).metadata.id;
  await act(page, "Reload");
  const link = page.getByRole("link", { name: /operation in the way/ }).first();
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("href", `/activity/${id}`);
  await app.config({ mute_events: false });
});

test("provisioner results, rerunning a single provisioner and a failing one", async ({ page, app }) => {
  await app.login(machineUrl("shop", "worker"));
  const row = page.getByRole("row", { name: /app/ });
  await expect(row).toContainText("failed");
  await expect(row).toContainText("exit 1");
  await page.getByRole("button", { name: "Run again: bootstrap" }).click();
  await expect(page.getByText("Provisioner bootstrap started.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Run again: app" })).toBeEnabled();
  // The app provisioner fails on purpose; the failure is reported.
  await page.getByRole("button", { name: "Run again: app" }).click();
  await expect(page.getByText(/provision failed on shop \/ worker/)).toBeVisible({ timeout: 20_000 });
});

test("provision options pick one provisioner", async ({ page, app }) => {
  await app.login(machineUrl("shop", "web"));
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: "Provision" }).click();
  const d = page.getByRole("dialog", { name: "Provision" });
  await expect(d).toContainText("run only from the CLI");
  await d.getByLabel("utf8").check();
  await d.getByRole("button", { name: "Provision" }).click();
  await page.locator("#log").scrollIntoViewIfNeeded();
  await expect.poll(() => app.termText()).toContain("OK provision succeeded");
});

test("snapshots: save, restore and delete with confirmation", async ({ page, app }) => {
  await app.login(machineUrl("blog", "site", "snapshots"));
  await page.getByLabel("Name").fill("e2e-snap");
  await page.getByRole("button", { name: "Save snapshot" }).click();
  await expect(page.getByRole("cell", { name: "e2e-snap", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Restore e2e-snap" }).click();
  const d = page.getByRole("dialog", { name: "Restore e2e-snap?" });
  await expect(d).toContainText("site");
  await d.getByRole("button", { name: "Restore" }).click();
  await expect(page.getByText("Restore of e2e-snap started.")).toBeVisible();
  await expect(page.locator(".page-head .state", { hasText: "Running" })).toBeVisible();
  await page.getByRole("button", { name: "Delete e2e-snap" }).click();
  await page.getByRole("dialog", { name: "Delete e2e-snap?" }).getByRole("button", { name: "Delete snapshot" }).click();
  await expect(page.getByRole("cell", { name: "e2e-snap", exact: true })).toBeHidden();
});

test("boxes: add with progress, 400 field errors, and remove with confirmation", async ({ page, app, allow }) => {
  allow.console.push(/400/);
  await app.config({ slow_boxes: true });
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
  const d = page.getByRole("dialog", { name: "Add a box" });
  await d.getByLabel("Name").fill("team/db");
  await d.getByLabel("Download address (optional)").fill("http://example.com/box.tar");
  await d.getByRole("button", { name: "Add box" }).click();
  await expect(d.getByText("The address must start with https://.")).toBeVisible();
  await d.getByLabel("Download address (optional)").fill("https://example.com/box.tar");
  await d.getByRole("button", { name: "Add box" }).click();
  await expect(d.getByRole("progressbar")).toBeVisible();
  await expect(d.getByText("The box was added.")).toBeVisible({ timeout: 20_000 });
  await d.getByRole("button", { name: "Close" }).click();
  await expect(page.getByRole("cell", { name: /^team\/db/ })).toBeVisible();
  await page.getByRole("button", { name: "Remove team/db" }).click();
  const c = page.getByRole("dialog", { name: "Remove team/db?" });
  await expect(c).toContainText("Machines already created from it keep working");
  await c.getByRole("button", { name: "Remove box" }).click();
  await expect(page.getByRole("cell", { name: /^team\/db/ })).toBeHidden();
});

test("SSH details show for a running machine only", async ({ page, app }) => {
  await app.login(machineUrl("shop", "web"));
  await page.getByRole("button", { name: "Show SSH details" }).click();
  await expect(page.getByText("ssh -i shop-web.key -p")).toBeVisible();
  await page.goto(machineUrl("blog", "site"));
  await expect(page.getByText("SSH details are available while the machine is running.")).toBeVisible();
});

test("Incus not ready: banner, and actions off with the reason", async ({ page, app }) => {
  await app.reset("notready");
  await app.login(machineUrl("shop", "web"));
  await expect(page.getByText(/Incus isn't ready yet: Waiting for incusd/).first()).toBeVisible();
  await stateMenu(page).click();
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  await expect(
    page.getByRole("main").getByRole("status").filter({ hasText: "Incus isn't ready" }).first(),
  ).toBeVisible();
});

test("machine configuration is read-only and flags CLI-only steps", async ({ page, app }) => {
  await app.login(machineUrl("shop", "web", "configuration"));
  await expect(page.getByText("Change the Vagrantfile and run the CLI")).toBeVisible();
  await expect(page.getByText("trigger before :up")).toBeVisible();
  await expect(page.getByText("ansible provisioner (runs on the host)")).toBeVisible();
});

test("ports: only http links to the reported host, corrected ports are marked", async ({ page, app }) => {
  await app.login(machineUrl("shop", "web"));
  const links = page.getByRole("main").locator('a[target="_blank"]');
  await expect(links).toHaveCount(2);
  await expect(links.first()).toHaveAttribute("href", "http://127.0.0.1:8080/");
  await expect(links.first()).toHaveAttribute("rel", "noopener noreferrer");
  await expect(page.getByText("corrected, asked for 3000")).toBeVisible();
});

test("unknown machine and unknown page have clear dead ends", async ({ page, app }) => {
  await app.login("/environments/shop/machines/nope");
  await expect(page.getByRole("heading", { name: "That machine doesn't exist" })).toBeVisible();
  await page.goto("/nothing-here");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
});

test("the page-wide live regions have names, so they can be told apart", async ({ page, app }) => {
  await app.login();
  await expect(
    page.getByRole("status", { name: "Connection to the daemon" }).filter({ hasText: "Live" }),
  ).toBeVisible();
  await expect(page.getByRole("status", { name: "Notifications" })).toHaveCount(1);
  await expect(page.getByRole("alert", { name: "Error notifications" })).toHaveCount(1);
  // None of them is an unnamed status or alert region.
  const unnamed = await page.evaluate(() =>
    [...document.querySelectorAll("[role=status], [role=alert], [aria-live]")]
      .filter(
        (el) =>
          !el.closest("[hidden]") &&
          !el.getAttribute("aria-label") &&
          !el.getAttribute("aria-labelledby") &&
          el.closest(".sidebar-foot, .toast-region, header"),
      )
      .map((el) => el.className),
  );
  expect(unnamed).toEqual([]);
});

import { test, expect, act, stateMenu } from "./fixtures";
import type { Page } from "@playwright/test";

test.beforeEach(async ({ app }) => app.reset());

const TABS = ["", "/logs", "/telemetry", "/terminal", "/screen", "/snapshots", "/settings"];
const box = async (page: Page, loc: ReturnType<Page["locator"]>) => {
  const b = (await loc.boundingBox())!;
  return [b.x, b.y, b.width, b.height].map((n) => Math.round(n * 2) / 2);
};

// One header on every tab: the tab bar does not move when the tab changes, and the header holds no actions (they are in the Overview).
for (const size of [
  { width: 1280, height: 800 },
  { width: 1024, height: 768 },
  { width: 700, height: 800 },
]) {
  for (const url of ["/environments/shop/machines/web", "/environments/lab/machines/runner"]) {
    test(`the header and tab bar are in the same place on every tab at ${size.width}px, with no actions in the header (${url.split("/").pop()})`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize(size);
      await app.login(url);
      const seen: Record<string, number[][]> = {};
      for (const t of TABS) {
        await page.goto(url + t);
        await expect(page.getByRole("tab", { name: "Overview" })).toBeVisible();
        await expect(page.getByRole("group", { name: "Machine actions" })).toHaveCount(0);
        await expect(page.locator(".machine-top").getByRole("button", { name: /: actions for |More/ })).toHaveCount(0);
        seen[t || "/overview"] = [await box(page, page.locator(".tabs")), await box(page, page.locator(".page-head"))];
      }
      const first = seen["/overview"]!;
      for (const [t, v] of Object.entries(seen)) expect(v, `tab ${t}`).toEqual(first);
    });
  }
}

const pane = (page: Page, name: string) => page.getByRole("region", { name, exact: true });

test("the state pull-down is the State row of the Status pane, and there is no More menu", async ({ page, app }) => {
  await app.login("/environments/shop/machines/web");
  const status = pane(page, "Status");
  await expect(status.getByRole("button", { name: "Running: actions for web" })).toBeVisible();
  await expect(stateMenu(page)).toHaveCount(1);
  await expect(page.getByRole("button", { name: "More" })).toHaveCount(0);
  for (const n of ["Up", "Reload", "Halt", "Resume", "Suspend", "Provision"])
    await expect(page.getByRole("button", { name: n, exact: true })).toHaveCount(0);
  // the state is the row's value: no second, plain state badge beside it
  await expect(status.locator("dt", { hasText: "State" })).toBeVisible();
  await expect(status.locator(".state")).toHaveCount(1);
});

test("the Overview's panes are in order: the Spec is the lowermost, Other actions come right below SSH", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  const ys: Record<string, number> = {};
  for (const [k, loc] of [
    ["status", pane(page, "Status")],
    ["prov", pane(page, "Provisioners")],
    ["ssh", pane(page, "SSH")],
    ["other", pane(page, "Other actions")],
    ["usage", page.locator("#usage")],
    ["spec", page.locator("#cfg-spec")],
  ] as const) {
    await expect(loc.first()).toBeAttached();
    ys[k] = (await loc.first().evaluate((e) => e.getBoundingClientRect().top + window.scrollY)) as number;
  }
  const order = Object.entries(ys)
    .sort((a, b) => a[1] - b[1])
    .map(([k]) => k);
  expect(order, JSON.stringify(ys)).toEqual(["status", "prov", "ssh", "other", "usage", "spec"]);
  // the address of a spec section still goes to it
  await page.goto("/environments/shop/machines/web#cfg-main");
  await expect(page.locator("#cfg-main")).toBeInViewport();
});

test("Other actions: Package as a box is there while the machine runs; Destroy asks first", async ({ page, app }) => {
  await app.login("/environments/shop/machines/web");
  const other = pane(page, "Other actions");
  const pkg = other.getByRole("button", { name: "Package as a box..." });
  await expect(pkg).toBeEnabled();
  await other.getByRole("button", { name: "Destroy..." }).click();
  await expect(page.getByRole("dialog", { name: "Destroy web?" })).toBeVisible();
  await page.keyboard.press("Escape");
  // a stopped machine can be packaged
  await page.goto("/environments/blog/machines/site");
  await expect(
    pane(page, "Other actions").getByRole("button", {
      name: "Package as a box...",
    }),
  ).toBeEnabled();
  await pane(page, "Other actions").getByRole("button", { name: "Package as a box..." }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
});

test("Provisioners: Run all... opens the Provision dialog when there are provisioners, and is not there when there are none", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  const prov = pane(page, "Provisioners");
  await prov.getByRole("button", { name: "Run all..." }).click();
  await expect(page.getByRole("dialog", { name: "Provision" })).toBeVisible();
  await page.keyboard.press("Escape");
  // off, with its reason beside it, while the machine isn't running
  await page.goto("/environments/blog/machines/site");
  const off = pane(page, "Provisioners").getByRole("button", {
    name: "Run all...",
  });
  await expect(off).toBeDisabled();
  await expect(off).toHaveAccessibleDescription("It isn't running.");
  // no provisioners: no button, the pane says so
  await page.goto("/environments/lab/machines/vm1");
  await expect(pane(page, "Provisioners")).toContainText("This machine has no provisioners.");
  await expect(pane(page, "Provisioners").getByRole("button")).toHaveCount(0);
});

test("the Status pane's links to the Settings tab are small, and still name where they go", async ({ page, app }) => {
  await app.login("/environments/shop/machines/web");
  const link = pane(page, "Status").getByRole("link", {
    name: "Tailnet settings",
  });
  await expect(link).toHaveText("Settings");
  const [size, body] = await Promise.all([
    link.evaluate((e) => parseFloat(getComputedStyle(e).fontSize)),
    page.locator("body").evaluate((e) => parseFloat(getComputedStyle(e).fontSize)),
  ]);
  expect(size).toBeLessThan(body);
});

test("the state menu: the actions with their reasons, then the options; Provision, Package and Destroy are not in it", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await stateMenu(page).click();
  const items = page.getByRole("menuitem");
  const names = (await items.allInnerTexts()).map((t) => t.split("\n")[0]!.trim());
  expect(names).toEqual([
    "Up",
    "Resume",
    "Halt",
    "Reload",
    "Up with options...",
    "Reload with options...",
    "Suspend",
    "Force stop...",
  ]);
  await expect(page.getByRole("menuitem", { name: /^Up(?! with)/ })).toContainText(/Already running/); // off, with its reason
  await expect(page.getByRole("menuitem", { name: /^Up(?! with)/ })).toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).not.toHaveAttribute("aria-disabled", "true");
  await expect(page.getByRole("menuitem", { name: /Provision|Package|Destroy/ })).toHaveCount(0);
  // an item that opens a dialog
  await page.getByRole("menuitem", { name: "Force stop..." }).click();
  await expect(page.getByRole("dialog", { name: "Force stop?" })).toBeVisible();
  await page.keyboard.press("Escape");
  await stateMenu(page).click();
  await page.getByRole("menuitem", { name: "Reload with options..." }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
});

test("while an operation runs the state menu starts with View log and Cancel", async ({ page, app }) => {
  await app.login("/environments/lab/machines/runner");
  await expect(stateMenu(page)).toHaveAccessibleName(/running: actions for runner$/);
  await stateMenu(page).click();
  const names = (await page.getByRole("menuitem").allInnerTexts()).map((t) => t.split("\n")[0]!.trim());
  expect(names.slice(0, 2)).toEqual(["View log", "Cancel"]);
  await expect(page.getByRole("menuitem", { name: /^Halt/ })).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  await expect(stateMenu(page)).toBeFocused();
  await act(page, "View log");
  await expect(page).toHaveURL(/\/activity\//);
  await page.goBack();
  await act(page, "Cancel");
  await expect(page.getByText(/Cancelling/)).toBeVisible();
  await expect(stateMenu(page)).not.toHaveAccessibleName(/running:/, {
    timeout: 15_000,
  });
});

// Opening the state menu must not move the page (its portal is mounted beside the trigger, and the wrapper takes no room).
for (const url of ["/environments/shop/machines/web", "/environments/lab/machines/runner"]) {
  test(`opening the state menu does not move the Status pane (${url.split("/").pop()})`, async ({ page, app }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await app.login(url);
    const trigger = stateMenu(page);
    const status = pane(page, "Status");
    await expect(trigger).toBeVisible();
    const before = [await box(page, trigger), await box(page, status), await box(page, pane(page, "Provisioners"))];
    await trigger.click();
    await expect(page.getByRole("menu")).toBeVisible();
    expect([await box(page, trigger), await box(page, status), await box(page, pane(page, "Provisioners"))]).toEqual(
      before,
    );
    const m = (await page.getByRole("menu").boundingBox())!;
    expect(m.x).toBeGreaterThanOrEqual(0);
    expect(m.x + m.width).toBeLessThanOrEqual(1280);
    // the menu is drawn above the panes below it: its last item is what a click at its middle reaches
    const last = page.getByRole("menuitem").last();
    const lb = (await last.boundingBox())!;
    const hit = await page.evaluate(
      ([x, y]) => document.elementFromPoint(x!, y!)?.closest('[role="menuitem"]') !== null,
      [lb.x + lb.width / 2, lb.y + lb.height / 2],
    );
    expect(hit).toBe(true);
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
  });
}

// The Operations tab: the operations of this machine as a table; the output is on the operation's own page.
test("the Operations tab lists this machine's operations, newest first, and the old #log and /log lead to it", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  const tabs = (await page.getByRole("tab").allInnerTexts()).map((t) => t.trim());
  expect(tabs.indexOf("Operations")).toBe(tabs.indexOf("Logs") + 1);
  await expect(page.locator("#log")).toHaveCount(0); // not in the Overview any more
  await expect(pane(page, "Operations")).toHaveCount(0);
  // do something, and it is the first row
  await act(page, "Reload");
  await page.getByRole("tab", { name: "Operations" }).click();
  await expect(page).toHaveURL(/\/machines\/web\/operations$/);
  const ops = pane(page, "Operations");
  await expect(ops.getByRole("columnheader", { name: "Action", exact: true })).toBeVisible();
  await expect(ops.getByRole("columnheader", { name: "Status" })).toBeVisible();
  await expect(ops.getByRole("columnheader", { name: "Started" })).toBeVisible();
  await expect(ops.getByRole("columnheader", { name: "Machines" })).toHaveCount(0); // only this machine's own operations
  await expect(ops.getByRole("row").nth(1)).toContainText(/reload/i);
  // no select and no inline stream: the log is on the operation's page
  await expect(page.locator(".xterm-rows")).toHaveCount(0);
  await ops.getByRole("link", { name: "Log of reload" }).click();
  await expect(page).toHaveURL(/\/activity\//);
  await expect(page.locator(".xterm-rows").first()).toBeVisible();
  // old addresses
  await page.goto("/environments/shop/machines/web/log");
  await expect(page).toHaveURL(/\/machines\/web\/operations$/);
  await expect(page.getByRole("tab", { name: "Operations" })).toHaveAttribute("aria-selected", "true");
  await page.goto("/environments/shop/machines/web#log");
  await expect(page).toHaveURL(/\/machines\/web\/operations$/);
});

test("the Operations tab: a running operation is first, with Cancel; an operation of several machines adds a Machines column", async ({
  page,
  app,
}) => {
  await app.login("/environments/lab/machines/runner/operations");
  const ops = pane(page, "Operations");
  const first = ops.getByRole("row").nth(1);
  await expect(first).toContainText("Running");
  await first.getByRole("button", { name: "Cancel provision" }).click();
  await expect(page.getByText(/Cancelling/)).toBeVisible();
  await expect(ops.getByRole("button", { name: /^Cancel/ })).toHaveCount(0, {
    timeout: 15_000,
  });
  // an operation that covered the other machines too
  await page.goto("/environments/shop");
  await page.getByRole("button", { name: "More" }).click();
  await page.getByRole("menuitem", { name: /Provision \(/ }).click();
  await page.getByRole("dialog", { name: "Provision" }).getByRole("button", { name: "Provision" }).click();
  await expect(page.getByText(/Provision on shop started/)).toBeVisible();
  await page.goto("/environments/shop/machines/web/operations");
  await expect(pane(page, "Operations").getByRole("columnheader", { name: "Machines" })).toBeVisible();
});

// The tab used to take the environment's last 100 operations and keep this machine's: a machine whose operations are older than
// those said it had none. The daemon filters by machine before it cuts the list.
test("the Operations tab lists a machine's old operations under more than 100 newer ones of other machines", async ({
  page,
  app,
  request,
}) => {
  const seed = (operations: unknown[]) => request.post("/__mock/operations", { data: { operations } });
  await seed([
    { action: "provision", environment: "shop", machines: ["worker"], ago_s: 200_000 },
    { action: "halt", environment: "shop", machines: ["worker"], ago_s: 190_000 },
    { action: "reload", environment: "shop", machines: ["web"], ago_s: 1000, count: 120 },
  ]);
  await app.login("/environments/shop/machines/worker/operations");
  const ops = pane(page, "Operations");
  await expect(ops.getByRole("row")).toHaveCount(3); // the header and the two
  await expect(ops.getByRole("row").nth(1)).toContainText(/halt/i);
  await expect(ops.getByRole("row").nth(2)).toContainText(/provision/i);
  await expect(ops).not.toContainText(/No operations have run on this machine yet/);
  // the other machine has its newest 100 of the 120
  await page.goto("/environments/shop/machines/web/operations");
  await expect(pane(page, "Operations").getByRole("row")).toHaveCount(101);
  // a machine without its environment is refused by the daemon, naming the field
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const refused = await request.get("/wei/1.0/operations?machine=web", {
    headers: { Authorization: `Bearer ${token}` },
  });
  expect(refused.status()).toBe(400);
  expect(await refused.text()).toContain("/environment");
});

test("the Operations tab of a machine that nothing was done to says so", async ({ page, app }) => {
  await app.login("/environments/shop/machines/worker/operations");
  await expect(pane(page, "Operations")).toContainText(/No operations have run on this machine yet/);
  await expect(pane(page, "Operations").getByRole("table")).toHaveCount(0);
});

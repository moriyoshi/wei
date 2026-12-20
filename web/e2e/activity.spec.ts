import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// Activity (the change log, web/mock/changes.mjs) and the tabs of an environment page: the Activity page's list and its filters in the
// address, the environment's own Activity tab, the tabs' addresses and the old anchors that lead to them.
const seed = (page: Page, entries: object[]) => page.request.post("/__mock/changes", { data: { entries } });
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const api = async (page: Page, method: string, path: string, data?: unknown) =>
  page.request.fetch(`/wei/1.0${path}`, {
    method,
    data,
    headers: { Authorization: `Bearer ${await token(page)}` },
  });
const rows = (page: Page) => page.getByTestId("change");

const ENTRIES = [
  {
    environment: "shop",
    kind: "volume",
    action: "create",
    subject: "data",
    by: "person",
    detail: "shared, 1073741824 bytes",
  },
  {
    environment: "shop",
    kind: "volume",
    action: "mount",
    subject: "data",
    machines: ["web"],
    by: "machine:web",
    detail: "at /mnt/data",
  },
  {
    environment: "shop",
    kind: "volume",
    action: "sync",
    subject: "cache",
    by: "vagrantfile",
    detail: "from the Vagrantfile",
  },
  {
    environment: "blog",
    kind: "egress-rule",
    action: "add",
    subject: "api.example.org",
    by: "web",
    detail: "allow api.example.org:[443]",
  },
  {
    environment: "blog",
    kind: "egress-rule",
    action: "sync_remove",
    subject: "old.example.org",
    by: "vagrantfile",
  },
  {
    environment: "gone",
    kind: "volume",
    action: "delete",
    subject: "data",
    by: "daemon",
    outcome: "failed",
    detail: "the volume is busy",
  },
];

test.beforeEach(async ({ app }) => app.reset());

test.describe("the Activity page", () => {
  test("lists the changes of every kind, newest first, with who made each, and an operation links to its log", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await seed(page, ENTRIES);
    const up = await api(page, "POST", "/environments/blog/:up", {});
    expect(up.status()).toBe(202);
    await page.goto("/activity");
    await expect(page.getByRole("heading", { level: 1, name: "Activity" })).toBeVisible();
    const t = page.getByTestId("changes");
    await expect(t).toContainText("Volume mounted");
    await expect(t).toContainText("Machine web");
    await expect(t).toContainText("The Vagrantfile");
    await expect(t).toContainText("Network: rule added");
    await expect(t).toContainText("Network: rule dropped by the Vagrantfile");
    await expect(t).toContainText("the volume is busy");
    // An entry of an environment that was forgotten is still there.
    await expect(rows(page).filter({ hasText: "gone" })).toHaveCount(1);
    // The operation started and ended: two lines of the same operation, each with its log.
    const op = rows(page).filter({
      has: page.getByRole("link", { name: "Log" }),
    });
    await expect(op.first()).toBeVisible();
    await expect(op.first().getByRole("link", { name: "Log" })).toHaveAttribute("href", /\/activity\/[0-9a-f-]{36}$/);
    // Newest first: the operation's entries come before the volume ones.
    const kinds = await rows(page).evaluateAll((els) => els.map((e) => e.getAttribute("data-kind")));
    expect(kinds.indexOf("operation")).toBeLessThan(kinds.indexOf("volume"));
    await scan(page, "activity");
  });

  test("filters by environment, kind and who made it, and keeps the filter in the address", async ({ page, app }) => {
    await app.login("/");
    await seed(page, ENTRIES);
    await page.goto("/activity");
    await expect(rows(page)).toHaveCount(ENTRIES.length);
    await page.getByLabel("Environment", { exact: true }).selectOption("shop");
    await expect(page).toHaveURL(/\/activity\?env=shop$/);
    await expect(rows(page)).toHaveCount(3);
    await page.getByLabel("Kind", { exact: true }).selectOption("volume");
    await expect(page).toHaveURL(/env=shop&kind=volume$/);
    await page.getByLabel("Made by", { exact: true }).selectOption("vagrantfile");
    await expect(page).toHaveURL(/env=shop&kind=volume&by=vagrantfile$/);
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page).first()).toContainText("cache");
    await scan(page, "activity filtered");
    // The address is the view: it opens with the filters set.
    await page.goto("/activity?kind=egress-rule&by=person");
    await expect(page.getByLabel("Kind", { exact: true })).toHaveValue("egress-rule");
    await expect(page.getByLabel("Made by", { exact: true })).toHaveValue("person");
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page).first()).toContainText("api.example.org");
    // An environment that was forgotten can be filtered by, from a link.
    await page.goto("/activity?env=gone");
    await expect(page.getByLabel("Environment", { exact: true })).toHaveValue("gone");
    await expect(rows(page)).toHaveCount(1);
    // Nothing matches: a sentence says so.
    await page.goto("/activity?env=blog&kind=volume");
    await expect(page.getByText("No changes to show")).toBeVisible();
  });

  test("shows older entries on request, and a new change shows up without a reload", async ({ page, app }) => {
    await app.login("/");
    await seed(
      page,
      Array.from({ length: 120 }, (_, i) => ({
        environment: "shop",
        kind: "volume",
        action: "resize",
        subject: `v${i}`,
        by: "person",
      })),
    );
    await page.goto("/activity");
    await expect(rows(page)).toHaveCount(50);
    await page.getByRole("button", { name: "Show older" }).click();
    await expect(rows(page)).toHaveCount(120);
    await expect(page.getByRole("button", { name: "Show older" })).toBeHidden();
    await seed(page, [
      {
        environment: "shop",
        kind: "volume",
        action: "create",
        subject: "brand-new",
        by: "person",
      },
    ]);
    await expect(rows(page).first()).toContainText("brand-new");
  });

  test("a change made on the page is in the list: a volume is created and the Activity tab says so", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await page.getByRole("button", { name: "Add a volume..." }).click();
    const d = page.getByRole("dialog", { name: "Add a volume" });
    await d.getByLabel("Name").fill("scratch");
    await d.getByRole("button", { name: "Add volume" }).click();
    await expect(page.getByTestId("volume-scratch")).toBeVisible();
    await page.getByRole("tab", { name: "Activity" }).click();
    await expect(page).toHaveURL(/\/environments\/shop\/activity$/);
    await expect(page.getByTestId("env-activity")).toContainText("Volume created");
    await expect(page.getByTestId("env-activity")).toContainText("scratch");
    await page.getByTestId("env-activity-all").click();
    await expect(page).toHaveURL(/\/activity\?env=shop$/);
    await expect(page.getByLabel("Environment", { exact: true })).toHaveValue("shop");
  });
});

test.describe("the state of a machine's SSH server", () => {
  test("is a line of the log, made by the machine, and can be filtered by its kind", async ({ page, app }) => {
    const say = (ssh: object | null) =>
      page.request.post("/__mock/ssh", {
        data: { env: "shop", machine: "web", ssh },
      });
    await app.login("/activity?kind=ssh-server");
    await say({
      server: false,
      state: "absent",
      watching: true,
      detail: "no sshd",
    });
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page).first()).toContainText("SSH server gone from the machine");
    await say(null); // sshd was installed and started: found
    await expect(rows(page)).toHaveCount(2);
    await expect(rows(page).first()).toContainText("SSH server found in the machine");
    await expect(rows(page).first()).toContainText("Machine web");
    await expect(rows(page).first()).toHaveAttribute("data-by", "machine");
    await expect(page.getByLabel("Kind", { exact: true })).toHaveValue("ssh-server");
    await scan(page, "activity ssh-server");
  });
});

test.describe("the tabs of an environment page", () => {
  const TABS = ["Network", "Volumes", "Plugins", "Snapshots", "Activity"];
  const SEGMENTS: Record<string, string> = {
    Network: "",
    Volumes: "/volumes",
    Plugins: "/plugins",
    Snapshots: "/snapshots",
    Activity: "/activity",
  };

  test("are Network, Volumes, Plugins, Snapshots and Activity, and each has an address of its own", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    const list = page.getByRole("tablist", { name: "Environment sections" });
    await expect(list.getByRole("tab")).toHaveText(TABS);
    await expect(list.getByRole("tab", { name: "Network" })).toHaveAttribute("aria-selected", "true");
    await expect(page.getByTestId("env-key-status")).toBeVisible();
    for (const name of TABS.slice(1)) {
      await list.getByRole("tab", { name }).click();
      await expect(page).toHaveURL(new RegExp(`/environments/shop${SEGMENTS[name]}$`));
      await expect(list.getByRole("tab", { name })).toHaveAttribute("aria-selected", "true");
    }
    await list.getByRole("tab", { name: "Network" }).click();
    await expect(page).toHaveURL(/\/environments\/shop$/);
    // The panel has a heading for a screen reader, once: the tab says it for the eyes.
    await list.getByRole("tab", { name: "Volumes" }).click();
    await expect(page.getByRole("heading", { level: 2, name: "Volumes" })).toHaveCount(1);
    await page.goBack();
    await expect(page.getByRole("tab", { name: "Network" })).toHaveAttribute("aria-selected", "true");
  });

  test("the Network tab has its sections with a visible heading each, and no heading twice", async ({ page, app }) => {
    await app.login("/environments/shop");
    const h2 = page.getByRole("tabpanel").getByRole("heading", { level: 2 });
    // Certificates (the certs plugin) is shown beside Network access while the egress feature is on.
    await expect(h2).toHaveText(["Tailnet", "Network access", "Certificates"]);
    await expect(page.locator("section#tailnet")).toBeVisible();
    await expect(page.locator("section#egress")).toBeVisible();
    await expect(page.locator("section#certs")).toBeVisible();
    await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
    // the sections of the tab: the tailnet one first, and the rules' toolbar is in the head of the second
    const tail = await page.locator("section#tailnet").boundingBox();
    const net = await page.locator("section#egress").boundingBox();
    expect(tail!.y).toBeLessThan(net!.y);
    await scan(page, "environment Network tab");
  });

  for (const name of ["Volumes", "Plugins", "Snapshots", "Activity"]) {
    test(`a link to the ${name} tab opens it, and the page passes the accessibility scan`, async ({ page, app }) => {
      await app.login(`/environments/shop${SEGMENTS[name]}`);
      await expect(page.getByRole("tab", { name, selected: true })).toBeVisible();
      await expect(
        page.getByRole("heading", {
          level: 2,
          name: new RegExp(`^(${name}|Recent activity)$`),
        }),
      ).toHaveCount(1);
      await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
      await scan(page, `environment ${name}`);
    });
  }

  test("an old address with an anchor leads to the tab that has the section", async ({ page, app }) => {
    await app.login("/");
    for (const [hash, tab, url] of [
      ["#volumes", "Volumes", /\/environments\/shop\/volumes$/],
      ["#network", "Network", /\/environments\/shop$/],
      ["#egress", "Network", /\/environments\/shop#egress$/],
      ["#env-tailnet", "Network", /\/environments\/shop#tailnet$/],
      ["#snapshots", "Snapshots", /\/environments\/shop\/snapshots$/],
      ["#operations", "Activity", /\/environments\/shop\/activity$/],
      ["#tailnet", "Network", /\/environments\/shop#tailnet$/],
    ] as const) {
      await page.goto(`/environments/shop${hash}`);
      await expect(page.getByRole("tab", { name: tab, selected: true })).toBeVisible();
      await expect(page).toHaveURL(url);
    }
  });

  test("the old Tailnet tab address leads to the tailnet section of the Network tab, which is scrolled to", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 360, height: 500 });
    await app.login("/");
    await page.goto("/environments/shop/tailnet");
    await expect(page).toHaveURL(/\/environments\/shop#tailnet$/);
    await expect(page.getByRole("tab", { name: "Network", selected: true })).toBeVisible();
    // the egress section is far below on a narrow screen: an address with its id scrolls to it
    await page.goto("/environments/shop/network#egress");
    await expect(page.getByRole("heading", { level: 2, name: "Network access" })).toBeInViewport();
    await page.goto("/environments/shop/network#tailnet");
    await expect(page.getByRole("heading", { level: 2, name: "Tailnet" })).toBeInViewport();
  });

  test("a section of the Network tab is there only while its feature is on, and the tab while either is", async ({
    page,
    app,
  }) => {
    await app.login("/");
    const list = page.getByRole("tablist", { name: "Environment sections" });
    // the tailnet off: the tab stays for the rules, with no Tailnet section, and the old address leads to it
    await page.request.post("/__mock/tailnet/scenario", {
      data: { configured: false },
    });
    await page.goto("/environments/shop");
    await expect(list.getByRole("tab")).toHaveText(TABS);
    await expect(page.locator("section#tailnet")).toHaveCount(0);
    await expect(page.locator("section#egress")).toBeVisible();
    await page.goto("/environments/shop/tailnet");
    await expect(list.getByRole("tab", { name: "Network", selected: true })).toBeVisible();
    // both off: no Network tab, and the first one is Volumes, at the page's own address
    await page.request.post("/__mock/egress/scenario", {
      data: { enabled: false, isolated: [] },
    });
    await page.goto("/environments/shop");
    await expect(list.getByRole("tab")).toHaveText(TABS.slice(1));
    await expect(list.getByRole("tab", { name: "Volumes", selected: true })).toBeVisible();
    await page.goto("/environments/shop/tailnet");
    await expect(page).toHaveURL(/\/environments\/shop$/);
    await page.goto("/environments/shop/network");
    await expect(page).toHaveURL(/\/environments\/shop$/);
    // the egress feature only: the tab has the one section
    await page.request.post("/__mock/tailnet/scenario", {
      data: { configured: true },
    });
    await page.request.post("/__mock/egress/scenario", {
      data: { enabled: true },
    });
    await page.goto("/environments/shop");
    await expect(page.locator("section#tailnet")).toBeVisible();
  });

  test("link from the Volumes tab to the Activity page with the volume changes of the environment", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await seed(page, ENTRIES);
    await page.getByTestId("vol-changes-link").getByRole("link", { name: "Changes of these volumes" }).click();
    await expect(page).toHaveURL(/\/activity\?env=shop&kind=volume$/);
    await expect(rows(page)).toHaveCount(3);
    await page.goBack();
    await page.getByRole("tab", { name: "Network" }).click();
    await page.getByTestId("net-changes-link").getByRole("link", { name: "Changes to these rules" }).click();
    await expect(page).toHaveURL(/\/activity\?env=shop&kind=egress-rule$/);
  });

  for (const size of [
    { width: 360, height: 740, zoom: false },
    { width: 360, height: 740, zoom: true },
  ]) {
    test(`the tab bar fits at ${size.width}px${size.zoom ? " with the text at 200%" : ""}`, async ({ page, app }) => {
      await page.setViewportSize(size);
      await app.login("/environments/shop/activity");
      if (size.zoom)
        await page.addStyleTag({
          content: "html { font-size: 200% !important }",
        });
      const list = page.getByRole("tablist", { name: "Environment sections" });
      for (const name of TABS) await expect(list.getByRole("tab", { name })).toBeVisible();
      // A badge of a machine's port row (MachineParts) leaves the window at 200% text; it is above the tabs and is not theirs.
      expect((await clippedContent(page)).filter((c) => !c.includes("corrected, asked for"))).toEqual([]);
      await scan(page, "environment tabs narrow");
    });
  }
});

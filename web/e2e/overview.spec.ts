import { test, expect } from "./fixtures";
import { launchMachine } from "./pages";

// The first page: the environments with the host they run on (it was two pages, "All environments" and "Host").

test.beforeEach(async ({ app }) => app.reset());

const calls = async (page: import("@playwright/test").Page) =>
  (
    (await (await page.request.get("/__mock/metrics/calls")).json()) as {
      calls: { kind: string; env: string; machine?: string }[];
    }
  ).calls;

test("the Overview has the host and the environments, with h1 and h2 headings in that order", async ({ page, app }) => {
  await app.login("/");
  const main = page.getByRole("main");
  await expect(main.getByRole("heading", { level: 1 })).toHaveText("Overview");
  await expect(main.getByRole("heading", { level: 2, name: "Environments" })).toBeVisible();
  await expect(main.getByRole("link", { name: "runner", exact: true })).toBeVisible();
  await expect(main.getByRole("heading", { level: 2, name: /^Host/ })).toBeVisible();
  for (const h of ["System", "Resources", "Guest agents"])
    await expect(main.getByRole("heading", { level: 3, name: h })).toBeVisible();
  await expect(main.getByText("Debian GNU/Linux 13")).toBeVisible();
  await expect(main.getByRole("meter", { name: "Memory" })).toBeVisible();
  await expect(main.getByRole("region", { name: "Host summary" })).toHaveCount(0);
  // host first, environments after
  const order = await main.locator("h2").evaluateAll((hs) => hs.map((h) => h.textContent?.trim().slice(0, 12)));
  expect(order.findIndex((t) => t?.startsWith("Host"))).toBeLessThan(order.indexOf("Environments"));
  await expect(page).toHaveTitle(/^Overview - /);
});

test("panels of one section sit 1rem apart; a heading sits between the sections", async ({ page, app }) => {
  await app.login("/");
  await expect(page.getByRole("link", { name: "runner", exact: true })).toBeVisible();
  const gaps = await page.evaluate(() => {
    const top = (sel: string) => [...document.querySelectorAll<HTMLElement>(sel)].map((c) => c.getBoundingClientRect());
    const between = (r: DOMRect[]) => r.slice(1).map((b, i) => Math.round(b.top - r[i]!.bottom));
    return {
      envs: between(top("main > section.card")),
      host: between(top("#host > .stack > .grid-2 > .card, #host > .stack > section.card")),
    };
  });
  for (const g of gaps.envs) expect(g).toBeGreaterThanOrEqual(15);
  expect(gaps.envs.length).toBeGreaterThan(1);
});

test("the sidebar has Overview and no Host entry", async ({ page, app }) => {
  await app.login("/");
  const nav = page.getByRole("navigation", { name: "Main" });
  await expect(nav.getByRole("link", { name: "Overview" })).toHaveAttribute("aria-current", "page");
  await expect(nav.getByRole("link", { name: "Host", exact: true })).toHaveCount(0);
  await expect(nav.getByRole("link", { name: /All environments/ })).toHaveCount(0);
});

test("/host leads to the host section of the Overview", async ({ page, app }) => {
  await app.login("/host");
  await expect(page).toHaveURL(/\/#host$/);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Overview");
  await expect(page.getByRole("heading", { level: 2, name: /^Host/ })).toBeInViewport();
});

test("a warning about Incus is on the Overview above the environments, without scrolling", async ({ page, app }) => {
  await app.reset("notready");
  await app.login("/");
  const warn = page
    .getByRole("main")
    .getByRole("status")
    .filter({ hasText: "Incus isn't ready yet. Waiting for incusd" });
  await expect(warn).toBeInViewport();
  await expect(page.getByRole("main").getByRole("heading", { level: 2, name: /^Host/ })).toBeVisible();
  await expect(page.getByRole("link", { name: "runner", exact: true })).toBeVisible();
});

test.describe("small charts", () => {
  test("each running machine has one, a stopped one says so, and one request serves an environment", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await expect(page.getByTestId("usage-spark").first()).toHaveAttribute("data-ready", "");
    const running = await page.locator(".mrow[data-state='running']").count();
    expect(await page.getByTestId("usage-spark").count()).toBe(running);
    // a stopped machine of an environment that has a running one says so (an environment with none shows no charts)
    const cards = page.locator("section.card").filter({ has: page.locator(".mrow[data-state='running']") });
    expect(await page.getByTestId("usage-spark-none").count()).toBe(
      await cards.locator(".mrow:not([data-state='running'])").count(),
    );
    expect(await page.getByTestId("usage-spark-none").count()).toBeGreaterThan(0);
    // four boxes, each with its word and its figure as text; the drawing is hidden from a screen reader; hover says the range
    const first = page.getByTestId("usage-spark").first();
    await expect(first.locator(".uchart")).toHaveCount(4);
    await expect(first.locator(".uchart-label")).toHaveText(["CPU", "Memory", "Network", "Disk"]);
    await expect(first.locator(".uchart-value").nth(0)).toHaveText(/^\d\.\d\d$/);
    await expect(first.locator(".uchart-value").nth(1)).toHaveText(/ (MiB|GiB)$/);
    await expect(first.locator(".uchart-value").nth(2)).toHaveText(/\/s$/);
    await expect(first.locator(".uchart-value").nth(3)).toHaveText(/\/s$/);
    await expect(first.locator("svg.uchart-draw[aria-hidden='true']")).toHaveCount(4);
    await expect(first.getByTestId("usage-chart-cpu")).toHaveAttribute("title", /^CPU, last 30 minutes: .* to /);
    await expect(first.getByTestId("usage-chart-disk").locator("path.usage-line")).toHaveCount(2);
    await expect(first.getByTestId("usage-chart-memory").locator("path.usage-line")).toHaveCount(1);
    const cs = await calls(page);
    expect(cs.filter((c) => c.kind === "machine")).toEqual([]);
    const envs = new Set(cs.filter((c) => c.kind === "trend").map((c) => c.env));
    expect(cs.filter((c) => c.kind === "trend")).toHaveLength(envs.size);
  });

  test("the environment page has them too", async ({ page, app }) => {
    await app.login("/environments/shop");
    await expect(page.getByTestId("usage-spark").first()).toHaveAttribute("data-ready", "");
    expect(await page.getByTestId("usage-spark").count()).toBe(
      await page.locator(".mrow[data-state='running']").count(),
    );
    expect((await calls(page)).filter((c) => c.kind === "machine")).toEqual([]);
  });

  test("a row keeps its height when the figures arrive", async ({ page, app }) => {
    await app.login("/environments/shop");
    const row = page.locator(".mrow[data-state='running']").first();
    const spark = row.getByTestId("usage-spark");
    await expect(spark).toBeVisible();
    const before = (await row.boundingBox())!.height;
    const boxes = await spark.boundingBox();
    await expect(spark).toHaveAttribute("data-ready", "");
    expect((await row.boundingBox())!.height).toBe(before);
    expect((await spark.boundingBox())!.height).toBe(boxes!.height);
  });

  test("a stopped machine has the same four boxes, empty, and the same height as a running one", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await expect(page.getByTestId("usage-spark").first()).toHaveAttribute("data-ready", "");
    const none = page.getByTestId("usage-spark-none").first();
    await expect(none).toBeVisible();
    await expect(none).toHaveAttribute("title", "Not running");
    await expect(none.locator(".uchart")).toHaveCount(4);
    await expect(none.locator("path.usage-line")).toHaveCount(0);
    const running = page.getByTestId("usage-spark").first();
    expect((await none.boundingBox())!.height).toBe((await running.boundingBox())!.height);
    expect((await none.boundingBox())!.width).toBe((await running.boundingBox())!.width);
  });

  test("the charts sit to the right across the first two rows, the warning is a row of its own across the whole pane", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await app.login("/environments/shop");
    const row = page.locator(".mrow", { has: page.locator(".mrow-notes") }).first();
    await expect(row).toBeVisible();
    const r = (await row.boundingBox())!;
    const notes = (await row.locator(".mrow-notes").boundingBox())!;
    const name = (await row.locator(".mrow-name").boundingBox())!;
    expect(notes.y).toBeGreaterThan(name.y + name.height - 1);
    expect(notes.x).toBeLessThan(r.x + 24);
    expect(notes.x + notes.width).toBeGreaterThan(r.x + r.width - 24);
    const charts = row.locator(".mrow-charts");
    const addr = row.locator(".mrow-addr");
    if (await addr.count())
      expect((await addr.boundingBox())!.y).toBeGreaterThan((await row.locator(".mrow-meta").boundingBox())!.y);
    if (await charts.count()) {
      const c = (await charts.boundingBox())!;
      expect(c.x + c.width).toBeGreaterThan(r.x + r.width - 24);
      expect(c.y + c.height).toBeLessThanOrEqual(notes.y + 1);
      expect(c.x).toBeGreaterThan(name.x + name.width);
    }
  });

  test("a phone's width: name and state, then the kind, addresses, the four charts in a row, the warning last", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await app.login("/");
    const row = page
      .locator(".mrow[data-state='running']", {
        has: page.locator(".mrow-notes"),
      })
      .first();
    await expect(row.getByTestId("usage-spark")).toHaveAttribute("data-ready", "");
    const box = async (sel: string) => (await row.locator(sel).first().boundingBox())!;
    const name = await box(".mrow-name"),
      state = await box(".state-pill"),
      meta = await box(".mrow-meta");
    const charts = await box(".mrow-charts"),
      notes = await box(".mrow-notes"),
      r = (await row.boundingBox())!;
    // the state is on the name's row at the right; the kind is on the next line
    expect(Math.abs(state.y - name.y)).toBeLessThan(12);
    expect(state.x + state.width).toBeGreaterThan(r.x + r.width - 24);
    expect(meta.y).toBeGreaterThan(name.y + name.height - 2);
    // nothing is cut: the figures in the chart boxes and the warning show in full
    expect(
      await row
        .locator(".uchart-value, .mrow-notes")
        .evaluateAll((els) => els.every((e) => e.scrollWidth <= e.clientWidth + 1)),
    ).toBe(true);
    // the four charts are a row of their own under them, the warning is below
    expect(charts.y).toBeGreaterThanOrEqual(meta.y + meta.height - 1);
    const xs = await row
      .locator(".uchart")
      .evaluateAll((els) => els.map((e) => [e.getBoundingClientRect().left, e.getBoundingClientRect().top]));
    expect(new Set(xs.map((v) => Math.round(v[1]!))).size).toBe(1);
    expect(notes.y).toBeGreaterThanOrEqual(charts.y + charts.height - 1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  });

  test("the addresses are small text; a tailnet member that has joined has its DNS name on its own line below them", async ({
    page,
    app,
  }) => {
    await page.request.post("/__mock/tailnet/scenario", {
      data: { host_key: true },
    });
    await app.login("/environments/shop");
    const [env, machine] = ["shop", "web"];
    const web = page.locator(".mrow", { hasText: "web" }).first();
    const other = page.locator(".mrow", { hasText: "db" }).first();
    await expect(web.getByTestId("mrow-addresses")).toBeVisible();
    await expect(web.getByTestId("mrow-dns")).toHaveCount(0);
    const size = (l: import("@playwright/test").Locator) => l.evaluate((e) => parseFloat(getComputedStyle(e).fontSize));
    expect(await size(web.getByTestId("mrow-addresses"))).toBeLessThan(
      await size(web.getByTestId("usage-chart-cpu").locator(".uchart-value")),
    );
    const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
    const r = await page.request.put(`/wei/1.0/environments/${env}/machines/${machine}/tailnet`, {
      headers: { Authorization: `Bearer ${token}` },
      data: {
        incoming_only: false,
        dns: true,
        ssh: false,
        follow_recreate: false,
      },
    });
    expect(r.ok()).toBe(true);
    const dns = web.getByTestId("mrow-dns");
    await expect(dns).toHaveText(`${machine}-${env}.tail1234.ts.net`.toLowerCase(), { timeout: 15_000 });
    const a = (await web.getByTestId("mrow-addresses").boundingBox())!;
    expect((await dns.boundingBox())!.y).toBeGreaterThanOrEqual(a.y + a.height - 1);
    expect(await size(dns)).toBe(await size(web.getByTestId("mrow-addresses")));
    // a machine that is not a member has no such line
    await expect(other.getByTestId("mrow-addresses")).toBeVisible();
    // an address that came from the DHCP lease says so (db of the mock); one from Incus's own answer says nothing
    await expect(other.getByTestId("mrow-address-source")).toHaveText("(from the DHCP lease)");
    await expect(web.getByTestId("mrow-address-source")).toHaveCount(0);
    await expect(other.getByTestId("mrow-dns")).toHaveCount(0);
  });

  test("the machine's page says where an address from the DHCP lease came from", async ({ page, app }) => {
    await app.login("/environments/shop/machines/db");
    await expect(page.getByTestId("address-source")).toHaveText(
      "from the DHCP lease (Incus's agent in the machine isn't answering)",
    );
    await page.goto("/environments/shop/machines/web");
    await expect(page.getByRole("heading", { name: "Status" })).toBeVisible();
    await expect(page.getByTestId("address-source")).toHaveCount(0);
  });

  test("a daemon that keeps no figures shows no charts", async ({ page, app, allow }) => {
    allow.console.push(/501/);
    await page.request.post("/__mock/metrics/unkept", { data: { on: true } });
    await app.login("/");
    await expect(page.locator(".mrow").first()).toBeVisible();
    await expect(page.getByTestId("usage-spark")).toHaveCount(0);
    await expect(page.getByTestId("usage-spark-none")).toHaveCount(0);
  });
});

test.describe("where an environment comes from", () => {
  test("a project shows a folder and when its spec was sent, a launched one its box and when; each has the right big icon", async ({
    page,
    app,
    request,
  }) => {
    await app.login("/");
    const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
    await launchMachine(request, token, "scratch");
    await page.reload();
    const shop = page.getByRole("region", { name: "shop" });
    await expect(shop.getByRole("img", { name: "From a Vagrantfile" })).toHaveAttribute("title", "From a Vagrantfile");
    await expect(shop.getByRole("img", { name: "Launched from a box" })).toHaveCount(0);
    await expect(shop.getByTestId("env-source")).toHaveAttribute("title", /^Project folder \//);
    await expect(shop.getByTestId("env-source")).toContainText("Project folder /");
    await expect(shop.getByTestId("env-when")).toContainText(/Spec last sent .* ago/);
    // the words are read out, but only the icon and the figure are on the screen
    await expect(shop.getByTestId("env-source").locator(".sr-only")).toHaveCount(1);
    const scratch = page.getByRole("region", { name: "scratch" });
    await expect(scratch.getByRole("img", { name: "Launched from a box" })).toBeVisible();
    await expect(scratch.getByTestId("env-source")).toHaveAttribute("title", "Launched from images:debian/13/cloud");
    await expect(scratch.getByTestId("env-when")).toContainText(/Launched .*(ago|now)/);
    await expect(scratch.getByTestId("env-when")).not.toContainText("Spec");
    // one row with the name
    const y = async (l: import("@playwright/test").Locator) => Math.round((await l.boundingBox())!.y);
    expect(
      Math.abs((await y(shop.getByRole("heading", { level: 2 }))) - (await y(shop.getByTestId("env-source")))),
    ).toBeLessThanOrEqual(6);
  });

  test("the environment page has the big icon next to its title", async ({ page, app }) => {
    await app.login("/environments/shop");
    await expect(page.getByRole("main").getByRole("img", { name: "From a Vagrantfile" }).first()).toBeVisible();
  });

  test("a narrow window wraps the row without overflow", async ({ page, app }) => {
    await page.setViewportSize({ width: 360, height: 800 });
    await app.login("/");
    await expect(page.getByTestId("env-source").first()).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth),
    ).toBeLessThanOrEqual(0);
  });
});

test.describe("the whole machine pane opens the machine", () => {
  for (const path of ["/", "/environments/shop"]) {
    test(`on ${path}: no Open button, a click on an empty area navigates, an inner button does not, the name is the one link`, async ({
      page,
      app,
    }) => {
      await app.login(path);
      await expect(
        page.getByRole("button", {
          name: /^Open (web|db|worker|site|runner|vm1)$/,
        }),
      ).toHaveCount(0);
      await expect(
        page.getByRole("link", {
          name: /^Open (web|db|worker|site|runner|vm1)$/,
        }),
      ).toHaveCount(0);
      const row = page.locator(".mrow[data-state='running']", { hasText: "web" }).first();
      await expect(row.getByRole("link", { name: "web", exact: true })).toHaveCount(1);
      // a click on the pane, away from every control, opens the machine
      await row.scrollIntoViewIfNeeded();
      const b = (await row.boundingBox())!;
      await page.mouse.click(b.x + b.width * 0.3, b.y + 6);
      await expect(page).toHaveURL(/\/environments\/shop\/machines\/web$/);
    });

    test(`on ${path}: a button in the pane works on its own and does not navigate`, async ({ page, app }) => {
      await app.login(path);
      const row = page.locator(".mrow[data-state='running']", { hasText: "web" }).first();
      // the pill is the pane's one control: its pull-down has the actions, and choosing one does not open the machine
      await row.getByRole("button", { name: "Running: actions for web" }).click();
      await expect(page.getByRole("menuitem", { name: "Halt" })).toBeVisible();
      await page.getByRole("menuitem", { name: "Halt" }).click();
      await expect(page).toHaveURL(path === "/" ? /\/$/ : /\/environments\/shop$/);
      await expect(page.getByRole("menuitem", { name: "Halt" })).toHaveCount(0);
    });
  }

  test("the keyboard: Tab reaches the name, then the state's pull-down, nothing else; Enter opens, and the pane shows the focus", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    const row = page.locator(".mrow", { hasText: "web" }).first();
    const name = row.getByRole("link", { name: "web", exact: true });
    await name.focus();
    await expect(row).toHaveCSS("outline-style", "solid");
    await page.keyboard.press("Tab");
    await expect(row.getByRole("button", { name: /^Running: actions for web$/ })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menuitem", { name: "Halt" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menuitem", { name: "Halt" })).toHaveCount(0);
    await expect(row.getByRole("button", { name: /^Running: actions for web$/ })).toBeFocused();
    await name.focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/machines\/web$/);
  });

  test("it is a real link: the pane's hit area is the name's, so a new tab opens the machine", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    const row = page.locator(".mrow", { hasText: "web" }).first();
    await expect(row.getByRole("link", { name: "web", exact: true })).toHaveAttribute(
      "href",
      /\/environments\/shop\/machines\/web$/,
    );
    const b = (await row.boundingBox())!;
    await page.keyboard.down("Control");
    const [popup] = await Promise.all([
      page.context().waitForEvent("page"),
      page.mouse.click(b.x + b.width * 0.3, b.y + 6),
    ]);
    await page.keyboard.up("Control");
    await expect(popup).toHaveURL(/\/machines\/web$/);
  });
});

test("a machine's state menu is drawn above the panes below it", async ({ page, app }) => {
  await app.login("/environments/lab");
  await page.getByRole("button", { name: /actions for runner/ }).click();
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  // Every item of the open menu is the topmost element at its own centre: nothing of the next pane covers it.
  for (const item of await menu.getByRole("menuitem").all()) {
    const b = (await item.boundingBox())!;
    const top = await page.evaluate(
      ({ x, y }) => {
        const el = document.elementFromPoint(x, y);
        return !!el?.closest("[role=menu]");
      },
      { x: b.x + b.width / 2, y: b.y + b.height / 2 },
    );
    expect(top, `${await item.innerText()} is covered`).toBe(true);
  }
});

test("each running machine's pane says how its guest agent is", async ({ page, app }) => {
  await app.login("/environments/lab");
  const runner = page.locator(".mrow", {
    has: page.getByRole("link", { name: "runner", exact: true }),
  });
  await expect(runner.getByTestId("agent-chip")).toHaveText(
    /Agent (up to date|outdated|updating|update waiting|update failed|unreachable)/,
  );
  await app.login("/environments/blog");
  const site = page.locator(".mrow", {
    has: page.getByRole("link", { name: "site", exact: true }),
  });
  await expect(site.getByTestId("agent-chip")).toHaveCount(0);
});

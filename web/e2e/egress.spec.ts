import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";
import { DEBIAN_BOX } from "./pages";

// The approval tray, the environment's Network section and the launch form's Network part, against the mock (web/mock/egress.mjs).
const raise = async (page: Page, data: Record<string, unknown> = {}) =>
  ((await (await page.request.post("/__mock/egress/raise", { data })).json()) as { id: string }).id;
const scenario = (page: Page, data: Record<string, unknown>) => page.request.post("/__mock/egress/scenario", { data });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/egress/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const tray = (page: Page) => page.getByRole("region", { name: "Network access requests" });
const cards = (page: Page) => tray(page).getByTestId("egress-card");
/** Opens the dialog that adds a rule, from the button in the head of the Network access section, and gives back the dialog. */
const openAdd = async (page: Page) => {
  await page.getByTestId("env-network").getByRole("button", { name: "Add a rule..." }).click();
  const d = page.getByRole("dialog", { name: "Add a rule" });
  await expect(d).toBeVisible();
  return d;
};

test.beforeEach(async ({ app }) => app.reset());

test.describe("the tray", () => {
  test("a request opens the tray without taking the focus, and says so once", async ({ page, app }) => {
    await app.login("/");
    await expect(tray(page)).toHaveCount(0);
    // something is isolated, so the shield is there, with nothing waiting
    await expect(page.getByRole("button", { name: "Network access requests: none waiting" }).first()).toBeVisible();
    const before = await page.evaluate(() => document.activeElement?.tagName);
    await raise(page, {
      machines: ["web"],
      destination: "archive.ubuntu.com",
      port: 443,
      attempts: 3,
      first_ago: 12,
    });
    await expect(tray(page)).toBeVisible();
    await expect(cards(page)).toHaveCount(1);
    const card = cards(page).first();
    await expect(card).toContainText("web");
    await expect(card).toContainText("(shop)");
    await expect(card).toContainText("wants to reach");
    await expect(card).toContainText("archive.ubuntu.com:443");
    await expect(card).toContainText("via transparent");
    await expect(card).toContainText("3 attempts, first 12 s ago");
    await expect(card).toContainText(/waits 1:\d\d more|waits 2:00 more/);
    // the focus is where it was, and the one live line is the announcement
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe(before);
    await expect(page.getByTestId("egress-announcer")).toHaveText(
      "Network request: web wants archive.ubuntu.com port 443. 1 waiting.",
    );
    // the shield has the count, in its name, and the title has it in front
    const shield = page.getByRole("button", { name: "Network access requests: 1 waiting" }).first();
    await expect(shield).toBeVisible();
    await expect(shield).toHaveAttribute("aria-expanded", "true");
    await expect(page).toHaveTitle(/^\(1\) Overview - wei$/);
    // a second request is a second card and says its own line
    await raise(page, {
      machines: ["db"],
      destination: "registry.npmjs.org",
      port: 443,
    });
    await expect(cards(page)).toHaveCount(2);
    await expect(page.getByTestId("egress-announcer")).toHaveText(
      "Network request: db wants registry.npmjs.org port 443. 2 waiting.",
    );
    await expect(page).toHaveTitle(/^\(2\) Overview - wei$/);
    // the title keeps its count when the page changes
    await page.getByRole("link", { name: "Boxes", exact: true }).first().click();
    await expect(page).toHaveTitle(/^\(2\) Boxes - wei$/);
  });

  test("allow once says how long, and answers; the card goes and the title goes back", async ({ page, app }) => {
    await app.login("/");
    await raise(page, { destination: "archive.ubuntu.com" });
    const once = cards(page).getByRole("button", { name: "Allow once" });
    await once.hover();
    await expect(page.getByRole("tooltip")).toContainText("5 minutes");
    await once.click();
    await expect(cards(page)).toHaveCount(0);
    await expect(page).toHaveTitle(/^Overview - wei$/);
    await expect(page.getByRole("button", { name: "Network access requests: none waiting" }).first()).toBeVisible();
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([
      { decision: "allow", scope: "once" },
    ]);
    // the duration is the daemon's setting
    await scenario(page, { settings: { once_seconds: 90 } });
    await raise(page, { destination: "pypi.org" });
    await cards(page).getByRole("button", { name: "Allow once" }).hover();
    await expect(page.getByRole("tooltip")).toContainText("90 seconds");
  });

  test("allow always, its menu, deny and deny always each send their own answer", async ({ page, app }) => {
    await app.login("/");
    await raise(page, { destination: "archive.ubuntu.com", port: 443 });
    await cards(page).getByRole("button", { name: "Allow always", exact: true }).click();
    await expect(cards(page)).toHaveCount(0);
    await raise(page, { destination: "cdn.example.org", port: 443 });
    await cards(page).getByRole("button", { name: "Other ways to allow it always" }).click();
    await expect(page.getByRole("menuitem")).toHaveText([
      "cdn.example.org port 443",
      "cdn.example.org, any port",
      "Any name under example.org",
      "Only web",
    ]);
    await page.getByRole("menuitem", { name: "Any name under example.org" }).click();
    await expect(cards(page)).toHaveCount(0);
    await raise(page, { destination: "ads.example.net" });
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(cards(page)).toHaveCount(0);
    await raise(page, { destination: "tracker.example.net" });
    await cards(page).getByRole("button", { name: "Deny always" }).click();
    await expect(cards(page)).toHaveCount(0);
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([
      { decision: "allow", scope: "environment" },
      {
        decision: "allow",
        scope: "environment",
        rule: { host: "**.example.org" },
      },
      { decision: "deny", scope: "once" },
      { decision: "deny", scope: "environment" },
    ]);
  });

  test("Esc collapses the tray and the focus goes to the shield; the shield opens it again", async ({ page, app }) => {
    await app.login("/");
    await raise(page, { destination: "archive.ubuntu.com" });
    await cards(page).getByRole("button", { name: "Deny", exact: true }).focus();
    await page.keyboard.press("Escape");
    await expect(tray(page)).toHaveCount(0);
    const shield = page.getByRole("button", { name: "Network access requests: 1 waiting" }).first();
    await expect(shield).toBeFocused();
    await expect(shield).toHaveAttribute("aria-expanded", "false");
    await shield.click();
    await expect(cards(page)).toHaveCount(1);
    // Esc inside the menu closes the menu only
    await cards(page).getByRole("button", { name: "Other ways to allow it always" }).click();
    await expect(page.getByRole("menu")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await expect(tray(page)).toBeVisible();
  });

  test("the guest's text is text: no markup, no link, cut in the middle, whole in the title", async ({ page, app }) => {
    await app.login("/");
    const hostile = "<img src=x onerror=alert(1)>.example.com";
    const long = `${"a".repeat(60)}.${"b".repeat(60)}.tail.example.com`;
    await raise(page, {
      destination: hostile,
      machines: ["web"],
      program: { name: "<b>curl</b>‮gpj", pid: 7, user: "root" },
      unicode: "pаypal.example.com",
    });
    await raise(page, {
      destination: long,
      port: 8443,
      names: ["<i>x</i>.example.com"],
    });
    await expect(cards(page)).toHaveCount(2);
    await expect(tray(page).locator("img, b, i, a")).toHaveCount(0);
    const first = cards(page).first();
    await expect(first.locator(".egress-dest")).toHaveText(`${hostile}:443`);
    await expect(first).toContainText("Program, as the machine reports it:");
    await expect(first).toContainText("curl");
    await expect(first).toContainText("pid 7, user root");
    await expect(first).toContainText("look at both");
    const second = cards(page).nth(1);
    const dest = second.locator(".egress-dest");
    await expect(dest).toContainText("…");
    await expect(dest).toHaveText(/^a{10,}.*tail\.example\.com:8443$|^a{10,}.*….*:8443$/);
    await expect(dest).toHaveAttribute("title", `${long}:8443`);
    expect(await page.evaluate(() => (window as any).__xss ?? 0)).toBe(0);
  });

  test("a lookup is asked as a lookup, and an address says what the machine looked up", async ({ page, app }) => {
    await app.login("/");
    await raise(page, {
      destination: "example.org",
      kind: "dns",
      port: 0,
      via: "transparent",
    });
    await raise(page, {
      destination: "93.184.216.34",
      address: "93.184.216.34",
      names: ["example.com", "www.example.com"],
      port: 443,
    });
    await raise(page, {
      destination: "203.0.113.9",
      address: "203.0.113.9",
      port: 22,
    });
    await expect(cards(page)).toHaveCount(3);
    await expect(cards(page).nth(0)).toContainText("wants to look up");
    await expect(cards(page).nth(0)).toContainText("(DNS lookup)");
    await expect(cards(page).nth(1)).toContainText("This machine looked up, recently: example.com, www.example.com");
    await expect(cards(page).nth(2)).toContainText("no name is known for it");
    // an answer to a lookup makes a rule with no port
    await cards(page).nth(0).getByRole("button", { name: "Other ways to allow it always" }).click();
    await expect(page.getByRole("menuitem").first()).toHaveText("example.org");
    await page.keyboard.press("Escape");
  });

  test("the tray, in two tabs: an answer in one takes the card from the other", async ({ page, app, context }) => {
    await app.login("/");
    const other = await context.newPage();
    await other.goto("/#login=dev");
    await expect(other.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
    await raise(page, { destination: "archive.ubuntu.com" });
    await expect(cards(page)).toHaveCount(1);
    await expect(cards(other)).toHaveCount(1);
    await expect(other).toHaveTitle(/^\(1\) /);
    await cards(page).getByRole("button", { name: "Allow once" }).click();
    await expect(cards(page)).toHaveCount(0);
    await expect(cards(other)).toHaveCount(0);
    await expect(other).toHaveTitle(/^Overview - wei$/);
    await other.close();
  });

  test("a late answer is told it was decided, in the card, and the card goes", async ({ page, app, allow }) => {
    allow.console.push(/409/);
    await app.login("/");
    const id = await raise(page, { destination: "archive.ubuntu.com" });
    await expect(cards(page)).toHaveCount(1);
    // this window does not hear of the other window's answer before it answers (a slow stream)
    await app.config({ mute_events: true });
    await page.request.post("/__mock/egress/decide", {
      data: { id, decision: "deny", scope: "environment" },
    });
    await app.config({ mute_events: false });
    await cards(page).getByRole("button", { name: "Allow once" }).click();
    // the 409 carries the answer that stands, and the card says it
    await expect(cards(page).getByTestId("egress-note")).toHaveText("Already denied always in another window");
    await expect(cards(page).getByRole("button", { name: "Allow once" })).toHaveCount(0);
    await expect(page.getByTestId("egress-announcer")).toContainText("Already denied always in another window");
    await expect(cards(page)).toHaveCount(0);
  });

  test("a failure other than that keeps the card and says what happened", async ({ page, app, allow }) => {
    allow.console.push(/404/);
    await app.login("/");
    const id = await raise(page, { destination: "archive.ubuntu.com" });
    await expect(cards(page)).toHaveCount(1);
    // the daemon has forgotten the question (a restart loses them), and this window is not told
    await app.config({ mute_events: true });
    await page.request.post("/__mock/egress/forget", { data: { id } });
    await app.config({ mute_events: false });
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(cards(page).getByRole("alert")).toContainText("no such question");
    await expect(cards(page).getByRole("button", { name: "Deny", exact: true })).toBeEnabled();
  });

  test("a screen reader finds the tray by its landmark and the page passes the accessibility scan with it open", async ({
    page,
    app,
  }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await app.login("/");
    await raise(page, {
      destination: "archive.ubuntu.com",
      machines: ["web", "db"],
      program: { name: "apt", pid: 1, user: "root" },
    });
    await raise(page, { destination: "example.org", kind: "dns", port: 0 });
    await expect(cards(page)).toHaveCount(2);
    await scan(page, "tray open");
    await cards(page).first().getByRole("button", { name: "Other ways to allow it always" }).click();
    await expect(page.getByRole("menu")).toBeVisible();
    await scan(page, "tray with a menu");
    await page.keyboard.press("Escape");
    // no colour alone: the wait is words, and it is not in a live region (it would be read every second)
    await expect(cards(page).first().locator(".egress-wait")).toContainText("more");
    expect(
      await cards(page)
        .first()
        .evaluate((el) => !!el.closest("[aria-live]")),
    ).toBe(false);
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `tray, ${theme}`);
    }
  });

  for (const size of [
    { width: 360, height: 740 },
    { width: 768, height: 900 },
    { width: 1280, height: 800 },
  ]) {
    test(`the tray fits at ${size.width}px with long names and several requests`, async ({ page, app }) => {
      await page.setViewportSize(size);
      await app.login("/");
      for (let i = 0; i < 4; i++)
        await raise(page, {
          destination: `${"x".repeat(50)}${i}.${"y".repeat(60)}.example.com`,
          machines: ["web", "db", "worker"],
          program: { name: "p".repeat(200), pid: 1, user: "u".repeat(100) },
          names: ["n".repeat(100) + ".example.com"],
          address: "93.184.216.34",
        });
      await expect(cards(page)).toHaveCount(4);
      await page.waitForTimeout(150);
      expect(await clippedContent(page)).toEqual([]);
    });
  }

  test("the shield stays while the tray is open and nothing waits; the tray closes by itself when the last is answered", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await raise(page, { destination: "archive.ubuntu.com" });
    await expect(tray(page)).toBeVisible();
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(tray(page)).toHaveCount(0);
  });

  test("with the feature off there is no shield and no tray", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    await app.login("/");
    await raise(page, { destination: "archive.ubuntu.com" });
    await page.waitForTimeout(300);
    await expect(tray(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: /Network access requests/ })).toHaveCount(0);
  });
});

test.describe("browser notifications", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(() => {
      const w = window as any;
      w.__notes = [];
      w.__hidden = false;
      Object.defineProperty(document, "hidden", { get: () => w.__hidden });
      w.Notification = class {
        static permission = "granted";
        static requestPermission = async () => "granted";
        onclick: unknown;
        constructor(
          public title: string,
          public opts: { body: string; tag: string },
        ) {
          w.__notes.push({ title, body: opts.body, tag: opts.tag });
        }
        close() {}
      };
    });
  });

  test("off until asked for, kept in this browser, and plain text about the machine and the destination", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    const box = page.getByLabel("Notify me about new requests while this tab is hidden");
    await expect(box).not.toBeChecked();
    // a request while it is off, with the tab hidden, tells nobody
    await page.evaluate(() => ((window as any).__hidden = true));
    await raise(page, { destination: "first.example.com" });
    await expect(cards(page)).toHaveCount(1);
    expect(await page.evaluate(() => (window as any).__notes.length)).toBe(0);
    await box.check();
    expect(await page.evaluate(() => localStorage.getItem("wei.egress-notify"))).toBe("on");
    await raise(page, {
      destination: "<b>second</b>.example.com",
      program: { name: "evil" },
    });
    await expect(cards(page)).toHaveCount(2);
    const notes = await page.evaluate(() => (window as any).__notes);
    expect(notes).toHaveLength(1);
    expect(notes[0].body).toBe("web wants to reach <b>second</b>.example.com:443");
    expect(notes[0].body).not.toContain("evil");
    // visible tab: no notification
    await page.evaluate(() => ((window as any).__hidden = false));
    await raise(page, { destination: "third.example.com" });
    await expect(cards(page)).toHaveCount(3);
    expect(await page.evaluate(() => (window as any).__notes.length)).toBe(1);
    await box.uncheck();
    expect(await page.evaluate(() => localStorage.getItem("wei.egress-notify"))).toBeNull();
  });
});

test.describe("the Network section of an environment", () => {
  test("shows each machine, how it is isolated, how it reaches out, and why one does not work", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    const sec = page.getByTestId("env-network");
    await expect(sec.getByRole("heading", { level: 2, name: "Network access" })).toBeVisible();
    const web = sec.getByTestId("net-machine-web");
    await expect(web).toContainText("Isolated, with peers");
    await expect(web).toContainText("via transparent (default)");
    await expect(web).toContainText("Egress: Working");
    await expect(web).toContainText("10.99.4.2");
    const worker = sec.getByTestId("net-machine-worker");
    await expect(worker).toContainText("Isolated, alone");
    await expect(worker).toContainText("via proxy (default)");
    await expect(worker).toContainText("Egress: Not working");
    await expect(worker.getByTestId("net-reason")).toContainText("agent is too old");
    await expect(sec.getByTestId("net-machine-db")).toContainText("resolver was changed");
    // an environment that is not isolated says so, in one line
    await page.goto("/environments/blog/network");
    await expect(page.getByTestId("net-none")).toContainText("None of this environment's machines is isolated");
  });

  test("lists the rules with their source, and a Vagrantfile rule can't be deleted here", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    const rules = page.getByTestId("net-rules");
    await expect(rules.getByTestId("net-rule")).toHaveCount(3);
    const spec = rules.locator('[data-source="spec"]');
    await expect(spec).toContainText("Vagrantfile");
    await expect(spec).toContainText("archive.ubuntu.com");
    await expect(spec).toContainText("tcp 80, 443");
    await expect(spec).toContainText("12");
    await expect(spec.getByRole("button")).toHaveCount(0);
    await expect(spec).toContainText("Edit the Vagrantfile");
    const mine = rules.locator('[data-source="person"]').filter({ hasText: "*.npmjs.org" });
    await expect(mine).toContainText("You");
    await expect(mine).toContainText("Allow");
    await expect(rules.locator("tr", { hasText: "ads.example" })).toContainText("Deny");
    await mine.getByRole("button", { name: "Delete the rule for *.npmjs.org" }).click();
    await expect(rules.getByTestId("net-rule")).toHaveCount(2);
    await expect(rules).not.toContainText("*.npmjs.org");
  });

  test("Delete takes the row away at once, in a second tab too, and so does a removal that nobody did here", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    const rules = page.getByTestId("net-rules");
    const other = await page.context().newPage();
    await other.goto("/environments/shop/network#login=dev");
    const there = other.getByTestId("net-rules");
    await expect(there.getByTestId("net-rule")).toHaveCount(3);
    await expect(rules.getByTestId("net-rule")).toHaveCount(3);
    // this tab: the row goes as soon as the answer comes (the daemon sends nothing for a change that leaves its overview as it was)
    await rules.getByRole("button", { name: "Delete the rule for *.npmjs.org" }).click();
    await expect(rules.getByTestId("net-rule")).toHaveCount(2);
    // the other tab learns it from the stream: the overview changes with the rules (rules_revision)
    await expect(there.getByTestId("net-rule")).toHaveCount(2);
    await expect(there).not.toContainText("*.npmjs.org");
    // somebody else (the CLI) removes one: no click anywhere, and both tabs follow
    const gone = await page.request.post("/__mock/egress/remove-rule", {
      data: { env: "shop", host: "ads.example" },
    });
    expect(((await gone.json()) as { removed: number }).removed).toBe(1);
    await expect(rules.getByTestId("net-rule")).toHaveCount(1);
    await expect(there.getByTestId("net-rule")).toHaveCount(1);
    await expect(rules).not.toContainText("ads.example");
    // and a rule that someone adds shows up the same way
    await page.request.post("/__mock/egress/rule", {
      data: { env: "shop", rule: { host: "added.example", ports: [443] } },
    });
    await expect(rules).toContainText("added.example");
    await expect(there).toContainText("added.example");
    await other.close();
  });

  test("adds `**.name`, `name:*` and `*:*`, and says what is wrong with a star before asking the daemon", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    const dest = form.getByLabel("Destination");
    await expect(form).toContainText("**.name");
    for (const bad of ["a*.example.org", "x.*.example.org", "***.example.org", "**", "**."]) {
      await dest.fill(bad);
      await form.getByRole("button", { name: "Add rule" }).click();
      await expect(form.locator(".field-error")).toContainText("**.name (any depth)");
    }
    await dest.fill("**.example.org:*");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form).toHaveCount(0);
    const rules = page.getByTestId("net-rules");
    const deep = rules.getByTestId("net-rule").filter({ hasText: "**.example.org" });
    await expect(deep).toContainText("tcp, any port");
    await (await openAdd(page)).getByLabel("Destination").fill("*.example.net:443");
    await page.getByRole("dialog").getByRole("button", { name: "Add rule" }).click();
    await expect(rules.getByTestId("net-rule").filter({ hasText: "*.example.net" })).toContainText("tcp 443");
    await (await openAdd(page)).getByLabel("Destination").fill("*:*");
    await page.getByRole("dialog").getByRole("button", { name: "Add rule" }).click();
    await expect(rules.locator(".net-rule-dest .mono").getByText("*", { exact: true })).toHaveCount(1);
    const sent = (await calls(page)).filter((c) => c.method === "POST" && c.path.endsWith("/rules")).map((c) => c.body);
    // `:*` is no port at all, which is what the API means by every port
    expect(sent).toEqual([
      { action: "allow", host: "**.example.org" },
      { action: "allow", host: "*.example.net", ports: [443] },
      { action: "allow", host: "*" },
    ]);
    // editing starts from what the rule says
    await deep.getByRole("button", { name: "Edit the rule for **.example.org" }).click();
    await expect(page.getByRole("dialog").getByLabel("Destination")).toHaveValue("**.example.org");
  });

  test("an answer in the tray shows up as a rule, and a capped one says why", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    await page.request.post("/__mock/egress/rule", {
      data: {
        env: "shop",
        rule: { host: "*", ports: [] },
        extra: { state: "capped", hits: 0 },
      },
    });
    await expect(page.getByTestId("net-rule-why")).toContainText("Capped");
    await raise(page, { destination: "archive.debian.org", port: 80 });
    await cards(page).getByRole("button", { name: "Allow always", exact: true }).click();
    await expect(
      page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "archive.debian.org" }),
    ).toContainText("tcp 80");
  });

  test("adds a rule in the Vagrantfile's grammar, and says what is wrong where the person looks", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    const dest = form.getByLabel("Destination");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form.locator(".field-error")).toContainText("Write a destination");
    await expect(dest).toHaveAttribute("aria-invalid", "true");
    await dest.fill("host:99999");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form.locator(".field-error")).toContainText("Ports are numbers from 1 to 65535");
    await dest.fill("10.0.0.5:22");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form.locator(".field-error")).toContainText("can never be reached");
    await dest.fill("udp://pool.ntp.org:123");
    await form.getByLabel("For").selectOption("web");
    await form.getByLabel("Lasts").selectOption("hour");
    await form.getByLabel("Rule", { exact: true }).selectOption("deny");
    await form.getByRole("button", { name: "Add rule" }).click();
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "pool.ntp.org" });
    await expect(row).toContainText("Deny");
    await expect(row).toContainText("only web");
    await expect(row).toContainText("udp 123");
    // the dialog closes on success, and the next one starts empty
    await expect(form).toHaveCount(0);
    await expect((await openAdd(page)).getByLabel("Destination")).toHaveValue("");
    const added = (await calls(page)).filter((c) => c.method === "POST" && c.path.endsWith("/rules")).at(-1)!;
    expect(added.body).toEqual({
      action: "deny",
      host: "pool.ntp.org",
      proto: "udp",
      ports: [123],
      machine: "web",
      expires_in: 3600,
    });
  });

  test("the dialog that adds a rule: offered with no rules, closed by Escape or Cancel with the focus back on its button, kept open by an error", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/network");
    const rules = page.getByTestId("net-rules");
    for (const host of ["archive.ubuntu.com", "*.npmjs.org", "ads.example"])
      await page.request.post("/__mock/egress/remove-rule", {
        data: { env: "shop", host },
      });
    await expect(rules).toContainText("No rules yet");
    const open = page.getByTestId("env-network").getByRole("button", { name: "Add a rule..." });
    await expect(open).toBeVisible();
    // nothing of the form is on the page until the button is pressed
    await expect(page.getByTestId("net-add")).toHaveCount(0);
    await open.focus();
    await page.keyboard.press("Enter");
    const d = page.getByRole("dialog", { name: "Add a rule" });
    await expect(d).toContainText("Allow or deny a destination");
    await expect(d.getByLabel("Destination")).toBeFocused();
    // an error from the daemon stays in the dialog, with what was typed
    await d.getByLabel("Destination").fill("host:99999");
    await d.getByRole("button", { name: "Add rule" }).click();
    await expect(d.locator(".field-error")).toContainText("Ports are numbers");
    await expect(d.getByLabel("Destination")).toHaveValue("host:99999");
    // Escape closes it, saves nothing and gives the focus back
    await page.keyboard.press("Escape");
    await expect(d).toHaveCount(0);
    await expect(open).toBeFocused();
    // Cancel does the same, and a form made again is empty
    await open.click();
    await expect(d.getByLabel("Destination")).toHaveValue("");
    await d.getByLabel("Destination").fill("example.org");
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(d).toHaveCount(0);
    await expect(open).toBeFocused();
    expect((await calls(page)).filter((c) => c.method === "POST")).toHaveLength(0);
    // and it adds the first rule
    await open.click();
    await d.getByLabel("Destination").fill("example.org:443");
    await d.getByRole("button", { name: "Add rule" }).click();
    await expect(d).toHaveCount(0);
    await expect(rules.getByTestId("net-rule")).toHaveCount(1);
    await expect(open).toBeFocused();
  });

  test("the dialog that adds a rule fits from 360 to 1280 px and at 200% text, with its options open and an error showing", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    for (const size of [
      { width: 360, height: 740 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      for (const text of ["", "200%"]) {
        await page.evaluate((t) => (document.documentElement.style.fontSize = t), text);
        const d = await openAdd(page);
        await d.getByLabel("Destination").fill("host:99999");
        await d.getByRole("button", { name: "Add rule" }).click();
        const opts = await options(d);
        await opts.getByLabel("Look inside HTTPS").check();
        await opts.getByRole("button", { name: "Add a header" }).click();
        await page.waitForTimeout(100);
        const what = `${size.width}px, ${text || "normal"} text`;
        // what the dialog holds stays inside it (the page behind has its own known limits at 200% text)
        expect(
          await d.evaluate((el) => {
            const box = el.getBoundingClientRect();
            const out: string[] = [];
            if (el.scrollWidth > el.clientWidth + 1)
              out.push(`the dialog scrolls ${el.scrollWidth - el.clientWidth}px sideways`);
            for (const c of el.querySelectorAll("*")) {
              const r = c.getBoundingClientRect();
              if (r.width === 0 || c.closest(".sr-only")) continue;
              if (r.left < box.left - 1 || r.right > box.right + 1)
                out.push(
                  `${c.tagName.toLowerCase()}.${c.className} (${Math.round(r.left)}..${Math.round(r.right)} of ${Math.round(box.left)}..${Math.round(box.right)})`,
                );
            }
            return out;
          }),
          what,
        ).toEqual([]);
        // the buttons stay reachable: the dialog scrolls, the foot is in it
        await d.getByRole("button", { name: "Add rule" }).scrollIntoViewIfNeeded();
        await expect(d.getByRole("button", { name: "Add rule" })).toBeInViewport();
        await page.keyboard.press("Escape");
        await expect(d).toHaveCount(0);
      }
    }
  });

  test("forgets only the rules that people made, after asking, in one request", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    await page.getByRole("button", { name: "Forget my rules" }).click();
    const d = page.getByRole("dialog", { name: "Forget your rules of shop?" });
    await expect(d).toContainText("2 rules");
    await expect(d).toContainText("The Vagrantfile's rules and the daemon's stay");
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByTestId("net-rules").getByTestId("net-rule")).toHaveCount(3);
    await page.getByRole("button", { name: "Forget my rules" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Forget my rules" }).click();
    await expect(page.getByTestId("net-rules").getByTestId("net-rule")).toHaveCount(1);
    await expect(page.getByTestId("net-rules").getByTestId("net-rule")).toHaveAttribute("data-source", "spec");
    await expect(page.getByRole("button", { name: "Forget my rules" })).toBeDisabled();
    // one request to the route made for it: not a delete for each rule
    const sent = (await calls(page)).filter((c) => c.method !== "GET");
    expect(sent.map((c) => `${c.method} ${c.path}`)).toEqual(["POST /environments/shop/egress/forget"]);
    await expect(page.getByText("2 rules of shop forgotten")).toBeVisible();
  });

  test("shows the recent connections and filters them", async ({ page, app }) => {
    await page.request.post("/__mock/egress/log", {
      data: {
        env: "shop",
        entries: [
          {
            kind: "allow",
            machine: "web",
            destination: "archive.ubuntu.com",
            port: 443,
            proto: "tcp",
            count: 5,
            rule: "r1",
          },
          {
            kind: "deny",
            machine: "web",
            destination: "ads.example",
            port: 443,
            proto: "tcp",
          },
          {
            kind: "refuse",
            machine: "db",
            destination: "192.168.1.1",
            port: 80,
            proto: "tcp",
            detail: "private address",
          },
          {
            kind: "allow",
            machine: "db",
            destination: "<b>x</b>.example",
            port: 80,
            proto: "tcp",
          },
        ],
      },
    });
    await app.login("/environments/shop/network");
    const log = page.getByTestId("net-log");
    await expect(log.getByTestId("net-log-row")).toHaveCount(4);
    await expect(log.getByTestId("net-log-row").first()).toContainText("<b>x</b>.example");
    await expect(log.locator("b")).toHaveCount(0);
    await log.getByRole("button", { name: "Refused" }).click();
    await expect(log.getByTestId("net-log-row")).toHaveCount(1);
    await expect(log.getByTestId("net-log-row")).toContainText("192.168.1.1:80");
    await expect(log.getByRole("button", { name: "Refused" })).toHaveAttribute("aria-pressed", "true");
    await log.getByRole("button", { name: "Allowed" }).click();
    await expect(log.getByTestId("net-log-row")).toHaveCount(2);
    await expect(log.getByTestId("net-log-row").nth(1)).toContainText("x5");
    await log.getByRole("button", { name: "Denied" }).click();
    await expect(log.getByTestId("net-log-row")).toHaveCount(1);
  });

  test("a machine that was muted says so and can be unmuted; a request that gave up can be answered", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    await page.request.post("/__mock/egress/mute", {
      data: { env: "shop", machine: "web" },
    });
    const web = page.getByTestId("net-machine-web");
    await expect(web).toContainText("Muted after repeated denials");
    await web.getByRole("button", { name: "Unmute" }).click();
    await expect(web).not.toContainText("Muted");
    const id = await raise(page, { destination: "slow.example.com" });
    await page.request.post("/__mock/egress/expire", { data: { id } });
    await expect(tray(page)).toHaveCount(0);
    const gone = page.getByTestId("net-gave-up");
    await expect(gone).toContainText("slow.example.com:443");
    await expect(gone).toContainText("gave up waiting");
    await gone.getByRole("button", { name: "Allow once" }).click();
    await expect(gone).toHaveCount(0);
  });

  test("proposed Vagrantfile rules wait to be adopted", async ({ page, app }) => {
    await page.request.post("/__mock/egress/rule", {
      data: {
        env: "shop",
        source: "spec",
        rule: { host: "proposed.example", ports: [443] },
        extra: { state: "proposed" },
      },
    });
    await app.login("/environments/shop/network");
    await expect(page.getByTestId("net-rule-why")).toContainText("Proposed");
    await page.getByRole("button", { name: /Adopt the Vagrantfile's 1 proposed rule/ }).click();
    await expect(page.getByTestId("net-rule-why")).toHaveCount(0);
    await expect(page.getByRole("button", { name: /Adopt the Vagrantfile/ })).toHaveCount(0);
  });

  test("with the helper missing it says why transparent machines have no way out", async ({ page, app }) => {
    await scenario(page, {
      helper: { state: "absent", message: "nft_nat is missing" },
    });
    await app.login("/environments/shop/network");
    await expect(page.getByTestId("env-network")).toContainText("nft_nat is missing");
  });

  test("passes the accessibility scan, and fits, at a narrow width", async ({ page, app }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.request.post("/__mock/egress/log", {
      data: {
        env: "shop",
        entries: [
          {
            kind: "allow",
            machine: "web",
            destination: "x".repeat(120) + ".example",
            port: 443,
            count: 2,
          },
        ],
      },
    });
    await app.login("/environments/shop/network");
    await expect(page.getByTestId("net-log-row")).toHaveCount(1);
    await scan(page, "network section");
    for (const size of [
      { width: 360, height: 740 },
      { width: 768, height: 900 },
    ]) {
      await page.setViewportSize(size);
      await page.waitForTimeout(100);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
    }
  });
});

test.describe("the launch form's Network part", () => {
  const open = async (page: Page, app: { login: (p?: string) => Promise<void> }) => {
    await app.login(`/boxes/${DEBIAN_BOX}`);
    await page.getByRole("button", { name: "Launch a machine" }).first().click();
    const d = page.getByRole("dialog", { name: /Launch a machine from/ });
    await d.getByText("Network", { exact: true }).click();
    return d;
  };

  test("starts normal, follows the isolation for the way out, and sends what was chosen", async ({ page, app }) => {
    const d = await open(page, app);
    await expect(d.getByRole("radio", { name: /^Normal/ })).toBeChecked();
    await expect(d.getByText("How it reaches the internet")).toHaveCount(0);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    await expect(d.getByRole("radio", { name: /^Transparent/ })).toBeChecked();
    await expect(d.locator("label", { hasText: /^Transparent/ })).toContainText("(default)");
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    await expect(d.getByRole("radio", { name: /^Proxy/ })).toBeChecked();
    await expect(d.getByRole("radio", { name: /^Transparent/ })).toBeDisabled();
    await expect(d.getByText("It needs a network card")).toBeVisible();
    await d.getByLabel("Allowed destinations").fill("archive.ubuntu.com:80,443\n**.npmjs.org:*");
    await d.getByLabel("Ask me when something else is needed").uncheck();
    await d.getByLabel("Name", { exact: true }).fill("isolated-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/isolated-one/network");
    const m = page.getByTestId("net-machine-isolated-one");
    await expect(m).toContainText("Isolated, alone");
    await expect(m).toContainText("via proxy (default)");
    // A launch has no Vagrantfile: what was typed in the form is the person's own rules, for the machine, with Edit and Delete.
    const rules = page.getByTestId("net-rules");
    await expect(rules.locator('[data-source="spec"]')).toHaveCount(0);
    const mine = rules.locator('[data-source="person"]');
    await expect(mine).toHaveCount(2);
    await expect(mine.first()).toContainText("You");
    await expect(mine.first()).toContainText("only isolated-one");
    await expect(mine.filter({ hasText: "**.npmjs.org" })).toContainText("tcp, any port");
    await expect(rules).not.toContainText("Edit the Vagrantfile");
    await mine
      .filter({ hasText: "**.npmjs.org" })
      .getByRole("button", { name: "Delete the rule for **.npmjs.org" })
      .click();
    await expect(mine).toHaveCount(1);
    await expect(rules).not.toContainText("**.npmjs.org");
    expect((await calls(page)).filter((c) => c.method === "DELETE").map((c) => c.path.replace(/r\d+$/, "ID"))).toEqual([
      "/environments/isolated-one/egress/rules/ID",
    ]);
  });

  test("under peers there is a choice of the peers' network: filtered by default, open with its warning, sent and shown afterwards", async ({
    page,
    app,
  }) => {
    const d = await open(page, app);
    await expect(d.getByRole("radiogroup", { name: "Peers' network" })).toHaveCount(0);
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    await expect(d.getByRole("radiogroup", { name: "Peers' network" })).toHaveCount(0);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    const group = d.getByRole("radiogroup", { name: "Peers' network" });
    await expect(group).toBeVisible();
    await expect(group.getByRole("radio", { name: /^Filtered \(recommended\)/ })).toBeChecked();
    await expect(group.getByRole("radio", { name: /^Open/ })).not.toBeChecked();
    await expect(d.getByTestId("launch-peers-open-warning")).toHaveCount(0);
    await group.getByRole("radio", { name: /^Open/ }).check();
    const warn = d.getByTestId("launch-peers-open-warning");
    await expect(warn).toContainText("redirect the other machines' network traffic, not only their DNS");
    await scan(page, "launch network, open peers");
    await d.getByLabel("Name", { exact: true }).fill("open-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/open-one/network");
    const m = page.getByTestId("net-machine-open-one");
    await expect(m).toContainText("Isolated, with open peers");
    await expect(m.getByTestId("net-peers")).toHaveAttribute("data-level", "open");
    await expect(m.getByTestId("net-peers")).toContainText("not only their DNS");
    await page.goto("/");
    const card = page.getByRole("region", { name: "open-one", exact: true });
    await expect(card.getByTestId("mrow-isolation")).toContainText("Isolated, with open peers");
  });

  test("routed peers are an opt-in with their cost said; sent, refused naming the field where the host can't, and shown afterwards", async ({
    page,
    app,
    allow,
  }) => {
    // The refusal is a 400 that the browser logs.
    allow.console.push(/status of 400/);
    const d = await open(page, app);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    const group = d.getByRole("radiogroup", { name: "Peers' network" });
    await expect(group.getByRole("radio", { name: /^Routed/ })).not.toBeChecked();
    await expect(d.getByTestId("launch-peers-routed-note")).toHaveCount(0);
    await group.getByRole("radio", { name: /^Routed/ }).check();
    await expect(d.getByTestId("launch-peers-routed-note")).toContainText("Broadcast and multicast discovery");
    await scan(page, "launch network, routed peers");
    // A host that can't route says what it lacks, on the field.
    await scenario(page, {
      settings: { routed_unavailable: "the host lacks ipv4_forwarding_sysctl" },
    });
    await d.getByLabel("Name", { exact: true }).fill("routed-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByText(/cannot route between the machines/)).toBeVisible();
    await expect(d.getByText(/ipv4_forwarding_sysctl/)).toBeVisible();
    await scenario(page, { settings: { routed_unavailable: "" } });
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/routed-one/network");
    const m = page.getByTestId("net-machine-routed-one");
    await expect(m).toContainText("Isolated, with routed peers");
    await expect(m.getByTestId("net-peers")).toHaveAttribute("data-level", "routed");
    await expect(m.getByTestId("net-peers")).toContainText("the host routes between them");
  });

  test("a machine launched with the default level is filtered, with the usual chip", async ({ page, app }) => {
    const d = await open(page, app);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    await d.getByLabel("Name", { exact: true }).fill("filtered-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/filtered-one/network");
    const m = page.getByTestId("net-machine-filtered-one");
    await expect(m).toContainText("Isolated, with peers");
    await expect(m).not.toContainText("open peers");
    await expect(m.getByTestId("net-peers")).toHaveAttribute("data-level", "filtered");
  });

  test("where the daemon does not allow open peers only filtered is offered, with the reason", async ({
    page,
    app,
  }) => {
    await scenario(page, { settings: { allow_open_peers: false } });
    const d = await open(page, app);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    const group = d.getByRole("radiogroup", { name: "Peers' network" });
    await expect(group.getByRole("radio", { name: /^Filtered/ })).toBeChecked();
    await expect(group.getByRole("radio", { name: /^Open/ })).toHaveCount(0);
    await expect(d.getByTestId("launch-peers-open-off")).toContainText("egress.allow_open_peers");
    await scan(page, "launch network, open peers not allowed");
  });

  test("a machine made normal has no network section", async ({ page, app }) => {
    const d = await open(page, app);
    await d.getByLabel("Name", { exact: true }).fill("plain-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/plain-one/network");
    await expect(page.getByTestId("net-none")).toBeVisible();
  });

  test("what the daemon does not allow is off, with its reason", async ({ page, app }) => {
    await scenario(page, {
      settings: { force_isolation: "peers", allow_via: ["proxy"] },
      helper: { state: "absent", message: "nft_nat is missing" },
    });
    const d = await open(page, app);
    const normal = d.getByRole("radio", { name: /^Normal/ });
    await expect(normal).toBeDisabled();
    await expect(d.getByText(/isolates every machine at least as peers/)).toBeVisible();
    // the forced level is already chosen
    await expect(
      d.getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      }),
    ).toBeChecked();
    const transparent = d.getByRole("radio", { name: /^Transparent/ });
    await expect(transparent).toBeDisabled();
    await expect(d.getByText(/does not allow this way out/)).toBeVisible();
    // the choice that follows is the one that is left: nothing is sent that the daemon would refuse before the person chooses
    await expect(d.getByRole("radio", { name: /^Proxy/ })).toBeEnabled();
  });

  test("with egress off, the ways out are off and a machine can still be isolated with none", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    const d = await open(page, app);
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    await expect(d.getByRole("radio", { name: /^Proxy/ })).toBeDisabled();
    await expect(d.getByRole("radio", { name: /^Not at all/ })).toBeEnabled();
    await expect(d.getByText(/Egress is turned off in the daemon's configuration/).first()).toBeVisible();
  });

  test("a destination that is wrong is pointed at on its line, before and after asking the daemon", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    const d = await open(page, app);
    await d
      .getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      })
      .check();
    await d.getByLabel("Name", { exact: true }).fill("bad-allow");
    const text = d.getByLabel("Allowed destinations");
    await text.fill("ok.example.com\nbad host");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.locator("#launch-allow-error")).toContainText("Line 2");
    await expect(text).toHaveAttribute("aria-invalid", "true");
    await expect(text).toBeFocused();
    // the daemon refuses an address that can never be reached: its pointer is mapped to the line
    await text.fill("# the registry\nok.example.com\n10.0.0.5:22");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.locator("#launch-allow-error")).toContainText("Line 3: 10.0.0.5 is a private address");
    await expect(d.getByText("Some fields need another value.")).toBeVisible();
    await scan(page, "launch dialog, network, with an error");
  });

  test("the launch dialog's Network part passes the accessibility scan in both themes", async ({ page, app }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    const d = await open(page, app);
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `launch network, ${theme}`);
    }
  });
});

const shield = (page: Page) => page.getByRole("button", { name: /^Network access requests/ });

test.describe("isolation, shown where machines are listed", () => {
  test("the overview's machines say how they are isolated, and the shield is there with nothing waiting", async ({
    page,
    app,
  }) => {
    await app.login("/");
    const shop = page.getByRole("region", { name: "shop", exact: true });
    const web = shop.locator(".mrow", { hasText: "web" }).first();
    await expect(web.getByTestId("mrow-isolation")).toContainText("Isolated, with peers");
    await expect(web.getByTestId("mrow-isolation")).toContainText("via transparent");
    const worker = shop.locator(".mrow", { hasText: "worker" }).first();
    await expect(worker.getByTestId("mrow-isolation")).toContainText("Isolated, alone");
    await expect(worker.getByTestId("mrow-isolation")).toContainText("via proxy");
    // an environment with no isolated machine has no chip
    const others = page.getByRole("region").filter({ hasNotText: "Isolated" }).locator(".mrow");
    expect(await others.count()).toBeGreaterThan(0);
    await expect(shield(page).first()).toHaveAccessibleName("Network access requests: none waiting");
    await expect(shield(page).first()).toHaveAttribute("title", /3 machines are isolated/);
    await scan(page, "overview with isolation chips");
  });

  test("a machine on open peers says so in its chip, in the warning tone", async ({ page, app }) => {
    await scenario(page, { peer_network: { "shop/web": "open" } });
    await app.login("/");
    const shop = page.getByRole("region", { name: "shop", exact: true });
    const web = shop.locator(".mrow", { hasText: "web" }).first();
    await expect(web.getByTestId("mrow-isolation")).toContainText("Isolated, with open peers");
    await expect(web.getByTestId("mrow-isolation").locator(".badge.warn")).toHaveCount(1);
    const db = shop.locator(".mrow", { hasText: "db" }).first();
    await expect(db.getByTestId("mrow-isolation")).toContainText("Isolated, with peers");
    await expect(db.getByTestId("mrow-isolation")).not.toContainText("open");
    await scan(page, "overview with an open peers chip");
  });

  test("nothing isolated: no chips and no shield; one machine isolated is enough for both", async ({ page, app }) => {
    await scenario(page, { isolated: [] });
    await app.login("/");
    await expect(page.getByTestId("mrow-isolation")).toHaveCount(0);
    await expect(shield(page)).toHaveCount(0);
    await scenario(page, { isolated: ["shop/db"] });
    await page.reload();
    await expect(page.getByTestId("mrow-isolation")).toHaveCount(1);
    await expect(shield(page).first()).toHaveAttribute("title", /1 machine is isolated/);
  });

  test("a machine launched isolated gets its chip at once", async ({ page, app }) => {
    await app.login(`/boxes/${DEBIAN_BOX}`);
    await page.getByRole("button", { name: "Launch a machine" }).first().click();
    const d = page.getByRole("dialog", { name: /Launch a machine from/ });
    await d.getByText("Network", { exact: true }).click();
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    await d.getByLabel("Name", { exact: true }).fill("chip-one");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/");
    const card = page.getByRole("region", { name: "chip-one", exact: true });
    await expect(card.getByTestId("mrow-isolation")).toContainText("Isolated, alone");
  });
});

test.describe("answering with the machine named", () => {
  test("one 'Only <machine>' for each machine that asked; the choice names the machine", async ({ page, app }) => {
    await app.login("/");
    await raise(page, {
      destination: "cdn.example.org",
      machines: ["web", "db"],
    });
    await cards(page).getByRole("button", { name: "Other ways to allow it always" }).click();
    const items = page.getByRole("menuitem");
    await expect(items).toHaveText([
      "cdn.example.org port 443",
      "cdn.example.org, any port",
      "Any name under example.org",
      "Only web",
      "Only db",
    ]);
    await expect(page.getByRole("menuitem", { name: "Only db" })).not.toHaveAttribute("aria-disabled", "true");
    await page.getByRole("menuitem", { name: "Only db" }).click();
    await expect(cards(page)).toHaveCount(0);
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([
      { decision: "allow", scope: "machine", machine: "db" },
    ]);
    await page.goto("/environments/shop/network");
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "cdn.example.org" });
    await expect(row).toContainText("only db");
  });
});

test.describe("editing a rule", () => {
  test("changes a rule that a person made, with what the form shows, and says what the daemon refuses", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/network");
    const rules = page.getByTestId("net-rules");
    await rules.getByRole("button", { name: "Edit the rule for *.npmjs.org" }).click();
    const d = page.getByRole("dialog", {
      name: "Edit the rule for *.npmjs.org",
    });
    await expect(d.getByLabel("Destination")).toHaveValue("*.npmjs.org:443");
    await expect(d.getByLabel("Lasts")).toHaveValue("keep");
    await d.getByLabel("Destination").fill("10.0.0.5:22");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d.locator(".field-error")).toContainText("can never be reached");
    await d.getByLabel("Destination").fill("*.npmjs.org:443,80");
    await d.getByLabel("For").selectOption("web");
    await scan(page, "edit rule dialog");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toHaveCount(0);
    const row = rules.getByTestId("net-rule").filter({ hasText: "*.npmjs.org" });
    await expect(row).toContainText("only web");
    await expect(row).toContainText("tcp 443, 80");
    const patch = (await calls(page)).filter((c) => c.method === "PATCH").at(-1)!;
    expect(patch.path).toMatch(/\/egress\/rules\/r\d+$/);
    expect(patch.body).toEqual({
      action: "allow",
      host: "*.npmjs.org",
      ports: [443, 80],
      machine: "web",
    });
    // the Vagrantfile's rule has no Edit
    await expect(rules.locator('[data-source="spec"]').getByRole("button")).toHaveCount(0);
  });
});

const SECRET = "s3cr3t-sentinel-value-0001";
const SECRET2 = "s3cr3t-sentinel-value-0002";
const LONG = "Look inside HTTPS, limit requests, add a header";

/** Opens the options of a rule form. */
/** A rule that inspects needs the certificate manager (the certs plugin), which is off in an environment to begin with. */
const enableCerts = (page: Page) => page.request.post("/__mock/plugins/enable", { data: { env: "shop" } });
const options = async (form: ReturnType<Page["getByTestId"]>) => {
  const d = form.locator("details.disclosure");
  if ((await d.getAttribute("open")) === null) await d.locator("summary").click();
  return d;
};

test.describe("HTTPS inspection in a rule", () => {
  test("a rule that looks inside HTTPS, with the requests it lets through; its CA is shown, and each machine says whether it trusts it", async ({
    page,
    app,
  }) => {
    await enableCerts(page);
    await app.login("/environments/shop/network");
    await expect(page.getByTestId("net-ca")).toHaveCount(0);
    for (const m of ["web", "db", "worker"])
      await expect(page.getByTestId(`net-machine-${m}`).getByTestId("net-inspection")).toHaveCount(0);
    const form = await openAdd(page);
    await form.getByLabel("Destination").fill("api.example.com:443");
    const opts = await options(form);
    await expect(opts.locator("summary")).toHaveText(LONG);
    await opts.getByLabel("Look inside HTTPS").check();
    await opts.getByLabel("Methods").fill("get, head");
    await opts.getByLabel("Paths").fill("/v2/, /acme/");
    await scan(page, "rule form, options open");
    await form.getByRole("button", { name: "Add rule" }).click();
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "api.example.com" });
    await expect(row.getByTestId("net-rule-inspect")).toContainText("Inspects HTTPS");
    await expect(row.getByTestId("net-rule-requests")).toHaveText("GET, HEAD paths /v2/, /acme/");
    const added = (await calls(page)).filter((c) => c.method === "POST" && c.path.endsWith("/rules")).at(-1)!;
    expect(added.body).toEqual({
      action: "allow",
      host: "api.example.com",
      ports: [443],
      inspect: true,
      methods: ["GET", "HEAD"],
      path_prefixes: ["/v2/", "/acme/"],
    });
    // the CA of the environment: its fingerprint, and the machines' trust
    const ca = page.getByTestId("net-ca");
    await expect(ca.getByTestId("net-ca-fingerprint")).toHaveText(/^([0-9A-F]{2}:){31}[0-9A-F]{2}$/);
    await expect(ca).toContainText("wei egress CA");
    await expect(ca).toContainText("Its private key stays in the daemon");
    await expect(page.getByTestId("net-machine-web").getByTestId("net-inspection")).toContainText(
      "HTTPS inspection: the machine trusts the CA",
    );
    await expect(page.getByTestId("net-machine-worker").getByTestId("net-inspection")).toContainText(
      "not possible here",
    );
    await expect(page.getByTestId("net-machine-worker").getByTestId("net-inspection")).toContainText("egress-ca/1");
    await page.request.post("/__mock/egress/inspection", {
      data: {
        key: "shop/db",
        state: "pending",
        reason: "The agent can't be reached yet.",
      },
    });
    await expect(page.getByTestId("net-machine-db").getByTestId("net-inspection")).toContainText("being installed");
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `network section with inspection, ${theme}`);
    }
  });

  test("the certificate is a public file to download, and a new CA is made only after asking", async ({
    page,
    app,
  }) => {
    await enableCerts(page);
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    await form.getByLabel("Destination").fill("api.example.com");
    await (await options(form)).getByLabel("Look inside HTTPS").check();
    await form.getByRole("button", { name: "Add rule" }).click();
    const ca = page.getByTestId("net-ca");
    const before = await ca.getByTestId("net-ca-fingerprint").innerText();
    const [dl] = await Promise.all([
      page.waitForEvent("download"),
      ca.getByRole("button", { name: "Download certificate (PEM)" }).click(),
    ]);
    expect(dl.suggestedFilename()).toBe("wei-egress-ca-shop.pem");
    const text = await (await import("node:fs/promises")).readFile((await dl.path())!, "utf8");
    expect(text).toContain("BEGIN CERTIFICATE");
    expect(text).not.toContain("PRIVATE");
    // a new one: asked first, and Cancel changes nothing
    await ca.getByRole("button", { name: "Make a new one" }).click();
    const d = page.getByRole("dialog", {
      name: "Make a new certificate authority for shop?",
    });
    await expect(d).toContainText("must be given the new one");
    await d.getByRole("button", { name: "Cancel" }).click();
    expect((await calls(page)).filter((c) => c.path.endsWith("/ca/rotate"))).toHaveLength(0);
    await ca.getByRole("button", { name: "Make a new one" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Make a new one" }).click();
    await expect(ca.getByTestId("net-ca-fingerprint")).not.toHaveText(before);
    expect((await calls(page)).filter((c) => c.path.endsWith("/ca/rotate"))).toHaveLength(1);
  });

  test("what is plainly wrong is said at the field, before the request", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    const add = form.getByRole("button", { name: "Add rule" });
    await form.getByLabel("Destination").fill("api.example.com:443");
    const opts = await options(form);
    await form.getByLabel("Rule", { exact: true }).selectOption("deny");
    await opts.getByLabel("Look inside HTTPS").check();
    await add.click();
    await expect(opts).toContainText("A deny rule refuses the connection");
    await form.getByLabel("Rule", { exact: true }).selectOption("allow");
    await opts.getByLabel("Paths").fill("v2");
    await add.click();
    await expect(opts).toContainText("A path starts with a slash");
    await opts.getByLabel("Paths").fill("/v2/");
    await opts.getByRole("button", { name: "Add a header" }).click();
    await opts.getByLabel("Header").fill("Host");
    await opts.getByLabel("Value").fill("x");
    await add.click();
    await expect(opts).toContainText("The host does not add Host");
    expect((await calls(page)).filter((c) => c.method === "POST")).toHaveLength(0);
  });
});

test.describe("the headers a rule adds are write-only", () => {
  /** Every request and answer of the page, to look for a secret in. */
  const watch = (page: Page) => {
    const sent: { method: string; url: string; body: string }[] = [];
    const heard: { url: string; body: string }[] = [];
    page.on("request", (r) => sent.push({ method: r.method(), url: r.url(), body: r.postData() ?? "" }));
    page.on("response", (r) => {
      void r
        .text()
        .then((body) => heard.push({ url: r.url(), body }))
        .catch(() => {});
    });
    return { sent, heard };
  };
  /** Where a secret may be, apart from the request that sets it: the page, its inputs, the browser's storage, the title. */
  const everywhere = (page: Page) =>
    page.evaluate(() => {
      const inputs = [...document.querySelectorAll("input, textarea, select")].map(
        (e) => (e as HTMLInputElement).value,
      );
      const attrs = [...document.querySelectorAll("*")].flatMap((e) => [...e.attributes].map((a) => a.value));
      return JSON.stringify({
        html: document.documentElement.outerHTML,
        text: document.body.innerText,
        inputs,
        attrs,
        title: document.title,
        local: { ...localStorage },
        session: { ...sessionStorage },
        cookie: document.cookie,
      });
    });
  const without = async (page: Page, w: ReturnType<typeof watch>, secret: string, setting: string) => {
    await page.waitForTimeout(400); // the refetches that follow a change have come
    const where = await everywhere(page);
    expect(where, "the page, its inputs, storage or title").not.toContain(secret);
    expect(
      w.sent
        .filter((r) => r.body.includes(secret) || r.url.includes(secret))
        .map((r) => `${r.method} ${new URL(r.url).pathname}`),
      "requests that carry it",
    ).toEqual([setting]);
    expect(
      w.heard.filter((r) => r.body.includes(secret) || r.url.includes(secret)).map((r) => r.url),
      "answers that have it",
    ).toEqual([]);
  };

  test("typed into password boxes, sent once, never shown back, and gone from the page, its storage and every other request", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await enableCerts(page);
    await app.login("/environments/shop/network");
    const w = watch(page);
    const form = await openAdd(page);
    await form.getByLabel("Destination").fill("api.example.com:443");
    const opts = await options(form);
    await opts.getByLabel("Look inside HTTPS").check();
    await opts.getByRole("button", { name: "Add a header" }).click();
    await opts.getByLabel("Header").fill("Authorization");
    const box = opts.getByLabel("Value");
    await expect(box).toHaveAttribute("type", "password");
    await expect(box).toHaveAttribute("autocomplete", "new-password");
    await box.fill(`Bearer ${SECRET}`);
    // every secret box of the page is a password box
    expect(await page.locator("[data-secret]").evaluateAll((l) => l.map((e) => (e as HTMLInputElement).type))).toEqual([
      "password",
    ]);
    await form.getByRole("button", { name: "Add rule" }).click();
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "api.example.com" });
    await expect(row.getByTestId("net-rule-headers")).toContainText("Authorization");
    await expect(row.getByTestId("net-rule-headers")).toContainText("set");
    await expect(row.getByTestId("net-rule-headers")).toContainText("never shown");
    await without(page, w, SECRET, "POST /wei/1.0/environments/shop/egress/rules");
    // the daemon does hold it, and the record of calls has none
    const held = (await (await page.request.get("/__mock/egress/secrets")).json()) as Record<
      string,
      Record<string, string>
    >;
    expect(Object.values(held)).toEqual([{ Authorization: `Bearer ${SECRET}` }]);
    expect(JSON.stringify(await calls(page))).not.toContain(SECRET);
    // the dialog is gone with what was typed in it, and the next one starts empty
    await expect(form).toHaveCount(0);
    await expect((await options(await openAdd(page))).getByLabel("Value")).toHaveCount(0);
    await page.keyboard.press("Escape");

    // Replace: the box starts empty (the value is not here to fill it with), and only the request that sets it has it
    await row.getByRole("button", { name: "Edit the rule for api.example.com" }).click();
    const d = page.getByRole("dialog", {
      name: "Edit the rule for api.example.com",
    });
    const cred = d.getByTestId("net-cred");
    await expect(cred).toContainText("Authorization");
    await expect(cred).toContainText("set");
    await expect(cred.getByLabel(/^New value/)).toHaveCount(0);
    await scan(page, "edit rule with a header, dialog");
    await cred.getByRole("button", { name: "Replace of Authorization" }).click();
    const fresh = cred.getByLabel("New value for Authorization");
    await expect(fresh).toHaveValue("");
    await expect(fresh).toHaveAttribute("type", "password");
    await fresh.fill(`Bearer ${SECRET2}`);
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toHaveCount(0);
    const patch = w.sent.filter((r) => r.method === "PATCH").at(-1)!;
    expect(JSON.parse(patch.body).credentials).toEqual([{ header: "Authorization", value: `Bearer ${SECRET2}` }]);
    await without(page, w, SECRET2, new URL(patch.url).pathname.replace(/^/, "PATCH "));
    // the first value is gone from the daemon: replaced
    const held2 = (await (await page.request.get("/__mock/egress/secrets")).json()) as Record<
      string,
      Record<string, string>
    >;
    expect(Object.values(held2)).toEqual([{ Authorization: `Bearer ${SECRET2}` }]);

    // an edit that leaves the headers alone sends none: the daemon keeps what it holds
    await row.getByRole("button", { name: "Edit the rule for api.example.com" }).click();
    await d.getByLabel("Destination").fill("api.example.com:443,8443");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toHaveCount(0);
    const keep = w.sent.filter((r) => r.method === "PATCH").at(-1)!;
    expect(JSON.parse(keep.body)).not.toHaveProperty("credentials");
    await expect(row.getByTestId("net-rule-headers")).toContainText("Authorization");

    // Clear: an empty list removes the headers, and the values go with them
    await row.getByRole("button", { name: "Edit the rule for api.example.com" }).click();
    await cred.getByRole("button", { name: "Clear Authorization" }).click();
    await expect(cred).toContainText("Will be removed");
    await d.getByRole("button", { name: "Save" }).click();
    await expect(d).toHaveCount(0);
    expect(JSON.parse(w.sent.filter((r) => r.method === "PATCH").at(-1)!.body).credentials).toEqual([]);
    await expect(row.getByTestId("net-rule-headers")).toHaveCount(0);
    expect(await (await page.request.get("/__mock/egress/secrets")).json()).toEqual({});
  });

  test("a value typed in the dialog that adds a rule is gone when it is closed without saving", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/network");
    const w = watch(page);
    const d = await openAdd(page);
    await d.getByLabel("Destination").fill("api.example.com:443");
    const opts = await options(d);
    await opts.getByLabel("Look inside HTTPS").check();
    await opts.getByRole("button", { name: "Add a header" }).click();
    await opts.getByLabel("Header").fill("Authorization");
    await opts.getByLabel("Value").fill(`Bearer ${SECRET}`);
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(d).toHaveCount(0);
    await page.waitForTimeout(400);
    expect(await everywhere(page), "the page, its inputs, storage or title").not.toContain(SECRET);
    // the form made again has nothing of it
    const again = await openAdd(page);
    await expect(again.getByLabel("Destination")).toHaveValue("");
    await expect((await options(again)).getByLabel("Header")).toHaveCount(0);
    expect(await everywhere(page)).not.toContain(SECRET);
    expect(w.sent.filter((r) => r.method === "POST" || r.body.includes(SECRET))).toHaveLength(0);
    expect(w.heard.filter((r) => r.body.includes(SECRET))).toHaveLength(0);
  });

  test("a value the daemon refuses is wiped from the form, with the reason named at the headers", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/network");
    const w = watch(page);
    const form = await openAdd(page);
    // a secret must not go to an address: the page can't tell, the daemon says
    await form.getByLabel("Destination").fill("203.0.113.9:443");
    const opts = await options(form);
    await opts.getByLabel("Look inside HTTPS").check();
    await opts.getByRole("button", { name: "Add a header" }).click();
    await opts.getByLabel("Header").fill("X-Api-Key");
    await opts.getByLabel("Value").fill(SECRET);
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(opts.getByRole("alert")).toContainText("credentials are for one name");
    await expect(opts.getByLabel("Value")).toHaveValue("");
    await expect(form).toContainText("type them again");
    await without(page, w, SECRET, "POST /wei/1.0/environments/shop/egress/rules");
    expect(await (await page.request.get("/__mock/egress/secrets")).json()).toEqual({});
    await scan(page, "a refused header");
  });
});

test.describe("limits, the lookup gate, and the name a machine claims", () => {
  test("the Network section shows each machine's speed limit and what the daemon sets", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    const sec = page.getByTestId("env-network");
    await expect(sec.getByTestId("net-machine-worker").getByTestId("net-rate")).toHaveText(
      "Speed limit: 512 KiB a second, each way.",
    );
    await expect(sec.getByTestId("net-machine-web").getByTestId("net-rate")).toHaveCount(0);
    await expect(sec.getByTestId("net-settings")).toContainText("The daemon sets no speed limit of its own.");
    await expect(sec.getByTestId("net-settings")).toContainText("egress.dns.gate: strict");
    // the daemon's own limit applies to every machine, and a lower one of the spec holds
    await scenario(page, {
      settings: { bytes_per_second: 1048576, dns_gate: "connect" },
    });
    await page.reload();
    await expect(sec.getByTestId("net-machine-web").getByTestId("net-rate")).toContainText("1 MiB a second");
    await expect(sec.getByTestId("net-machine-worker").getByTestId("net-rate")).toContainText("512 KiB a second");
    await expect(sec.getByTestId("net-settings")).toContainText("limits every machine to 1 MiB a second");
    await expect(sec.getByTestId("net-settings")).toContainText("egress.dns.gate: connect");
    await scan(page, "network section with limits");
  });

  test("a card shows the name the machine claims as its word, and the answer stays with the address", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await raise(page, {
      destination: "203.0.113.50",
      address: "203.0.113.50",
      claimed_name: "evil.example‮gnp.exe",
    });
    const card = cards(page).first();
    await expect(card.getByTestId("egress-claimed")).toContainText("The machine says it is connecting to");
    await expect(card.getByTestId("egress-claimed")).toContainText("never to this name");
    // text, not markup, and no control character that turns it around
    expect(await card.getByTestId("egress-claimed").innerHTML()).not.toContain("‮");
    // the choices are about the address, and none of them names what the machine claimed
    await card.getByRole("button", { name: "Other ways to allow it always" }).click();
    for (const t of await page.getByRole("menuitem").allInnerTexts()) expect(t).not.toContain("evil.example");
    await page.keyboard.press("Escape");
    await card.getByRole("button", { name: "Allow always", exact: true }).click();
    const post = (await calls(page)).filter((c) => c.method === "POST").at(-1)!;
    expect(JSON.stringify(post.body)).not.toContain("evil.example");
    await scan(page, "a card with a claimed name");
  });

  test("the launch form takes a speed limit in KiB, says what is wrong with it, and sends bytes", async ({
    page,
    app,
  }) => {
    await app.login(`/boxes/${DEBIAN_BOX}`);
    await page.getByRole("button", { name: "Launch a machine" }).first().click();
    const d = page.getByRole("dialog", { name: /Launch a machine from/ });
    await d.getByText("Network", { exact: true }).click();
    await d.getByRole("radio", { name: /^Isolated, alone/ }).check();
    const rate = d.getByLabel("Speed limit (KiB a second, each way)");
    await expect(rate).toBeVisible();
    await d.getByLabel("Name", { exact: true }).fill("slow-one");
    await rate.fill("fast");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.locator("#launch-rate-error")).toContainText("whole number of KiB a second");
    await expect(rate).toHaveAttribute("aria-invalid", "true");
    await scan(page, "launch dialog, a wrong speed limit");
    // with no way out there is nothing to limit
    await d.getByRole("radio", { name: /^Not at all/ }).check();
    await expect(rate).toHaveCount(0);
    await d.getByRole("radio", { name: /^Proxy/ }).check();
    await rate.fill("256");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/slow-one/network");
    await expect(page.getByTestId("net-machine-slow-one").getByTestId("net-rate")).toContainText("256 KiB a second");
  });
});

// A plugin's container is a subject of egress (.agents/docs/design/plugin-egress.md): no network card, a proxy of its own, a declared set of
// destinations, and questions with two answers (once, the plugin) and never a wider rule.
const GOSSIP = {
  plugin: "gossip",
  kind: "first_party",
  declared: ["github.com:443"],
  daemon_rules: true,
};
const setPlugins = (page: Page, list: Record<string, unknown>[]) =>
  page.request.post("/__mock/egress/plugins", {
    data: { env: "shop", plugins: list },
  });
const pluginRule = (page: Page, data: Record<string, unknown>) =>
  page.request.post("/__mock/egress/rule", { data: { env: "shop", ...data } });
const posted = async (page: Page) => (await calls(page)).filter((c) => c.method === "POST").map((c) => c.body);

test.describe("a plugin's way out: the tray", () => {
  test("says which plugin of which environment asks, with a badge, and offers four answers and no menu", async ({
    page,
    app,
  }) => {
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    await raise(page, {
      plugins: ["gossip"],
      destination: "github.com",
      port: 443,
      // a plugin has no program: whatever is sent is not shown as one
      program: { name: "git", pid: 7 },
    });
    await expect(cards(page)).toHaveCount(1);
    const card = cards(page).first();
    await expect(card).toHaveAttribute("data-subject", "plugin");
    await expect(card).toContainText("gossip");
    await expect(card).toContainText("(plugin of shop)");
    await expect(card).toContainText("wants to reach");
    await expect(card).toContainText("github.com:443");
    await expect(card).toContainText("via proxy");
    await expect(card.getByTestId("egress-plugin-badge")).toHaveText("plugin");
    await expect(card.getByTestId("egress-third-party-badge")).toHaveCount(0);
    await expect(card).not.toContainText("Program, as the machine reports it");
    await expect(page.getByTestId("egress-announcer")).toHaveText(
      "Network request: gossip (plugin of shop) wants github.com port 443. 1 waiting.",
    );
    // the four answers, and nothing wider: no menu, no machine, no environment
    await expect(card.getByRole("button")).toHaveText(["Allow once", "Allow always", "Deny", "Deny always"]);
    await expect(card.getByRole("button", { name: "Other ways to allow it always" })).toHaveCount(0);
    await expect(card).not.toContainText("Only ");
    await scan(page, "tray, a plugin's question");
  });

  test("a third-party plugin says so, and Allow always is a rule of the plugin for this destination and port", async ({
    page,
    app,
  }) => {
    await setPlugins(page, [
      {
        ...GOSSIP,
        plugin: "pgbackup",
        kind: "third_party",
        declared: ["s3.example.org:443"],
      },
    ]);
    await app.login("/");
    await raise(page, {
      plugins: ["pgbackup"],
      destination: "s3.example.org",
      port: 443,
    });
    const card = cards(page).first();
    await expect(card.getByTestId("egress-plugin-badge")).toBeVisible();
    await expect(card.getByTestId("egress-third-party-badge")).toHaveText("third party");
    await card.getByRole("button", { name: "Allow always" }).click();
    await expect(cards(page)).toHaveCount(0);
    expect(await posted(page)).toEqual([{ decision: "allow", scope: "plugin" }]);
    await page.goto("/environments/shop/network");
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "s3.example.org" });
    await expect(row.getByTestId("net-rule-for")).toContainText("pgbackup");
    await expect(row.getByTestId("net-rule-for")).toContainText("plugin");
  });

  test("Deny, Deny always and Allow once send once or plugin, and never environment or machine", async ({
    page,
    app,
  }) => {
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    for (const [name, host] of [
      ["Allow once", "a.example"],
      ["Allow always", "b.example"],
      ["Deny", "c.example"],
      ["Deny always", "d.example"],
    ] as const) {
      await raise(page, { plugins: ["gossip"], destination: host, port: 443 });
      await cards(page).getByRole("button", { name, exact: true }).click();
      await expect(cards(page)).toHaveCount(0);
    }
    const sent = await posted(page);
    expect(sent).toEqual([
      { decision: "allow", scope: "once" },
      { decision: "allow", scope: "plugin" },
      { decision: "deny", scope: "once" },
      { decision: "deny", scope: "plugin" },
    ]);
    // no answer of a plugin's question is for the environment or a machine, and the body never names a machine or a rule
    for (const b of sent) {
      expect(["once", "plugin"]).toContain(b.scope);
      expect(b).not.toHaveProperty("machine");
      expect(b).not.toHaveProperty("rule");
    }
  });

  test("a question that a machine and a plugin raise at once are two cards, each with its own answers", async ({
    page,
    app,
  }) => {
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    await raise(page, {
      plugins: ["gossip"],
      destination: "github.com",
      port: 443,
    });
    await raise(page, {
      machines: ["web"],
      destination: "github.com",
      port: 443,
    });
    await expect(cards(page)).toHaveCount(2);
    const plugin = cards(page).filter({
      has: page.getByTestId("egress-plugin-badge"),
    });
    await expect(plugin).toHaveCount(1);
    await expect(plugin.getByRole("button", { name: "Other ways to allow it always" })).toHaveCount(0);
    const machine = cards(page).filter({
      hasNot: page.getByTestId("egress-plugin-badge"),
    });
    await expect(machine.getByRole("button", { name: "Other ways to allow it always" })).toHaveCount(1);
  });

  test("text from a plugin's question is text: no markup, no link", async ({ page, app }) => {
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    await raise(page, {
      plugins: ["gossip"],
      destination: '<img src=x onerror="window.__pwned=1">.example‮',
      port: 443,
    });
    const card = cards(page).first();
    await expect(card).toBeVisible();
    await expect(card.locator("img, a, script")).toHaveCount(0);
    expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  });

  test("in a second window, a late answer is told it was decided, and what was decided", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/409/);
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    const id = await raise(page, {
      plugins: ["gossip"],
      destination: "github.com",
      port: 443,
    });
    await expect(cards(page)).toHaveCount(1);
    await app.config({ mute_events: true });
    await page.request.post("/__mock/egress/decide", {
      data: { id, decision: "allow", scope: "plugin" },
    });
    await app.config({ mute_events: false });
    await cards(page).getByRole("button", { name: "Allow once" }).click();
    await expect(cards(page).getByTestId("egress-note")).toHaveText(
      "Already allowed always for the plugin in another window",
    );
    await expect(cards(page).getByRole("button", { name: "Allow once" })).toHaveCount(0);
    await expect(cards(page)).toHaveCount(0);
  });

  test("in two tabs, an answer in one takes the plugin's card from the other", async ({ page, app, context }) => {
    await setPlugins(page, [GOSSIP]);
    await app.login("/");
    const other = await context.newPage();
    await other.goto("/#login=dev");
    await expect(other.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
    await raise(page, {
      plugins: ["gossip"],
      destination: "github.com",
      port: 443,
    });
    await expect(cards(page)).toHaveCount(1);
    await expect(cards(other)).toHaveCount(1);
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(cards(page)).toHaveCount(0);
    await expect(cards(other)).toHaveCount(0);
    await other.close();
  });
});

test.describe("a plugin's way out: the Network section", () => {
  test("lists each plugin with how it reaches out, what it may ask for and what it did", async ({ page, app }) => {
    await setPlugins(page, [
      GOSSIP,
      {
        plugin: "pgbackup",
        kind: "third_party",
        declared: ["s3.example.org:443"],
        state: "down",
        reason: "The plugin's agent is too old.",
      },
    ]);
    await app.login("/environments/shop/network");
    const block = page.getByTestId("net-plugins");
    await expect(page.getByRole("heading", { name: "Plugins", level: 3 })).toBeVisible();
    const g = block.getByTestId("net-plugin-gossip");
    await expect(g).toContainText("gossip");
    await expect(g.getByTestId("net-plugin-state")).toContainText("Working");
    await expect(g).toContainText("via proxy");
    await expect(g.getByTestId("net-plugin-declared")).toContainText("github.com:443, the daemon's rules");
    await expect(g.getByTestId("net-plugin-counters")).toContainText("7 allowed, 1 denied, 2 refused");
    await expect(g).not.toContainText("third party");
    const p = block.getByTestId("net-plugin-pgbackup");
    await expect(p).toContainText("third party");
    await expect(p.getByTestId("net-plugin-state")).toContainText("Not working");
    await expect(p.getByTestId("net-plugin-reason")).toContainText("too old");
    await expect(p.getByTestId("net-plugin-declared")).toContainText("s3.example.org:443");
    await expect(p.getByTestId("net-plugin-declared")).not.toContainText("the daemon's rules");
    await scan(page, "network section, plugins");
    await clippedContent(page);
  });

  test("a section with no plugin has no Plugins block", async ({ page, app }) => {
    await app.login("/environments/shop/network");
    await expect(page.getByTestId("net-rules")).toBeVisible();
    await expect(page.getByTestId("net-plugins")).toHaveCount(0);
  });

  test("the rules say who they are for, and a daemon's rule has no delete or edit button", async ({ page, app }) => {
    await setPlugins(page, [GOSSIP]);
    await pluginRule(page, {
      rule: { plugin: "gossip", host: "github.com", ports: [443] },
      source: "daemon",
      extra: { created_by: "gossip remote origin" },
    });
    await pluginRule(page, {
      rule: { plugin: "gossip", host: "gist.github.com", ports: [443] },
      source: "person",
    });
    await pluginRule(page, {
      rule: { host: "gone.example", plugin: "gossip", ports: [443] },
      source: "person",
      extra: { state: "not_declared" },
    });
    await pluginRule(page, {
      rule: { host: "db-only.example", machine: "db", ports: [443] },
      source: "person",
    });
    await app.login("/environments/shop/network");
    const rules = page.getByTestId("net-rules");
    await expect(rules.getByRole("columnheader", { name: "For" })).toBeVisible();
    // the rules of the Vagrantfile and of the environment are for the environment
    await expect(
      rules.getByTestId("net-rule").filter({ hasText: "archive.ubuntu.com" }).getByTestId("net-rule-for"),
    ).toHaveText("environment");
    await expect(
      rules.getByTestId("net-rule").filter({ hasText: "db-only.example" }).getByTestId("net-rule-for"),
    ).toHaveText("db");
    const daemon = rules.locator('tr[data-source="daemon"]');
    await expect(daemon).toHaveCount(1);
    await expect(daemon.getByTestId("net-rule-for")).toContainText("gossip");
    await expect(daemon.getByTestId("net-rule-for")).toContainText("plugin");
    await expect(daemon.locator("td").first().locator(".badge")).toHaveText("Daemon");
    await expect(daemon.locator("td").first().locator(".badge")).toHaveAttribute(
      "title",
      "made by the remote origin; remove the remote",
    );
    await expect(daemon.getByTestId("net-rule-daemon")).toHaveAttribute(
      "title",
      "made by the remote origin; remove the remote",
    );
    await expect(daemon.getByRole("button")).toHaveCount(0);
    // a person's rule for the plugin keeps both
    const mine = rules.locator('[data-source="person"]').filter({ hasText: "gist.github.com" });
    await expect(mine.getByTestId("net-rule-for")).toContainText("gossip");
    await expect(mine.getByRole("button", { name: /^Edit the rule/ })).toBeVisible();
    await expect(mine.getByRole("button", { name: /^Delete the rule/ })).toBeVisible();
    // a rule for what the manifest does not ask for any more says so
    const gone = rules.getByTestId("net-rule").filter({ hasText: "gone.example" });
    await expect(gone.getByTestId("net-rule-why")).toContainText("not asked for by the plugin any more");
    await scan(page, "network section, rules for plugins");
    await clippedContent(page);
  });

  test("deleting a plugin's rule goes by the plugin's route", async ({ page, app }) => {
    await setPlugins(page, [GOSSIP]);
    await pluginRule(page, {
      rule: { plugin: "gossip", host: "github.com", ports: [443] },
      source: "person",
    });
    await app.login("/environments/shop/network");
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "github.com" });
    await row.getByRole("button", { name: /^Delete the rule/ }).click();
    await expect(row).toHaveCount(0);
    const del = (await calls(page)).filter((c) => c.method === "DELETE");
    expect(del.map((c) => c.path)).toEqual([
      expect.stringMatching(/^\/environments\/shop\/plugins\/gossip\/egress\/rules\/r\d+$/),
    ]);
  });

  test("the add-rule form can be for a plugin, and a destination outside what it declares is refused under the host", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/400/);
    await setPlugins(page, [GOSSIP]);
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    const forBox = form.getByLabel("For");
    await expect(forBox.locator("option")).toHaveText([
      "Every machine",
      "web only",
      "db only",
      "worker only",
      "gossip (plugin) only",
    ]);
    await forBox.selectOption("plugin:gossip");
    await expect(form.getByTestId("net-add-for-hint")).toContainText("github.com:443");
    const dest = form.getByLabel("Destination");
    await dest.fill("evil.example:443");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form.locator(".field-error")).toContainText("gossip does not ask for evil.example:443");
    await expect(dest).toHaveAttribute("aria-invalid", "true");
    await scan(page, "add a rule for a plugin, refused");
    await dest.fill("github.com:443");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form).toHaveCount(0);
    const row = page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "github.com" });
    await expect(row.getByTestId("net-rule-for")).toContainText("gossip");
    const sent = (await calls(page)).filter((c) => c.method === "POST" && c.path.endsWith("/rules"));
    expect(sent.map((c) => c.path)).toEqual([
      "/environments/shop/plugins/gossip/egress/rules",
      "/environments/shop/plugins/gossip/egress/rules",
    ]);
    expect(sent.at(-1)!.body).toEqual({
      action: "allow",
      host: "github.com",
      ports: [443],
    });
    expect(sent.at(-1)!.body).not.toHaveProperty("machine");
  });

  test("a deny rule for a plugin may name anything, and a plugin's rule is edited by the plugin's route", async ({
    page,
    app,
  }) => {
    await setPlugins(page, [GOSSIP]);
    await pluginRule(page, {
      rule: { plugin: "gossip", host: "github.com", ports: [443] },
      source: "person",
    });
    await app.login("/environments/shop/network");
    const form = await openAdd(page);
    await form.getByLabel("For").selectOption("plugin:gossip");
    await form.getByLabel("Rule", { exact: true }).selectOption("deny");
    await form.getByLabel("Destination").fill("tracker.example:443");
    await form.getByRole("button", { name: "Add rule" }).click();
    await expect(form).toHaveCount(0);
    await expect(
      page.getByTestId("net-rules").getByTestId("net-rule").filter({ hasText: "tracker.example" }),
    ).toContainText("Deny");
    // editing keeps the plugin: the choice is fixed
    await page.getByRole("button", { name: /^Edit the rule for github.com/ }).click();
    const edit = page.getByRole("dialog", {
      name: /Edit the rule for github.com/,
    });
    await expect(edit.getByLabel("For")).toBeDisabled();
    await expect(edit.getByLabel("For")).toHaveValue("plugin:gossip");
  });
});

test.describe("a plugin's way out: the Plugins tab", () => {
  test("a plugin that has a way out shows its network, and one that has none shows no line", async ({ page, app }) => {
    await page.request.post("/__mock/plugins/scenario", {
      data: { gossip: true },
    });
    await page.request.post("/__mock/plugins/enable", {
      data: { env: "shop", name: "gossip" },
    });
    await page.request.post("/__mock/plugins/enable", {
      data: { env: "shop" },
    });
    await setPlugins(page, [GOSSIP]);
    await app.login("/environments/shop/plugins");
    const g = page.getByTestId("plugin-gossip").getByTestId("plugin-network");
    await expect(g).toContainText("Working, via proxy");
    await expect(g).toContainText("github.com:443, the daemon's rules");
    await expect(g.getByRole("link", { name: "Its rules" })).toHaveAttribute("href", "/environments/shop/network");
    await expect(page.getByTestId("plugin-certs").getByTestId("plugin-network")).toHaveCount(0);
    await scan(page, "plugins tab, a plugin's network");
  });
});

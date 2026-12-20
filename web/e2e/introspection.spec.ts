import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Introspection section of the machine's Settings tab and the tray's card for what a Vagrantfile asks for, against the mock
// (web/mock/introspection.mjs). Nothing is on, granted or asked for to begin with: a test makes what it needs.
const control = (page: Page, name: string, data: Record<string, unknown> = {}) =>
  page.request.post(`/__mock/introspection/${name}`, { data });
const scenario = (page: Page, data: Record<string, unknown>) => control(page, "scenario", data);
const propose = (
  page: Page,
  requests: Record<string, unknown>[],
  extra: Record<string, unknown> = {},
  machine = "web",
) => control(page, "propose", { env: "shop", machine, requests, ...extra });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/introspection/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const section = (page: Page) => page.locator("#introspection");
const tray = (page: Page) => page.getByRole("region", { name: "Requests from machines" });
const cards = (page: Page) => tray(page).getByTestId("proposal-card");
const grants = (page: Page) => section(page).getByTestId("introspection-grant");
const proposals = (page: Page) => section(page).getByTestId("introspection-proposal");
const sw = (page: Page) =>
  section(page).getByRole("switch", {
    name: "The endpoint for the AI agent in this machine",
  });
const ENV_WARNING =
  "Every machine of this environment: its AI agent can read what they show and log: screens, terminals' text, logs. Private data and secrets may be among it.";

test.beforeEach(async ({ app }) => app.reset());

test.describe("the endpoint", () => {
  test("is off to begin with, with nothing granted; the switch turns it on and off", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await expect(s.getByRole("heading", { name: "Introspection" })).toBeVisible();
    await expect(sw(page)).toHaveAttribute("aria-checked", "false");
    await expect(s.getByTestId("introspection-origin")).toContainText("Not set by anyone");
    await expect(s.getByTestId("introspection-state")).toContainText("Off");
    await expect(s.getByTestId("introspection-none")).toContainText("Nothing");
    await sw(page).click();
    await expect(sw(page)).toHaveAttribute("aria-checked", "true");
    await expect(s.getByTestId("introspection-origin")).toContainText("Set by a person");
    await expect(s.getByTestId("introspection-state")).toContainText("Connected");
    await expect(s.getByTestId("introspection-connect")).toBeVisible();
    await s.getByTestId("introspection-connect").getByText("How the AI agent connects").click();
    await expect(s.getByTestId("introspection-connect")).toContainText(
      "claude mcp add wei -- /usr/local/lib/wei/wei-agent mcp",
    );
    await sw(page).click();
    await expect(sw(page)).toHaveAttribute("aria-checked", "false");
    expect((await calls(page)).filter((c) => c.method === "PUT").map((c) => c.body)).toEqual([
      { enabled: true },
      { enabled: false },
    ]);
  });

  test("follows what the Vagrantfile says until a person decides, and goes back to it", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await propose(page, [], { endpoint: true });
    await expect(sw(page)).toHaveAttribute("aria-checked", "true");
    await expect(section(page).getByTestId("introspection-origin")).toContainText("From the Vagrantfile");
    await sw(page).click();
    await expect(sw(page)).toHaveAttribute("aria-checked", "false");
    await section(page).getByRole("button", { name: "Use the Vagrantfile's" }).click();
    await expect(sw(page)).toHaveAttribute("aria-checked", "true");
    expect((await calls(page)).filter((c) => c.method === "PUT").map((c) => c.body)).toEqual([
      { enabled: false },
      { enabled: null },
    ]);
  });

  test("another window's change shows without a reload, and each state is said in words", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await control(page, "endpoint", { env: "shop", machine: "web", on: true });
    await expect(sw(page)).toHaveAttribute("aria-checked", "true");
    await control(page, "endpoint", {
      env: "shop",
      machine: "web",
      state: "unsupported",
      reason: "the guest agent is too old",
    });
    await expect(section(page).getByTestId("introspection-state")).toContainText("Not supported");
    await expect(section(page).getByTestId("introspection-state")).toContainText("the guest agent is too old");
    await control(page, "endpoint", {
      env: "shop",
      machine: "web",
      state: "error",
      reason: "<b>no socket</b>",
    });
    await expect(section(page).getByTestId("introspection-state")).toContainText("<b>no socket</b>");
    await expect(section(page).getByTestId("introspection-state").locator("b")).toHaveCount(0);
    await control(page, "endpoint", {
      env: "shop",
      machine: "web",
      state: "",
      reason: "",
    });
    await expect(section(page).getByTestId("introspection-state")).toContainText("Connected");
  });

  test("a feature that is off says so, and nothing can be changed", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await expect(s.getByTestId("introspection-off")).toContainText("introspection.enabled");
    await expect(sw(page)).toBeDisabled();
    await expect(s.getByRole("button", { name: "Grant" })).toHaveCount(0);
  });

  test("a page over plain http from another computer decides nothing, and says where", async ({ page, app, allow }) => {
    allow.console.push(/403/);
    await scenario(page, { insecure: true });
    await app.login("/environments/shop/machines/web/settings");
    // the mock refuses with 403 insecure_origin; the page shows the daemon's words
    await sw(page).click();
    await expect(section(page).getByRole("alert")).toContainText("not decided over plain http");
  });
});

test.describe("the grants", () => {
  test("a group at the machine itself, with its tools named, and revoke takes it away", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByLabel("Let the AI agent use").selectOption("observe");
    await s.getByRole("button", { name: "Grant" }).click();
    await expect(grants(page)).toHaveCount(1);
    await expect(grants(page)).toContainText("observe (group, 8 tools)");
    await expect(grants(page)).toContainText("this machine only");
    await expect(grants(page)).toContainText("By a person");
    await grants(page).getByRole("button", { name: "Revoke observe, this machine only" }).click();
    await expect(grants(page)).toHaveCount(0);
    const c = await calls(page);
    expect(c.find((x) => x.method === "POST")?.body).toEqual({
      tool: "observe",
      scope: "self",
    });
    expect(c.find((x) => x.method === "DELETE")?.path).toContain("tool=observe&scope=self");
  });

  test("a wide scope shows the warning before the grant and after it, in the design's words", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByLabel("Let the AI agent use").selectOption("observe");
    await expect(s.getByTestId("introspection-scope-warning")).toHaveCount(0);
    await s.getByRole("radio", { name: "Every machine of this environment" }).check();
    await expect(s.getByTestId("introspection-scope-warning")).toHaveText(
      new RegExp(ENV_WARNING.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")),
    );
    await s.getByRole("button", { name: "Grant" }).click();
    await expect(grants(page)).toHaveCount(1);
    await expect(grants(page)).toContainText(ENV_WARNING);
    expect(await grants(page).getAttribute("data-scope")).toBe("environment");
    // the warning stays while the grant is there, also after a reload
    await page.reload();
    await expect(grants(page)).toContainText(ENV_WARNING);
  });

  test("named machines are the other machines of the environment, and one is needed", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByLabel("Let the AI agent use").selectOption("usage_get");
    await s.getByRole("radio", { name: "Named machines of this environment" }).check();
    await expect(s.getByRole("checkbox", { name: "web" })).toHaveCount(0);
    await s.getByRole("button", { name: "Grant" }).click();
    await expect(s.getByRole("alert").filter({ hasText: "at least one machine" })).toBeVisible();
    await s.getByRole("checkbox", { name: "db" }).check();
    await s.getByRole("button", { name: "Grant" }).click();
    await expect(grants(page)).toContainText("machines db");
    expect((await calls(page)).find((x) => x.method === "POST")?.body).toEqual({
      tool: "usage_get",
      scope: "machines",
      machines: ["db"],
    });
  });

  test("a tool that acts has no scope to choose and says what it can do", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByLabel("Let the AI agent use").selectOption("terminal");
    await expect(s.getByRole("radio")).toHaveCount(0);
    await expect(s.getByTestId("introspection-acting")).toContainText("This machine only.");
    await expect(s.getByTestId("introspection-acting")).toContainText(
      "It can type into a terminal of this machine, as the machine's user.",
    );
    await s.getByRole("button", { name: "Grant" }).click();
    await expect(grants(page)).toContainText("It can type into a terminal of this machine, as the machine's user.");
    await s.getByLabel("Let the AI agent use").selectOption("screen-control");
    await expect(s.getByTestId("introspection-acting")).toContainText("desktop");
  });

  test("the choices are the daemon's table, and the names that can never be granted are not among them", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    const options = await s.getByLabel("Let the AI agent use").locator("option").allTextContents();
    expect(options.slice(0, 4).map((o) => o.split(" ")[0])).toEqual([
      "observe",
      "screen-view",
      "terminal",
      "screen-control",
    ]);
    expect(options).toContain("logs_search (observe)");
    expect(options.join(" ")).not.toMatch(/egress|ssh_agent|machine_destroy|token/);
    await s.getByTestId("introspection-never").getByText("What can never be granted").click();
    await expect(s.getByTestId("introspection-never")).toContainText("egress");
    await expect(s.getByTestId("introspection-never")).toContainText("it manages MCP tokens");
  });

  test("what the daemon's caps hold back is said, and the choice is off", async ({ page, app }) => {
    await scenario(page, { allow_tools: ["observe"], max_scope: "machines" });
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    const t = s
      .getByLabel("Let the AI agent use")
      .locator("option", { hasText: /^terminal \(/ })
      .first();
    await expect(t).toBeDisabled();
    await expect(t).toContainText("not allowed by the daemon");
    await s.getByLabel("Let the AI agent use").selectOption("observe");
    await expect(s.getByRole("radio", { name: "Every machine of this environment" })).toHaveCount(0);
    await expect(s.getByRole("radio", { name: "Named machines of this environment" })).toBeVisible();
    // a grant made elsewhere that the caps hold back says so
    await control(page, "grant", {
      env: "shop",
      machine: "web",
      grant: { tool: "screen-view", scope: "self" },
    });
    await expect(grants(page).filter({ hasText: "screen-view" })).toContainText("Held back");
  });

  test("a grant made in another window shows without a reload", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await expect(grants(page)).toHaveCount(0);
    await control(page, "grant", {
      env: "shop",
      machine: "web",
      grant: { tool: "logs_search", scope: "self" },
    });
    await expect(grants(page)).toHaveCount(1);
  });
});

test.describe("what the Vagrantfile asks for", () => {
  const ASK = [
    { tool: "observe", scope: "self" },
    { tool: "screen_screenshot", scope: "environment" },
  ];

  test("each proposal can be adopted or declined, a declined one can be adopted later, and all of them at once", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web/settings");
    await propose(page, ASK);
    const s = section(page);
    await expect(proposals(page)).toHaveCount(2);
    await expect(s.getByTestId("introspection-proposals")).toContainText("It has not been granted");
    await expect(proposals(page).nth(1)).toContainText(ENV_WARNING);
    await proposals(page)
      .nth(0)
      .getByRole("button", { name: /^Decline observe/ })
      .click();
    await expect(proposals(page).nth(0)).toContainText("Declined");
    await expect(s.getByRole("button", { name: "Adopt all" })).toHaveCount(0);
    await proposals(page)
      .nth(0)
      .getByRole("button", { name: /^Adopt observe/ })
      .click();
    await expect(grants(page)).toHaveCount(1);
    await expect(proposals(page).nth(0)).toContainText("Granted");
    await proposals(page)
      .nth(1)
      .getByRole("button", { name: /^Adopt screen_screenshot/ })
      .click();
    await expect(grants(page)).toHaveCount(2);
    const bodies = (await calls(page)).filter((c) => c.method === "POST").map((c) => c.body);
    expect(bodies.map((b) => b.decision)).toEqual(["decline", "adopt", "adopt"]);
    expect(bodies.every((b) => typeof b.id === "string")).toBe(true);
  });

  test("with two waiting there are Adopt all and Decline all, which name no id", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await propose(page, ASK);
    await section(page).getByRole("button", { name: "Decline all" }).click();
    await expect(proposals(page).filter({ hasText: "Declined" })).toHaveCount(2);
    await propose(page, [...ASK, { tool: "usage_get", scope: "self" }, { tool: "logs_search", scope: "self" }]);
    await section(page).getByRole("button", { name: "Adopt all" }).click();
    // what was declined stays declined; the two that waited are granted
    await expect(grants(page)).toHaveCount(2);
    await expect(proposals(page).filter({ hasText: "Declined" })).toHaveCount(2);
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([
      { decision: "decline" },
      { decision: "adopt" },
    ]);
  });

  test("a proposal that can't be granted says why and has no Adopt", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await propose(page, [
      { tool: "terminal", scope: "environment" },
      { tool: "egress_rules_set", scope: "self" },
    ]);
    await expect(proposals(page)).toHaveCount(2);
    await expect(proposals(page).nth(0)).toContainText("Can't be granted");
    await expect(proposals(page).nth(0)).toContainText("acts in a machine");
    await expect(proposals(page).nth(1)).toContainText("can never be granted");
    await expect(proposals(page).getByRole("button", { name: /^Adopt/ })).toHaveCount(0);
  });

  test("a daemon that ignores requests says so, and one that holds them back says why", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    await scenario(page, { spec_policy: "ignore" });
    await propose(page, ASK);
    await expect(proposals(page).first()).toContainText("Ignored");
    await expect(proposals(page).getByRole("button", { name: /^Adopt/ })).toHaveCount(0);
    await scenario(page, { spec_policy: "propose", max_scope: "self" });
    await expect(proposals(page).nth(1)).toContainText("Held back by the daemon");
    await expect(proposals(page).nth(1)).toContainText("max_scope");
  });
});

test.describe("the tray", () => {
  const ASK = [
    { tool: "observe", scope: "self" },
    { tool: "screen_screenshot", scope: "environment" },
  ];

  test("a proposal that appears opens a card without taking the focus, with the warning, and Adopt grants", async ({
    page,
    app,
  }) => {
    await app.login("/");
    await expect(tray(page)).toHaveCount(0);
    const before = await page.evaluate(() => document.activeElement?.tagName);
    await propose(page, ASK);
    await expect(tray(page)).toBeVisible();
    await expect(cards(page)).toHaveCount(1);
    const card = cards(page).first();
    await expect(card).toContainText("web");
    await expect(card).toContainText("Vagrantfile");
    await expect(card.getByTestId("proposal-warning")).toContainText(ENV_WARNING);
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe(before);
    await expect(page.getByTestId("requests-announcer")).toContainText(
      "Introspection request: the Vagrantfile of web asks for 2 tools. 1 waiting.",
    );
    // proposals can wait as long as you like: the shield counts them, the title does not
    await expect(page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first()).toBeVisible();
    await expect(page).toHaveTitle(/^Overview - wei$/);
    await card
      .getByRole("link", { name: /machine's settings/ })
      .first()
      .click();
    await expect(page).toHaveURL(/\/environments\/shop\/machines\/web\/settings#introspection$/);
    await expect(proposals(page)).toHaveCount(2);
  });

  test("Adopt and Decline on the card decide all of what it asks, and the card goes", async ({ page, app }) => {
    await app.login("/");
    await propose(page, ASK);
    await cards(page)
      .getByRole("button", { name: /^Adopt/ })
      .click();
    await expect(cards(page)).toHaveCount(0);
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([{ decision: "adopt" }]);
    await propose(page, [{ tool: "usage_get", scope: "self" }], {}, "db");
    await expect(cards(page)).toHaveCount(1);
    await cards(page)
      .getByRole("button", { name: /^Decline/ })
      .click();
    await expect(cards(page)).toHaveCount(0);
  });

  test("a proposal that was there when the page opened is not announced, and Esc collapses an opened tray", async ({
    page,
    app,
  }) => {
    await propose(page, ASK);
    await app.login("/");
    await expect(page.getByTestId("requests-announcer")).toHaveText("");
    await expect(tray(page)).toHaveCount(0);
    const shield = page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first();
    await shield.click();
    await expect(cards(page)).toHaveCount(1);
    await cards(page)
      .getByRole("button", { name: /^Decline/ })
      .focus();
    await page.keyboard.press("Escape");
    await expect(tray(page)).toHaveCount(0);
    await expect(shield).toBeFocused();
  });

  test("a card is gone when another window decided, and a feature that is off shows none", async ({ page, app }) => {
    await app.login("/");
    await propose(page, ASK);
    await expect(cards(page)).toHaveCount(1);
    await page.request.post("/wei/1.0/environments/shop/machines/web/introspection/proposals", {
      data: { decision: "decline" },
    });
    await scenario(page, { enabled: false });
    await expect(tray(page)).toHaveCount(0);
  });

  test("it stacks with the SSH agent's cards and the title counts the signatures only", async ({ page, app }) => {
    await app.login("/");
    await propose(page, ASK);
    await page.request.post("/__mock/ssh-agent/raise", {
      data: { machine: "db" },
    });
    await expect(tray(page).getByTestId("ssh-card")).toHaveCount(1);
    await expect(cards(page)).toHaveCount(1);
    await expect(page.getByRole("button", { name: "Requests from machines: 2 waiting" }).first()).toBeVisible();
    await expect(page).toHaveTitle(/^\(1\) Overview - wei$/);
  });

  test("axe and layout, in both themes and at three widths", async ({ page, app }) => {
    await app.login("/");
    await propose(page, ASK);
    await propose(page, [{ tool: "observe", scope: "machines", machines: ["web"] }], {}, "worker");
    await expect(cards(page)).toHaveCount(2);
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `introspection tray, ${theme}`);
    }
    for (const size of [
      { width: 360, height: 740 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
    }
  });
});

test.describe("the log", () => {
  test("is read only while it is open, lists refused calls too, and shows what a machine says as text", async ({
    page,
    app,
  }) => {
    await control(page, "call", {
      env: "shop",
      machine: "web",
      tool: "logs_search",
      scope: "self",
      result: "ok",
      ms: 8,
    });
    await control(page, "call", {
      env: "shop",
      machine: "web",
      tool: "<img src=x onerror=alert(1)>",
      result: "refused",
      detail: "not granted: " + "x".repeat(300),
    });
    await app.login("/environments/shop/machines/web/settings");
    await sw(page).click();
    const log = section(page).getByTestId("introspection-log");
    await expect(section(page).getByTestId("introspection-counters")).toContainText("Calls so far: 2, refused: 1");
    await log.getByText("Calls the AI agent made").click();
    await expect(log.getByRole("row")).toHaveCount(3);
    await expect(log).toContainText("logs_search");
    await expect(log).toContainText("<img src=x onerror=alert(1)>");
    await expect(log.locator("img")).toHaveCount(0);
    await expect(log).toContainText("refused");
    expect(await clippedContent(page)).toEqual([]);
  });
});

test.describe("axe and layout", () => {
  test("the section with grants, proposals and an error is clean in both themes and fits at three widths", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web/settings");
    await propose(page, [
      { tool: "observe", scope: "environment" },
      { tool: "terminal", scope: "environment" },
    ]);
    await control(page, "grant", {
      env: "shop",
      machine: "web",
      grant: { tool: "terminal", scope: "self" },
    });
    await control(page, "grant", {
      env: "shop",
      machine: "web",
      grant: {
        tool: "usage_get",
        scope: "machines",
        machines: ["db", "worker"],
      },
    });
    await expect(grants(page)).toHaveCount(2);
    await section(page).scrollIntoViewIfNeeded();
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `introspection section, ${theme}`);
    }
    for (const size of [
      { width: 360, height: 740 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
    }
  });
});

test.describe("the Overview's summary", () => {
  const row = (page: Page) => page.getByTestId("ov-introspection");

  test("says whether the endpoint is on and what is the matter with it, as the stream tells, and leads to the section", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web");
    await expect(row(page)).toContainText("Off");
    // only a read-out
    await expect(page.getByRole("switch")).toHaveCount(0);
    await control(page, "endpoint", {
      env: "shop",
      machine: "web",
      on: true,
      state: "connected",
    });
    await expect(row(page)).toContainText("On");
    await expect(row(page).locator(".badge:not(.ok)")).toHaveCount(0);
    await control(page, "endpoint", {
      env: "shop",
      machine: "web",
      on: true,
      state: "unsupported",
    });
    await expect(row(page)).toContainText("Not supported");
    await propose(page, [{ tool: "observe", scope: "self" }]);
    await expect(row(page)).toContainText("1 waiting");
    // another machine has none of it
    await propose(page, [{ tool: "observe", scope: "self" }], {}, "db");
    await expect(row(page)).toContainText("1 waiting");
    await row(page).getByRole("link", { name: "Introspection settings" }).click();
    await expect(page).toHaveURL(/\/machines\/web\/settings#introspection$/);
    await expect(section(page)).toBeInViewport();
    await expect(proposals(page)).toHaveCount(1);
  });

  test("says when the daemon has the feature off", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    await app.login("/environments/shop/machines/web");
    await expect(row(page)).toContainText("Off");
    await expect(row(page)).toContainText("turned off in the daemon");
  });
});

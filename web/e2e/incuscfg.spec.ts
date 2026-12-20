import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// The tray's card for the Incus options that a Vagrantfile sets and that are not on the daemon's list of safe ones, and the machine's
// Overview, against the mock (web/mock/incuscfg.mjs). Nothing is held to begin with: a test makes what it needs.
const hold = (page: Page, data: Record<string, unknown>) =>
  page.request.post("/__mock/incus-config/hold", {
    data: { env: "shop", machine: "web", ...data },
  });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/incus-config/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const tray = (page: Page) => page.getByRole("region", { name: "Requests from machines" });
const card = (page: Page) => tray(page).getByTestId("incus-config-card");
const HELD = [
  {
    key: "raw.lxc",
    value: "lxc.cap.drop=",
    class: "raw",
    reason: "hands Incus's own configuration to the instance",
  },
  {
    key: "security.nesting",
    value: "true",
    class: "privilege",
    reason: "lets the guest run containers of its own",
  },
];

test.beforeEach(async ({ app }) => app.reset());

test.describe("Incus options that are not on the list", () => {
  test("nothing is asked to begin with", async ({ page, app }) => {
    await app.login("/environments/shop");
    await expect(page.getByTestId("incus-config-card")).toHaveCount(0);
  });

  test("a Vagrantfile that sets them is a card in the tray, said once, naming each key and why", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    await hold(page, { held: HELD });
    const shield = page.getByRole("button", {
      name: /Requests from machines: 1 waiting/,
    });
    await expect(shield).toBeVisible();
    await expect(page.getByTestId("requests-announcer")).toContainText(
      "sets 2 Incus options that are not on the list of safe ones",
    );
    const c = card(page);
    await expect(c).toBeVisible();
    await expect(c).toContainText("The machine is made without them until you allow each");
    const keys = c.getByTestId("incus-config-key");
    await expect(keys).toHaveCount(2);
    await expect(keys.nth(0)).toContainText("raw.lxc = lxc.cap.drop=");
    await expect(keys.nth(0)).toContainText("Raw configuration");
    await expect(keys.nth(0)).toContainText("hands Incus's own configuration to the instance");
    await expect(keys.nth(1)).toContainText("security.nesting = true");
    await scan(page, "requests tray, Incus options held back");
  });

  test("allowing one key sends that key with the value that was shown, and the other stays", async ({ page, app }) => {
    await app.login("/environments/shop");
    await hold(page, { held: HELD });
    const c = card(page);
    await c.getByTestId("incus-config-key").nth(1).getByRole("button", { name: /Allow/ }).click();
    await expect(c.getByTestId("incus-config-key")).toHaveCount(1);
    await expect(c.getByTestId("incus-config-key")).toContainText("raw.lxc");
    expect((await calls(page)).map((x) => x.body)).toEqual([
      { decision: "allow", keys: [{ key: "security.nesting", value: "true" }] },
    ]);
    // The last one answered: the card goes, and the tray has nothing waiting.
    await c
      .getByTestId("incus-config-key")
      .getByRole("button", { name: /Decline/ })
      .click();
    await expect(page.getByTestId("incus-config-card")).toHaveCount(0);
    expect((await calls(page)).map((x) => x.body.decision)).toEqual(["allow", "decline"]);
  });

  test("declining all of them answers the card in one request", async ({ page, app }) => {
    await app.login("/environments/shop");
    await hold(page, { held: HELD });
    await card(page).getByRole("button", { name: "Decline all" }).click();
    await expect(page.getByTestId("incus-config-card")).toHaveCount(0);
    expect((await calls(page)).map((x) => x.body)).toEqual([
      {
        decision: "decline",
        keys: HELD.map((h) => ({ key: h.key, value: h.value })),
      },
    ]);
  });

  test("a Vagrantfile that changed since it was shown says so and changes nothing", async ({ page, app, allow }) => {
    allow.console.push(/409 \(Conflict\)/); // the refusal is the point
    await app.login("/environments/shop");
    await hold(page, { held: [HELD[0]] });
    const c = card(page);
    await expect(c).toBeVisible();
    // Behind the page's back the Vagrantfile now says another value; the page still shows the old one.
    await page.route("**/incus-config/:decide", (r) =>
      r.fulfill({
        status: 409,
        contentType: "application/json",
        body: JSON.stringify({
          type: "error",
          error: "changed since it was shown",
          error_code: 409,
          metadata: { code: "incus_config_changed" },
        }),
      }),
    );
    await c.getByRole("button", { name: /Allow/ }).click();
    await expect(c.getByRole("alert")).toContainText("The Vagrantfile changed since this was shown");
    await expect(c).toBeVisible();
  });
});

test.describe("the machine's Overview", () => {
  test("shows how each key stands, and takes an allowed one back", async ({ page, app }) => {
    await hold(page, {
      held: [{ ...HELD[0] }, { ...HELD[1], state: "declined" }],
      allowed: [{ key: "linux.sysctl.net.ipv4.ip_forward", value: "1" }],
      applied: [{ key: "limits.processes", value: "4096" }],
    });
    await app.login("/environments/shop/machines/web");
    const spec = page.locator("#cfg-incus").locator("..");
    const states = spec.getByTestId("incus-key-state");
    await expect(states).toHaveCount(3);
    await expect(states.filter({ hasText: "Waiting for you: not applied" })).toHaveCount(1);
    await expect(states.filter({ hasText: "You declined: not applied" })).toHaveCount(1);
    await expect(states.filter({ hasText: "Allowed by you" })).toHaveCount(1);
    await expect(spec).toContainText("limits.processes");
    await scan(page, "machine overview, Incus options");
    await spec.getByRole("button", { name: /Take back/ }).click();
    // Taken back, the key is in the Vagrantfile and not allowed: it waits for an answer again.
    await expect(states.filter({ hasText: "Allowed by you" })).toHaveCount(0);
    await expect(states.filter({ hasText: "Waiting for you: not applied" })).toHaveCount(2);
    expect((await calls(page)).map((x) => x.body)).toEqual([
      {
        decision: "revoke",
        keys: [{ key: "linux.sysctl.net.ipv4.ip_forward", value: "1" }],
      },
    ]);
  });
});

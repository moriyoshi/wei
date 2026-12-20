import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";
import { DEBIAN_BOX } from "./pages";

// The tray's cards for the SSH agent's questions, the machine's SSH agent section (in its Settings tab) and the launch form's checkbox, against the mock
// (web/mock/sshagent.mjs). Nothing waits to begin with: a test raises what it needs.
const raise = async (page: Page, data: Record<string, unknown> = {}) =>
  ((await (await page.request.post("/__mock/ssh-agent/raise", { data })).json()) as { id: string }).id;
const control = (page: Page, name: string, data: Record<string, unknown> = {}) =>
  page.request.post(`/__mock/ssh-agent/${name}`, { data });
const scenario = (page: Page, data: Record<string, unknown>) => control(page, "scenario", data);
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/ssh-agent/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const tray = (page: Page) => page.getByRole("region", { name: "Requests from machines" });
const cards = (page: Page) => tray(page).getByTestId("ssh-card");
const section = (page: Page) => page.locator("#ssh-agent");
const KEY = `SHA256:${"a".repeat(43)}`;
const KEY2 = `SHA256:${"b".repeat(43)}`;

test.beforeEach(async ({ app }) => app.reset());

test.describe("the tray", () => {
  test("a signature opens the tray without taking the focus, and says so once", async ({ page, app }) => {
    await app.login("/");
    await expect(tray(page)).toHaveCount(0);
    // nothing waits, so there is no shield
    await expect(page.getByRole("button", { name: /^Requests from machines/ })).toHaveCount(0);
    const before = await page.evaluate(() => document.activeElement?.tagName);
    await raise(page, { machine: "web", attempts: 2, first_ago: 7 });
    await expect(tray(page)).toBeVisible();
    await expect(cards(page)).toHaveCount(1);
    const card = cards(page).first();
    await expect(card).toContainText("web");
    await expect(card).toContainText("(shop)");
    await expect(card).toContainText("wants to log in to github.com as git");
    await expect(card).toContainText("work laptop");
    await expect(card).toContainText("2 attempts, first 7 s ago");
    await expect(card).toContainText(/waits \d:\d\d more/);
    await expect(card).toContainText("Program, as the machine reports it");
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe(before);
    await expect(page.getByTestId("requests-announcer")).toHaveText(
      "SSH signature request: web wants to log in to github.com as git. 1 waiting.",
    );
    const shield = page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first();
    await expect(shield).toBeVisible();
    await expect(shield).toHaveAttribute("aria-expanded", "true");
    await expect(page).toHaveTitle(/^\(1\) Overview - wei$/);
    // a second one is a second card, and the title counts it
    await raise(page, { machine: "db", kind: "sshsig", namespace: "git" });
    await expect(cards(page)).toHaveCount(2);
    await expect(cards(page).nth(1)).toContainText("sign a message for Git");
    await expect(page).toHaveTitle(/^\(2\) Overview - wei$/);
    await page.getByRole("link", { name: "Boxes", exact: true }).first().click();
    await expect(page).toHaveTitle(/^\(2\) Boxes - wei$/);
  });

  test("once, for a while, and deny each send their own answer; the card goes", async ({ page, app }) => {
    await app.login("/");
    await raise(page, { host_names: ["github.com"] });
    const once = cards(page).getByRole("button", { name: "Allow once" });
    await once.hover();
    await expect(page.getByRole("tooltip")).toContainText("60 seconds");
    await once.click();
    await expect(cards(page)).toHaveCount(0);
    await expect(page).toHaveTitle(/^Overview - wei$/);
    await raise(page, { host_names: ["gitlab.com"] });
    await cards(page).getByRole("button", { name: "Allow for 15 minutes" }).click();
    await expect(cards(page)).toHaveCount(0);
    await raise(page, { host_names: ["example.org"] });
    await cards(page).getByRole("button", { name: "Other lengths of time to allow it for" }).click();
    await expect(page.getByRole("menuitem")).toHaveText([
      /^Allow for 5 minutes/,
      /^Allow for 15 minutes/,
      /^Allow for 30 minutes/,
      /^Allow for 1 hour/,
    ]);
    await page.getByRole("menuitem", { name: /^Allow for 30 minutes/ }).click();
    await expect(cards(page)).toHaveCount(0);
    await raise(page, { host_names: ["bad.example"] });
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(cards(page)).toHaveCount(0);
    expect((await calls(page)).filter((c) => c.method === "POST").map((c) => c.body)).toEqual([
      { decision: "allow", scope: "once" },
      { decision: "allow", scope: "minutes", minutes: 15 },
      { decision: "allow", scope: "minutes", minutes: 30 },
      { decision: "deny", scope: "once" },
    ]);
  });

  test("data that is not a login can be allowed once only; the daemon's longest sets the menu", async ({
    page,
    app,
  }) => {
    await scenario(page, { max_grant_minutes: 10 });
    await app.login("/");
    await raise(page, { kind: "other" });
    const card = cards(page).first();
    await expect(card).toContainText("not a login or a signed message");
    await expect(card.getByRole("button", { name: /^Allow for/ })).toHaveCount(0);
    await expect(card).toContainText("only be allowed once");
    await card.getByRole("button", { name: "Deny", exact: true }).click();
    await raise(page, {});
    await cards(page).getByRole("button", { name: "Other lengths of time to allow it for" }).click();
    await expect(page.getByRole("menuitem")).toHaveText([/^Allow for 5 minutes/, /^Allow for 10 minutes/]);
  });

  test("a request decided in another window says so and keeps no buttons", async ({ page, app, allow }) => {
    allow.console.push(/409/);
    await app.login("/");
    const id = await raise(page, {});
    await expect(cards(page)).toHaveCount(1);
    // another window answers: the card goes with the stream's list
    await control(page, "decide", { id, decision: "allow", scope: "once" });
    await expect(cards(page)).toHaveCount(0);
    // the race: this window answers a moment after the other
    const id2 = await raise(page, { host_names: ["gitlab.com"] });
    await expect(cards(page)).toHaveCount(1);
    await page.route(/\/ssh-agent\/pending\//, async (route) => {
      await control(page, "decide", { id: id2, decision: "deny" });
      await route.continue();
    });
    await cards(page).getByRole("button", { name: "Allow once" }).click();
    const note = tray(page).getByTestId("requests-note");
    await expect(note).toContainText("Already denied once in another window");
    await expect(cards(page).getByRole("button", { name: "Allow once" })).toHaveCount(0);
    await expect(page.getByTestId("requests-announcer")).toContainText(/Already (denied|decided)/);
  });

  test("a request that expires goes; the focus and Esc work as the network tray's do", async ({ page, app }) => {
    await app.login("/");
    const id = await raise(page, {});
    await expect(cards(page)).toHaveCount(1);
    await cards(page).getByRole("button", { name: "Deny", exact: true }).focus();
    await page.keyboard.press("Escape");
    await expect(tray(page)).toHaveCount(0);
    const shield = page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first();
    await expect(shield).toBeFocused();
    await expect(shield).toHaveAttribute("aria-expanded", "false");
    await shield.click();
    await expect(cards(page)).toHaveCount(1);
    await cards(page).getByRole("button", { name: "Other lengths of time to allow it for" }).click();
    await expect(page.getByRole("menu")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await expect(tray(page)).toBeVisible();
    await control(page, "expire", { id });
    await expect(cards(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: /^Requests from machines/ })).toHaveCount(0);
  });

  test("what a machine says is shown as text, cut short, and never as markup", async ({ page, app }) => {
    await app.login("/");
    await raise(page, {
      machine: "web",
      user: "<img src=x onerror=alert(1)>" + "u".repeat(200),
      host_names: ["<b>evil</b>.example"],
      program: {
        name: "<script>alert(1)</script>" + "p".repeat(300),
        pid: 4,
        user: "root\u202Eevil",
      },
      key: { comment: "<i>comment</i>" + "c".repeat(200) },
    });
    const card = cards(page).first();
    await expect(card).toContainText("<b>evil</b>.example");
    await expect(card).toContainText("<script>alert(1)</script>");
    await expect(card.locator("img, script, b, i")).toHaveCount(0);
    await expect(card).not.toContainText("\u202E");
    expect(await clippedContent(page)).toEqual([]);
  });

  test("the answer goes to every window", async ({ page, app, browser }) => {
    await app.login("/");
    const other = await (await browser.newContext()).newPage();
    await other.goto("/#login=dev");
    await raise(page, {});
    await expect(cards(page)).toHaveCount(1);
    await expect(cards(other)).toHaveCount(1);
    await cards(page).getByRole("button", { name: "Deny", exact: true }).click();
    await expect(cards(other)).toHaveCount(0);
    await other.context().close();
  });

  test("a feature that is off has no card and no shield", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    await app.login("/");
    await raise(page, {});
    await expect(tray(page)).toHaveCount(0);
    await expect(page).toHaveTitle(/^Overview - wei$/);
  });

  test("a page over plain http from another computer can't answer, and says where", async ({ page, app, allow }) => {
    allow.console.push(/403/);
    await scenario(page, { insecure: true });
    await app.login("/");
    await raise(page, {});
    const card = cards(page).first();
    await card.getByRole("button", { name: "Deny", exact: true }).click();
    await expect(card.getByRole("alert")).toContainText("not decided over plain http");
  });

  test("axe finds nothing, in both themes, and the tray fits narrow windows", async ({ page, app }) => {
    await app.login("/");
    for (let i = 0; i < 3; i++)
      await raise(page, {
        machine: i === 0 ? "web" : i === 1 ? "db" : "worker",
        host_names: [`${"x".repeat(60)}${i}.${"y".repeat(60)}.example.com`],
        program: { name: "p".repeat(200), pid: 1, user: "u".repeat(100) },
      });
    await expect(cards(page)).toHaveCount(3);
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `ssh tray, ${theme}`);
    }
    for (const size of [
      { width: 360, height: 740 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
      const box = await tray(page).boundingBox();
      expect(box!.x + box!.width).toBeLessThanOrEqual(size.width);
    }
  });

  test("it stacks above the network tray without covering it", async ({ page, app }) => {
    await app.login("/");
    await page.request.post("/__mock/egress/raise", {
      data: { destination: "archive.ubuntu.com" },
    });
    await raise(page, {});
    const egress = page.getByRole("region", {
      name: "Network access requests",
    });
    await expect(egress).toBeVisible();
    await expect(tray(page)).toBeVisible();
    const a = (await egress.boundingBox())!;
    const b = (await tray(page).boundingBox())!;
    expect(b.y + b.height).toBeLessThanOrEqual(a.y + 1);
    // the page title counts both
    await expect(page).toHaveTitle(/^\(2\) Overview - wei$/);
  });
});

test.describe("the machine's Settings tab", () => {
  test("a machine with a policy from its Vagrantfile shows it, and switching it off sends the form's values", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/db/settings");
    const s = section(page);
    await expect(s.getByRole("heading", { name: "SSH agent" })).toBeVisible();
    const sw = s.getByRole("switch", {
      name: "Forward my SSH agent into this machine",
    });
    await expect(sw).toHaveAttribute("aria-checked", "true");
    await expect(s.getByTestId("ssh-agent-origin")).toContainText("Vagrantfile");
    await expect(s.getByRole("radio", { name: /Ask me for each signature/ })).toBeChecked();
    await expect(s.getByRole("radio", { name: /Every key my agent has/ })).toBeChecked();
    await expect(s.getByTestId("ssh-agent-hosts")).toContainText("github.com");
    await sw.click();
    await expect(sw).toHaveAttribute("aria-checked", "false");
    await expect(s.getByTestId("ssh-agent-origin")).toContainText("Set by a person");
    const puts = (await calls(page)).filter((c) => c.method === "PUT");
    expect(puts.at(-1)?.body).toMatchObject({
      enabled: false,
      confirm: "each",
      hosts: ["github.com"],
    });
    // back to the Vagrantfile's
    await s.getByRole("button", { name: "Use the Vagrantfile's" }).click();
    await expect(sw).toHaveAttribute("aria-checked", "true");
    await expect(s.getByTestId("ssh-agent-origin")).toContainText("Vagrantfile");
    expect((await calls(page)).at(-1)).toMatchObject({ method: "DELETE" });
  });

  test("a machine with nothing starts off; the form saves keys and hosts and shows what they resolved to", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    const sw = s.getByRole("switch", {
      name: "Forward my SSH agent into this machine",
    });
    await expect(sw).toHaveAttribute("aria-checked", "false");
    await s.getByRole("radio", { name: /Only these keys/ }).check();
    await s.getByLabel("Fingerprints of the keys, one on each line").fill(`${KEY}\n${KEY2}`);
    await s.getByRole("radio", { name: /Only logins to these hosts/ }).check();
    await s.getByLabel(/Hosts, one on each line/).fill("github.com\ngitlab.com");
    await s.getByRole("button", { name: "Save policy" }).click();
    await expect(s.getByRole("button", { name: "Save policy" })).toBeDisabled();
    const put = (await calls(page)).filter((c) => c.method === "PUT").at(-1)!;
    expect(put.body).toEqual({
      enabled: false,
      keys: [KEY, KEY2],
      hosts: ["github.com", "gitlab.com"],
      confirm: "each",
      source: "any",
    });
    await expect(s.getByTestId("ssh-agent-hosts")).toContainText("gitlab.com");
    await sw.click();
    await expect(sw).toHaveAttribute("aria-checked", "true");
    await expect(s.getByTestId("ssh-agent-status")).toBeVisible();
  });

  test("the daemon's complaints stand at the entry they are about", async ({ page, app, allow }) => {
    allow.console.push(/400/);
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByRole("radio", { name: /Only logins to these hosts/ }).check();
    await s.getByLabel(/Hosts, one on each line/).fill("github.com\nunknown.example");
    await s.getByRole("button", { name: "Save policy" }).click();
    await expect(s.getByRole("alert").filter({ hasText: "unknown.example" })).toBeVisible();
    // a fingerprint that is not one is refused before the request
    await s.getByRole("radio", { name: /Only these keys/ }).check();
    await s.getByLabel("Fingerprints of the keys, one on each line").fill("SHA256:short");
    await s.getByRole("button", { name: "Save policy" }).click();
    await expect(s.getByRole("alert").filter({ hasText: "SHA256" }).first()).toBeVisible();
  });

  test("never asking, with every key and host, asks once more before it is in force", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    const sw = s.getByRole("switch", {
      name: "Forward my SSH agent into this machine",
    });
    await s.getByRole("radio", { name: /Never ask/ }).check();
    await expect(s.getByText(/lets any program in the machine/)).toBeVisible();
    // saved while it is off, it is only a policy
    await s.getByRole("button", { name: "Save policy" }).click();
    await expect(s.getByRole("button", { name: "Save policy" })).toBeDisabled();
    expect((await calls(page)).filter((c) => c.method === "PUT")).toHaveLength(1);
    await sw.click();
    const dialog = page.getByRole("dialog", {
      name: "Sign without asking, for every key?",
    });
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(sw).toHaveAttribute("aria-checked", "false");
    expect((await calls(page)).filter((c) => c.method === "PUT")).toHaveLength(1);
    await sw.click();
    await page.getByRole("button", { name: "Sign without asking" }).click();
    await expect(sw).toHaveAttribute("aria-checked", "true");
    expect((await calls(page)).filter((c) => c.method === "PUT").at(-1)?.body).toMatchObject({
      enabled: true,
      confirm: "never",
    });
  });

  test("grants of the last minutes are listed from the log, with no way to revoke, and say what ends them", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/db/settings");
    await raise(page, { machine: "db", host_names: ["github.com"] });
    await cards(page).getByRole("button", { name: "Allow for 15 minutes" }).click();
    const s = section(page);
    await expect(s.getByTestId("ssh-agent-grant")).toHaveCount(1);
    await expect(s.getByTestId("ssh-agent-grant")).toContainText("github.com");
    await expect(s.getByTestId("ssh-agent-grants").getByRole("button")).toHaveCount(0);
    await expect(s.getByTestId("ssh-agent-grants")).toContainText("ends");
    await s
      .getByTestId("ssh-agent-activity")
      .getByText(/Recent activity/)
      .click();
    await expect(s.getByTestId("ssh-agent-activity")).toContainText("Grant");
    // a change of the policy ends them
    await s.getByRole("switch", { name: "Forward my SSH agent into this machine" }).click();
    await expect(s.getByTestId("ssh-agent-grant")).toHaveCount(0);
  });

  test("a policy that changed elsewhere follows, and the unsaved form is kept", async ({ page, app }) => {
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await s.getByRole("radio", { name: /Never ask/ }).check();
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      policy: { enabled: true, confirm: "each", source: "any" },
      force: true,
    });
    await expect(s.getByRole("switch", { name: "Forward my SSH agent into this machine" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    await expect(s.getByRole("radio", { name: /Never ask/ })).toBeChecked();
  });

  test("a feature that is off says so and offers no form", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    await app.login("/environments/shop/machines/web/settings");
    const s = section(page);
    await expect(s.getByTestId("ssh-agent-off")).toContainText("ssh_agent.enabled");
    await expect(s.getByRole("switch")).toBeDisabled();
    await expect(s.getByRole("button", { name: "Save policy" })).toHaveCount(0);
  });

  test("a daemon with no agent of its own is named where forwarding is on, with what to do", async ({ page, app }) => {
    await scenario(page, { global: { configured: false, state: "absent" } });
    await app.login("/environments/shop/machines/db/settings");
    const why = section(page).getByTestId("ssh-agent-reach");
    await expect(why).toContainText("Web terminals and provisioners get no agent: the daemon has none.");
    await expect(why).toContainText("ssh_agent.socket or ssh_agent.command");
    await expect(why).toContainText("wei ssh");
    await scan(page, "ssh section, no agent");
    // where forwarding is off, there is nothing to explain
    await page.goto("/environments/shop/machines/web/settings");
    await expect(section(page)).toBeVisible();
    await expect(section(page).getByTestId("ssh-agent-reach")).toHaveCount(0);
  });

  test("says why nothing signs when the machine takes only a command line's agent, only the daemon's, or the agent is down", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/db/settings");
    await expect(section(page).getByTestId("ssh-agent-reach")).toHaveCount(0);
    await control(page, "policy", {
      env: "shop",
      machine: "db",
      source: "spec",
      force: true,
      policy: { enabled: true, source: "cli" },
    });
    const why = section(page).getByTestId("ssh-agent-reach");
    await expect(why).toContainText("takes only the agent of a command line");
    await control(page, "policy", {
      env: "shop",
      machine: "db",
      source: "spec",
      force: true,
      policy: { enabled: true, source: "daemon" },
    });
    await scenario(page, { global: { configured: false, state: "absent" } });
    await expect(why).toContainText("takes only the daemon's agent, and the daemon has none");
    await scenario(page, {
      global: {
        configured: true,
        kind: "command",
        state: "down",
        message: "relay: the service is not running",
      },
    });
    await expect(why).toContainText("The daemon's agent does not answer: relay: the service is not running");
    // what the daemon found when a session began wins
    await scenario(page, {
      global: { configured: true, kind: "socket", state: "ok" },
    });
    await control(page, "last", {
      env: "shop",
      machine: "db",
      last: {
        socket: false,
        why: "machine_failed",
        message: "the machine's agent is too old",
      },
    });
    await expect(why).toContainText("could not get an agent socket: the machine's agent is too old");
  });

  test("axe and layout, in both themes and at three widths", async ({ page, app }) => {
    await app.login("/environments/shop/machines/db/settings");
    const s = section(page);
    await s.scrollIntoViewIfNeeded();
    await s.getByRole("radio", { name: /Never ask/ }).check();
    await s.getByRole("radio", { name: /Only these keys/ }).check();
    await s.getByLabel("Fingerprints of the keys, one on each line").fill(`${KEY}\nnot a key`);
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `ssh section, ${theme}`);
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

test.describe("the launch form", () => {
  const open = async (page: Page, app: { login: (p?: string) => Promise<void> }) => {
    await app.login(`/boxes/${DEBIAN_BOX}`);
    await page.getByRole("button", { name: "Launch a machine" }).first().click();
    const d = page.getByRole("dialog", { name: /Launch a machine from/ });
    await d.getByText("SSH agent", { exact: true }).click();
    return d;
  };

  test("Forward my SSH agent is off, is sent when ticked, and gives the machine a policy", async ({ page, app }) => {
    const d = await open(page, app);
    const box = d.getByRole("checkbox", { name: /Forward my SSH agent/ });
    await expect(box).not.toBeChecked();
    await box.check();
    await d.getByLabel("Name", { exact: true }).fill("agentbox");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/agentbox/machines/agentbox/settings");
    await expect(
      section(page).getByRole("switch", {
        name: "Forward my SSH agent into this machine",
      }),
    ).toHaveAttribute("aria-checked", "true");
  });

  test("it is not sent when it is not ticked", async ({ page, app }) => {
    const d = await open(page, app);
    await d.getByLabel("Name", { exact: true }).fill("plainbox");
    await d.getByRole("button", { name: "Launch", exact: true }).click();
    await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
    await page.goto("/environments/plainbox/machines/plainbox/settings");
    await expect(
      section(page).getByRole("switch", {
        name: "Forward my SSH agent into this machine",
      }),
    ).toHaveAttribute("aria-checked", "false");
  });

  test("a daemon with the feature off disables it and says why", async ({ page, app }) => {
    await scenario(page, { enabled: false });
    const d = await open(page, app);
    await expect(d.getByRole("checkbox", { name: /Forward my SSH agent/ })).toBeDisabled();
    await expect(d).toContainText("ssh_agent.enabled");
  });
});

test.describe("the Overview's summary", () => {
  test("says whether the SSH agent is on, how many signatures wait for this machine, and leads to the section", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/db");
    const row = page.getByTestId("ov-ssh-agent");
    await expect(row).toContainText("On");
    await expect(row.locator(".badge.warn")).toHaveCount(0);
    // only a read-out
    await expect(page.getByRole("switch")).toHaveCount(0);
    await raise(page, { machine: "db", attempts: 1 });
    await expect(row.locator(".badge.warn")).toHaveText("1 waiting");
    // a question for another machine is not counted here
    await raise(page, { machine: "web", host_names: ["gitlab.com"] });
    await expect(page.getByRole("button", { name: "Requests from machines: 2 waiting" }).first()).toBeVisible();
    await expect(row.locator(".badge.warn")).toHaveText("1 waiting");
    await row.getByRole("link", { name: "SSH agent settings" }).click();
    await expect(page).toHaveURL(/\/machines\/db\/settings#ssh-agent$/);
    await expect(section(page)).toBeInViewport();
  });

  test("follows a change made in the Settings tab, and says so when the daemon has the feature off", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/machines/web/settings");
    const sw = section(page).getByRole("switch", {
      name: "Forward my SSH agent into this machine",
    });
    await sw.click();
    await expect(sw).toHaveAttribute("aria-checked", "true");
    await page.getByRole("tab", { name: "Overview" }).click();
    await expect(page.getByTestId("ov-ssh-agent")).toContainText("On");
    await scenario(page, { enabled: false });
    await expect(page.getByTestId("ov-ssh-agent")).toContainText("Off");
    await expect(page.getByTestId("ov-ssh-agent")).toContainText("turned off in the daemon");
  });
});

test.describe("a machine that forwards, whose web terminals get no agent", () => {
  test("the Overview's row says it in a word, and only where it is so", async ({ page, app }) => {
    await app.login("/environments/shop/machines/db");
    const row = page.getByTestId("ov-ssh-agent");
    await expect(row).toContainText("On");
    await expect(page.getByTestId("ov-ssh-agent-reach")).toHaveCount(0);
    await scenario(page, { global: { configured: false, state: "absent" } });
    await expect(page.getByTestId("ov-ssh-agent-reach")).toHaveText("No agent for web terminals");
    await expect(page.getByTestId("ov-ssh-agent-reach")).toHaveAttribute(
      "title",
      /ssh_agent\.socket or ssh_agent\.command/,
    );
    await scan(page, "overview, no agent for web terminals");
    // a machine that does not forward has nothing to say
    await page.goto("/environments/shop/machines/web");
    await expect(page.getByTestId("ov-ssh-agent")).toContainText("Off");
    await expect(page.getByTestId("ov-ssh-agent-reach")).toHaveCount(0);
    // and the daemon's agent that is there and fails is another word
    await scenario(page, {
      global: {
        configured: true,
        kind: "socket",
        state: "down",
        message: "no such file",
      },
    });
    await page.goto("/environments/shop/machines/db");
    await expect(page.getByTestId("ov-ssh-agent-reach")).toHaveText("Agent not answering");
  });

  test("the terminal says so in one line, leads to the section and can be dismissed", async ({ page, app }) => {
    await scenario(page, { global: { configured: false, state: "absent" } });
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      source: "person",
      force: true,
      policy: { enabled: true },
    });
    await app.login("/environments/shop/machines/web/terminal");
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    const note = page.getByTestId("term-ssh-agent");
    await expect(note).toContainText(
      "SSH agent forwarding is on for this machine, but this terminal has no SSH_AUTH_SOCK",
    );
    await expect(note).toContainText("the daemon has no agent of its own");
    await scan(page, "terminal, no agent");
    await page.getByRole("button", { name: "Dismiss" }).click();
    await expect(note).toHaveCount(0);
    await page.reload();
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    await expect(note).toHaveCount(0);
    // another reason shows again
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      source: "person",
      force: true,
      policy: { enabled: true, source: "cli" },
    });
    await expect(note).toContainText("takes only the agent of a command line");
    await page.getByRole("link", { name: "See the SSH agent settings" }).click();
    await expect(page).toHaveURL(/\/machines\/web\/settings#ssh-agent$/);
    await expect(section(page).getByTestId("ssh-agent-reach")).toBeVisible();
  });

  test("a terminal with an agent, or of a machine that does not forward, says nothing", async ({ page, app }) => {
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      source: "person",
      force: true,
      policy: { enabled: true },
    });
    await app.login("/environments/shop/machines/web/terminal");
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    await expect(page.getByTestId("term-ssh-agent")).toHaveCount(0);
    // The daemon has no agent, and the machine does not forward: nothing to explain. Forwarding on, and it does.
    await scenario(page, { global: { configured: false, state: "absent" } });
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      source: "person",
      force: true,
      policy: { enabled: false },
    });
    await expect(page.getByTestId("term-ssh-agent")).toHaveCount(0);
    await control(page, "policy", {
      env: "shop",
      machine: "web",
      source: "person",
      force: true,
      policy: { enabled: true },
    });
    await expect(page.getByTestId("term-ssh-agent")).toBeVisible();
  });
});

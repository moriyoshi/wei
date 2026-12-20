import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { openNotices } from "./checks";

test.beforeEach(async ({ app }) => app.reset());

const API = "/wei/1.0";
const WEB = "/environments/shop/machines/web/screen";
const VM = "/environments/lab/machines/vm1/screen";

const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const post = async (page: Page, path: string, data: object = {}) =>
  page.request.post(`${API}${path}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });
const mockState = async (page: Page) =>
  (await page.request.get("/__mock/screen/state")).json() as Promise<{
    sessions: { id: string; kind: string; channels: number }[];
    desktops: Record<string, any>;
    deletes: number;
    installs: number;
  }>;
const events = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
const ctl = (page: Page, path: string, query = "", data = "") =>
  page.request.post(`/__mock/screen/ctl/${path}${query}`, { data });
const stage = (page: Page) => page.locator(".screen-stage");
const status = (page: Page) => page.locator(".screen-status");

async function openDesktop(page: Page, path = WEB) {
  await page.goto(path);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
}

async function resumeVm(page: Page) {
  await post(page, "/environments/lab/:resume", { machines: ["vm1"] });
  await expect
    .poll(
      async () =>
        (
          await (
            await page.request.get(`${API}/environments/lab/machines/vm1`, {
              headers: { Authorization: `Bearer ${await token(page)}` },
            })
          ).json()
        ).metadata.state,
    )
    .toBe("running");
}

test("a container offers its desktop; the console says why it can't open, and nothing is downloaded yet", async ({
  page,
  app,
}) => {
  const heavy: string[] = [];
  page.on("request", (r) => /\.wasm|LiveScreen|worker-/.test(r.url()) && heavy.push(r.url()));
  await app.login(WEB);
  const consoleOpt = page.getByRole("radio", { name: /Console/ });
  await expect(consoleOpt).toBeDisabled();
  await expect(
    page.getByText("Not available: A container has no display of its own: open its desktop instead."),
  ).toBeVisible();
  await expect(page.getByRole("radio", { name: /Desktop/ })).toBeChecked();
  await expect(page.getByRole("button", { name: "Open the desktop" })).toBeEnabled();
  await expect(page.getByText(/downloaded the first time you open a screen/)).toBeVisible();
  expect(heavy).toEqual([]);
});

test("a stopped machine has neither screen, and the reasons say so", async ({ page, app }) => {
  await app.login("/environments/blog/machines/site/screen");
  await expect(
    page.getByText("Not available: The machine is not running: bring it up to open its desktop."),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "No screen to open" })).toBeDisabled();
});

test("a virtual machine offers its console only, Linux or Windows; the host without SPICE says why the console can't open", async ({
  page,
  app,
}) => {
  await app.login("/");
  await resumeVm(page);
  await page.goto(VM);
  await expect(page.getByRole("radio", { name: /Console/ })).toBeChecked();
  await expect(page.getByRole("radio", { name: /Desktop/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Open the console" })).toBeEnabled();
  // A Windows machine is a virtual machine too: the same, and the daemon says so for it.
  await app.config({ windows_guest: true });
  await page.reload();
  await expect(page.getByRole("radio", { name: /Console/ })).toBeChecked();
  await expect(page.getByRole("radio", { name: /Desktop/ })).toHaveCount(0);
  await app.config({ windows_guest: false, spice: false });
  await page.reload();
  await expect(page.getByText(/Not available: SPICE is not supported by the host/)).toBeVisible();
  await expect(page.getByRole("radio", { name: /Desktop/ })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "No screen to open" })).toBeDisabled();
});

test("the daemon refuses a desktop for a virtual machine, and says why", async ({ page, app }) => {
  await app.login("/");
  await resumeVm(page);
  const list = await (
    await page.request.get(`${API}/environments/lab/machines/vm1/screens`, {
      headers: { Authorization: `Bearer ${await token(page)}` },
    })
  ).json();
  expect(list.metadata.screens.find((s: any) => s.kind === "desktop")).toMatchObject({
    available: false,
    reason: expect.stringContaining("A desktop is for containers"),
  });
  const r = await post(page, "/environments/lab/machines/vm1/screens", {
    kind: "desktop",
  });
  expect(r.status()).toBe(409);
});

test("open the desktop: honest progress, then a connected screen that takes the keyboard", async ({ page, app }) => {
  const wasm: string[] = [];
  page.on("request", (r) =>
    r.url().endsWith(".wasm") || /\.wasm\?|\.wasm$/.test(r.url()) ? wasm.push(r.url()) : undefined,
  );
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.getByText(/Opening the desktop/)).toBeVisible();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  expect(wasm.length).toBeGreaterThan(0);
  // The picture arrived and keys reach the machine.
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  await page.keyboard.type("a");
  await expect.poll(async () => (await events(page)).some((e) => e.startsWith("key down"))).toBe(true);
  // The keyboard hint says how to leave; Shift+Escape does, without sending Escape.
  await expect(page.getByText(/Shift\+Escape moves the focus back to the controls/)).toBeVisible();
  await ctl(page, "clear");
  await page.keyboard.press("Shift+Escape");
  await expect(page.getByRole("button", { name: "Type in the screen" })).toBeFocused();
  await expect(status(page)).toContainText("Click the screen, or press");
  // Shift itself goes to the machine (it is a key; when its event is recorded depends on timing), Escape does not: its SPICE scancode is 0x1.
  // (This once filtered on the word "shift", which never matches the scancodes the sidecar logs, so it passed or failed by timing.)
  expect((await events(page)).filter((e) => /^key down 0x1$/.test(e))).toEqual([]);
  // And the way back in.
  await page.keyboard.press("Enter");
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  await expect(status(page)).toContainText("Keys go to the machine now");
  // Desktop-only controls are there; the console-only one isn't.
  await expect(page.getByRole("button", { name: "Ctrl+Alt+Del" })).toHaveCount(0);
  for (const name of ["Apps", "Run a command", "Stop desktop", "Full screen", "Screenshot"])
    await expect(page.getByRole("button", { name })).toBeEnabled();
});

test("the console has Ctrl+Alt+Del and no desktop controls", async ({ page, app }) => {
  await app.login("/");
  await resumeVm(page);
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(page.getByRole("button", { name: "Apps" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Stop desktop" })).toHaveCount(0);
  await ctl(page, "clear");
  await page.getByRole("button", { name: "Ctrl+Alt+Del" }).click();
  await expect
    .poll(async () => (await events(page)).filter((e) => e.startsWith("key down")).length)
    .toBeGreaterThanOrEqual(3);
});

test("the console open elsewhere: the page says so and offers to take over", async ({ page, app, allow }) => {
  allow.console.push(/409/);
  await app.login("/");
  await resumeVm(page);
  await page.request.post("/__mock/screen/hold-console", {
    data: { env: "lab", machine: "vm1" },
  });
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  const alert = page.locator(".screen-tab").getByRole("alert");
  await expect(alert).toContainText("The console is open somewhere else");
  await expect(alert).toContainText("incus console --type vga");
  await expect(page.getByRole("button", { name: "Take over the console" })).toBeFocused();
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByRole("button", { name: "Open the console" })).toBeFocused();
  await page.getByRole("button", { name: "Open the console" }).click();
  await page.getByRole("button", { name: "Take over the console" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
});

test("when another viewer takes the console, the reason is shown and reconnecting works", async ({ page, app }) => {
  await app.login("/");
  await resumeVm(page);
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await page.request.post("/__mock/screen/close", {
    data: {
      env: "lab",
      machine: "vm1",
      reason: "the console was taken over by another viewer",
    },
  });
  const alert = page.locator(".screen-tab").getByRole("alert");
  await expect(alert).toContainText("The console was taken over by another viewer.");
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeFocused();
  await page.getByRole("button", { name: "Reconnect" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
});

test("a session that the daemon ends is not answered with a delete, and always shows the daemon's reason", async ({
  page,
  app,
}) => {
  // The daemon's close frame names the reason; a viewer that reported a lost connection instead would delete a session that is
  // already gone (404 in the console). It used to depend on whether the mock's close frame left before the socket was destroyed.
  test.setTimeout(120_000);
  const deletes: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "DELETE" && r.url().includes("/screens/")) deletes.push(r.url());
  });
  await app.login("/");
  await resumeVm(page);
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  for (let i = 0; i < 12; i++) {
    await expect(status(page)).toContainText("Keys go to the machine now", {
      timeout: 20_000,
    });
    await page.request.post("/__mock/screen/close", {
      data: {
        env: "lab",
        machine: "vm1",
        reason: `closed for the test, time ${i}`,
      },
    });
    await expect(page.locator(".screen-tab").getByRole("alert")).toContainText(`Closed for the test, time ${i}.`);
    await page.getByRole("button", { name: "Reconnect" }).click();
  }
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  expect(deletes).toEqual([]);
});

test("a machine that stops ends its screen with the machine's reason", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await post(page, "/environments/shop/:halt", { machines: ["web"] });
  await expect(page.locator(".screen-tab").getByRole("alert")).toContainText("The machine stopped.", {
    timeout: 20_000,
  });
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
});

test("the session stays on the daemon across tab switches, and is closed when the person leaves the machine's page or the page", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  expect((await mockState(page)).sessions).toHaveLength(1);
  // another tab of the machine: the screen is kept, hidden
  await page.getByRole("tab", { name: "Overview" }).click();
  await page.waitForTimeout(500);
  expect((await mockState(page)).sessions).toHaveLength(1);
  expect((await mockState(page)).deletes).toBe(0);
  // another page: it is closed
  await page.getByRole("navigation", { name: "Breadcrumb" }).getByRole("link", { name: "shop" }).click();
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(0);
  expect((await mockState(page)).deletes).toBe(1);

  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  // Closing the tab: the page is hidden, and the request is made with keepalive.
  await page.goto("about:blank");
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(0);
});

test("fit: a desktop starts by asking for the size of its place, actual size scrolls", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  // a desktop starts with Resize: the size of the place it has was asked for at the start
  await expect(page.getByLabel("Fit")).toHaveValue("resize");
  await expect
    .poll(async () => (await events(page)).some((e) => e.startsWith("agent monitors")), { timeout: 10_000 })
    .toBe(true);
  await page.getByLabel("Fit").selectOption("none");
  await expect(stage(page)).toHaveAttribute("data-fit", "none");
});

test("a screenshot downloads as a PNG named for the machine", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  const dl = page.waitForEvent("download");
  await page.getByRole("button", { name: "Screenshot" }).click();
  const d = await dl;
  expect(d.suggestedFilename()).toMatch(/^web-desktop-\d{8}-\d{6}\.png$/);
  const path = await d.path();
  const bytes = (await import("node:fs")).readFileSync(path!);
  expect([...bytes.subarray(0, 8)]).toEqual([137, 80, 78, 71, 13, 10, 26, 10]);
  expect(bytes.length).toBeGreaterThan(200);
});

test("full screen puts the screen itself full screen", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Full screen" }).click();
  await expect.poll(() => page.evaluate(() => document.fullscreenElement?.className ?? "")).toContain("screen-view");
  await page.evaluate(() => document.exitFullscreen());
});

test("clipboard sharing is off for every new session, and says what it does when on", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  const box = page.getByRole("switch", { name: "Clipboard" });
  await expect(box).toHaveAttribute("aria-checked", "false");
  await expect(box).toHaveAccessibleDescription(/Off\. Nothing you copy is sent to the machine/);
  await box.focus(); // the explanation comes with the keyboard focus, too
  await expect(page.getByText(/Off\. Nothing you copy is sent to the machine/)).toBeVisible();
  // Off: what the guest copies stays there.
  await page.evaluate(() => navigator.clipboard.writeText("untouched"));
  await ctl(page, "guestcopy", "", "from the guest");
  await page.waitForTimeout(500);
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("untouched");
  await box.click();
  await expect(box).toHaveAttribute("aria-checked", "true");
  await expect(page.getByText(/On for this session\. Text you copy here is sent to the machine/)).toBeVisible();
  await page.locator("canvas.screen-canvas").focus();
  await ctl(page, "guestcopy", "", "from the guest 2");
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe("from the guest 2");
  // A new session starts off again.
  await page.reload();
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(page.getByRole("switch", { name: "Clipboard" })).not.toBeChecked();
});

test("Enter in the app search before the slow list is here starts the first app when it arrives, once", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await app.config({ apps_delay_ms: 1500 });
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  await expect(d.getByRole("status", { name: "Loading the apps" })).toBeVisible();
  await d.getByLabel("Search apps").press("Enter");
  await d.getByLabel("Search apps").press("Enter");
  await expect(d.getByRole("status", { name: "Waiting to start" })).toHaveText(
    /Starting the first match as soon as the list is here/,
  );
  expect((await mockState(page)).desktops["shop/web"].launched ?? []).toEqual([]);
  await expect(page.getByText(/opened a window\.|was already open/)).toBeVisible({ timeout: 10_000 });
  await expect(d).toBeHidden();
  expect((await mockState(page)).desktops["shop/web"].launched).toHaveLength(1);
});

test("the app list: search, start with Enter, and the focus returns to the screen", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  const list = d.getByRole("list", { name: "Apps" });
  await expect(list.getByRole("listitem")).toHaveCount(4);
  await expect(list).toContainText("Browse the web");
  await d.getByLabel("Search apps").fill("brow");
  await expect(list.getByRole("listitem")).toHaveCount(1);
  await d.getByLabel("Search apps").fill("zzz");
  await expect(d.getByText('No app matches "zzz".')).toBeVisible();
  await d.getByLabel("Search apps").fill("web");
  await page.keyboard.press("Enter");
  await expect(page.getByText("Web Browser opened a window.")).toBeVisible();
  await expect(d).toBeHidden();
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  // the dialog hands the focus back to its opener when it has finished closing: the screen must have it after that too
  await page.waitForTimeout(800);
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  expect((await mockState(page)).desktops["shop/web"].launched).toEqual([{ app: "firefox.desktop" }]);
  // A click starts one too.
  await page.getByRole("button", { name: "Apps" }).click();
  await d.getByRole("button", { name: /Calculator/ }).click();
  await expect.poll(async () => (await mockState(page)).desktops["shop/web"].launched.length).toBe(2);
});

test("a desktop with no apps says how to get some", async ({ page, app }) => {
  await app.config({ apps: "empty" });
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  await expect(d).toContainText("This desktop doesn't list any apps.");
  await expect(d).toContainText("install a program that comes with a desktop entry");
  await expect(d).toContainText("run a command");
});

test("names and comments from the guest are shown as short plain text", async ({ page, app }) => {
  page.on("dialog", (x) => {
    throw new Error(`the guest ran script: ${x.message()}`);
  });
  await app.config({ apps: "evil" });
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  const list = d.getByRole("list", { name: "Apps" });
  await expect(list.getByRole("listitem")).toHaveCount(3);
  expect(await d.locator("img, script, svg[onload]").count()).toBe(0);
  const text = await list.innerText();
  expect(text).toContain("<img src=x onerror=alert(1)>");
  for (const bad of ["‮", "\u0007", "\u001b", "​", "\u0000"]) expect(text).not.toContain(bad);
  for (const li of await list.getByRole("listitem").all()) expect((await li.innerText()).length).toBeLessThan(260);
  // Nothing but blanks and controls: the id stands in for the name.
  await expect(list).toContainText("evil3.desktop");
  await d.getByLabel("Search apps").fill("N".repeat(10));
  await expect(list.getByRole("listitem")).toHaveCount(1);
  expect(await list.getByRole("listitem").first().innerText()).toContain("…");
});

test("a long list shows its first 200 and says to search", async ({ page, app }) => {
  await app.config({ apps: "many" });
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Apps" }).click();
  const d = page.getByRole("dialog", { name: "Start an app" });
  await expect(d.getByRole("listitem")).toHaveCount(200);
  await expect(d).toContainText("Showing the first 200 of 260");
});

test("run a command: split into arguments, refused at its field when empty or unknown", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/400/);
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Run a command" }).click();
  const d = page.getByRole("dialog", { name: "Run a command" });
  await expect(d).toContainText("It is not a shell");
  await d.getByRole("button", { name: "Run" }).click();
  await expect(d.getByLabel("Command")).toHaveAttribute("aria-invalid", "true");
  await expect(d.getByText("Give a command to run.")).toBeVisible();
  await d.getByLabel("Command").fill('foot -T "my terminal');
  await d.getByRole("button", { name: "Run" }).click();
  await expect(d.getByText("A double quote isn't closed.")).toBeVisible();
  await d.getByLabel("Command").fill("nonexistent --flag");
  await d.getByRole("button", { name: "Run" }).click();
  await expect(d.getByText('no such program "nonexistent"')).toBeVisible();
  await d.getByLabel("Command").fill('foot -T "my terminal" --server');
  await d.getByRole("button", { name: "Run" }).click();
  await expect(d).toBeHidden();
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  expect((await mockState(page)).desktops["shop/web"].launched).toEqual([
    { command: ["foot", "-T", "my terminal", "--server"] },
  ]);
});

const layoutButton = (page: Page) => page.getByRole("button", { name: /^Keyboard layout:/ });
const layoutDialog = (page: Page) => page.getByRole("dialog", { name: "Keyboard layout" });
const pickLayout = async (page: Page, search: string, name: RegExp) => {
  await layoutButton(page).click();
  await layoutDialog(page).getByRole("searchbox", { name: "Search layouts" }).fill(search);
  await layoutDialog(page)
    .getByRole("list", { name: "Keyboard layouts" })
    .getByRole("button", { name })
    .first()
    .click();
};

test("the chooser has no layout choice; the toolbar changes it in place, the pick is kept, and the screen gets the keyboard back", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await page.goto(WEB);
  await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible();
  await expect(page.getByText("Keyboard layout")).toHaveCount(0);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  // The default came from the browser's language (the test browser is English): US.
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe("us");
  await expect(layoutButton(page)).toHaveText("Keyboard layout: English (US)");
  await pickLayout(page, "nodeadkeys", /^German \(no dead keys\)/);
  await expect(page.getByText("The keyboard layout is now German (no dead keys).")).toBeVisible();
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe("de(nodeadkeys)");
  await expect(layoutButton(page)).toHaveText("Keyboard layout: German (no dead keys)");
  await expect(layoutDialog(page)).toBeHidden();
  await expect(page.locator("canvas.screen-canvas")).toBeFocused(); // the dialog handed the keyboard to the screen
  expect(await page.evaluate(() => localStorage.getItem("wei.keymap"))).toBe("de(nodeadkeys)");
  // The helper session it used is gone again, and the screen in use is untouched.
  await expect.poll(async () => (await mockState(page)).sessions.length).toBe(1);
  // Opening again while it runs changes nothing of its layout, however the pick in this browser stands.
  await page.reload();
  await expect(page.getByText(/keyboard layout German \(no dead keys\)/)).toBeVisible();
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  const opened = (await mockState(page)).desktops["shop/web"].opened;
  expect(opened.at(-1).keymap).toBeUndefined();
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe("de(nodeadkeys)");
});

test("the layout picker finds by name, language and id, lists the current layout first, and the keyboard alone does it", async ({
  page,
  app,
}) => {
  await openAfterLogin(page, app);
  await layoutButton(page).click();
  const dlg = layoutDialog(page);
  const list = dlg.getByRole("list", { name: "Keyboard layouts" });
  await expect(list.getByRole("button").first()).toContainText("English (US)");
  await expect(list.getByRole("button").first()).toContainText("Current");
  await expect(list.getByRole("button")).toHaveCount(120); // the first screenful of the whole list; searching narrows it
  const box = dlg.getByRole("searchbox", { name: "Search layouts" });
  await expect(box).toBeFocused();
  await box.fill("deu"); // a language code
  await expect(list.getByRole("button", { name: /^German \(Austria\)|^German\b/ }).first()).toBeVisible();
  await box.fill("jp"); // an id
  await expect(list.getByRole("button").first()).toContainText("Japanese");
  await box.fill("zzzzzz");
  await expect(dlg.getByRole("status", { name: "Search result" })).toContainText('No layout matches "zzzzzz"');
  await box.fill("dvorak");
  await page.keyboard.press("ArrowDown");
  await expect(list.getByRole("button").first()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowUp");
  await expect(box).toBeFocused();
  await page.keyboard.press("Enter"); // the first of the list
  await expect(layoutDialog(page)).toBeHidden();
  const km = (await mockState(page)).desktops["shop/web"].keymap as string;
  expect(km).toMatch(/dvorak/);
  await expect(page.locator("canvas.screen-canvas")).toBeFocused();
  // Escape leaves it as it was and the focus goes back to the button
  await layoutButton(page).click();
  await page.keyboard.press("Escape");
  await expect(layoutDialog(page)).toBeHidden();
  await expect(layoutButton(page)).toBeFocused();
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe(km);
});

async function openAfterLogin(page: Page, app: { login: (p?: string) => Promise<void> }) {
  await app.login(WEB);
  await openDesktop(page);
}

test("an older guest agent refuses a layout it doesn't know, and the dialog says why at the field and keeps what was shown", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/400/); // the refusal is the point
  await openAfterLogin(page, app);
  await app.config({ agent_old_keymaps: true });
  await pickLayout(page, "de", /^German\b(?!.*\()/);
  const dlg = layoutDialog(page);
  await expect(dlg.getByRole("alert")).toContainText("too old to know any layout but us and jp");
  await expect(dlg).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem("wei.keymap"))).toBeNull();
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe("us");
  // and the ones it knows still work
  await dlg.getByRole("searchbox", { name: "Search layouts" }).fill("japanese");
  await dlg
    .getByRole("list", { name: "Keyboard layouts" })
    .getByRole("button", { name: /^Japanese/ })
    .first()
    .click();
  await expect(dlg).toBeHidden();
  expect((await mockState(page)).desktops["shop/web"].keymap).toBe("jp");
});

test.describe("what a desktop starts with", () => {
  test("a pick of this person's wins, then the layout the machine had, then a guess from the browser's languages", async ({
    page,
    app,
  }) => {
    await app.login(WEB);
    await page.evaluate(() => localStorage.setItem("wei.keymap", "fr"));
    await openDesktop(page);
    expect((await mockState(page)).desktops["shop/web"].opened.at(-1).keymap).toBe("fr");
    // Stopped, the desktop still says which layout it had; a new start with no pick of this browser keeps it (nothing is sent).
    await page.getByRole("button", { name: "Stop desktop" }).click();
    await page.getByRole("dialog", { name: "Stop the desktop?" }).getByRole("button", { name: "Stop desktop" }).click();
    await expect(page.locator(".screen-tab").getByRole("alert")).toContainText("The desktop was stopped.", {
      timeout: 20_000,
    });
    await page.evaluate(() => localStorage.removeItem("wei.keymap"));
    await page.reload();
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(status(page)).toContainText("Keys go to the machine now", {
      timeout: 20_000,
    });
    const desk = (await mockState(page)).desktops["shop/web"];
    expect(desk.opened.at(-1).keymap).toBeUndefined();
    expect(desk.keymap).toBe("fr");
  });

  test("with nothing known, a guess from the browser's languages, and a guess is not remembered", async ({
    page,
    app,
  }) => {
    await app.login(WEB);
    await page.goto(WEB);
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(status(page)).toContainText("Keys go to the machine now", {
      timeout: 20_000,
    });
    expect((await mockState(page)).desktops["shop/web"].opened.at(-1).keymap).toBe("us");
    expect(await page.evaluate(() => localStorage.getItem("wei.keymap"))).toBeNull();
  });
});

test.describe("in a Japanese browser", () => {
  test.use({ locale: "ja" });
  test("a desktop starts with jp though the language has no region", async ({ page, app }) => {
    await app.login(WEB);
    await page.goto(WEB);
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(status(page)).toContainText("Keys go to the machine now", {
      timeout: 20_000,
    });
    expect((await mockState(page)).desktops["shop/web"].opened.at(-1).keymap).toBe("jp");
    await expect(layoutButton(page)).toContainText("Japanese");
  });
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });
  test("the layout list is a dialog that fits, scrolls and is chosen by touch", async ({ page, app }) => {
    await openAfterLogin(page, app);
    await layoutButton(page).tap();
    const dlg = layoutDialog(page);
    await expect(dlg).toBeVisible();
    const box = (await dlg.boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
    expect(box.y + box.height).toBeLessThanOrEqual(844);
    await dlg.getByRole("searchbox", { name: "Search layouts" }).fill("french");
    await dlg
      .getByRole("list", { name: "Keyboard layouts" })
      .getByRole("button", { name: /^French/ })
      .first()
      .tap();
    await expect(dlg).toBeHidden();
    expect((await mockState(page)).desktops["shop/web"].keymap as string).toMatch(/^fr/);
  });
});

test("stopping the desktop asks first and says what it ends", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Stop desktop" }).click();
  const d = page.getByRole("alertdialog").or(page.getByRole("dialog", { name: "Stop the desktop?" }));
  await expect(d).toContainText("every app running on it");
  await expect(d).toContainText("Anything they hadn't saved is lost");
  await d.getByRole("button", { name: "Cancel" }).click();
  expect((await mockState(page)).desktops["shop/web"]).toBeTruthy();
  await page.getByRole("button", { name: "Stop desktop" }).click();
  await d.getByRole("button", { name: "Stop desktop" }).click();
  await expect(page.locator(".screen-tab").getByRole("alert")).toContainText("The desktop was stopped.", {
    timeout: 20_000,
  });
  expect((await mockState(page)).desktops["shop/web"]).toBeUndefined();
  await page.getByRole("button", { name: "Choose a screen" }).click();
  await expect(page.getByText(/Running now at/)).toHaveCount(0);
});

test("a desktop that can't start says so and offers to try again", async ({ page, app, allow }) => {
  allow.console.push(/500/);
  await app.config({ desktop_start_fails: true });
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(page.locator(".screen-tab").getByRole("alert")).toContainText(
    "The desktop didn't start: the guest agent reported an error.",
  );
  await app.config({ desktop_start_fails: false });
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
});

test("the machine page has no Open screen / Open terminal links, and the box page's table has none either", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await expect(page.locator(".page-head").getByRole("link", { name: /Open (screen|terminal)/ })).toHaveCount(0);
  await page.getByRole("tab", { name: "Screen" }).click();
  await expect(page.getByRole("tab", { name: "Screen" })).toHaveAttribute("aria-selected", "true");
  await page.goto("/boxes/a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90");
  const row = page.getByRole("table", { name: "Machines from this box" }).getByRole("row", { name: /^web/ });
  // The box page's table has no links to the machine's pages: its icon buttons act, and the name leads to the machine.
  await expect(row.getByRole("link", { name: /Open (screen|terminal)/ })).toHaveCount(0);
});

const setMissing = (page: Page, missing = true) =>
  page.request.post("/__mock/screen/missing", {
    data: { env: "shop", machine: "web", missing },
  });

test("a machine without D-Bus says so in plain words and installs it only when asked, following the operation", async ({
  page,
  app,
}) => {
  await setMissing(page);
  await app.login(WEB);
  const note = page.getByRole("group", { name: "D-Bus is missing" });
  await expect(note).toContainText("This machine has no D-Bus.");
  await expect(note).toContainText("Nothing is installed unless you press the button.");
  // Opening the desktop doesn't install anything.
  await page.waitForTimeout(300);
  expect((await mockState(page)).installs).toBe(0);
  await note.getByRole("button", { name: "Install D-Bus" }).click();
  await expect(page.getByText("Installing D-Bus on web started.")).toBeVisible();
  await expect(page.getByRole("link", { name: "View log" }).first()).toHaveAttribute("href", /\/activity\//);
  await expect(note.getByRole("button", { name: "Installing D-Bus..." })).toBeDisabled();
  await expect(page.getByText(/installing the desktop's packages finished on shop \/ web/)).toBeVisible({
    timeout: 15_000,
  });
  await expect(note).toHaveCount(0);
  expect((await mockState(page)).installs).toBe(1);
});

test("a failed D-Bus installation says so and leaves the notice and the button", async ({ page, app }) => {
  await app.config({ install_fails: true });
  await setMissing(page);
  await app.login(WEB);
  await page.getByRole("button", { name: "Install D-Bus" }).click();
  await expect(page.getByText(/installing the desktop's packages failed on shop \/ web\. apt-get failed/)).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByRole("button", { name: "Install D-Bus" })).toBeEnabled();
});

test("the notice shows on an open desktop too, and goes when D-Bus is installed", async ({ page, app }) => {
  await setMissing(page);
  await app.login(WEB);
  await openDesktop(page);
  const note = page.getByRole("group", { name: "D-Bus is missing" });
  await expect(note).toBeHidden(); // a notice waits behind the button of the status line; it is not on the picture
  await openNotices(page);
  await expect(note).toBeVisible();
  await note.getByRole("button", { name: "Install D-Bus" }).click();
  await expect(note).toHaveCount(0, { timeout: 15_000 });
});

test("with the desktop on, the screen and terminal pages say that programs start from a terminal, and give the command for older shells", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await expect(page.getByText("The desktop is on, so you can start programs")).toHaveCount(0);
  await openDesktop(page);
  // The live screen has no room for it (it is all picture); the terminal says it, where the commands are typed, and so does the chooser.
  await expect(page.locator(".desktop-hint")).toHaveCount(0);
  await page.getByRole("tab", { name: "Terminal" }).click();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  const hint = page.locator(".desktop-hint:visible");
  await expect(hint).toContainText("such as firefox or foot");
  await expect(hint).toContainText("A terminal that was open before the desktop started");
  await expect(hint.locator("code")).toHaveText(". /etc/profile.d/wei-desktop.sh");
  await hint.getByRole("button", { name: "Copy the command" }).click();
  await expect(hint.locator(".copy-word:visible")).toHaveText("Copied");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(". /etc/profile.d/wei-desktop.sh");
  await expect(page.locator(".desktop-hint:visible")).toContainText("Run this in it once");
  // Stopping the desktop takes the hint away.
  await page.getByRole("tab", { name: "Screen" }).click();
  await page.request.post("/wei/1.0/environments/shop/machines/web/desktop/:stop", {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data: {},
  });
  await page.goto("/environments/shop/machines/web/terminal");
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await expect(page.locator(".desktop-hint")).toHaveCount(0);
});

test("the terminal of a virtual machine does not say that programs start on a desktop", async ({ page, app }) => {
  await app.login("/");
  await resumeVm(page);
  await page.goto("/environments/lab/machines/vm1/terminal");
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await expect(page.locator(".desktop-hint")).toHaveCount(0);
  await expect(page.getByText("The desktop is on, so you can start programs")).toHaveCount(0);
});

test.describe("the browser's language goes to the desktop as a locale", () => {
  test.use({ locale: "ja-JP" });
  test("ja-JP becomes ja_JP.UTF-8", async ({ page, app }) => {
    await app.login(WEB);
    await openDesktop(page);
    const d = (await mockState(page)).desktops["shop/web"];
    expect(d.locale).toBe("ja_JP.UTF-8");
  });
});

test.describe("a language without a region sends no locale", () => {
  test.use({ locale: "en" });
  test("en sends none", async ({ page, app }) => {
    await app.login(WEB);
    await openDesktop(page);
    const d = (await mockState(page)).desktops["shop/web"];
    expect(d.locale).toBe("");
  });
});

// A desktop that was started before the agent was upgraded keeps the program it started with.
const outdated = (page: Page) =>
  page.request.post("/__mock/screen/outdated", {
    data: { env: "shop", machine: "web" },
  });
const notice = (page: Page) => page.getByRole("group", { name: "The desktop is out of date" });

test("an out-of-date desktop says so on the chooser, asks before restarting, and opens the new one in one go", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await openDesktop(page);
  await outdated(page);
  await page.reload();
  await expect(notice(page)).toContainText(
    "This desktop still runs the version from before the update. Restart it to get the new one; programs open in it will close.",
  );
  await notice(page).getByRole("button", { name: "Restart desktop" }).click();
  const d = page.getByRole("dialog", { name: "Restart the desktop?" });
  await expect(d).toContainText("Every app running on it ends");
  await d.getByRole("button", { name: "Cancel" }).click();
  expect((await mockState(page)).desktops["shop/web"].opened).toHaveLength(1); // nothing was stopped
  await notice(page).getByRole("button", { name: "Restart desktop" }).click();
  await d.getByRole("button", { name: "Restart desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(notice(page)).toHaveCount(0);
  const desk = (await mockState(page)).desktops["shop/web"];
  expect(desk.opened).toHaveLength(1); // a new desktop, opened once
  expect(desk.outdated).toBeFalsy();
});

test("while the screen shows it, the same notice restarts it and the screen comes back", async ({ page, app }) => {
  await app.config({ desktop_outdated: true });
  await app.login(WEB);
  await openDesktop(page);
  await openNotices(page);
  await expect(notice(page)).toBeVisible();
  await app.config({ desktop_outdated: false });
  await notice(page).getByRole("button", { name: "Restart desktop" }).click();
  await page
    .getByRole("dialog", { name: "Restart the desktop?" })
    .getByRole("button", { name: "Restart desktop" })
    .click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(notice(page)).toHaveCount(0);
});

test("when the desktop can't be stopped it is left as it was and the page says so; when it can't be started again it says that too", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/409|500/);
  await app.config({ desktop_outdated: true });
  await app.login(WEB);
  await openDesktop(page);
  const restart = async () => {
    await openNotices(page);
    await notice(page).getByRole("button", { name: "Restart desktop" }).click();
    await page
      .getByRole("dialog", { name: "Restart the desktop?" })
      .getByRole("button", { name: "Restart desktop" })
      .click();
  };
  await app.config({ desktop_stop_fails: true });
  await restart();
  await expect(page.getByRole("alert", { name: "The desktop could not be stopped" })).toContainText(
    "not restarted and still runs as before: The machine is busy with another operation.",
  );
  expect((await mockState(page)).desktops["shop/web"]).toBeTruthy();
  await app.config({ desktop_stop_fails: false });
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await app.config({ desktop_start_fails: true });
  await restart();
  await expect(page.getByRole("alert", { name: "The desktop could not be started again" })).toContainText(
    "The desktop was stopped, and every program on it ended, but it couldn't be started again",
  );
  expect((await mockState(page)).desktops["shop/web"]).toBeUndefined();
  await app.config({ desktop_start_fails: false });
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
});

test("a desktop that starts is asked for the size of the viewer's area, so nothing jumps on opening; a running one keeps its size at the request", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  const box = (await page.locator(".screen-stage").boundingBox())!;
  const asked = (await mockState(page)).desktops["shop/web"].opened[0];
  expect(asked.width, "the width asked for at the start").toBe((Math.floor(box.width) - 2) & ~1);
  expect(asked.height, "the height asked for at the start").toBe((Math.floor(box.height) - 2) & ~1);
  // The viewer's own request is for the size the desktop was started with, so a real guest has nothing to change. (The mock's
  // SPICE sidecar always shows 1024x768 first, which is why the viewer still asks here: what it asks for is what is checked.)
  await expect
    .poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")))
    .toEqual([`agent monitors ${asked.width}x${asked.height}`]);
  // Opened again while it runs: its own size is sent, whatever the area.
  await page.reload();
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  const again = (await mockState(page)).desktops["shop/web"].opened.at(-1);
  expect([again.width, again.height]).toEqual([asked.width, asked.height]);
});

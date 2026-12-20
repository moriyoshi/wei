import { test, expect, stateMenu } from "./fixtures";
import { DEBIAN_BOX, PAGES, multiMachineOperationId, openDesktop, runningOperationId } from "./pages";

import { scan, openNotices } from "./checks";

for (const theme of ["light", "dark"] as const) {
  test.describe(`accessibility, ${theme} theme`, () => {
    test.beforeEach(async ({ page, app }) => {
      await app.reset();
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    });

    test("every page", async ({ page, app, request }) => {
      test.setTimeout(120_000);
      await app.login();
      const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
      const opId = await runningOperationId(request, token);
      const multi = await multiMachineOperationId(request, token);
      const all = [
        ...PAGES,
        {
          name: "multi-machine operation",
          path: `/activity/${multi}`,
          ready: async (p: import("@playwright/test").Page) => {
            await p.getByText("Saving snapshot shot-all").first().waitFor();
          },
        },
        {
          name: "operation",
          path: `/activity/${opId}`,
          ready: async (p: import("@playwright/test").Page) => {
            await p
              .getByText(/tick \d+/)
              .first()
              .waitFor();
          },
        },
      ];
      for (const spec of all) {
        if (spec.loggedOut) {
          await page.evaluate(() => sessionStorage.clear());
          await page.goto("/");
          await page.reload();
        } else await page.goto(spec.path);
        await spec.ready(page);
        await scan(page, spec.name);
        if (spec.loggedOut) await app.login();
      }
    });

    test("dialogs and menus", async ({ page, app }) => {
      await app.login("/environments/shop/machines/web");
      await stateMenu(page).click();
      await expect(page.getByRole("menu")).toBeVisible();
      await scan(page, "state menu");
      await page.keyboard.press("Escape");
      await scan(page, "other actions pane");
      await page.getByRole("button", { name: "Destroy..." }).click();
      await expect(page.getByRole("alertdialog").or(page.getByRole("dialog"))).toBeVisible();
      await scan(page, "destroy dialog");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Run all..." }).click();
      await expect(page.getByRole("dialog", { name: "Provision" })).toBeVisible();
      await scan(page, "provision dialog");
      await page.keyboard.press("Escape");
      await page.goto("/boxes");
      await page.getByRole("button", { name: "Add box" }).first().click();
      await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
      await expect(page.getByRole("dialog", { name: "Add a box" })).toBeVisible();
      await scan(page, "add box dialog");
    });

    test("console sign-in row, its reset dialog and a refusal, and the row with Reset off", async ({
      page,
      app,
      allow,
    }) => {
      allow.console.push(/409 \(Conflict\)/); // the refusal is the point
      await app.login("/environments/shop/machines/web");
      await page.request.post("/__mock/signin", {
        data: {
          env: "shop",
          machine: "web",
          reset_refused: 'the agent of machine "web" can\'t be reached',
        },
      });
      await page.getByRole("button", { name: "Show password" }).click();
      await expect(page.getByTestId("console-password")).toBeVisible();
      await scan(page, "console sign-in row");
      await page.getByRole("button", { name: "Reset password..." }).click();
      const d = page.getByRole("dialog", {
        name: "Reset the console password?",
      });
      await expect(d).toBeVisible();
      await scan(page, "reset password dialog");
      await d.getByRole("button", { name: "Reset password" }).click();
      await expect(d.getByRole("alert")).toBeVisible();
      await scan(page, "reset password refused");
      await page.keyboard.press("Escape");
      await page.request.post("/__mock/signin", {
        data: { env: "lab", machine: "vm1" },
      });
      await page.goto("/environments/lab/machines/vm1");
      await expect(page.getByRole("button", { name: "Reset password..." })).toHaveAttribute("aria-disabled", "true");
      await scan(page, "console sign-in row, reset off");
    });

    test("launch and terminate dialogs", async ({ page, app }) => {
      await app.login(`/boxes/${DEBIAN_BOX}`);
      await page.getByRole("button", { name: "Terminate web" }).click();
      await expect(page.getByRole("alertdialog").or(page.getByRole("dialog"))).toBeVisible();
      await scan(page, "terminate dialog");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Launch a machine" }).first().click();
      const d = page.getByRole("dialog", { name: /Launch a machine from/ });
      await d.getByText("More options").click();
      await d.getByRole("button", { name: "Add a port" }).click();
      await scan(page, "launch dialog");
      await d.getByLabel("Name", { exact: true }).fill("shop");
      await d.getByRole("button", { name: "Launch" }).click();
      await expect(d.getByText(/already exists/)).toBeVisible();
      await scan(page, "launch dialog with errors");
      await d.getByRole("button", { name: "Remove port 1" }).click();
      await d.getByLabel("Name", { exact: true }).fill("a11y-launch");
      await d.getByRole("button", { name: "Launch" }).click();
      await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
      await scan(page, "launch dialog in progress");
      await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
      await scan(page, "launch dialog ready");
    });

    test("environment snapshot dialogs", async ({ page, app }) => {
      await app.login("/environments/shop/snapshots");
      await page.getByRole("button", { name: "Restore before-migration" }).click();
      await expect(page.getByRole("dialog", { name: "Restore before-migration?" })).toBeVisible();
      await scan(page, "restore dialog");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Delete baseline" }).click();
      await expect(page.getByRole("dialog", { name: "Delete baseline?" })).toBeVisible();
      await scan(page, "delete dialog");
      await page.keyboard.press("Escape");
      await page.getByLabel("Name", { exact: true }).fill("baseline");
      await expect(page.getByLabel(/Replace it/)).toBeVisible();
      await scan(page, "replace offer");
    });

    test("terminal: kept shell, other sessions, the question and the end", async ({ page, app }) => {
      await app.login();
      await page.request.post("/__mock/webterm/create", {
        data: { env: "shop", machine: "web" },
      });
      await page.goto("/environments/shop/machines/web/terminal");
      await expect(page.getByText("Connected", { exact: true })).toBeVisible();
      await expect(
        page.getByRole("list", { name: "Other sessions on this machine" }).getByRole("listitem"),
      ).toHaveCount(1);
      await scan(page, "terminal with another session to pick up");
      await page.getByLabel("Terminal input").focus();
      await page.keyboard.type("vi");
      await page.keyboard.press("Enter");
      await expect
        .poll(async () =>
          (await (await page.request.post("/__mock/webterm/state")).json()).sessions.some(
            (x: { full_screen: boolean }) => x.full_screen,
          ),
        )
        .toBe(true);
      await page.getByRole("button", { name: "End session", exact: true }).click();
      await expect(page.getByRole("dialog", { name: "End this session?" })).toBeVisible();
      await scan(page, "end session question");
      await page.getByRole("dialog").getByRole("button", { name: "End session" }).click();
      await expect(page.getByRole("status", { name: "Session ended" })).toBeVisible();
      await scan(page, "terminal, session ended");
    });

    test("screens: a desktop from before the update, with the question", async ({ page, app }) => {
      await app.config({ desktop_outdated: true });
      await app.login();
      await openDesktop(page);
      await expect(page.getByRole("button", { name: "1 notice" })).toBeVisible();
      await scan(page, "live desktop with the button for its notice");
      await openNotices(page);
      await expect(page.getByRole("group", { name: "The desktop is out of date" })).toBeVisible();
      await scan(page, "live desktop with the out-of-date notice");
      await page.getByRole("button", { name: "Restart desktop" }).click();
      await expect(page.getByRole("dialog", { name: "Restart the desktop?" })).toBeVisible();
      await scan(page, "restart the desktop question");
      await page.keyboard.press("Escape");
      await page.reload(); // the session is closed as the page goes
      await expect(page.getByRole("group", { name: "The desktop is out of date" })).toBeVisible();
      await scan(page, "chooser with the out-of-date notice");
    });

    test("screens: viewer, apps, command, stop, take over", async ({ page, app, allow }) => {
      allow.console.push(/409/);
      await app.login();
      await page.request.post("/__mock/screen/missing", {
        data: { env: "shop", machine: "web" },
      });
      await page.goto("/environments/shop/machines/web/screen");
      await expect(page.getByRole("group", { name: "D-Bus is missing" })).toBeVisible();
      await scan(page, "chooser with the D-Bus notice");
      await openDesktop(page);
      await scan(page, "desktop screen with the button for the D-Bus notice");
      await openNotices(page);
      await expect(page.getByRole("group", { name: "D-Bus is missing" })).toBeVisible();
      await scan(page, "desktop screen with the D-Bus notice open");
      await page.request.post("/__mock/screen/missing", {
        data: { env: "shop", machine: "web", missing: false },
      });
      await page.goto("/environments/shop/machines/web/terminal");
      await expect(page.locator(".desktop-hint")).toBeVisible();
      await scan(page, "terminal with the desktop hint");
      await openDesktop(page);
      await scan(page, "desktop screen");
      // Windows: the list, one with the keyboard, a dialog under its window, a long and a hostile title, and a note about a close.
      const add = (w: object) =>
        page.request.post("/__mock/screen/window", {
          data: { env: "shop", machine: "web", ...w },
        });
      await add({
        title: "Documents",
        app: "firefox.desktop",
        app_id: "firefox",
      });
      await add({
        title: "report.txt " + "long ".repeat(40),
        app_id: "gedit",
        closes: "dialog",
      });
      await add({ title: "<b>bold</b>\u202eelif", app_id: "evil" });
      await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(3);
      await scan(page, "desktop screen with windows");
      await page.getByRole("button", { name: /^Close gedit: report/ }).click();
      await openNotices(page);
      await expect(page.getByRole("status", { name: "Last request" })).toContainText("may be asking something");
      await expect(page.getByRole("list", { name: /^Dialogs of gedit/ })).toBeVisible();
      await scan(page, "desktop screen with windows, a dialog and a note");
      await page.getByRole("switch", { name: "Clipboard" }).click();
      await scan(page, "desktop screen with the clipboard on");
      await page.getByRole("button", { name: "Apps" }).click();
      await expect(page.getByRole("dialog", { name: "Start an app" }).getByRole("listitem").first()).toBeVisible();
      await scan(page, "apps dialog");
      await page.getByLabel("Search apps").fill("zzz");
      await expect(page.getByText('No app matches "zzz".')).toBeVisible();
      await scan(page, "apps dialog without a match");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Run a command" }).click();
      await page.getByRole("button", { name: "Run", exact: true }).click();
      await expect(page.getByText("Give a command to run.")).toBeVisible();
      await scan(page, "run a command dialog with an error");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Stop desktop" }).click();
      await expect(page.getByRole("dialog", { name: "Stop the desktop?" })).toBeVisible();
      await scan(page, "stop desktop dialog");
      await page.keyboard.press("Escape");
      await page.reload(); // the session is closed as the page goes
      await expect(page.getByRole("button", { name: "Open the desktop" })).toBeVisible();
      await scan(page, "screen chooser, desktop running");
      // A virtual machine: both kinds, then the console held elsewhere.
      await page.request.post("/wei/1.0/environments/lab/:resume", {
        headers: {
          Authorization: `Bearer ${await page.evaluate(() => sessionStorage.getItem("wei.session")!)}`,
        },
        data: { machines: ["vm1"] },
      });
      await expect(async () => {
        await page.goto("/environments/lab/machines/vm1/screen");
        await expect(page.getByRole("radio", { name: /Console/ })).toBeEnabled({
          timeout: 1000,
        });
      }).toPass();
      await scan(page, "screen chooser, virtual machine");
      await page.request.post("/__mock/screen/hold-console", {
        data: { env: "lab", machine: "vm1" },
      });
      await page.getByRole("button", { name: "Open the console" }).click();
      await expect(page.getByRole("button", { name: "Take over the console" })).toBeVisible();
      await scan(page, "console in use");
      await page.getByRole("button", { name: "Take over the console" }).click();
      await expect(page.locator(".screen-status").getByText("Keys go to the machine now")).toBeVisible({
        timeout: 20_000,
      });
      await scan(page, "console screen");
      await page.request.post("/__mock/screen/close", {
        data: { env: "lab", machine: "vm1", reason: "the machine stopped" },
      });
      await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
      await scan(page, "screen closed");
    });

    test("screens: watching an AI client, the clipboard line, the end of a watch", async ({ page, app }) => {
      test.setTimeout(90_000);
      await app.login();
      const id = (
        (await (
          await page.request.post("/__mock/ai/screen", {
            data: { client: "Claude Code", kind: "desktop" },
          })
        ).json()) as { id: string }
      ).id;
      await page.request.post("/__mock/ai/screen-clipboard", {
        data: { id, ago_ms: 120_000 },
      });
      await page.goto("/environments/shop/machines/web/screen");
      await expect(page.getByRole("status", { name: "Screen state" })).toHaveText(/You're watching/, {
        timeout: 20_000,
      });
      await expect(page.getByLabel("Clipboard use")).toBeVisible({
        timeout: 15_000,
      });
      const add = (w: object) =>
        page.request.post("/__mock/screen/window", {
          data: { env: "shop", machine: "web", ...w },
        });
      await add({
        title: "Documents",
        app: "firefox.desktop",
        app_id: "firefox",
      });
      await add({ title: "report.txt " + "long ".repeat(40), app_id: "gedit" });
      await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2);
      await scan(page, "watching, with windows and the clipboard line");
      await page.request.post("/__mock/ai/screen-end", {
        data: { id, reason: "closed by the client" },
      });
      await expect(page.getByText("Claude Code has finished with the desktop.")).toBeVisible({ timeout: 10_000 });
      await scan(page, "the client has finished");
    });

    test("AI clients: list, live watch with the keyboard taken, end dialog", async ({ page, app }) => {
      await app.login();
      await page.request.post("/__mock/ai/session", { data: {} });
      await page.request.post("/__mock/ai/session", {
        data: {
          client: "Other client",
          machine: "db",
          state: "ended",
          reason: "idle for 30 minutes",
        },
      });
      await page.request.post("/__mock/ai/screen", {
        data: { width: 1280, height: 800 },
      });
      await page.request.post("/__mock/ai/screen", {
        data: {
          client: "Other client",
          machine: "db",
          kind: "console",
          state: "ended",
          reason: "a person took the console over",
        },
      });
      await page.goto("/ai");
      await expect(page.getByRole("table", { name: "Terminals held by AI clients" })).toBeVisible();
      await expect(page.getByRole("table", { name: "Screens held by AI clients" })).toBeVisible();
      await scan(page, "AI clients");
      await page.getByRole("link", { name: /^Watch Claude Code/ }).click();
      await expect(page.locator(".logbar .badge")).toHaveText("Watching");
      await expect(page.locator(".watchbox .xterm-rows")).toContainText("make test");
      await scan(page, "watching a terminal");
      await page.getByRole("button", { name: "Take over keyboard" }).click();
      await expect(page.getByRole("button", { name: "Give back" })).toBeVisible();
      await scan(page, "watching with the keyboard taken");
      await page.getByRole("button", { name: "End", exact: true }).click();
      await expect(page.getByRole("dialog", { name: "End this terminal?" })).toBeVisible();
      await scan(page, "end terminal dialog");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: /^End Claude Code's desktop of web/ }).click();
      await expect(page.getByRole("dialog", { name: "End this screen?" })).toBeVisible();
      await scan(page, "end screen dialog");
      await page.keyboard.press("Escape");
      await page.goto("/environments/shop");
      await expect(
        page.locator(".mrow", { hasText: "web" }).getByRole("link", { name: /AI client at work in web/ }),
      ).toBeVisible({ timeout: 10_000 });
      await scan(page, "environment with an AI client marker");
    });

    test("mobile with the menu drawer open", async ({ page, app }) => {
      await page.setViewportSize({ width: 360, height: 740 });
      await app.login();
      await scan(page, "mobile environments");
      await page.getByRole("button", { name: "Open navigation" }).click();
      await expect(page.getByRole("dialog")).toBeVisible();
      await scan(page, "mobile drawer");
    });
  });
}

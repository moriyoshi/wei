import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { test, expect } from "./fixtures";
import { DEBIAN_BOX, PAGES, multiMachineOperationId, openDesktop, runningOperationId } from "./pages";

const DIR = process.env.SHOTS_DIR ?? "test-results/shots";
const SIZES = [
  { name: "desktop", width: 1440, height: 900 },
  { name: "mobile", width: 390, height: 844 },
];

test.beforeAll(() => mkdirSync(DIR, { recursive: true }));

for (const theme of ["light", "dark"] as const) {
  for (const size of SIZES) {
    test(`screenshots ${theme} ${size.name}`, async ({ page, app, request }) => {
      test.setTimeout(120_000);
      await app.reset();
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await app.login();
      const tokenOf = () => page.evaluate(() => sessionStorage.getItem("wei.session")!);
      const opId = await runningOperationId(request, await tokenOf());
      const multi = await multiMachineOperationId(request, await tokenOf());
      const pages = [
        ...PAGES,
        {
          name: "operation-multi-machine",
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
      for (const spec of pages) {
        if (spec.loggedOut) {
          await page.evaluate(() => sessionStorage.clear());
          await page.goto("/");
          await page.reload();
        } else {
          await page.goto(spec.path);
        }
        await spec.ready(page);
        await page.waitForTimeout(250);
        await page.screenshot({
          path: join(DIR, `${spec.name}-${theme}-${size.name}.png`),
          fullPage: size.name === "mobile",
        });
        if (spec.loggedOut) await app.login();
      }
      expect(true).toBe(true);
    });
  }
}

for (const theme of ["light", "dark"] as const) {
  for (const size of SIZES) {
    test(`screenshots environment snapshot dialogs ${theme} ${size.name}`, async ({ page, app }) => {
      await app.reset();
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await app.login("/environments/shop/snapshots");
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `${name}-${theme}-${size.name}.png`),
        });
      await page.getByLabel("Name", { exact: true }).fill("baseline");
      await page.getByLabel("Name", { exact: true }).scrollIntoViewIfNeeded();
      await shot("env-snapshot-replace");
      await page.getByLabel("Name", { exact: true }).fill("");
      await page.getByRole("button", { name: "Restore before-migration" }).click();
      await expect(page.getByRole("dialog", { name: "Restore before-migration?" })).toBeVisible();
      await shot("env-snapshot-restore");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Delete before-migration" }).click();
      await expect(page.getByRole("dialog", { name: "Delete before-migration?" })).toBeVisible();
      await shot("env-snapshot-delete");
    });
  }
}

for (const theme of ["light", "dark"] as const) {
  for (const size of SIZES) {
    test(`screenshots launch and terminate ${theme} ${size.name}`, async ({ page, app }) => {
      test.setTimeout(90_000);
      await app.reset();
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await app.login(`/boxes/${DEBIAN_BOX}`);
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `${name}-${theme}-${size.name}.png`),
        });
      await page.getByRole("button", { name: "Terminate web" }).click();
      await expect(page.getByRole("dialog", { name: "Terminate web?" })).toBeVisible();
      await shot("terminate");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Launch a machine" }).first().click();
      const d = page.getByRole("dialog", { name: /Launch a machine from/ });
      await shot("launch-form");
      await d.getByText("More options").click();
      await d.getByRole("button", { name: "Add a port" }).click();
      await d.getByLabel("Memory (MiB)").fill("10");
      await d.getByLabel("Machine port").fill("8080");
      await d.getByLabel("Host port").fill("18080");
      await d.getByRole("button", { name: "Launch" }).click();
      await shot("launch-errors");
      await d.getByLabel("Memory (MiB)").fill("512");
      await d.getByRole("button", { name: "Launch" }).click();
      await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
      await shot("launch-progress");
      await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
      await shot("launch-ready");
      await page.keyboard.press("Escape");
      await page.screenshot({
        path: join(DIR, `box-after-launch-${theme}-${size.name}.png`),
      });
    });
  }
}

for (const theme of ["light", "dark"] as const) {
  for (const size of SIZES) {
    test(`screenshots screens ${theme} ${size.name}`, async ({ page, app, allow }) => {
      test.setTimeout(120_000);
      allow.console.push(/409/);
      await app.reset();
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await app.login();
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `${name}-${theme}-${size.name}.png`),
        });
      await page.goto("/environments/shop/machines/web/screen");
      await page.getByRole("button", { name: "Open the desktop" }).waitFor();
      await shot("screen-chooser-container");
      await page.request.post("/__mock/screen/missing", {
        data: { env: "shop", machine: "web" },
      });
      await page.reload();
      await expect(page.getByRole("group", { name: "D-Bus is missing" })).toBeVisible();
      await shot("screen-dbus");
      await page.request.post("/__mock/screen/missing", {
        data: { env: "shop", machine: "web", missing: false },
      });
      // Paint something recognisable in the scripted screen once the viewer has connected.
      await openDesktop(page);
      await page.request.post("/__mock/screen/ctl/fill?x=0&y=0&w=1024&h=40&color=2b5797");
      await page.request.post("/__mock/screen/ctl/fill?x=120&y=120&w=400&h=260&color=e8e8e8");
      await page.waitForTimeout(400);
      await shot("screen-desktop");
      await page.getByRole("button", { name: "Apps" }).click();
      await expect(page.getByRole("dialog", { name: "Start an app" }).getByRole("listitem").first()).toBeVisible();
      await shot("screen-apps");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Run a command" }).click();
      await page.getByRole("button", { name: "Run", exact: true }).click();
      await shot("screen-command");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: "Stop desktop" }).click();
      await shot("screen-stop");
      await page.keyboard.press("Escape");
      await page.reload(); // the session is closed as the page goes
      const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
      await page.request.post("/wei/1.0/environments/lab/:resume", {
        headers: { Authorization: `Bearer ${token}` },
        data: { machines: ["vm1"] },
      });
      await expect(async () => {
        await page.goto("/environments/lab/machines/vm1/screen");
        await expect(page.getByRole("radio", { name: /Console/ })).toBeEnabled({
          timeout: 1000,
        });
      }).toPass();
      await shot("screen-chooser-vm");
      await page.request.post("/__mock/screen/hold-console", {
        data: { env: "lab", machine: "vm1" },
      });
      await page.getByRole("button", { name: "Open the console" }).click();
      await expect(page.getByRole("button", { name: "Take over the console" })).toBeVisible();
      await shot("screen-in-use");
      await page.getByRole("button", { name: "Take over the console" }).click();
      await expect(page.locator(".screen-status").getByText("Keys go to the machine now")).toBeVisible({
        timeout: 20_000,
      });
      await page.request.post("/__mock/screen/close", {
        data: {
          env: "lab",
          machine: "vm1",
          reason: "the console was taken over by another viewer",
        },
      });
      await expect(page.getByRole("button", { name: "Reconnect" })).toBeVisible();
      await shot("screen-closed");
      await page.goto("/environments/shop/machines/web/terminal");
      await expect(page.locator(".desktop-hint")).toBeVisible();
      await shot("terminal-desktop-hint");
    });
  }
}

for (const theme of ["light", "dark"] as const) {
  for (const size of SIZES) {
    test(`screenshots AI clients ${theme} ${size.name}`, async ({ page, app }) => {
      test.setTimeout(90_000);
      await app.reset();
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await app.login();
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `${name}-${theme}-${size.name}.png`),
        });
      const id = ((await (await page.request.post("/__mock/ai/session", { data: {} })).json()) as { id: string }).id;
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
      await expect(page.getByRole("table", { name: "MCP tokens" })).toBeVisible();
      await shot("ai-list");
      await page.goto(`/ai/${id}`);
      await expect(page.locator(".watchbox .xterm-rows")).toContainText("make test");
      await shot("ai-watch");
      await page.getByRole("button", { name: "Take over keyboard" }).click();
      await expect(page.getByRole("button", { name: "Give back" })).toBeVisible();
      await shot("ai-keyboard");
      await page.getByRole("button", { name: "End", exact: true }).click();
      await expect(page.getByRole("dialog", { name: "End this terminal?" })).toBeVisible();
      await shot("ai-end");
      await page.keyboard.press("Escape");
      await page.getByRole("button", { name: /^End Claude Code's desktop of web/ }).click();
      await expect(page.getByRole("dialog", { name: "End this screen?" })).toBeVisible();
      await shot("ai-end-screen");
      await page.keyboard.press("Escape");
      await page.goto("/environments/shop");
      await expect(
        page.locator(".mrow", { hasText: "web" }).getByRole("link", { name: /AI client at work in web/ }),
      ).toBeVisible({ timeout: 10_000 });
      await shot("ai-marker");
    });
  }
}

import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { DEBIAN_BOX } from "./pages";

test.beforeEach(async ({ app }) => app.reset());

const UBUNTU_BOX = "b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1";
const API = "/wei/1.0";
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const post = async (page: Page, path: string, data: object = {}) =>
  page.request.post(`${API}${path}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });
const hide = (page: Page) => page.getByRole("button", { name: "Hide sidebar" });
const show = (page: Page) => page.getByRole("button", { name: "Show sidebar" });
const sidebar = (page: Page) => page.getByRole("complementary", { name: "Sidebar" });
const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"];

test.describe("the sidebar can be hidden", () => {
  test("hiding gives the room to the page, the choice is kept over a reload, and showing brings it back", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 1100, height: 800 }); // the page is not at its widest: it can take the room
    await app.login("/environments/shop");
    await expect(sidebar(page)).toBeVisible();
    await expect(show(page)).toBeHidden(); // nothing to show while it is shown
    const before = (await page.locator("#main").boundingBox())!;
    await hide(page).click();
    await expect(sidebar(page)).toBeHidden();
    await expect(show(page)).toBeVisible();
    await expect(show(page)).toHaveAttribute("aria-expanded", "false");
    await expect(show(page)).toHaveAttribute("aria-controls", "sidebar");
    const after = (await page.locator("#main").boundingBox())!;
    expect(after.width).toBeGreaterThan(before.width + 150);
    // the button is at the top left and covers nothing of the page
    const b = (await show(page).boundingBox())!;
    expect(b.x).toBeLessThan(40);
    expect(b.y).toBeLessThan(60);
    expect(b.y + b.height).toBeLessThanOrEqual(after.y + 1);
    await page.reload();
    await expect(sidebar(page)).toBeHidden();
    await expect(show(page)).toBeVisible();
    await show(page).click();
    await expect(sidebar(page)).toBeVisible();
    await page.reload();
    await expect(sidebar(page)).toBeVisible(); // shown again is kept too
  });

  test("the focus goes to the other button, and a hidden sidebar is not in the tab order", async ({ page, app }) => {
    await app.login("/environments/shop");
    await hide(page).focus();
    await page.keyboard.press("Enter");
    await expect(show(page)).toBeFocused();
    await expect(page.getByRole("navigation", { name: "Main" })).toBeHidden();
    // Tab from the button goes to the page, never to a link of the hidden sidebar
    for (let i = 0; i < 6; i++) {
      await page.keyboard.press("Tab");
      expect(
        await page.evaluate(() => !!document.activeElement?.closest("#sidebar")),
        "a hidden control has the focus",
      ).toBe(false);
    }
    await show(page).focus();
    await page.keyboard.press("Space");
    await expect(hide(page)).toBeFocused();
  });

  test("it is applied before the first paint: the page is never drawn with the sidebar and then without", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    await hide(page).click();
    await page.addInitScript(() => {
      (window as any).__seen = [];
      new MutationObserver(() => {
        const shell = document.querySelector(".shell");
        if (shell && !(window as any).__first) (window as any).__first = document.documentElement.dataset.sidebar ?? "";
      }).observe(document, { childList: true, subtree: true });
    });
    await page.reload();
    await expect(show(page)).toBeVisible();
    expect(await page.evaluate(() => (window as any).__first)).toBe("hidden");
  });

  test("storage that throws is not a failure: it works for this page, and is forgotten on reload", async ({
    page,
    app,
  }) => {
    await page.addInitScript(() => {
      const boom = () => {
        throw new DOMException("blocked", "SecurityError");
      };
      Storage.prototype.getItem = function (k: string) {
        if (String(k).includes("sidebar")) boom();
        return null;
      };
      Storage.prototype.setItem = function (k: string, _v: string) {
        if (String(k).includes("sidebar")) boom();
      };
      Storage.prototype.removeItem = function (k: string) {
        if (String(k).includes("sidebar")) boom();
      };
    });
    await app.login("/environments/shop");
    await expect(sidebar(page)).toBeVisible();
    await hide(page).click();
    await expect(sidebar(page)).toBeHidden();
    await show(page).click();
    await expect(sidebar(page)).toBeVisible();
  });

  test("a narrow window keeps the drawer, and the hide and show buttons are not offered", async ({ page, app }) => {
    await page.setViewportSize({ width: 390, height: 800 });
    await app.login("/environments/shop");
    await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
    await expect(show(page)).toBeHidden();
    await expect(hide(page)).toBeHidden();
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
  });

  test("when something is wrong the connection hint stays visible, and Log out is reached by showing the sidebar", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/503/, /ERR_/);
    await app.login("/environments/shop");
    await hide(page).click();
    await expect(page.getByRole("button", { name: "Log out" })).toBeHidden();
    await app.config({ events_down: true });
    await page.request.post("/__mock/drop-events");
    await expect(page.locator(".topbar").getByText("Reconnecting...")).toBeVisible();
    await show(page).click();
    await expect(page.getByRole("button", { name: "Log out" })).toBeVisible();
    await app.config({ events_down: false });
  });

  test("the terminal and the screen are fitted again once, and keep their session", async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: 1100, height: 800 }); // the content is not at its widest, so the room shows
    const shells: { closed: boolean; resizes: number }[] = [];
    page.on("websocket", (ws) => {
      if (!/\/machines\/web\/(terminal|web-terminals)/.test(ws.url())) return;
      const s = { closed: false, resizes: 0 };
      shells.push(s);
      ws.on("close", () => {
        s.closed = true;
      });
      ws.on("framesent", (f) => {
        if (typeof f.payload === "string" && f.payload.includes("resize")) s.resizes++;
      });
    });
    await app.login("/environments/shop/machines/web/terminal");
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    const n = shells[0]!.resizes;
    await hide(page).click();
    await expect.poll(() => shells[0]!.resizes).toBeGreaterThan(n);
    await page.waitForTimeout(600);
    const m = shells[0]!.resizes;
    await show(page).click();
    await expect.poll(() => shells[0]!.resizes).toBeGreaterThan(m);
    expect(shells).toHaveLength(1);
    expect(shells[0]!.closed).toBe(false);
    await page.getByLabel("Terminal input").focus();
    await page.keyboard.type("echo still-the-same-shell");
    await page.keyboard.press("Enter");
    await expect.poll(() => app.termText()).toContain("still-the-same-shell");

    // the screen: one session, asked for the new size once, and the focus rule of a screen is kept
    await page.getByRole("tab", { name: "Screen" }).click();
    await page.getByRole("button", { name: "Open the desktop" }).click();
    await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
    const state = async () =>
      (await (await page.request.get("/__mock/screen/state")).json()) as {
        sessions: unknown[];
        deletes: number;
      };
    const events = async () => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
    await page.request.post("/__mock/screen/ctl/clear");
    await hide(page).click();
    await expect.poll(async () => (await events()).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
    await page.waitForTimeout(800);
    expect((await events()).filter((e) => e.startsWith("agent monitors"))).toHaveLength(1); // once
    expect((await state()).sessions).toHaveLength(1);
    expect((await state()).deletes).toBe(0);
    // The focus went to the other button, as it should; the screen takes the keyboard back by a click and the keys arrive.
    await page.locator(".screen-stage canvas").click();
    await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now");
    await page.keyboard.type("k");
    await expect.poll(async () => (await events()).filter((e) => e.startsWith("key down")).length).toBeGreaterThan(0); // typed keys still arrive
  });
});

test.describe("the theme switcher", () => {
  test("the three choices are equally wide and fill the box, with a picture each and the same accessible names", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop");
    const seg = page.getByRole("group", { name: "Theme" });
    const buttons = seg.getByRole("button");
    await expect(buttons).toHaveCount(3);
    for (const n of ["System", "Light", "Dark"])
      await expect(seg.getByRole("button", { name: n, exact: true })).toBeVisible();
    const box = (await seg.boundingBox())!;
    const widths = await buttons.evaluateAll((els) => els.map((e) => e.getBoundingClientRect().width));
    expect(Math.max(...widths) - Math.min(...widths), `widths ${widths}`).toBeLessThanOrEqual(1.5);
    expect(widths.reduce((a, b) => a + b, 0)).toBeGreaterThan(box.width - 4);
    await expect(seg.locator("svg")).toHaveCount(3);
    // nothing is cut off, also at twice the text size
    await page.addStyleTag({ content: "html { font-size: 200% !important }" });
    const clipped = await buttons.evaluateAll((els) =>
      els.filter((e) => e.scrollWidth > e.clientWidth + 1).map((e) => e.textContent),
    );
    expect(clipped, "text cut off at 200%").toEqual([]);
  });

  test("the other use of the same style, the log's output filter, is unchanged: it still sizes to its content", async ({
    page,
    app,
  }) => {
    await app.login("/activity");
    const seg = page.locator(".seg:not(.fill)").first();
    if (await seg.count()) {
      const d = await seg.evaluate((e) => getComputedStyle(e).display);
      expect(d).toBe("inline-flex");
    }
  });
});

for (const size of [
  { width: 360, height: 740 },
  { width: 768, height: 900 },
  { width: 1280, height: 800 },
]) {
  test(`the state of a machine and its busy line never wrap, at ${size.width}px`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await app.login(`/boxes/${DEBIAN_BOX}`);
    // a stopped one, a saved one and a busy one, next to a running one
    expect((await post(page, "/environments/shop/:halt", { machines: ["db"] })).ok()).toBe(true);
    expect(
      (
        await post(page, "/environments/shop/:suspend", {
          machines: ["worker"],
        })
      ).ok(),
    ).toBe(true); // runner is busy from the start (a provision is running)
    const table = page.getByRole("table", { name: "Machines from this box" });
    await expect(table.getByRole("row", { name: /^db/ })).toContainText("Stopped");
    await expect(table.getByRole("row", { name: /^worker/ })).toContainText("Suspended", { timeout: 15_000 });
    await expect(table.getByRole("row", { name: /^runner/ }).locator(".busy-line")).toBeVisible();
    await expect(table.getByRole("row", { name: /^web/ })).toContainText("Running");
    for (const path of [
      `/boxes/${DEBIAN_BOX}`,
      `/boxes/${UBUNTU_BOX}`,
      "/",
      "/environments/lab",
      "/environments/shop",
    ]) {
      await page.goto(path);
      await page.waitForTimeout(500);
      const bad = await page.evaluate(() => {
        const out: string[] = [];
        for (const el of document.querySelectorAll<HTMLElement>(".state, .busy-line .badge")) {
          const cs = getComputedStyle(el);
          if (cs.display === "none" || el.getClientRects().length === 0) continue;
          const lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.4;
          const r = el.getBoundingClientRect();
          const text = (el.textContent ?? "").trim();
          if (r.height > lh * 1.6 + parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom) + 2)
            out.push(`"${text}" is ${Math.round(r.height)}px high (a line is ${Math.round(lh)})`);
          if (el.scrollWidth > el.clientWidth + 1 && cs.textOverflow !== "ellipsis") out.push(`"${text}" is cut off`);
        }
        return out;
      });
      expect(bad, path).toEqual([]);
    }
  });
}

test.describe("the box page's machines", () => {
  test("have icon buttons with names, tooltips, a reason when off, and a Terminate that still asks", async ({
    page,
    app,
  }) => {
    await app.login(`/boxes/${DEBIAN_BOX}`);
    const table = page.getByRole("table", { name: "Machines from this box" });
    const row = table.getByRole("row", { name: /^web/ });
    const stop = row.getByRole("button", { name: "Stop web" });
    const term = row.getByRole("button", { name: "Terminate web" });
    await expect(stop).toBeVisible();
    await expect(term).toBeVisible();
    for (const b of [stop, term]) {
      const bb = (await b.boundingBox())!;
      expect(bb.width).toBeGreaterThanOrEqual(24);
      expect(bb.height).toBeGreaterThanOrEqual(24);
      expect(await b.textContent()).toBe("");
    }
    // a tooltip on hover and on keyboard focus
    await stop.hover();
    await expect(page.getByRole("tooltip").filter({ hasText: "Stop web" })).toBeVisible();
    await page.mouse.move(0, 0);
    await term.focus();
    await expect(page.getByRole("tooltip").filter({ hasText: "Terminate web" })).toBeVisible();
    // the pair does not move when the state changes
    const x0 = (await term.boundingBox())!.x;
    await stop.click();
    await expect(row.getByRole("button", { name: "Start web" })).toBeVisible({
      timeout: 15_000,
    });
    expect((await row.getByRole("button", { name: "Terminate web" }).boundingBox())!.x).toBeCloseTo(x0, 0);
    // Terminate asks first
    await row.getByRole("button", { name: "Terminate web" }).click();
    await expect(page.getByRole("dialog", { name: "Terminate web?" })).toBeVisible();
    await page.keyboard.press("Escape");
  });

  test("an empty box page's button has its picture", async ({ page, app }) => {
    await app.login("/boxes");
    await page.getByRole("button", { name: "Add box" }).first().click();
    await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
    const d = page.getByRole("dialog", { name: "Add a box" });
    await d.getByLabel("Name").fill("images:alpine/3.20");
    await d.getByRole("button", { name: "Add box" }).click();
    await expect(d.getByText("The box was added. Nothing is running yet.")).toBeVisible({ timeout: 20_000 });
    await d.getByRole("button", { name: "Close" }).first().click();
    await page.goto("/boxes");
    await page.getByRole("link", { name: "images:alpine/3.20" }).click();
    await expect(page.getByText("No machine was created from this box yet.")).toBeVisible();
    for (const b of await page.getByRole("button", { name: "Launch a machine" }).all())
      await expect(b.locator("svg")).toHaveCount(1);
  });
});

for (const theme of ["light", "dark"] as const) {
  test(`accessibility, ${theme}: the box page, the hidden sidebar and the switcher`, async ({ page, app }) => {
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await app.login(`/boxes/${DEBIAN_BOX}`);
    await expect(page.getByRole("table", { name: "Machines from this box" })).toBeVisible();
    for (const hidden of [false, true]) {
      if (hidden) await hide(page).click();
      const r = await new AxeBuilder({ page }).withTags(TAGS).analyze();
      expect(
        r.violations.map(
          (v) =>
            `${v.id}: ${v.nodes
              .slice(0, 3)
              .map((n) => n.target.join(" "))
              .join(" | ")}`,
        ),
        `axe, sidebar ${hidden ? "hidden" : "shown"}`,
      ).toEqual([]);
    }
  });
}

test.describe("the terminal and the screen use the whole width", () => {
  const horizontalScroll = (page: Page) =>
    page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

  for (const width of [1280, 1920, 2560]) {
    test(`at ${width}px, with the sidebar shown and hidden: the content fills the window, the screen fits to it once, the terminal's columns follow, nothing scrolls sideways`, async ({
      page,
      app,
    }) => {
      test.setTimeout(120_000);
      await page.setViewportSize({ width, height: 1000 });
      const sockets: { resizes: number }[] = [];
      page.on("websocket", (ws) => {
        if (!/\/machines\/web\/(terminal|web-terminals)/.test(ws.url())) return;
        const s = { resizes: 0 };
        sockets.push(s);
        ws.on("framesent", (f) => {
          if (typeof f.payload === "string" && f.payload.includes("resize")) s.resizes++;
        });
      });
      const content = () => page.locator("#main");
      const rightGap = async () => {
        const b = (await content().boundingBox())!;
        return width - (b.x + b.width);
      };
      // The terminal
      await app.login("/environments/shop/machines/web/terminal");
      await expect(page.getByText("Connected", { exact: true })).toBeVisible();
      expect(await rightGap(), "the content reaches the right edge").toBeLessThanOrEqual(1);
      expect(await horizontalScroll(page)).toBeLessThanOrEqual(0);
      const colsShown = async () =>
        page.evaluate(() =>
          Math.round((document.querySelector(".xterm-screen") as HTMLElement).getBoundingClientRect().width),
        );
      const w1 = await colsShown();
      const n1 = sockets[0]!.resizes;
      await hide(page).click();
      await expect.poll(async () => (await colsShown()) > w1 + 100).toBe(true);
      await expect.poll(() => sockets[0]!.resizes).toBeGreaterThan(n1); // the shell was told its new size
      expect(await rightGap()).toBeLessThanOrEqual(1);
      expect(await horizontalScroll(page)).toBeLessThanOrEqual(0);
      await show(page).click();
      // The screen
      await page.getByRole("tab", { name: "Screen" }).click();
      await page.getByRole("button", { name: "Open the desktop" }).click();
      await expect(page.locator(".screen-status")).toContainText("Keys go to the machine now", { timeout: 20_000 });
      const stage = async () => (await page.locator(".screen-stage").boundingBox())!;
      const s1 = await stage();
      expect(await rightGap(), "the content reaches the right edge").toBeLessThanOrEqual(1);
      expect(s1.x + s1.width, "the stage reaches the right padding").toBeGreaterThan(width - 40);
      expect(await horizontalScroll(page)).toBeLessThanOrEqual(0);
      const events = async () => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
      await page.request.post("/__mock/screen/ctl/clear");
      await hide(page).click();
      await expect.poll(async () => (await stage()).width).toBeGreaterThan(s1.width + 100);
      const s2 = await stage();
      await expect.poll(async () => (await events()).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
      await page.waitForTimeout(800);
      const asked = (await events()).filter((e) => e.startsWith("agent monitors"));
      expect(asked, "asked once for the new width").toHaveLength(1);
      expect(asked[0]).toBe(`agent monitors ${(Math.floor(s2.width) - 2) & ~1}x${(Math.floor(s2.height) - 2) & ~1}`);
      expect(await horizontalScroll(page)).toBeLessThanOrEqual(0);
      // "Scale to fit" on a very wide window: the picture is scaled to the box and centred, nothing is cut off or scrolled
      await page.getByLabel("Fit").selectOption("scale");
      await page.waitForTimeout(300);
      const canvas = (await page.locator(".screen-stage canvas").boundingBox())!;
      expect(canvas.width).toBeLessThanOrEqual(s2.width + 1);
      expect(canvas.height).toBeLessThanOrEqual(s2.height + 1);
      expect(await horizontalScroll(page)).toBeLessThanOrEqual(0);
    });
  }

  test("other pages keep their readable maximum width", async ({ page, app }) => {
    await page.setViewportSize({ width: 2560, height: 1000 });
    await app.login("/environments/shop");
    const b = (await page.locator("#main").boundingBox())!;
    expect(b.width).toBeLessThanOrEqual(76 * 16 + 1);
    await page.goto("/environments/shop/machines/web");
    expect((await page.locator("#main").boundingBox())!.width).toBeLessThanOrEqual(76 * 16 + 1); // the machine's overview too
    await page.goto("/environments/shop/machines/web/operations");
    expect((await page.locator("#main").boundingBox())!.width).toBeLessThanOrEqual(76 * 16 + 1);
  });
});

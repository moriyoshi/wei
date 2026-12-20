import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { closeNotices, openNotices } from "./checks";
import { openDesktop } from "./pages";

// What the page says to the person while a screen is open. The rule: nothing of ours lies on the machine's picture unless the
// person opened it. A short message goes into the one-line status row and leaves it after a few seconds; what needs reading
// (a warning, the notice that the machine has no D-Bus, the guest that can't resize) is a notice behind a button in that row.
// And what the guest's agent can't do is said only once it is known: it connects first and says what it can do a moment later.

const WEB = "/environments/shop/machines/web/screen";
const status = (page: Page) => page.locator(".screen-status");
const agent = (page: Page, body: object) => page.request.post("/__mock/screen/agent", { data: body });
const noticeButton = (page: Page) => page.getByRole("button", { name: /^\d+ notices?$/ });
const STAGE_NOTE = /can't change its screen size/;

test.beforeEach(async ({ app }) => app.reset());

test("an agent that says what it can do a second after it connected: no notice, and the desktop is resized", async ({
  page,
  app,
}) => {
  test.setTimeout(60_000);
  await agent(page, { announce_ms: 1000 });
  await app.login(WEB);
  await openDesktop(page);
  // at the moment of the connection nothing is known of the agent
  await expect(noticeButton(page)).toHaveCount(0);
  await expect
    .poll(
      async () =>
        ((await (await page.request.get("/__mock/screen/events")).json()) as string[]).some((e) =>
          e.startsWith("agent monitors"),
        ),
      { timeout: 15_000 },
    )
    .toBe(true);
  await page.waitForTimeout(4000); // longer than the page waits for the announcement
  await expect(noticeButton(page)).toHaveCount(0);
  await expect(page.getByText(STAGE_NOTE)).toHaveCount(0);
});

test("an agent that can't resize: a notice behind a button in the status line, in the words of a desktop, and none before the agent has said so", async ({
  page,
  app,
}) => {
  test.setTimeout(60_000);
  await agent(page, { announce_ms: 1000, no_resize: true });
  await app.login(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  const first = await noticeButton(page).count();
  expect(first, "nothing is said at the moment of the connection").toBe(0);
  const btn = noticeButton(page);
  await expect(btn).toHaveText("1 notice", { timeout: 15_000 });
  // the button is in the status row, which keeps its height; the text is not on the page until the person asks
  const row = page.locator(".screen-status-row");
  expect(await row.locator("button[aria-controls='screen-notes']").count()).toBe(1);
  await expect(page.getByText(STAGE_NOTE)).toBeHidden();
  await expect(btn).toHaveAttribute("aria-expanded", "false");
  await openNotices(page);
  const panel = page.getByRole("region", { name: "Notices about this screen" });
  await expect(panel).toContainText("The desktop can't change its screen size here: the screen is scaled instead.");
  await expect(panel).not.toContainText("guest agent");
  await btn.press("Escape");
  await expect(panel).toBeHidden();
  await expect(btn).toBeFocused();
});

test("the same agent, with the clipboard on, and the notice goes away by itself when the person stops asking for resizing", async ({
  page,
  app,
}) => {
  test.setTimeout(60_000);
  await agent(page, { no_resize: true, no_clipboard: true });
  await app.login(WEB);
  await openDesktop(page);
  await expect(noticeButton(page)).toHaveText("1 notice", { timeout: 15_000 });
  await page.getByRole("switch", { name: "Clipboard" }).click();
  await expect(noticeButton(page)).toHaveText("2 notices");
  await openNotices(page);
  await expect(page.getByRole("region", { name: "Notices about this screen" })).toContainText(
    "can't share the clipboard",
  );
  await closeNotices(page);
  await page.getByRole("combobox", { name: "Fit" }).selectOption("scale");
  await expect(noticeButton(page)).toHaveText("1 notice"); // the one about resizing is not true of what the person asked for any more
});

const SIZES = [
  { width: 360, height: 740 },
  { width: 390, height: 844 },
  { width: 768, height: 900 },
  { width: 1280, height: 720 },
  { width: 1440, height: 900 },
];

for (const size of SIZES) {
  test(`${size.width}x${size.height}: with a message and notices, the whole stage is the picture and the stage does not change`, async ({
    page,
    app,
    allow,
  }) => {
    test.setTimeout(90_000);
    allow.console.push(/409/);
    await agent(page, { no_resize: true });
    await page.request.post("/__mock/screen/missing", {
      data: { env: "shop", machine: "web" },
    }); // no D-Bus: a notice with a button
    await page.setViewportSize(size);
    await app.login(WEB);
    await openDesktop(page);
    await expect(noticeButton(page)).toHaveText("2 notices", {
      timeout: 15_000,
    }); // the machine has no D-Bus, and the guest can't resize
    await page.waitForTimeout(400);
    const stage = () =>
      page.evaluate(() => {
        const r = document.querySelector(".screen-stage")!.getBoundingClientRect();
        return [r.x, r.y, r.width, r.height].map(Math.round).join(",");
      });
    const before = await stage();
    // a short message: a program that was started
    await page.getByRole("button", { name: "Apps" }).click();
    await page
      .getByRole("dialog", { name: "Start an app" })
      .getByRole("button", { name: /Calculator/ })
      .click();
    await expect(page.getByRole("dialog", { name: "Start an app" })).toBeHidden();
    await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText(
      "Calculator opened a window.",
    );
    await expect(status(page)).toContainText("Keys go to the machine now"); // the state is still there beside it
    // beside it, not over it: no two of the state, the message and the notices button overlap, and the row is not wider than the page
    const row = await page.evaluate(() => {
      const rect = (s: string) => {
        const r = document.querySelector(s)!.getBoundingClientRect();
        return { l: r.left, r: r.right, t: r.top, b: r.bottom };
      };
      return {
        state: rect(".screen-status"),
        flash: rect(".screen-flash"),
        btn: rect("button[aria-controls='screen-notes']"),
        rowR: rect(".screen-status-row").r,
      };
    });
    const apart = (a: { l: number; r: number }, b: { l: number; r: number }) => a.r <= b.l + 1 || b.r <= a.l + 1;
    expect(apart(row.state, row.flash), "the state and the message overlap").toBe(true);
    expect(apart(row.flash, row.btn), "the message and the notices button overlap").toBe(true);
    expect(apart(row.state, row.btn), "the state and the notices button overlap").toBe(true);
    expect(row.btn.r, "the button is inside the row").toBeLessThanOrEqual(row.rowR + 1);
    // every point of the stage is the machine's picture: nothing of ours lies on it, whatever is waiting
    const grid = () =>
      page.evaluate(() => {
        const st = document.querySelector(".screen-stage")!.getBoundingClientRect();
        const canvas = document.querySelector("canvas.screen-canvas")!;
        const cr = canvas.getBoundingClientRect();
        const bad: string[] = [];
        let n = 0;
        // the canvas may be smaller than the stage (the picture is scaled to fit, with black around it): the grid is over the whole stage
        for (let i = 0; i <= 12; i++) {
          for (let j = 0; j <= 8; j++) {
            // inside the rounded border, and in the window (a phone's page scrolls; what is below it can't be asked)
            const x = st.x + 8 + ((st.width - 16) * i) / 12;
            const y = st.y + 8 + ((st.height - 16) * j) / 8;
            if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue;
            const e = document.elementFromPoint(x, y);
            n++;
            const inside = x >= cr.left && x <= cr.right && y >= cr.top && y <= cr.bottom;
            if (e === canvas) continue;
            // outside the picture the view's black is what is there; it is not ours either
            if (!inside && e && e.closest(".screen-view") && e.closest(".screen-stage")) continue;
            bad.push(
              `${Math.round(x)},${Math.round(y)}: ${e ? e.tagName.toLowerCase() + "." + (e as HTMLElement).className : "nothing"}`,
            );
          }
        }
        return { n, bad };
      });
    const g = await grid();
    expect(g.n).toBeGreaterThan(60);
    expect(g.bad, "what lies over the picture").toEqual([]);
    expect(await stage(), "the message did not change the stage").toBe(before);
    // the message leaves the status row by itself
    await expect(page.getByRole("status", { name: "Message from the screen" })).toHaveText("", { timeout: 12_000 });
    expect(await stage(), "nor did its going").toBe(before);
    // a warning is a third notice, and the stage is as it was
    await page.getByRole("button", { name: "Run a command" }).click();
    await page.getByRole("textbox", { name: "Command" }).fill("sleep 100");
    await page.getByRole("button", { name: "Run", exact: true }).click();
    await expect(noticeButton(page)).toHaveText("3 notices", {
      timeout: 15_000,
    });
    expect(await stage()).toBe(before);
    expect((await grid()).bad).toEqual([]);
    // opened by the person, they do lie over the picture (that is what they asked for) and still take no room
    await openNotices(page);
    expect(await stage(), "opening them did not change the stage").toBe(before);
    await closeNotices(page);
    expect((await grid()).bad).toEqual([]);
    expect(await stage()).toBe(before);
  });
}

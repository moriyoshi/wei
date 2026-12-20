import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The Performance panel's arrival timing: where a gap in the picture first shows. The scripted SPICE server stands for the machine
// (QEMU), the mock daemon times the display channel as the real one does and can hold data back in its relay or after it, and the
// page times what reaches the browser. Each test makes one kind of gap and checks the panel's verdict and the numbers behind it.

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web/screen";
const ctl = (page: Page, path: string, query = "") => page.request.post(`/__mock/screen/ctl/${path}${query}`);
const mock = (page: Page, path: string, body: object) => page.request.post(`/__mock/screen/${path}`, { data: body });
const status = (page: Page) => page.locator(".screen-status");
const panel = (page: Page) => page.getByRole("region", { name: "Performance of this screen" });

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await page.waitForTimeout(500);
}

/** The machine draws a small change every 10 ms, 150 times; after every `gapEvery`th one it says nothing for `gapMs`. */
async function draw(page: Page, o: { gapEvery?: number; gapMs?: number } = {}) {
  for (let i = 0; i < 150; i++) {
    await ctl(page, "paint", `?x=${(i * 7) % 900}&y=${(i * 5) % 700}&w=40&h=30&color=${i % 2 ? "ff0000" : "0000ff"}`);
    await page.waitForTimeout(o.gapEvery && i % o.gapEvery === o.gapEvery - 1 ? (o.gapMs ?? 0) : 10);
  }
}

async function scenario(
  page: Page,
  app: { login: (p: string) => Promise<void> },
  o: {
    inject?: { where: string; stall_ms: number; every: number };
    gapEvery?: number;
    gapMs?: number;
  },
) {
  await mock(page, "relay", o.inject ?? {});
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Performance" }).click();
  await expect(panel(page)).toContainText("Frames a second", {
    timeout: 10_000,
  });
  await draw(page, o); // the first requests have started both timings
  await page.getByRole("button", { name: "Start over" }).click();
  await draw(page, o);
}

const verdict = (page: Page) => panel(page).locator(".note[data-verdict]");
const row = (page: Page, name: string) =>
  panel(page).locator("dt", { hasText: name }).locator("xpath=following-sibling::dd[1]");

test("steady drawing arrives evenly: no gaps, and the panel says so", async ({ page, app }) => {
  await scenario(page, app, {});
  await expect(verdict(page)).toHaveAttribute("data-verdict", "even", {
    timeout: 15_000,
  });
  await expect(verdict(page)).toContainText("No gaps over 50 ms");
  await expect(row(page, "Browser: arriving")).toContainText("draw");
  await expect(row(page, "Daemon: from the machine")).toContainText("chunks");
});

test("a gap at the machine shows in the daemon's waits, and the verdict is the machine", async ({ page, app }) => {
  await scenario(page, app, { gapEvery: 8, gapMs: 120 });
  await expect(verdict(page)).toHaveAttribute("data-verdict", "machine", {
    timeout: 15_000,
  });
  await expect(verdict(page)).toContainText("From the machine");
  // both ends see the gaps: the browser's count of gaps over 50 ms is not zero, nor is the daemon's
  await expect(row(page, "Browser: gaps over")).not.toHaveText(/^\d+ \/ 0 \//);
  await expect(row(page, "Daemon: waits over")).not.toHaveText(/^\d+ \/ 0 \//);
});

test("a stall in the daemon's relay shows as relay delay, and the verdict is the daemon", async ({ page, app }) => {
  await scenario(page, app, {
    inject: { where: "relay", stall_ms: 100, every: 8 },
  });
  await expect(verdict(page)).toHaveAttribute("data-verdict", "daemon", {
    timeout: 15_000,
  });
  await expect(verdict(page)).toContainText("In the daemon");
  await expect(row(page, "Daemon: waits over")).toHaveText(/^\d+ \/ 0 \/ 0/);
  await expect(row(page, "Daemon: relay delay")).toContainText("slow writes");
  await expect(row(page, "Daemon: relay delay")).not.toContainText(" 0 slow writes");
});

test("a stall after the daemon is seen only by the browser, and the verdict is the network", async ({ page, app }) => {
  await scenario(page, app, {
    inject: { where: "network", stall_ms: 100, every: 8 },
  });
  await expect(verdict(page)).toHaveAttribute("data-verdict", "network", {
    timeout: 15_000,
  });
  await expect(verdict(page)).toContainText("After the daemon");
  await expect(row(page, "Daemon: waits over")).toHaveText(/^\d+ \/ 0 \/ 0/);
  await expect(row(page, "Daemon: relay delay")).toContainText(" 0 slow writes");
  await expect(row(page, "Browser: gaps over")).not.toHaveText(/^\d+ \/ 0 \//);
});

test("nothing is timed while the panel is shut, and the daemon is not asked", async ({ page, app }) => {
  await mock(page, "relay", {});
  await app.login(WEB);
  const state = async () =>
    (await (await page.request.get("/__mock/screen/state")).json()) as {
      statsAsked: number;
    };
  const before = (await state()).statsAsked; // the mock counts across tests
  await openDesktop(page);
  await draw(page);
  expect((await state()).statsAsked, "asked while the panel was shut").toBe(before);
  await page.getByRole("button", { name: "Performance" }).click();
  await expect.poll(async () => (await state()).statsAsked, { timeout: 10_000 }).toBeGreaterThan(before);
  await page.getByRole("button", { name: "Close the performance numbers" }).click();
  const asked = (await state()).statsAsked;
  await page.waitForTimeout(2500);
  expect((await state()).statsAsked).toBe(asked);
});

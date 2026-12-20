import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { openDesktop } from "./pages";

// The machine's sound in the screen viewer: off until the person turns it on (a browser plays only after a press), and said
// plainly when the machine has no sound device.

const WEB = "/environments/shop/machines/web/screen";
const agent = (page: Page, body: object) => page.request.post("/__mock/screen/agent", { data: body });
const ctl = (page: Page, q: string) => page.request.post(`/__mock/screen/ctl/audio?${q}`);
const events = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
const soundButton = (page: Page) => page.getByRole("switch", { name: /^Sound/ });
const counter = (page: Page, name: string) =>
  page.locator("canvas.screen-canvas").evaluate((c, n) => Number((c as HTMLCanvasElement).dataset[n] ?? 0), name);

test.beforeEach(async ({ app }) => app.reset());

test("a machine with no sound device: the switch says so, and the page gives the reason", async ({ page, app }) => {
  await app.login(WEB);
  await openDesktop(page);
  const b = soundButton(page);
  await expect(b).toHaveAttribute("aria-disabled", "true");
  await expect(b).toHaveAttribute("aria-label", "Sound none");
  await b.click({ force: true }); // it is aria-disabled: pressing it says why
  await expect(page.getByText("No sound device in this machine.")).toBeVisible();
  await expect(page.getByText(/own sound server/)).toBeVisible();
  expect((await events(page)).some((e) => e.startsWith("channel playback"))).toBe(false);
});

test("sound is off by default, asks the machine for nothing until it is turned on, and reaches the worklet", async ({
  page,
  app,
}) => {
  test.setTimeout(60_000);
  await agent(page, { audio: true });
  await app.login(WEB);
  await openDesktop(page);
  const b = soundButton(page);
  await expect(b).toHaveAttribute("aria-checked", "false");
  await expect(b).toHaveAttribute("aria-label", "Sound off");
  await page.waitForTimeout(500);
  expect((await events(page)).some((e) => e.startsWith("channel playback"))).toBe(false);

  await b.click();
  await expect(b).toHaveAttribute("aria-checked", "true");
  await expect(b).toHaveAttribute("aria-label", "Sound on");
  await expect.poll(async () => (await events(page)).some((e) => e.startsWith("channel playback linked"))).toBe(true);
  await ctl(page, "do=start&channels=2&rate=48000");
  // a tone, in 20 ms packets, as a machine plays: 1.5 s of it
  for (let i = 0; i < 75; i++) {
    await ctl(page, "do=tone&ms=20&hz=440");
    await page.waitForTimeout(20);
  }
  await expect.poll(() => counter(page, "soundReceived"), { timeout: 10_000 }).toBeGreaterThan(48000);
  await expect.poll(() => counter(page, "soundPlayed"), { timeout: 10_000 }).toBeGreaterThan(24000);

  // turning it off closes the machine's channel
  await b.click();
  await expect(b).toHaveAttribute("aria-checked", "false");
  await expect.poll(async () => (await events(page)).some((e) => e.startsWith("channel playback closed"))).toBe(true);
});

test("the volume and the mute are kept in this browser, and sound is off again in the next session", async ({
  page,
  app,
}) => {
  await agent(page, { audio: true });
  await app.login(WEB);
  await openDesktop(page);
  await soundButton(page).hover();
  const vol = page.getByRole("slider", { name: "Sound volume" });
  await vol.fill("30");
  await page.getByRole("checkbox", { name: "Mute" }).check({ force: true });
  await page.reload();
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await page.locator(".screen-status").getByText("Keys go to the machine now").waitFor({ timeout: 20_000 });
  const saved = JSON.parse((await page.evaluate(() => localStorage.getItem("wei.sound"))) ?? "{}");
  expect(saved).toEqual({ volume: 0.3, muted: true });
  await expect(soundButton(page)).toHaveAttribute("aria-checked", "false");
});

test("the speaker button and the Mute box agree: muted shows the crossed-out speaker, and turning sound on lifts the mute", async ({
  page,
  app,
}) => {
  await agent(page, { audio: true });
  await app.login(WEB);
  await openDesktop(page);
  const b = soundButton(page);
  await b.click();
  await expect(b).toHaveAttribute("aria-label", "Sound on");
  await expect(b).toHaveClass(/sound-on/);
  const mute = page.getByRole("checkbox", { name: "Mute" });
  await mute.check({ force: true });
  await expect(b).toHaveAttribute("aria-label", "Sound on, muted");
  await expect(b).toHaveAttribute("aria-checked", "true");
  await expect(b).not.toHaveClass(/sound-on/);
  await mute.uncheck({ force: true });
  await expect(b).toHaveAttribute("aria-label", "Sound on");

  // muted, then off; turning it on again means "let me hear it"
  await mute.check({ force: true });
  await b.click();
  await expect(b).toHaveAttribute("aria-label", "Sound off");
  await b.click();
  await expect(b).toHaveAttribute("aria-label", "Sound on");
  await expect(mute).not.toBeChecked();
});

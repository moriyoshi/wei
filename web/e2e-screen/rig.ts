import { test as baseTest, expect, type Page } from "@playwright/test";

/** Everything the page reports, and everything the scripted guest saw. */
export class Rig {
  /** Every URL the page and its worker asked for. */
  requests: string[] = [];
  constructor(
    readonly page: Page,
    /** The origin of the test server, without a trailing slash. */
    readonly base: string,
  ) {
    page.on("request", (r) => this.requests.push(r.url()));
  }
  async open(params: Record<string, string> = {}) {
    const q = new URLSearchParams({ url: "/screens/1/channel?ticket=T1", ...params });
    await this.ctl("clear");
    await this.page.goto(`${this.base}/#${q}`);
    await this.page.reload(); // a fresh worker for every hash
  }
  async ctl(path: string, body?: string) {
    const r = await this.page.request.post(`${this.base}/ctl/${path}`, { data: body });
    expect(r.status(), `ctl/${path}`).toBe(204);
  }
  async events(): Promise<string[]> {
    return (await this.page.request.get(`${this.base}/ctl/events`)).json();
  }
  /** Waits for an event starting with prefix, at or after index `from`. */
  async event(prefix: string, from = 0): Promise<string> {
    let found = "";
    await expect
      .poll(async () => (found = (await this.events()).slice(from).find((e) => e.startsWith(prefix)) ?? ""), {
        message: `event "${prefix}"`,
      })
      .not.toBe("");
    return found;
  }
  async count() {
    return (await this.events()).length;
  }
  states() {
    return this.page.evaluate(() => (window as any).__screen.states as any[]);
  }
  async connected() {
    await expect.poll(async () => (await this.states()).at(-1)?.state).toBe("connected");
    await expect.poll(async () => (await this.stats()).width).toBeGreaterThan(0);
  }
  stats() {
    return this.page.evaluate(() => (window as any).__screen.handle.stats());
  }
  notices() {
    return this.page.evaluate(() => (window as any).__screen.notices as string[]);
  }
  canvas() {
    return this.page.locator("canvas.screen-canvas");
  }
  /** The colour of a guest pixel, read from a screenshot of the screen. */
  async pixel(x: number, y: number): Promise<number[]> {
    return this.page.evaluate(
      async ([x, y]) => {
        const blob = await (window as any).__screen.handle.screenshot();
        const bmp = await createImageBitmap(blob);
        const c = new OffscreenCanvas(bmp.width, bmp.height);
        const g = c.getContext("2d")!;
        g.drawImage(bmp, 0, 0);
        return Array.from(g.getImageData(x!, y!, 1, 1).data).slice(0, 3);
      },
      [x, y],
    );
  }
  async waitPixel(x: number, y: number, rgb: number[]) {
    await expect.poll(() => this.pixel(x, y)).toEqual(rgb);
  }
  /** What "Type in the screen" does: the screen takes the keyboard and holds it until the person leaves. */
  async holdKeyboard() {
    await this.page.evaluate(() => (window as any).__screen.handle.focus());
  }
  async focus() {
    await this.canvas().focus();
  }
}

/** A Playwright `test` with a `rig` fixture that also fails a test on CSP violations and console errors. */
export function testWith(base: (title?: string) => string) {
  return baseTest.extend<{ rig: Rig; variant: string }>({
    variant: ["default", { option: true }],
    rig: async ({ page, variant }, use) => {
      const problems: string[] = [];
      await page.addInitScript(() => {
        (window as any).__csp = [];
        document.addEventListener("securitypolicyviolation", (e) =>
          (window as any).__csp.push(`${e.violatedDirective} ${e.blockedURI}`),
        );
      });
      page.on("console", (m) => {
        if (process.env.SCREEN_DEBUG) console.log(`console ${m.type()}: ${m.text()}`);
        if (m.type() === "error" || m.type() === "warning") problems.push(`console ${m.type()}: ${m.text()}`);
      });
      page.on("worker", (w) => {
        if (process.env.SCREEN_DEBUG) console.log(`worker started ${w.url()}`);
      });
      page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
      const rig = new Rig(page, base(variant));
      await use(rig);
      const csp: string[] = await page.evaluate(() => (window as any).__csp ?? []).catch(() => []);
      expect(csp, "CSP violations").toEqual([]);
      expect(
        problems.filter((p) => !/WebSocket|ERR_/.test(p)),
        "console errors",
      ).toEqual([]);
    },
  });
}

export const US_KEYS: Record<string, { code: string; shift?: boolean }> = {
  " ": { code: "Space" },
  "-": { code: "Minus" },
  "=": { code: "Equal" },
  ".": { code: "Period" },
  ",": { code: "Comma" },
  "/": { code: "Slash" },
  ";": { code: "Semicolon" },
  "'": { code: "Quote" },
  "[": { code: "BracketLeft" },
  "]": { code: "BracketRight" },
  "\\": { code: "Backslash" },
  "!": { code: "Digit1", shift: true },
  "@": { code: "Digit2", shift: true },
  "#": { code: "Digit3", shift: true },
  $: { code: "Digit4", shift: true },
  "%": { code: "Digit5", shift: true },
  "^": { code: "Digit6", shift: true },
  "&": { code: "Digit7", shift: true },
  "*": { code: "Digit8", shift: true },
  "(": { code: "Digit9", shift: true },
  ")": { code: "Digit0", shift: true },
  _: { code: "Minus", shift: true },
  "+": { code: "Equal", shift: true },
  ":": { code: "Semicolon", shift: true },
  '"': { code: "Quote", shift: true },
  "<": { code: "Comma", shift: true },
  ">": { code: "Period", shift: true },
  "?": { code: "Slash", shift: true },
  "|": { code: "Backslash", shift: true },
  "{": { code: "BracketLeft", shift: true },
  "}": { code: "BracketRight", shift: true },
};

/**
 * Types text on a US keyboard, key by key, holding Shift where a person would. (Playwright's own `type` does not
 * press Shift, and a guest sees only the keys: a capital or a symbol needs the Shift key down.) The page must have
 * the keyboard focus where the text is to go.
 */
export async function typeUS(page: Page, text: string, delay = 20) {
  const kb = page.keyboard;
  for (const ch of text) {
    const key = US_KEYS[ch];
    if (key) await kb.press(key.shift ? `Shift+${key.code}` : key.code, { delay });
    else if (/^[a-z]$/.test(ch)) await kb.press(`Key${ch.toUpperCase()}`, { delay });
    else if (/^[A-Z]$/.test(ch)) await kb.press(`Shift+Key${ch}`, { delay });
    else if (/^[0-9]$/.test(ch)) await kb.press(`Digit${ch}`, { delay });
    else if (ch === "\n") await kb.press("Enter", { delay });
    else throw new Error(`no key for ${JSON.stringify(ch)}`);
  }
}

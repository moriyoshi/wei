import { test, expect } from "@playwright/test";

const BASE = process.env.BASE!;
const CTL = process.env.CTL!;
const RUNS = Number(process.env.RUNS ?? "10");
const GAP = Number(process.env.GAP ?? "5");
const CODES: Record<string, string> = { "-": "Minus" };
const codeOf = (c: string) =>
  CODES[c] ?? (/[a-z]/.test(c) ? "Key" + c.toUpperCase() : /[0-9]/.test(c) ? "Digit" + c : c);

test("keys typed in a browser arrive whole in a program of a real desktop", async ({ page }) => {
  await page.addInitScript(() => {
    const log: string[] = ((window as any).__keys = []);
    const t0 = performance.now();
    for (const type of ["keydown", "keyup"]) {
      window.addEventListener(
        type,
        (e: any) => {
          const a = document.activeElement as HTMLElement | null;
          log.push(
            `${(performance.now() - t0).toFixed(1)} ${type} ${e.code} repeat=${e.repeat} in=${a ? a.tagName + "." + a.className : "none"}`,
          );
        },
        true,
      );
    }
  });
  page.on("console", (m) => process.env.SCREEN_DEBUG && console.log(`console ${m.type()}: ${m.text()}`));
  await page.goto(`${BASE}/#${new URLSearchParams({ url: "/screens/1/channel?ticket=T1", kind: "desktop" })}`);
  await page.reload();
  await expect
    .poll(async () => (await page.evaluate(() => (window as any).__screen.states as any[])).at(-1)?.state, {
      timeout: 60_000,
    })
    .toBe("connected");
  await expect
    .poll(async () => (await page.evaluate(() => (window as any).__screen.handle.stats())).width, { timeout: 60_000 })
    .toBeGreaterThan(0);
  await page.locator("canvas.screen-canvas").focus();
  const text = "guest-secret-1";
  const bad: Record<string, number> = {};
  const scenario = process.env.MODE === "scenario";
  const ready = async () => {
    await page.locator("canvas.screen-canvas").focus();
    await expect
      .poll(
        () =>
          page.evaluate(
            () => (document.activeElement as HTMLElement | null)?.classList.contains("screen-ime") === true,
          ),
        { timeout: 60_000 },
      )
      .toBe(true);
    await page.waitForTimeout(Math.random() * 500); // the scenario polls for the cursor every half second
  };
  for (let i = 0; scenario && i < RUNS; i++) {
    // the steps of chain_clipboard: an entry that gets a paste with nothing to paste and an "x", then a field that gets
    // the typed text, copied, and pasted into a second field
    expect((await fetch(`${CTL}/start?file=/tmp/clip-1`)).status).toBe(200);
    await ready();
    await page.keyboard.press("Control+V");
    await page.keyboard.type("x");
    await page.keyboard.press("Enter");
    await fetch(`${CTL}/result?file=/tmp/clip-1`);
    expect((await fetch(`${CTL}/start?file=/tmp/clip-2`)).status).toBe(200);
    await ready();
    await page.evaluate(() => ((window as any).__keys.length = 0));
    for (const ch of text) await page.keyboard.press(codeOf(ch), { delay: GAP });
    const seen = await page.evaluate(() => ((window as any).__keys as string[]).slice());
    await page.keyboard.press("Control+A");
    await page.keyboard.press("Control+C");
    expect((await fetch(`${CTL}/start?file=/tmp/clip-2b&keep=1`)).status).toBe(200);
    await ready();
    await page.keyboard.press("Control+V");
    await page.waitForTimeout(500);
    await page.keyboard.press("Enter");
    const got = (await (await fetch(`${CTL}/result?file=/tmp/clip-2b`)).text()).trim();
    if (got !== text) {
      bad[got] = (bad[got] ?? 0) + 1;
      console.log(`run ${i}: got ${JSON.stringify(got)}\n  ${seen.join("\n  ")}`);
    }
  }
  for (let i = 0; !scenario && i < RUNS; i++) {
    const r = await fetch(`${CTL}/start`);
    expect(r.status).toBe(200);
    await page.locator("canvas.screen-canvas").focus();
    // what a person (and the scenarios) wait for: the viewer's text input has the keyboard
    try {
      await expect
        .poll(
          () =>
            page.evaluate(
              () => (document.activeElement as HTMLElement | null)?.classList.contains("screen-ime") === true,
            ),
          { timeout: 20_000 },
        )
        .toBe(true);
    } catch (e) {
      console.log(
        "no text input:",
        JSON.stringify(
          await page.evaluate(() => ({
            active: document.activeElement?.tagName + "." + document.activeElement?.className,
            stats: (window as any).__screen.handle.stats(),
            states: (window as any).__screen.states.slice(-3),
            notices: (window as any).__screen.notices,
          })),
        ),
      );
      throw e;
    }
    await page.evaluate(() => ((window as any).__keys.length = 0));
    for (const ch of text) await page.keyboard.press(codeOf(ch), { delay: GAP });
    const seen = await page.evaluate(() => ((window as any).__keys as string[]).slice());
    await page.keyboard.press("Enter");
    const got = (await (await fetch(`${CTL}/result`)).text()).trim();
    if (got !== text) {
      bad[got] = (bad[got] ?? 0) + 1;
      console.log(`run ${i}: got ${JSON.stringify(got)}\n  ${seen.join("\n  ")}`);
    }
  }
  console.log(`${Object.keys(bad).length ? "WRONG" : "ALL RIGHT"}: ${RUNS} runs, ${JSON.stringify(bad)}`);
  expect(bad).toEqual({});
});

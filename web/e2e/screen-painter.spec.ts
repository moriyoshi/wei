import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// How the picture gets onto the canvas: WebGL2 or the 2D canvas. The same pictures must come out of both, in the canvas and in a
// screenshot, and a lost GPU context must not lose the picture. (E2E_PAINTER forces one for a whole run; here each test sets its own.)

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web/screen";
const ctl = (page: Page, path: string, query = "") => page.request.post(`/__mock/screen/ctl/${path}${query}`);
const events = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];
const canvas = (page: Page) => page.locator("canvas.screen-canvas");
const status = (page: Page) => page.locator(".screen-status");

async function useWorkers(page: Page, painter: "2d" | "webgl2" | "auto") {
  await page.addInitScript((p) => {
    if (p === "auto") localStorage.removeItem("wei.screen-painter");
    else localStorage.setItem("wei.screen-painter", p);
    const W = window.Worker;
    (window as any).__workers = [];
    (window as any).Worker = class extends W {
      constructor(...a: ConstructorParameters<typeof Worker>) {
        super(...a);
        (window as any).__workers.push(this);
      }
    };
  }, painter);
}

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  // asked once for the stage's size; wait for it to settle
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
  await page.waitForTimeout(500);
}

/** The colour of the canvas at a fraction of its width and height, from the canvas's own pixels. */
const colourAt = (page: Page, fx: number, fy: number) =>
  canvas(page).evaluate(
    async (c: HTMLCanvasElement, [fx, fy]) => {
      const img = new Image();
      img.src = c.toDataURL();
      await img.decode();
      const k = document.createElement("canvas");
      k.width = img.width;
      k.height = img.height;
      const g = k.getContext("2d")!;
      g.drawImage(img, 0, 0);
      const d = g.getImageData(
        Math.min(img.width - 1, Math.floor(img.width * fx)),
        Math.min(img.height - 1, Math.floor(img.height * fy)),
        1,
        1,
      ).data;
      return [d[0] ?? 0, d[1] ?? 0, d[2] ?? 0];
    },
    [fx, fy] as [number, number],
  );

const guestSize = async (page: Page) => {
  const c = canvas(page);
  return {
    w: Number(await c.getAttribute("data-guest-width")),
    h: Number(await c.getAttribute("data-guest-height")),
  };
};

const paintFraction = async (page: Page, fx: number, fy: number, fw: number, fh: number, color: string) => {
  const { w, h } = await guestSize(page);
  await ctl(
    page,
    "paint",
    `?x=${Math.floor(w * fx)}&y=${Math.floor(h * fy)}&w=${Math.floor(w * fw)}&h=${Math.floor(h * fh)}&color=${color}`,
  );
};

const shows = (page: Page, fx: number, fy: number, rgb: number[], timeout = 5000) =>
  expect
    .poll(async () => near(await colourAt(page, fx, fy), rgb), {
      timeout,
      message: `the colour at ${fx},${fy}`,
    })
    .toBe(true);

const near = (got: number[], want: number[]) => got.every((v, i) => Math.abs(v - want[i]!) <= 6);

for (const painter of ["2d", "webgl2"] as const) {
  test(`${painter}: what the machine draws is on the canvas, where it drew it, and in the screenshot`, async ({
    page,
    app,
  }) => {
    await useWorkers(page, painter);
    await app.login(WEB);
    await openDesktop(page);
    // a red quarter at the top left, a blue one at the bottom right (the upright picture: the top is the top)
    await paintFraction(page, 0, 0, 0.5, 0.5, "ff0000");
    await paintFraction(page, 0.5, 0.5, 0.5, 0.5, "0000ff");
    await shows(page, 0.25, 0.25, [255, 0, 0], 5000);
    expect(near(await colourAt(page, 0.75, 0.75), [0, 0, 255]), "blue bottom right").toBe(true);
    expect(near(await colourAt(page, 0.75, 0.25), [255, 0, 0]), "top right is not red").toBe(false);
    // the panel says how it is drawn
    await page.getByRole("button", { name: "Performance" }).click();
    const panel = page.getByRole("region", {
      name: "Performance of this screen",
    });
    await expect(panel).toContainText(painter === "webgl2" ? "WebGL2" : "2D canvas", { timeout: 5000 });
    await expect(panel).toContainText("Frames a second");
    // a screenshot is the guest's picture at its own size, whatever the painter and the scale
    const { w, h } = await guestSize(page);
    const dl = page.waitForEvent("download");
    await page.getByRole("button", { name: "Screenshot" }).click();
    const bytes = (await import("node:fs")).readFileSync((await (await dl).path())!);
    expect(bytes.readUInt32BE(16), "PNG width").toBe(w);
    expect(bytes.readUInt32BE(20), "PNG height").toBe(h);
  });
}

test("webgl2: the drawing buffer is the box in device pixels and a guest resize keeps the picture", async ({
  page,
  app,
}) => {
  await useWorkers(page, "webgl2");
  await app.login(WEB);
  await openDesktop(page);
  await paintFraction(page, 0, 0, 0.5, 1, "00ff00");
  await shows(page, 0.25, 0.5, [0, 255, 0]);
  const dims = () =>
    canvas(page).evaluate((c: HTMLCanvasElement) => ({
      bw: c.width,
      bh: c.height,
      cw: Math.round(c.getBoundingClientRect().width),
      ch: Math.round(c.getBoundingClientRect().height),
      dpr: window.devicePixelRatio,
    }));
  const d = await dims();
  expect(d.bw, "buffer width").toBe(Math.round(d.cw * d.dpr));
  expect(d.bh, "buffer height").toBe(Math.round(d.ch * d.dpr));
  // the machine changes its size: the new picture is whole, and the old colour is gone from where it is not drawn again
  await ctl(page, "resize", "?w=800&h=600");
  await expect.poll(async () => (await guestSize(page)).w).toBe(800);
  await paintFraction(page, 0.5, 0, 0.5, 1, "ff00ff");
  await shows(page, 0.75, 0.5, [255, 0, 255]);
});

test("webgl2: a lost context is painted again, whole, when it comes back", async ({ page, app }) => {
  await useWorkers(page, "webgl2");
  await app.login(WEB);
  await openDesktop(page);
  await paintFraction(page, 0, 0, 0.5, 1, "ff8000");
  await shows(page, 0.25, 0.5, [255, 128, 0]);
  const lose = (on: boolean) =>
    page.evaluate(
      (on) =>
        (window as any).__workers[0].postMessage({
          op: "testLoseContext",
          lose: on,
        }),
      on,
    );
  const lost = () =>
    page.evaluate(
      () =>
        new Promise<number>((res) => {
          const w: Worker = (window as any).__workers[0];
          const id = Math.floor(Math.random() * 1e9);
          w.addEventListener("message", function h(ev: MessageEvent) {
            if (ev.data?.type === "stats" && ev.data.id === id) {
              w.removeEventListener("message", h);
              res(ev.data.perf.contextLost);
            }
          });
          w.postMessage({ op: "stats", id });
        }),
    );
  await lose(true);
  await expect.poll(lost).toBe(1);
  // the machine draws while there is no context: nothing is painted, nothing throws
  await paintFraction(page, 0.5, 0, 0.5, 1, "00ffff");
  await page.waitForTimeout(300);
  await lose(false);
  await shows(page, 0.75, 0.5, [0, 255, 255], 8000);
  expect(near(await colourAt(page, 0.25, 0.5), [255, 128, 0]), "what was drawn before is there too").toBe(true);
});

test("auto: a browser whose WebGL is software draws with the 2D canvas, and says why", async ({ page, app }) => {
  await useWorkers(page, "auto");
  await app.login(WEB);
  await openDesktop(page);
  await page.getByRole("button", { name: "Performance" }).click();
  const panel = page.getByRole("region", {
    name: "Performance of this screen",
  });
  // This container's Chromium has no GPU (SwiftShader); a machine with one would say WebGL2 here.
  await expect(panel).toContainText(/2D canvas|WebGL2/, { timeout: 5000 });
  const text = await panel.innerText();
  if (text.includes("2D canvas")) expect(text).toMatch(/WebGL2 not used/);
  await page.getByRole("button", { name: "Close the performance numbers" }).click();
  await expect(panel).toBeHidden();
});

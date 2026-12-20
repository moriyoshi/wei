import { spawn, type ChildProcess } from "node:child_process";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// Lossy pictures of a desktop (design: .agents/docs/design/screen-lossy.md). The viewer draws JPEG (large pictures in the browser's
// decoder, small ones in the screen client), and a draw it can't decode costs only that draw. Against a real desktop server
// (internal/screen/perfdesk), a video area is sent as JPEG while it plays and is exact once it stops, "Sharp" sends none, and the
// choice is in the toolbar and kept. Both painters (the framebuffer is the client's: the checks read it, not the canvas).

test.beforeEach(async ({ app, page }) => {
  await app.reset();
  await page.addInitScript(() => {
    const W = window.Worker;
    (window as any).__workers = [];
    (window as any).Worker = class extends W {
      constructor(...a: ConstructorParameters<typeof Worker>) {
        super(...a);
        (window as any).__workers.push(this);
      }
    };
  });
});

const WEB = "/environments/shop/machines/web/screen";
const canvas = (page: Page) => page.locator("canvas.screen-canvas");
const status = (page: Page) => page.locator(".screen-status");
const ctl = (page: Page, path: string, query = "") => page.request.post(`/__mock/screen/ctl/${path}${query}`);

const stats = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<Record<string, number>>((res) => {
        const w: Worker = (window as any).__workers[0];
        const id = Math.floor(Math.random() * 1e9);
        const h = (ev: MessageEvent) => {
          if (ev.data?.type === "stats" && ev.data.id === id) {
            w.removeEventListener("message", h);
            res(ev.data.stats);
          }
        };
        w.addEventListener("message", h);
        w.postMessage({ op: "stats", id });
      }),
  );

/** FNV-1a (32 bit) of the viewer's own picture (the worker's screenshot: the client's framebuffer, whatever the painter) as red, green, blue bytes. */
const viewerHash = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<number>((res, rej) => {
        const w: Worker = (window as any).__workers[0];
        const id = Math.floor(Math.random() * 1e9);
        const h = async (ev: MessageEvent) => {
          if (ev.data?.type !== "screenshot" || ev.data.id !== id) return;
          w.removeEventListener("message", h);
          if (!ev.data.blob) return rej(new Error(ev.data.error ?? "no screenshot"));
          const bmp = await createImageBitmap(ev.data.blob, {
            colorSpaceConversion: "none",
            premultiplyAlpha: "none",
          });
          const c = new OffscreenCanvas(bmp.width, bmp.height);
          const g = c.getContext("2d")!;
          g.drawImage(bmp, 0, 0);
          const d = g.getImageData(0, 0, bmp.width, bmp.height).data;
          let x = 2166136261;
          for (let i = 0; i < d.length; i += 4) {
            x = Math.imul(x ^ d[i]!, 16777619);
            x = Math.imul(x ^ d[i + 1]!, 16777619);
            x = Math.imul(x ^ d[i + 2]!, 16777619);
          }
          res(x >>> 0);
        };
        w.addEventListener("message", h);
        w.postMessage({ op: "screenshot", id });
      }),
  );

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await page.waitForTimeout(800);
}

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
const near = (got: number[], want: number[], tol = 14) => got.every((v, i) => Math.abs(v - want[i]!) <= tol);
const shows = (page: Page, fx: number, fy: number, rgb: number[], timeout = 6000) =>
  expect
    .poll(async () => near(await colourAt(page, fx, fy), rgb), {
      timeout,
      message: `the colour at ${fx},${fy}`,
    })
    .toBe(true);
const guestSize = async (page: Page) => ({
  w: Number(await canvas(page).getAttribute("data-guest-width")),
  h: Number(await canvas(page).getAttribute("data-guest-height")),
});

for (const painter of ["2d", "webgl2"] as const) {
  test(`${painter}: JPEG pictures are drawn by the browser (large) and the client (small); one that can't be decoded costs only that draw`, async ({
    page,
    app,
  }) => {
    await page.addInitScript((p) => localStorage.setItem("wei.screen-painter", p), painter);
    await app.login(WEB);
    await openDesktop(page);
    const { w, h } = await guestSize(page);
    const at = (fx: number, fy: number, fw: number, fh: number) =>
      `?x=${Math.floor(w * fx)}&y=${Math.floor(h * fy)}&w=${Math.floor(w * fw)}&h=${Math.floor(h * fh)}`;
    // 0.5 x 0.5 of the screen is over 64k pixels at any size the harness uses: the browser's decoder; the small one is the client's
    await ctl(page, "jpeg", `${at(0, 0, 0.5, 0.5)}&color=ff0000`);
    await ctl(page, "jpeg", `${at(0.6, 0.6, 0.05, 0.05)}&color=0000ff`);
    await shows(page, 0.25, 0.25, [255, 0, 0]);
    await shows(page, 0.62, 0.62, [0, 0, 255]);
    const s0 = await stats(page);
    expect(s0["img:jpeg"]).toBeGreaterThanOrEqual(2);
    expect(s0.jpegDrops ?? 0).toBe(0);
    // three kinds of draw that can't be used: the red area stays, the session goes on, the page says so once, and the count is right
    for (const bad of ["garbage", "size", "huge"]) {
      await ctl(page, "jpeg", `${at(0, 0, 0.5, 0.5)}&color=00ff00&bad=${bad}`);
    }
    await ctl(page, "jpeg", `${at(0.6, 0, 0.3, 0.3)}&color=00ff00`);
    await shows(page, 0.75, 0.15, [0, 255, 0]);
    expect(near(await colourAt(page, 0.25, 0.25), [255, 0, 0]), "the area of the bad draws stays as it was").toBe(true);
    const s1 = await stats(page);
    expect(s1.jpegDrops).toBe(3);
    await expect(page.getByRole("button", { name: /^1 notice$/ })).toBeVisible({
      timeout: 8000,
    });
  });
}

test("the Picture choice is in the status line of a desktop, the toolbar stays on one row at 1280x800, and the browser keeps it", async ({
  page,
  app,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await app.login(WEB);
  await openDesktop(page);
  const pic = page.getByRole("combobox", { name: "Picture" });
  await expect(pic).toHaveValue("balanced");
  const bar = await page.locator(".screen-toolbar").boundingBox();
  expect(bar!.height, "one row").toBeLessThan(40);
  const perf = await page.getByRole("button", { name: "Performance" }).boundingBox();
  const p = await pic.boundingBox();
  expect(Math.abs(p!.y - perf!.y), "Picture is on the row of Performance").toBeLessThan(8);
  expect(p!.x + p!.width, "Picture is left of Performance").toBeLessThanOrEqual(perf!.x + 1);
  await pic.selectOption("fast");
  expect(await page.evaluate(() => localStorage.getItem("wei.picture"))).toBe("fast");
  await page.reload();
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect(page.getByRole("combobox", { name: "Picture" })).toHaveValue("fast");
});

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

test.describe("a real desktop server", () => {
  test.describe.configure({ mode: "serial" });
  let desk: ChildProcess | undefined;
  test.beforeAll(async () => {
    desk = spawn(".screen-mock/perfdesk", ["-spice", "127.0.0.1:5999", "-ctl", "127.0.0.1:5998"], {
      stdio: ["ignore", "inherit", "inherit"],
    });
    await sleep(800);
  });
  test.afterAll(() => void desk?.kill());
  const work = (name: string) =>
    fetch(`http://127.0.0.1:5998/work?name=${name}`).then((r) => void expect(r.ok).toBe(true));
  const deskHash = async () => Number(await (await fetch("http://127.0.0.1:5998/hash")).text());

  for (const painter of ["2d", "webgl2"] as const) {
    test(`${painter}: a video is sent as JPEG while it plays and is exact 600 ms after it stops; Sharp sends none`, async ({
      page,
      app,
    }) => {
      test.setTimeout(90_000);
      await page.addInitScript((p) => localStorage.setItem("wei.screen-painter", p), painter);
      await page.request.post("/__mock/screen/agent", {
        data: { spice: "tcp:127.0.0.1:5999" },
      });
      await app.login(WEB);
      await openDesktop(page);
      await work("animation");
      await expect
        .poll(async () => (await stats(page)).bytesJPEG ?? 0, {
          timeout: 15_000,
          message: "JPEG while the video plays",
        })
        .toBeGreaterThan(100_000);
      const playing = await stats(page);
      expect(playing.jpegDrops ?? 0).toBe(0);
      expect(playing.decodeErrors ?? 0).toBe(0);
      await work("stop");
      await sleep(600);
      await expect
        .poll(async () => (await viewerHash(page)) === (await deskHash()), {
          timeout: 5000,
          message: "the viewer's picture equals the desktop's",
        })
        .toBe(true);
      expect((await stats(page)).bytesRefine, "the exact picture came as refinement").toBeGreaterThan(0);
      // Sharp: nothing lossy any more
      await page.getByRole("combobox", { name: "Picture" }).selectOption("sharp");
      await sleep(500);
      const j0 = (await stats(page)).bytesJPEG;
      await work("animation");
      await sleep(3000);
      expect((await stats(page)).bytesJPEG, "no JPEG while Sharp").toBe(j0);
      await work("stop");
      await sleep(400);
      expect(await viewerHash(page)).toBe(await deskHash());
    });
  }
});

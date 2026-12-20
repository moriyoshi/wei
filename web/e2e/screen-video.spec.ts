import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// Video streams of the SPICE display channel (MJPEG here: it is the codec every browser has, and the scripted server can send it).
// The machine says "a stream is here", sends frames, moves its clip and ends it; the viewer must show the frames where they go, inside
// the clip, keep the last one when the stream ends, and say so (once) when a frame can't be decoded. Both painters.

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web/screen";
const canvas = (page: Page) => page.locator("canvas.screen-canvas");
const status = (page: Page) => page.locator(".screen-status");
const events = async (page: Page) => (await (await page.request.get("/__mock/screen/events")).json()) as string[];

async function useWorkers(page: Page, painter: "2d" | "webgl2") {
  await page.addInitScript((p) => localStorage.setItem("wei.screen-painter", p), painter);
}

async function openDesktop(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await expect.poll(async () => (await events(page)).filter((e) => e.startsWith("agent monitors")).length).toBe(1);
  await page.waitForTimeout(500);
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

const near = (got: number[], want: number[], tol = 24) => got.every((v, i) => Math.abs(v - want[i]!) <= tol);
const shows = (page: Page, fx: number, fy: number, rgb: number[], timeout = 6000) =>
  expect
    .poll(async () => near(await colourAt(page, fx, fy), rgb), {
      timeout,
      message: `the colour at ${fx},${fy}`,
    })
    .toBe(true);
const guestSize = async (page: Page) => {
  const c = canvas(page);
  return {
    w: Number(await c.getAttribute("data-guest-width")),
    h: Number(await c.getAttribute("data-guest-height")),
  };
};

/** A JPEG of one colour, made by the page. */
const jpeg = (page: Page, rgb: string) =>
  page.evaluate(async (rgb) => {
    const c = document.createElement("canvas");
    c.width = 64;
    c.height = 48;
    const g = c.getContext("2d")!;
    g.fillStyle = rgb;
    g.fillRect(0, 0, 64, 48);
    const blob: Blob = await new Promise((r) => c.toBlob((b) => r(b!), "image/jpeg", 0.95));
    return Array.from(new Uint8Array(await blob.arrayBuffer()));
  }, rgb);

/** The bodies of the display messages, as SPICE writes them (little-endian). */
class Body {
  private b: number[] = [];
  u8(v: number) {
    this.b.push(v & 255);
    return this;
  }
  u32(v: number) {
    for (let i = 0; i < 4; i++) this.b.push((v >>> (8 * i)) & 255);
    return this;
  }
  i32(v: number) {
    return this.u32(v >>> 0);
  }
  rect(l: number, t: number, r: number, b: number) {
    return this.i32(t).i32(l).i32(b).i32(r);
  }
  bytes(d: number[]) {
    this.b.push(...d);
    return this;
  }
  get data() {
    return Buffer.from(this.b);
  }
}
const send = (page: Page, type: number, body: Body) =>
  page.request.post(`/__mock/screen/ctl/display?type=${type}`, {
    data: body.data,
  });
const CREATE = 122,
  DATA = 123,
  CLIP = 124,
  DESTROY = 125;
const create = (page: Page, id: number, codec: number, r: number[], clipRects: number[][] | null = null) => {
  const b = new Body()
    .u32(0)
    .u32(id)
    .u8(0)
    .u8(codec)
    .u32(0)
    .u32(0)
    .u32(64)
    .u32(48)
    .u32(64)
    .u32(48)
    .rect(r[0]!, r[1]!, r[2]!, r[3]!);
  if (clipRects) {
    b.u8(1).u32(clipRects.length);
    for (const c of clipRects) b.rect(c[0]!, c[1]!, c[2]!, c[3]!);
  } else b.u8(0);
  return send(page, CREATE, b);
};
const frame = (page: Page, id: number, data: number[]) =>
  send(page, DATA, new Body().u32(id).u32(1).u32(data.length).bytes(data));

for (const painter of ["2d", "webgl2"] as const) {
  test(`${painter}: a video stream shows where the machine put it, inside its clip, and its last picture stays when it ends`, async ({
    page,
    app,
  }) => {
    await useWorkers(page, painter);
    await app.login(WEB);
    await openDesktop(page);
    const { w, h } = await guestSize(page);
    const box = [Math.floor(w * 0.25), Math.floor(h * 0.25), Math.floor(w * 0.75), Math.floor(h * 0.75)];
    const before = await colourAt(page, 0.5, 0.5);
    const corner = await colourAt(page, 0.1, 0.1);
    await create(page, 1, 1, box);
    await frame(page, 1, await jpeg(page, "rgb(255,0,0)"));
    await shows(page, 0.5, 0.5, [255, 0, 0]);
    expect(near(await colourAt(page, 0.1, 0.1), corner, 6), "outside the stream's rectangle").toBe(true);
    // the next frame replaces it
    await frame(page, 1, await jpeg(page, "rgb(0,0,255)"));
    await shows(page, 0.5, 0.5, [0, 0, 255]);
    // a window in front of the right half: the clip is the left half only, and the right half is the machine's picture again
    await send(
      page,
      CLIP,
      new Body()
        .u32(1)
        .u8(1)
        .u32(1)
        .rect(box[0]!, box[1]!, Math.floor(w * 0.5), box[3]!),
    );
    await shows(page, 0.4, 0.5, [0, 0, 255]);
    await shows(page, 0.6, 0.5, before);
    // the stream ends: the picture it had stays
    await send(page, DESTROY, new Body().u32(1));
    await page.waitForTimeout(300);
    await shows(page, 0.4, 0.5, [0, 0, 255]);
    await shows(page, 0.6, 0.5, before);
    expect(
      (await events(page)).filter((e) => /stream|video/i.test(e)),
      "nothing was sent back",
    ).toEqual([]);
  });

  test(`${painter}: a frame that can't be decoded ends that stream, with one notice, and the rest of the picture goes on`, async ({
    page,
    app,
  }) => {
    await useWorkers(page, painter);
    await app.login(WEB);
    await openDesktop(page);
    const { w, h } = await guestSize(page);
    const box = [Math.floor(w * 0.25), Math.floor(h * 0.25), Math.floor(w * 0.75), Math.floor(h * 0.75)];
    await create(page, 2, 1, box);
    await frame(page, 2, await jpeg(page, "rgb(0,255,0)"));
    await shows(page, 0.5, 0.5, [0, 255, 0]);
    await frame(page, 2, [1, 2, 3, 4, 5]);
    await expect(page.getByRole("button", { name: /^\d+ notices?$/ })).toBeVisible({ timeout: 8000 });
    // later frames of that stream are not shown, and the machine's own drawing is
    await frame(page, 2, await jpeg(page, "rgb(255,0,0)"));
    await page.request.post(
      `/__mock/screen/ctl/paint?x=0&y=0&w=${Math.floor(w * 0.1)}&h=${Math.floor(h * 0.1)}&color=ff00ff`,
    );
    await shows(page, 0.03, 0.03, [255, 0, 255]);
    expect(near(await colourAt(page, 0.5, 0.5), [255, 0, 0])).toBe(false);
  });

  test(`${painter}: a stream with a place or a size that makes no sense is not shown`, async ({ page, app }) => {
    await useWorkers(page, painter);
    await app.login(WEB);
    await openDesktop(page);
    const before = await colourAt(page, 0.5, 0.5);
    await create(page, 3, 1, [-1_000_000_000, 0, 1_000_000_000, 100]);
    await create(page, 4, 1, [5, 5, 5, 50]);
    await frame(page, 3, await jpeg(page, "rgb(255,0,0)"));
    await frame(page, 4, await jpeg(page, "rgb(255,0,0)"));
    await page.waitForTimeout(500);
    expect(near(await colourAt(page, 0.5, 0.5), before, 6)).toBe(true);
    await expect(page.locator(".screen-canvas")).toBeVisible();
  });
}

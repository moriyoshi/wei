import { spawn, type ChildProcess } from "node:child_process";
import { appendFileSync, mkdirSync } from "node:fs";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// A measurement, not a test: `PERF=1 [E2E_PAINTER=2d|webgl2] [PERF_OUT=file] scripts/pw.sh e2e/perf-screen.spec.ts`.
// It opens a desktop on (a) the scripted SPICE server and (b) a real compositor (internal/screen/perfdesk) with workloads, and
// writes what the viewer's Performance numbers say, one JSON line per workload, to PERF_OUT (default test-results/perf.jsonl).
// The container's Chromium has no GPU: WebGL there is SwiftShader, so its numbers are only good for comparing painters with each other.
test.skip(!process.env.PERF, "a measurement: set PERF=1");
test.describe.configure({ mode: "serial" });

const WEB = "/environments/shop/machines/web/screen";
const OUT = process.env.PERF_OUT ?? "test-results/perf.jsonl";
const SECONDS = Number(process.env.PERF_SECONDS ?? 6);
const status = (page: Page) => page.locator(".screen-status");
const ctl = (page: Page, path: string, query = "") => page.request.post(`/__mock/screen/ctl/${path}${query}`);

// PERF_PICTURE=sharp|balanced|fast: the viewer's Picture setting (the page keeps it in localStorage)
const PICTURE = process.env.PERF_PICTURE;
test.beforeEach(async ({ app, page }) => {
  await app.reset();
  if (PICTURE) await page.addInitScript((v) => localStorage.setItem("wei.picture", v), PICTURE);
  // PERF_JPEG=wasm: large JPEG pictures are decoded by the screen client instead of the browser (the default)
  if (process.env.PERF_JPEG)
    await page.addInitScript((v) => localStorage.setItem("wei.screen-jpeg", v), process.env.PERF_JPEG);
  // keep the worker so that its numbers can be asked for without the page's panel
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

const ask = (page: Page, op: object) =>
  page.evaluate(
    (op) =>
      new Promise<any>((res) => {
        const w: Worker = (window as any).__workers[0];
        const id = Math.floor(Math.random() * 1e9);
        const h = (ev: MessageEvent) => {
          if (ev.data?.type === "stats" && ev.data.id === id) {
            w.removeEventListener("message", h);
            res({ stats: ev.data.stats, perf: ev.data.perf });
          }
        };
        w.addEventListener("message", h);
        w.postMessage({ ...op, id });
      }),
    op,
  );

async function open(page: Page) {
  await page.goto(WEB);
  await page.getByRole("button", { name: "Open the desktop" }).click();
  await expect(status(page)).toContainText("Keys go to the machine now", {
    timeout: 20_000,
  });
  await page.waitForTimeout(1500);
}

/** CPU seconds the browser's processes have used, by kind (renderer is the page and its workers, gpu is the compositing and the GPU's work). */
async function cpu(page: Page): Promise<Record<string, number>> {
  const s = await page.context().browser()!.newBrowserCDPSession();
  try {
    const r = await s.send("SystemInfo.getProcessInfo");
    const out: Record<string, number> = {};
    for (const p of r.processInfo) out[p.type] = (out[p.type] ?? 0) + p.cpuTime;
    return out;
  } finally {
    await s.detach();
  }
}

async function measure(page: Page, source: string, workload: string, during: () => Promise<void>) {
  await ask(page, { op: "stats", timing: true }); // arrival timing is on only while somebody asks
  await page.evaluate(() => (window as any).__workers[0].postMessage({ op: "perfReset" }));
  const cpu0 = await cpu(page);
  const before = (await ask(page, { op: "stats" })).stats;
  const t0 = Date.now();
  const keep = setInterval(() => void ask(page, { op: "stats", timing: true }), 2000); // the worker stops timing 5 s after the last ask
  await during();
  clearInterval(keep);
  const after = await ask(page, { op: "stats", timing: true });
  const cpu1 = await cpu(page);
  const secs = (Date.now() - t0) / 1000;
  const p = after.perf;
  const row = {
    source,
    workload,
    painter: p.painter,
    renderer: p.renderer,
    why: p.why,
    guest: `${after.stats.width}x${after.stats.height}`,
    canvas: await page
      .locator("canvas.screen-canvas")
      .evaluate(
        (c: any) => `${c.dataset.guestWidth}x${c.dataset.guestHeight} css ${c.style.width} x ${c.style.height}`,
      ),
    seconds: +secs.toFixed(1),
    picture: PICTURE ?? "balanced",
    jpegDecoder: process.env.PERF_JPEG ?? "browser",
    mbIn: +((after.stats.bytesIn - before.bytesIn) / 1e6 / secs).toFixed(2),
    // images by encoding (compressed bytes a second), JPEG draws and what one costs to decode in the wasm client
    mbLZ4: +(((after.stats.bytesLZ4 ?? 0) - (before.bytesLZ4 ?? 0)) / 1e6 / secs).toFixed(3),
    mbJPEG: +(((after.stats.bytesJPEG ?? 0) - (before.bytesJPEG ?? 0)) / 1e6 / secs).toFixed(3),
    mbRefine: +(((after.stats.bytesRefine ?? 0) - (before.bytesRefine ?? 0)) / 1e6 / secs).toFixed(3),
    jpegImages: (after.stats["img:jpeg"] ?? 0) - (before["img:jpeg"] ?? 0),
    jpegMsEach: +(
      ((after.stats.jpegNanos ?? 0) - (before.jpegNanos ?? 0)) /
      1e6 /
      Math.max(1, (after.stats["img:jpeg"] ?? 0) - (before["img:jpeg"] ?? 0))
    ).toFixed(3),
    jpegDrops: (after.stats.jpegDrops ?? 0) - (before.jpegDrops ?? 0),
    msgsPerSec: +((after.stats.damagedMsgs - before.damagedMsgs) / secs).toFixed(1),
    cpuPct: Object.fromEntries(
      Object.keys(cpu1).map((k) => [
        k,
        +((((cpu1[k] ?? 0) - (cpu0[k] ?? 0)) / ((Date.now() - t0) / 1000)) * 100).toFixed(1),
      ]),
    ),
    busy: +(((p.paintMsTotal + p.decodeMsTotal) / 1000 / secs) * 100).toFixed(1),
    perf: Object.fromEntries(Object.entries(p).map(([k, v]) => [k, typeof v === "number" ? +v.toFixed(3) : v])),
  };
  mkdirSync(OUT.replace(/[^/]*$/, "") || ".", { recursive: true });
  appendFileSync(OUT, JSON.stringify(row) + "\n");
  console.log(
    `${source}/${workload}: ${row.painter} fps ${p.fps.toFixed(1)} upload ${p.uploadP50.toFixed(2)}/${p.uploadP95.toFixed(2)} ms draw ${p.drawP50.toFixed(2)} decode ${p.decodeP50.toFixed(2)}/${p.decodeP95.toFixed(2)} ms busy ${row.busy}% cpu ${JSON.stringify(row.cpuPct)} guest ${row.guest} toPaint ${p.arrival?.toPaintP50.toFixed(1)}/${p.arrival?.toPaintP95.toFixed(1)}/${p.arrival?.toPaintMax.toFixed(1)} ms ${p.renderer}`,
  );
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

test("the scripted server", async ({ page, app }) => {
  test.setTimeout(180_000);
  await app.login(WEB);
  await open(page);
  await measure(page, "scripted", "idle", () => sleep(SECONDS * 1000));
  await measure(page, "scripted", "repaint", async () => {
    const t = Date.now();
    let i = 0;
    while (Date.now() - t < SECONDS * 1000) {
      const c = (0x202020 + (i++ % 200) * 0x010101).toString(16).padStart(6, "0");
      await ctl(page, "paint", `?x=0&y=0&w=1000&h=600&color=${c}`);
      await sleep(25);
    }
  });
  await measure(page, "scripted", "resize", async () => {
    const t = Date.now();
    let i = 0;
    while (Date.now() - t < SECONDS * 1000) {
      await ctl(page, "resize", `?w=${i % 2 ? 1024 : 800}&h=${i % 2 ? 768 : 600}`);
      i++;
      await sleep(400);
    }
  });
});

test("a real compositor", async ({ page, app }) => {
  test.setTimeout(240_000);
  const desk: ChildProcess = spawn(".screen-mock/perfdesk", ["-spice", "127.0.0.1:5999", "-ctl", "127.0.0.1:5998"], {
    stdio: ["ignore", "inherit", "inherit"],
  });
  try {
    await sleep(800);
    await page.request.post("/__mock/screen/agent", {
      data: { spice: "tcp:127.0.0.1:5999" },
    });
    await app.login(WEB);
    await open(page);
    const work = (name: string) =>
      fetch(`http://127.0.0.1:5998/work?name=${name}`).then((r) => void expect(r.ok).toBe(true));
    for (const name of (process.env.PERF_WORK ?? "idle,terminal,animation,photo256,photo720,resize").split(",")) {
      await work(name);
      await sleep(800);
      await measure(page, "compositor", name, () => sleep(SECONDS * 1000));
    }
    await work("stop");
  } finally {
    desk.kill();
  }
});

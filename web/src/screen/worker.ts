/// <reference lib="webworker" />
// Runs the Go/WebAssembly screen client and paints its framebuffer into the
// page's OffscreenCanvas, so that decoding never blocks the page.
import "./wasm_exec.js";
import wasmUrl from "./screen.wasm?url";
import type { AgentState, FromWorker, ToWorker } from "./protocol";
import { PaintPerf } from "./perf";
import { AudioFromMachine, supportedAudioModes } from "./audiodec";
import { PaintScheduler } from "./scheduler";
import { StreamDecoder, codecName, supportedCodecs, type Picture, type StreamGeometry } from "./video";
import { Painter2D, PainterGL, probeWebGL2, type Painter, type PainterChoice, type StreamView } from "./painter";

/** The functions the Go program puts on `globalThis.spiceScreen`. Each returns an error string or null. */
interface SpiceScreen {
  connect(opts: object, handlers: Record<string, (...a: any[]) => void>): void;
  frame(): {
    ptr: number;
    w: number;
    h: number;
    x: number;
    y: number;
    dw: number;
    dh: number;
  } | null;
  surface(): { ptr: number; w: number; h: number } | null;
  drawTimes(): string;
  key(code: string, down: boolean): string | null;
  releaseAll(): string | null;
  ctrlAltDel(): string | null;
  mouseAbs(x: number, y: number): string | null;
  mouseRel(dx: number, dy: number): string | null;
  mouseButton(b: number, down: boolean): string | null;
  mouseMode(m: number): string | null;
  wheel(n: number): string | null;
  resize(w: number, h: number): string | null;
  setClipboard(on: boolean): string | null;
  setPicture(mode: number): string | null;
  setAudio(on: boolean): void;
  clipboardSend(text: string): string | null;
  textPreedit(begin: number, end: number, text: string): string | null;
  textCommit(text: string): string | null;
  agentState(): AgentState;
  stats(): string;
  streamFailed(id: number, why: string): void;
  putPixels(x: number, y: number, w: number, h: number, rgba: Uint8ClampedArray): void;
  arrivals(on: boolean): void;
  arrivalsReset(): void;
  close(): void;
}

declare const Go: new () => {
  importObject: WebAssembly.Imports;
  run(i: WebAssembly.Instance): Promise<void>;
};

const ctx: DedicatedWorkerGlobalScope = self as any;
const post = (m: FromWorker, transfer: Transferable[] = []) => ctx.postMessage(m, transfer);

let canvas: OffscreenCanvas | undefined;
let painter: Painter | undefined;
const perf = new PaintPerf();
let api: SpiceScreen | undefined;
let mem: WebAssembly.Memory | undefined;
let loading: Promise<void> | undefined;

/** Passes the response body through, counting it, and keeps the pieces for the fallback. */
function counted(res: Response, chunks: Uint8Array[]): Response {
  // Content-Length is the size on the wire: with a content encoding it isn't the size of what is read.
  const total = res.headers.get("content-encoding") ? 0 : Number(res.headers.get("content-length")) || 0;
  let loaded = 0;
  let last = 0;
  const report = (done: boolean) => post({ type: "progress", loaded, total, done });
  report(false);
  if (!res.body) return res;
  const reader = res.body.getReader();
  const body = new ReadableStream<Uint8Array>({
    async pull(c) {
      const r = await reader.read();
      if (r.done) {
        c.close();
        return;
      }
      chunks.push(r.value);
      loaded += r.value.byteLength;
      if (performance.now() - last > 60) {
        last = performance.now();
        report(false);
      }
      c.enqueue(r.value);
    },
    cancel: (why) => reader.cancel(why),
  });
  return new Response(body, {
    headers: { "content-type": "application/wasm" },
  });
}

async function load() {
  const go = new Go();
  let instance: WebAssembly.Instance;
  const res = await fetch(wasmUrl);
  if (!res.ok) throw new Error(`the screen client could not be loaded (${res.status})`);
  const chunks: Uint8Array[] = [];
  try {
    instance = (await WebAssembly.instantiateStreaming(counted(res, chunks), go.importObject)).instance;
  } catch {
    // no streaming compilation here: compile what was read
    const all = new Uint8Array(chunks.reduce((n, c) => n + c.byteLength, 0));
    let at = 0;
    for (const c of chunks) {
      all.set(c, at);
      at += c.byteLength;
    }
    instance = (await WebAssembly.instantiate(all, go.importObject)).instance;
  }
  const size = chunks.reduce((n, c) => n + c.byteLength, 0);
  post({ type: "progress", loaded: size, total: size, done: true });
  void go.run(instance); // returns only when the Go program ends, which it never does
  mem = instance.exports.mem as WebAssembly.Memory;
  api = (globalThis as any).spiceScreen as SpiceScreen;
  if (!api) throw new Error("the screen client did not start");
}

/** Arrival timing is on only while the panel keeps asking for it: it goes off this long after the last request. */
const TIMING_KEEP_MS = 5000;
let timingOff: ReturnType<typeof setTimeout> | undefined;
function keepTiming() {
  clearTimeout(timingOff);
  timingOff = setTimeout(() => api?.arrivals(false), TIMING_KEEP_MS);
}

let inputErrors = 0;
/**
 * Input that could not be sent is counted, logged and told to the person once, in words that don't say what it was: a key's
 * code or a text could be a password. The log has the first failure and then every tenth power of them, so that typing
 * into a broken connection doesn't fill it.
 */
function inputFailed(what: string, err: string) {
  inputErrors++;
  if (/^10*$/.test(String(inputErrors)))
    post({
      type: "log",
      message: `input not sent (${what}, ${inputErrors} so far): ${err.slice(0, 120)}`,
    });
  if (inputErrors === 1) {
    post({
      type: "notice",
      message:
        "Some of what you typed or clicked could not be sent to the machine, so it did not arrive. The connection for the keyboard and mouse has a problem: if this keeps on, disconnect and open the screen again.",
    });
  }
}

const taskPort = new MessageChannel();
const tasks: (() => void)[] = [];
taskPort.port1.onmessage = () => tasks.shift()?.();
function later(f: () => void) {
  tasks.push(f);
  taskPort.port2.postMessage(0);
}
const scheduler = new PaintScheduler({
  now: () => performance.now(),
  raf: (f) =>
    ((ctx as any).requestAnimationFrame ?? ((g: (t: number) => void) => setTimeout(() => g(performance.now()), 16)))(f),
  // a task of its own: it runs after the messages that are already queued, so a burst is painted once
  defer: later,
  paint: () => paint(),
});

function schedule() {
  perf.damage();
  scheduler.damage();
}

function paint() {
  const f = api?.frame();
  if (!painter || !mem || !canvas) return;
  const t0 = performance.now();
  let px = 0;
  if (f) {
    painter.present(mem.buffer, f);
    px = f.dw * f.dh;
  } else if (streamDirty) {
    painter.redraw();
    for (const v of painter.streams.values()) px += v.geo.dw * v.geo.dh;
  } else return;
  streamDirty = false;
  if (!painter.lost) perf.frame(t0, painter.upMs, painter.drawMs, px);
}

// ---- video streams (see video.ts): the client checks them and hands over their encoded frames
interface LiveStream {
  view: StreamView;
  dec: StreamDecoder;
}
const streams = new Map<number, LiveStream>();
/** A stream has a new picture that is not on the canvas yet. */
let streamDirty = false;
let streamNotice = false;

function geometry(
  id: number,
  codec: number,
  w: number,
  h: number,
  x: number,
  y: number,
  dw: number,
  dh: number,
  clip: Int32Array | null,
): StreamGeometry | undefined {
  const name = codecName(codec);
  return name
    ? {
        id,
        codec: name,
        w,
        h,
        x,
        y,
        dw,
        dh,
        clip: clip ? new Int32Array(clip) : null,
      }
    : undefined;
}

function streamCreate(...a: [number, number, number, number, number, number, number, number, Int32Array | null]) {
  const geo = geometry(...a);
  if (!geo || !painter) return;
  const id = geo.id;
  streamDestroy(id, false);
  const view: StreamView = { geo, pic: null, gen: 0 };
  const dec = new StreamDecoder(
    geo.codec,
    (p: Picture) => {
      const s = streams.get(id);
      if (!s || s.dec !== dec) return p.close();
      s.view.pic?.close();
      s.view.pic = p;
      s.view.gen++;
      streamDirty = true;
      schedule();
    },
    (why) => streamFailed(id, dec, why),
  );
  streams.set(id, { view, dec });
  painter.streams.set(id, view);
}

function streamUpdate(...a: [number, number, number, number, number, number, number, number, Int32Array | null]) {
  const geo = geometry(...a);
  const s = geo && streams.get(geo.id);
  if (!geo || !s) return;
  s.view.geo = geo;
  // what the stream covered before (or now doesn't, behind a window that moved) is the framebuffer's again
  paintWhole();
  streamDirty = true;
  schedule();
}

/** The last picture of a stream goes into the client's framebuffer, as the server left it when the stream ended. */
function bake(v: StreamView) {
  const g = v.geo;
  const s = api?.surface();
  if (!v.pic || !s || !mem) return;
  const x0 = Math.max(g.x, 0);
  const y0 = Math.max(g.y, 0);
  const x1 = Math.min(g.x + g.dw, s.w);
  const y1 = Math.min(g.y + g.dh, s.h);
  const w = x1 - x0;
  const h = y1 - y0;
  if (w <= 0 || h <= 0) return;
  try {
    const oc = new OffscreenCanvas(w, h);
    const c = oc.getContext("2d")!;
    const px = new Uint8ClampedArray(w * h * 4);
    for (let r = 0; r < h; r++)
      px.set(new Uint8ClampedArray(mem.buffer, s.ptr + ((y0 + r) * s.w + x0) * 4, w * 4), r * w * 4);
    c.putImageData(new ImageData(px, w, h), 0, 0);
    c.translate(-x0, -y0);
    c.beginPath();
    if (g.clip)
      for (let i = 0; i + 3 < g.clip.length; i += 4)
        c.rect(g.clip[i]!, g.clip[i + 1]!, g.clip[i + 2]! - g.clip[i]!, g.clip[i + 3]! - g.clip[i + 1]!);
    else c.rect(g.x, g.y, g.dw, g.dh);
    c.clip();
    c.drawImage(v.pic, g.x, g.y, g.dw, g.dh);
    api!.putPixels(x0, y0, w, h, c.getImageData(0, 0, w, h).data);
  } catch (e) {
    post({
      type: "log",
      message: `the last picture of a video could not be kept: ${e instanceof Error ? e.message : e}`,
    });
  }
}

function streamDestroy(id: number, keep = true) {
  const s = streams.get(id);
  if (!s) return;
  if (keep) bake(s.view);
  streams.delete(id);
  painter?.streams.delete(id);
  s.dec.close();
  s.view.pic?.close();
  s.view.pic = null;
  if (keep) {
    streamDirty = true;
    schedule();
  }
}

function streamFailed(id: number, dec: StreamDecoder, why: string) {
  const s = streams.get(id);
  if (!s || s.dec !== dec) return;
  post({
    type: "log",
    message: `a video (${dec.codec}) could not be decoded: ${why.slice(0, 160)}`,
  });
  streamDestroy(id);
  api?.streamFailed(id, why.slice(0, 160));
  if (!streamNotice) {
    streamNotice = true;
    post({
      type: "notice",
      message:
        "A video in the machine's picture could not be shown here, so that part of the screen stops where it was. Other parts are not affected.",
    });
  }
}

/** The whole picture again: after the GPU's context came back, its textures are gone and the client's memory has the picture. */
function paintWhole() {
  const s = api?.surface();
  if (!s || !painter || !mem) return;
  painter.present(mem.buffer, { ...s, x: 0, y: 0, dw: s.w, dh: s.h });
}

/** Chooses how the picture is put on the canvas. Done once: a canvas can have only one kind of context. */
function choosePainter(c: OffscreenCanvas, choice: PainterChoice): Painter {
  let why = "";
  let renderer = "";
  if (choice !== "2d") {
    const probe = probeWebGL2(choice === "webgl2");
    renderer = probe.renderer;
    why = probe.why;
    if (probe.ok) {
      try {
        const gl = PainterGL.create(c, choice === "webgl2");
        if (gl) {
          gl.onLost = () => {
            perf.contextLost++;
            post({
              type: "log",
              message: "the GPU context was lost; the picture is painted again when it is back",
            });
          };
          gl.onRestored = () => {
            post({ type: "log", message: "the GPU context is back" });
            paintWhole();
          };
          perf.painter = "webgl2";
          perf.renderer = gl.renderer;
          perf.why = choice === "webgl2" ? "forced" : "hardware WebGL2";
          return gl;
        }
        why = "no WebGL2 context";
      } catch (e) {
        // The probe passed and the real thing did not: the canvas can't be given the 2D context now.
        post({
          type: "log",
          message: `WebGL2 failed after it had passed its check: ${e instanceof Error ? e.message : e}`,
        });
        why = "failed to start";
      }
    }
  }
  const g = c.getContext("2d", {
    alpha: false,
    desynchronized: true,
  }) as OffscreenCanvasRenderingContext2D;
  perf.painter = "2d";
  perf.renderer = renderer;
  perf.why = choice === "2d" ? "chosen" : why ? `WebGL2 not used: ${why}` : "WebGL2 not used";
  return new Painter2D(c, g);
}

const sound = new AudioFromMachine(
  (audio, transfer) => post({ type: "audio", audio }, transfer),
  (message) => post({ type: "log", message }),
);

/**
 * Decodes a JPEG picture of the screen with the browser's decoder (the screen client's own is 3 to 4 times slower) and writes
 * the RGBA pixels into the client's memory at `ptr`. The client waits for this before it applies the next draw, so the order of
 * the draws is the order they came in; a failure makes the client decode the stream itself. Its header was checked by the client:
 * the size is the one promised and no bigger than the screen.
 */
let jpegCanvas: OffscreenCanvas | undefined;
let jpegCtx: OffscreenCanvasRenderingContext2D | undefined;
async function decodeJPEGInBrowser(data: Uint8Array<ArrayBuffer>, w: number, h: number, ptr: number): Promise<void> {
  const bmp = await createImageBitmap(new Blob([data], { type: "image/jpeg" }), {
    colorSpaceConversion: "none",
    premultiplyAlpha: "none",
  });
  try {
    if (bmp.width !== w || bmp.height !== h)
      throw new Error(`the picture is ${bmp.width}x${bmp.height}, not ${w}x${h}`);
    if (!jpegCanvas || jpegCanvas.width !== w || jpegCanvas.height !== h) {
      jpegCanvas = new OffscreenCanvas(w, h);
      jpegCtx = jpegCanvas.getContext("2d", {
        willReadFrequently: true,
        alpha: false,
        colorSpace: "srgb",
      }) as OffscreenCanvasRenderingContext2D;
    }
    jpegCtx!.drawImage(bmp, 0, 0);
    const px = jpegCtx!.getImageData(0, 0, w, h).data;
    // the client's memory may have grown while we waited: its buffer is looked at now
    if (!mem || ptr + px.length > mem.buffer.byteLength) throw new Error("no room in the client's memory");
    new Uint8ClampedArray(mem.buffer, ptr, px.length).set(px);
  } finally {
    bmp.close();
  }
}

function connect(opts: object) {
  api!.connect(opts, {
    jpeg(data: Uint8Array<ArrayBuffer>, w: number, h: number, ptr: number, done: (err: string) => void) {
      decodeJPEGInBrowser(data, w, h, ptr).then(
        () => done(""),
        (e) => done(String(e?.message ?? e)),
      );
    },
    damage: schedule,
    resize(w: number, h: number) {
      painter?.resize(w, h);
      post({ type: "resize", w, h });
    },
    status(s: string) {
      if (s === "connected") post({ type: "connected" });
    },
    log: (message: string) => post({ type: "log", message }),
    mouseMode: (mode: number) => post({ type: "mouseMode", mode }),
    // the call back into Go waits for this callback to return, so it is made afterwards
    agent: () => setTimeout(() => post({ type: "agent", agent: api!.agentState() }), 0),
    clipboard: (text: string) => post({ type: "clipboard", text }),
    notice: (message: string) => post({ type: "notice", message }),
    cursorRect: (enabled: boolean, x: number, y: number, w: number, h: number) =>
      post({ type: "cursorRect", enabled, x, y, w, h }),
    cursor(
      visible: boolean,
      x: number,
      y: number,
      hotX: number,
      hotY: number,
      width: number,
      height: number,
      rgba: Uint8Array | null,
    ) {
      const buf = rgba ? rgba.slice().buffer : null;
      post(
        {
          type: "cursor",
          cursor: { visible, x, y, hotX, hotY, width, height, rgba: buf },
        },
        buf ? [buf] : [],
      );
    },
    // The client calls these with its lock held, and some of what they do calls it back (a stream's last picture goes into its
    // framebuffer): they run as tasks of their own, in order.
    streamCreate: (...a: Parameters<typeof streamCreate>) => later(() => streamCreate(...a)),
    streamUpdate: (...a: Parameters<typeof streamUpdate>) => later(() => streamUpdate(...a)),
    streamFrame: (id: number, mm: number, data: Uint8Array) => later(() => streams.get(id)?.dec.push(data, mm)),
    streamDestroy: (id: number) => later(() => streamDestroy(id)),
    // The sound is the client's goroutine calling: the bytes are copied here and decoded as tasks of their own.
    audioAvailable: (available: boolean) => post({ type: "audioAvailable", available }),
    audioStart: (channels: number, rate: number, mode: number) => sound.start(channels, rate, mode),
    audioData: (data: Uint8Array) => sound.data(data),
    audioStop: () => sound.stop(),
    audioVolume: (v: number[]) => sound.volume(v),
    audioMute: (mute: boolean) => sound.mute(mute),
    audioEnd: (message: string) => {
      sound.stop();
      post({ type: "audioEnd", message });
    },
    end: (code: string, message: string) => post({ type: "end", code, message }),
  });
}

/** The guest's own pixels, from the client's memory: the same whatever the box, the scale or the painter. */
async function screenshot(id: number) {
  try {
    const f = api?.surface();
    if (!f || !mem) throw new Error("no screen");
    const c = new OffscreenCanvas(f.w, f.h);
    const g = c.getContext("2d", { alpha: false })!;
    // A copy: the picture is encoded after this, while the client goes on drawing into its memory.
    const px = new Uint8ClampedArray(f.w * f.h * 4);
    px.set(new Uint8ClampedArray(mem.buffer, f.ptr, px.length));
    for (let i = 3; i < px.length; i += 4) px[i] = 255;
    g.putImageData(new ImageData(px, f.w, f.h), 0, 0);
    post({
      type: "screenshot",
      id,
      blob: await c.convertToBlob({ type: "image/png" }),
    });
  } catch (e) {
    post({ type: "screenshot", id, blob: null, error: String(e) });
  }
}

ctx.onmessage = async (ev: MessageEvent<ToWorker>) => {
  const m = ev.data;
  if (m.op === "init") {
    canvas = m.canvas;
    painter = choosePainter(canvas, m.painter ?? "auto");
    loading = load();
    try {
      await loading;
      post({ type: "loaded" });
    } catch (e) {
      post({
        type: "error",
        code: "load",
        message: e instanceof Error ? e.message : String(e),
      });
    }
    return;
  }
  try {
    await loading;
  } catch {
    return;
  }
  if (!api) return;
  const a = api;
  const log = (what: string, err: string | null) => err && post({ type: "log", message: `${what}: ${err}` });
  const sent = (what: string, err: string | null) => void (err && inputFailed(what, err));
  switch (m.op) {
    case "connect":
      connect({
        ...m.opts,
        browserJPEG:
          m.opts.jpeg !== "wasm" && typeof createImageBitmap === "function" && typeof OffscreenCanvas !== "undefined",
        video: m.opts.video === false ? [] : await supportedCodecs(),
        audio: m.opts.audio === false ? [] : await supportedAudioModes(),
      });
      break;
    case "key":
      sent("key", a.key(m.code, m.down));
      break;
    case "mouseAbs":
      sent("mouse", a.mouseAbs(m.x, m.y));
      break;
    case "mouseRel":
      sent("mouse", a.mouseRel(m.dx, m.dy));
      break;
    case "mouseButton":
      sent("mouse button", a.mouseButton(m.button, m.down));
      break;
    case "mouseMode":
      log("mouse mode", a.mouseMode(m.mode));
      break;
    case "wheel":
      sent("wheel", a.wheel(m.steps));
      break;
    case "releaseAll":
      sent("release", a.releaseAll());
      break;
    case "ctrlAltDel":
      sent("Ctrl+Alt+Del", a.ctrlAltDel());
      break;
    case "resize":
      log("resize", a.resize(m.w, m.h));
      break;
    case "setClipboard":
      log("clipboard", a.setClipboard(m.on));
      break;
    case "setPicture":
      log("picture", a.setPicture(m.mode));
      break;
    case "setAudio":
      a.setAudio(m.on);
      if (!m.on) sound.stop();
      break;
    case "clipboardSend":
      log("clipboard", a.clipboardSend(m.text));
      break;
    case "textPreedit":
      log("text input", a.textPreedit(m.begin, m.end, m.text));
      break;
    case "textCommit":
      log("text input", a.textCommit(m.text));
      break;
    case "perfReset":
      a.drawTimes();
      a.arrivalsReset();
      perf.reset(JSON.parse(a.stats()));
      break;
    case "view":
      painter?.view(m.w, m.h);
      break;
    case "testLoseContext":
      (painter as PainterGL | undefined)?.loseContext?.(m.lose);
      break;
    case "stats": {
      let s = JSON.parse(a.stats()) as Record<string, number>;
      if (m.timing) {
        if (!s["arr:on"]) {
          a.arrivals(true);
          s = JSON.parse(a.stats()) as Record<string, number>;
        }
        keepTiming();
      }
      const ag = a.agentState();
      perf.decodeTimes(JSON.parse(a.drawTimes()) as number[]);
      post({
        type: "stats",
        id: m.id,
        stats: {
          ...s,
          inputErrors,
          agent: +ag.connected,
          canResize: +ag.resize,
          canClipboard: +ag.clipboard,
          canTextInput: +ag.textInput,
        },
        perf: perf.report(performance.now(), s),
      });
      break;
    }
    case "screenshot":
      await screenshot(m.id);
      break;
    case "close":
      a.close();
      break;
  }
};

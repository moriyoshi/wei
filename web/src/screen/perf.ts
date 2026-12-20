// What it costs to show the picture, kept by the worker in small fixed rings and read through `stats()`.
// Recording is a few array writes per painted frame, so it is always on; nothing is computed until somebody asks.
// The ring is modelled on the one in the author's own compositor (internal/perf).

/** A bounded ring of numbers: the newest `cap` are kept. */
export class Ring {
  private v: Float64Array;
  private n = 0;
  constructor(readonly cap: number) {
    this.v = new Float64Array(cap);
  }
  push(x: number) {
    this.v[this.n % this.cap] = x;
    this.n++;
  }
  get size() {
    return Math.min(this.n, this.cap);
  }
  /** The kept values, oldest first. */
  values(): number[] {
    const k = this.size;
    const out = Array.from<number>({ length: k });
    for (let i = 0; i < k; i++) out[i] = this.v[(this.n - k + i) % this.cap]!;
    return out;
  }
}

/** The p-th percentile (0..1) of the values, nearest rank; 0 for none. */
export function percentile(vals: number[], p: number): number {
  if (vals.length === 0) return 0;
  const s = [...vals].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.max(0, Math.ceil(p * s.length) - 1))]!;
}

/**
 * When the display channel's messages reached the browser (the WebSocket's own delivery, before decoding), in milliseconds.
 * A message here is one WebSocket message: what the daemon read from the machine in one go. Recorded only while the
 * Performance panel asks (`stats` with `timing`), and from the first such request on.
 */
export interface ArrivalPerf {
  /** Seconds the numbers cover. */
  windowS: number;
  /** WebSocket messages and bytes received on the display channel. */
  messages: number;
  bytes: number;
  bytesPerSec: number;
  /** SPICE messages read on the display channel: those that change the picture, and the others (acks, pings, monitor and surface messages). */
  drawMsgs: number;
  otherMsgs: number;
  /** Time between two messages (pauses of 2 s and more are not gaps: see `idle`). */
  gapP50: number;
  gapP95: number;
  gapMax: number;
  /** Gaps longer than 33, 50 and 100 ms. */
  over33: number;
  over50: number;
  over100: number;
  /** Pauses of 2 s or more: the screen was still. */
  idle: number;
  /** Draw messages that arrive together (a burst is messages less than 4 ms apart), counted as they are read. */
  burstP50: number;
  burstP95: number;
  /** From the start of the burst that carried a change to the moment the viewer took it to paint it. */
  toPaintP50: number;
  toPaintP95: number;
  toPaintMax: number;
}

/** What the Performance panel shows. Times are milliseconds. */
export interface ScreenPerf {
  /** "webgl2" or "2d": how the picture is put on the canvas. */
  painter: string;
  /** The GPU as the browser names it ("" when it doesn't say); "software" painters are not used unless forced. */
  renderer: string;
  /** Why this painter and not the other, in a few words. */
  why: string;
  /** Frames painted a second, over the last few seconds. */
  fps: number;
  /** Upload time of a frame (the damage rectangle into the canvas or the texture), and the draw call after it. */
  uploadP50: number;
  uploadP95: number;
  drawP50: number;
  drawP95: number;
  /** Time between two painted frames. */
  intervalP50: number;
  intervalP95: number;
  /** The size of the damage that was painted, in pixels. */
  damageP50Px: number;
  damageP95Px: number;
  /** Megabytes a second the painter was given, over the last few seconds. */
  uploadMBps: number;
  /** The viewer's decode and draw time for a message that changed pixels (wasm), and how much of it was LZ4. */
  decodeP50: number;
  decodeP95: number;
  decodeAvg: number;
  lz4Share: number;
  /** Of the decode time, the share that was JPEG (the lossy pictures of video areas). */
  jpegShare: number;
  /** Bytes a second of images by encoding, over the last second or so: lossless LZ4, JPEG, and the lossless images that make a JPEG area exact. */
  bytesLZ4PerSec: number;
  bytesJPEGPerSec: number;
  bytesRefinePerSec: number;
  /** JPEG draws that could not be decoded here and were dropped (the machine is asked for the whole picture again). */
  jpegDrops: number;
  /** Messages that changed pixels, damage notices from the client, frames painted, notices that were joined into another frame. */
  messages: number;
  damages: number;
  paints: number;
  coalesced: number;
  /** How often the GPU's context was lost (the picture is painted whole again when it comes back). */
  contextLost: number;
  /** Milliseconds the worker has spent painting and decoding since the start or the last reset: the difference of two readings over the time between them is how busy it is. */
  paintMsTotal: number;
  decodeMsTotal: number;
  /** When the display channel's messages arrived; absent until the panel has asked for it. */
  arrival?: ArrivalPerf;
}

/** Reads the client's `arr:*` counters (microseconds) as an `ArrivalPerf`; undefined when it is not recording. */
export function arrivalFrom(g: Record<string, number>): ArrivalPerf | undefined {
  if (!g["arr:on"]) return undefined;
  const ms = (k: string) => (g[k] ?? 0) / 1000;
  const windowS = (g["arr:windowMs"] ?? 0) / 1000;
  const bytes = g["arr:bytes"] ?? 0;
  return {
    windowS,
    messages: g["arr:chunks"] ?? 0,
    bytes,
    bytesPerSec: windowS > 0 ? bytes / windowS : 0,
    drawMsgs: g["arr:draws"] ?? 0,
    otherMsgs: g["arr:others"] ?? 0,
    gapP50: ms("arr:gapP50us"),
    gapP95: ms("arr:gapP95us"),
    gapMax: ms("arr:gapMaxUs"),
    over33: g["arr:over33"] ?? 0,
    over50: g["arr:over50"] ?? 0,
    over100: g["arr:over100"] ?? 0,
    idle: g["arr:idle"] ?? 0,
    burstP50: g["arr:burstP50"] ?? 0,
    burstP95: g["arr:burstP95"] ?? 0,
    toPaintP50: ms("arr:toPaintP50us"),
    toPaintP95: ms("arr:toPaintP95us"),
    toPaintMax: ms("arr:toPaintMaxUs"),
  };
}

const KEEP = 512;
const WINDOW_MS = 5000;

/** The worker's recorder. */
export class PaintPerf {
  private up = new Ring(KEEP);
  private draw = new Ring(KEEP);
  private interval = new Ring(KEEP);
  private area = new Ring(KEEP);
  private decode = new Ring(1024);
  /** `[time, pixels]` of the last paints, for rates over a window. */
  private at = new Ring(KEEP * 2);
  private last = 0;
  damages = 0;
  paints = 0;
  contextLost = 0;
  private paintMs = 0;
  /** The client's counters when the recording began: what is reported is since then. */
  private base: Record<string, number> = {};
  /** The image byte counters at the last report, for the rates. */
  private enc?: {
    t: number;
    lz4: number;
    jpeg: number;
    refine: number;
    rates: [number, number, number];
  };
  painter = "";
  renderer = "";
  why = "";

  /** Starts the numbers over (the Performance panel's Reset), and the painter's identity stays. */
  reset(goStats: Record<string, number>) {
    this.up = new Ring(KEEP);
    this.draw = new Ring(KEEP);
    this.interval = new Ring(KEEP);
    this.area = new Ring(KEEP);
    this.decode = new Ring(1024);
    this.at = new Ring(KEEP * 2);
    this.last = 0;
    this.damages = this.paints = this.paintMs = 0;
    this.base = {
      decodeNanos: goStats.decodeNanos ?? 0,
      damagedMsgs: goStats.damagedMsgs ?? 0,
      lz4Nanos: goStats.lz4Nanos ?? 0,
      jpegNanos: goStats.jpegNanos ?? 0,
    };
    this.enc = undefined;
  }

  damage() {
    this.damages++;
  }
  /** One painted frame: when it began (ms), the upload and draw times (ms), and the damage's size in pixels. */
  frame(t0: number, upMs: number, drawMs: number, px: number) {
    this.paints++;
    this.paintMs += upMs + drawMs;
    this.up.push(upMs);
    this.draw.push(drawMs);
    this.area.push(px);
    if (this.last) this.interval.push(t0 - this.last);
    this.last = t0;
    this.at.push(t0);
    this.at.push(px);
  }
  decodeTimes(nanos: number[]) {
    for (const n of nanos) this.decode.push(n / 1e6);
  }

  report(now: number, goStats: Record<string, number>): ScreenPerf {
    const a = this.at.values();
    let n = 0;
    let px = 0;
    let first = 0;
    for (let i = 0; i + 1 < a.length; i += 2) {
      if (now - a[i]! > WINDOW_MS) continue;
      if (!n) first = a[i]!;
      n++;
      px += a[i + 1]!;
    }
    const span = n > 1 ? (a[a.length - 2]! - first) / 1000 : 0;
    const dec = this.decode.values();
    const msgs = (goStats.damagedMsgs ?? 0) - (this.base.damagedMsgs ?? 0);
    const dn = (goStats.decodeNanos ?? 0) - (this.base.decodeNanos ?? 0);
    const ln = (goStats.lz4Nanos ?? 0) - (this.base.lz4Nanos ?? 0);
    const jn = (goStats.jpegNanos ?? 0) - (this.base.jpegNanos ?? 0);
    const lz = goStats.bytesLZ4 ?? 0;
    const jp = goStats.bytesJPEG ?? 0;
    const rf = goStats.bytesRefine ?? 0;
    if (!this.enc) this.enc = { t: now, lz4: lz, jpeg: jp, refine: rf, rates: [0, 0, 0] };
    else if (now - this.enc.t >= 900) {
      const s = (now - this.enc.t) / 1000;
      this.enc = {
        t: now,
        lz4: lz,
        jpeg: jp,
        refine: rf,
        rates: [(lz - this.enc.lz4) / s, (jp - this.enc.jpeg) / s, (rf - this.enc.refine) / s],
      };
    }
    const up = this.up.values();
    const dr = this.draw.values();
    const iv = this.interval.values();
    const ar = this.area.values();
    return {
      painter: this.painter,
      renderer: this.renderer,
      why: this.why,
      fps: span > 0 ? (n - 1) / span : 0,
      uploadP50: percentile(up, 0.5),
      uploadP95: percentile(up, 0.95),
      drawP50: percentile(dr, 0.5),
      drawP95: percentile(dr, 0.95),
      intervalP50: percentile(iv, 0.5),
      intervalP95: percentile(iv, 0.95),
      damageP50Px: percentile(ar, 0.5),
      damageP95Px: percentile(ar, 0.95),
      uploadMBps: span > 0 ? (px * 4) / span / 1e6 : 0,
      decodeP50: percentile(dec, 0.5),
      decodeP95: percentile(dec, 0.95),
      decodeAvg: msgs > 0 ? dn / msgs / 1e6 : 0,
      lz4Share: dn > 0 ? ln / dn : 0,
      jpegShare: dn > 0 ? jn / dn : 0,
      bytesLZ4PerSec: this.enc.rates[0],
      bytesJPEGPerSec: this.enc.rates[1],
      bytesRefinePerSec: this.enc.rates[2],
      jpegDrops: goStats.jpegDrops ?? 0,
      messages: msgs,
      damages: this.damages,
      paints: this.paints,
      coalesced: Math.max(0, this.damages - this.paints),
      contextLost: this.contextLost,
      paintMsTotal: this.paintMs,
      decodeMsTotal: dn / 1e6,
      arrival: arrivalFrom(goStats),
    };
  }
}

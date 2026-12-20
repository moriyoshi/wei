// Video streams of the SPICE display channel: what the machine's server sends for a picture that changes all the time (a film in a
// player), instead of images. The client (Go) checks the messages and hands over each stream's frames, still encoded; this decodes them
// with the browser's decoders (WebCodecs for VP8, VP9 and H.264; the image decoder for MJPEG, which WebCodecs does not have) and
// gives the painter a frame to show where the stream is.

export type Codec = "mjpeg" | "vp8" | "h264" | "vp9";
/** SPICE_VIDEO_CODEC_TYPE_*. */
const CODEC_NAMES: Record<number, Codec> = {
  1: "mjpeg",
  2: "vp8",
  3: "h264",
  4: "vp9",
};
export const codecName = (n: number): Codec | undefined => CODEC_NAMES[n];

/** What a stream is and where it shows. Positions are in the guest's pixels; `clip` is x0, y0, x1, y1 for each rectangle, or null for all. */
export interface StreamGeometry {
  id: number;
  codec: Codec;
  w: number;
  h: number;
  x: number;
  y: number;
  dw: number;
  dh: number;
  clip: Int32Array | null;
}

/** A decoded picture: a VideoFrame (WebCodecs) or an ImageBitmap (MJPEG). Both are closed when no longer needed. */
export type Picture = VideoFrame | ImageBitmap;

/** Whether a frame of this codec can be decoded without the ones before it. Frames the decoder can't start with are dropped. */
export function isKeyFrame(codec: Codec, d: Uint8Array): boolean {
  switch (codec) {
    case "mjpeg":
      return true;
    case "vp8":
      return d.length > 0 && (d[0]! & 1) === 0;
    case "vp9": {
      // uncompressed header: frame_marker(2) profile_low(1) profile_high(1) [reserved(1) if profile 3] show_existing_frame(1) frame_type(1)
      if (d.length < 1 || d[0]! >> 6 !== 2) return false;
      const profile = ((d[0]! >> 5) & 1) | (((d[0]! >> 4) & 1) << 1);
      let bit = 4 + (profile === 3 ? 1 : 0);
      const at = (i: number) => (d[i >> 3]! >> (7 - (i & 7))) & 1;
      if (bit >> 3 >= d.length) return false;
      if (at(bit)) return false; // show_existing_frame
      bit++;
      return bit >> 3 < d.length && at(bit) === 0; // frame_type 0 is a key frame
    }
    case "h264": {
      for (const n of nalUnits(d)) {
        const t = d[n]! & 0x1f;
        if (t === 5) return true; // IDR slice
      }
      return false;
    }
  }
}

/** The offsets of the NAL unit headers in an Annex B stream (00 00 01 or 00 00 00 01 before each). */
export function* nalUnits(d: Uint8Array): Generator<number> {
  for (let i = 0; i + 3 < d.length; i++) {
    if (d[i] === 0 && d[i + 1] === 0 && d[i + 2] === 1) yield i + 3;
  }
}

/** The codec string of WebCodecs for a stream, from its first key frame. H.264 says its profile and level in the SPS. */
export function codecString(codec: Codec, d: Uint8Array): string {
  switch (codec) {
    case "vp8":
      return "vp8";
    case "vp9":
      return "vp09.00.10.08";
    case "h264": {
      for (const n of nalUnits(d)) {
        if ((d[n]! & 0x1f) === 7 && n + 3 < d.length) {
          const hex = (b: number) => b.toString(16).padStart(2, "0");
          return `avc1.${hex(d[n + 1]!)}${hex(d[n + 2]!)}${hex(d[n + 3]!)}`;
        }
      }
      return "avc1.42E01E";
    }
    default:
      return "";
  }
}

/** The codecs this browser can decode, best first: VP8, H.264, VP9, then MJPEG, which every browser can. */
export async function supportedCodecs(): Promise<Codec[]> {
  const out: Codec[] = [];
  if (typeof VideoDecoder !== "undefined" && typeof EncodedVideoChunk !== "undefined") {
    for (const [name, codec] of [
      ["vp8", "vp8"],
      ["h264", "avc1.42E01E"],
      ["vp9", "vp09.00.10.08"],
    ] as const) {
      try {
        const r = await VideoDecoder.isConfigSupported({
          codec,
          optimizeForLatency: true,
        });
        if (r.supported) out.push(name);
      } catch {
        // not a codec here
      }
    }
  }
  // The server sends MJPEG streams to a viewer that says nothing about codecs, so this one is always said: it can be shown.
  if (typeof createImageBitmap === "function" && typeof Blob !== "undefined") out.push("mjpeg");
  return out;
}

/** The most frames that wait to be decoded before a stream is given up: a decoder that is this far behind will not catch up. */
const MAX_QUEUE = 30;

/** Decodes the frames of one stream, in order, and gives each picture to `out`. Failure is told once, to `fail`. */
export class StreamDecoder {
  private dec: VideoDecoder | undefined;
  private configured = false;
  private dead = false;
  private busy = false;
  private pending: Uint8Array | undefined;
  /** The decoders are asked for in order and a picture that comes after the stream is gone is closed at once. */
  frames = 0;

  constructor(
    readonly codec: Codec,
    private out: (p: Picture) => void,
    private fail: (why: string) => void,
  ) {}

  push(data: Uint8Array, mmTime: number) {
    if (this.dead) return;
    if (this.codec === "mjpeg") return this.pushImage(data);
    const key = isKeyFrame(this.codec, data);
    if (!this.configured) {
      if (!key) return; // wait for something to start from
      this.configure(data);
      if (this.dead) return;
    }
    const dec = this.dec!;
    if (dec.decodeQueueSize > MAX_QUEUE) return this.die("the decoder is too far behind");
    try {
      dec.decode(
        new EncodedVideoChunk({
          type: key ? "key" : "delta",
          timestamp: mmTime * 1000,
          data,
        }),
      );
    } catch (e) {
      this.die(e instanceof Error ? e.message : String(e));
    }
  }

  private configure(first: Uint8Array) {
    try {
      this.dec = new VideoDecoder({
        output: (f) => {
          if (this.dead) f.close();
          else {
            this.frames++;
            this.out(f);
          }
        },
        error: (e) => this.die(e.message),
      });
      this.dec.configure({
        codec: codecString(this.codec, first),
        optimizeForLatency: true,
      });
      this.configured = true;
    } catch (e) {
      this.die(e instanceof Error ? e.message : String(e));
    }
  }

  /** MJPEG: one decode at a time; frames that come meanwhile are replaced by the newest (each one is a whole picture). */
  private pushImage(data: Uint8Array) {
    if (this.busy) {
      this.pending = data;
      return;
    }
    this.busy = true;
    createImageBitmap(new Blob([data as BlobPart], { type: "image/jpeg" })).then(
      (b) => {
        this.busy = false;
        if (this.dead) b.close();
        else {
          this.frames++;
          this.out(b);
        }
        const next = this.pending;
        this.pending = undefined;
        if (next && !this.dead) this.pushImage(next);
      },
      (e) => this.die(e instanceof Error ? e.message : "a picture could not be decoded"),
    );
  }

  private die(why: string) {
    if (this.dead) return;
    this.dead = true;
    this.close();
    this.fail(why);
  }

  close() {
    this.dead = true;
    this.pending = undefined;
    try {
      if (this.dec && this.dec.state !== "closed") this.dec.close();
    } catch {
      // closed already
    }
  }
}

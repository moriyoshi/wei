import { afterEach, describe, expect, it, vi } from "vitest";
import { StreamDecoder, codecString, isKeyFrame, supportedCodecs } from "../src/screen/video";

const bytes = (...n: number[]) => new Uint8Array(n);

describe("key frames", () => {
  it("VP8: bit 0 of the first byte is 0 for a key frame", () => {
    expect(isKeyFrame("vp8", bytes(0x10, 0, 0))).toBe(true);
    expect(isKeyFrame("vp8", bytes(0x11, 0, 0))).toBe(false);
    expect(isKeyFrame("vp8", bytes())).toBe(false);
  });
  it("VP9: frame_type 0 and not show_existing_frame", () => {
    // marker 10, profile 0 (two 0 bits), show_existing 0, frame_type 0
    expect(isKeyFrame("vp9", bytes(0b10000000))).toBe(true);
    expect(isKeyFrame("vp9", bytes(0b10000100))).toBe(false); // frame_type 1
    expect(isKeyFrame("vp9", bytes(0b10001000))).toBe(false); // show_existing_frame
    expect(isKeyFrame("vp9", bytes(0b01000000))).toBe(false); // not the marker
    expect(isKeyFrame("vp9", bytes())).toBe(false);
    // profile 3 has a reserved bit before show_existing_frame
    expect(isKeyFrame("vp9", bytes(0b10110000))).toBe(true);
  });
  it("H.264: an IDR slice, in a stream of NAL units behind start codes", () => {
    const sps = [0, 0, 0, 1, 0x67, 0x64, 0x00, 0x1f, 0xac];
    const idr = [0, 0, 1, 0x65, 0x88];
    const p = [0, 0, 0, 1, 0x41, 0x9a];
    expect(isKeyFrame("h264", new Uint8Array([...sps, ...idr]))).toBe(true);
    expect(isKeyFrame("h264", new Uint8Array(p))).toBe(false);
    expect(isKeyFrame("h264", bytes())).toBe(false);
  });
  it("MJPEG: every frame", () => expect(isKeyFrame("mjpeg", bytes(0xff, 0xd8))).toBe(true));
});

describe("codec strings", () => {
  it("H.264 takes profile, constraints and level from the SPS", () => {
    expect(codecString("h264", new Uint8Array([0, 0, 0, 1, 0x67, 0x64, 0x00, 0x1f, 0xac]))).toBe("avc1.64001f");
    expect(codecString("h264", bytes(0, 0, 1, 0x65))).toBe("avc1.42E01E");
  });
  it("VP8 and VP9", () => {
    expect(codecString("vp8", bytes())).toBe("vp8");
    expect(codecString("vp9", bytes())).toMatch(/^vp09\./);
  });
});

class FakeDecoder {
  static made: FakeDecoder[] = [];
  state = "unconfigured";
  decodeQueueSize = 0;
  configured: unknown;
  chunks: { type: string; timestamp: number }[] = [];
  constructor(public init: { output: (f: { close(): void }) => void; error: (e: Error) => void }) {
    FakeDecoder.made.push(this);
  }
  configure(c: unknown) {
    this.configured = c;
    this.state = "configured";
  }
  decode(c: { type: string; timestamp: number }) {
    this.chunks.push(c);
  }
  close() {
    this.state = "closed";
  }
  static isConfigSupported = async (c: { codec: string }) => ({ supported: c.codec !== "vp09.00.10.08" });
}

function fake() {
  FakeDecoder.made = [];
  vi.stubGlobal("VideoDecoder", FakeDecoder);
  vi.stubGlobal(
    "EncodedVideoChunk",
    class {
      constructor(public o: { type: string; timestamp: number }) {
        Object.assign(this, o);
      }
    },
  );
}
afterEach(() => vi.unstubAllGlobals());

describe("the decoder of a stream", () => {
  it("waits for a key frame, then decodes in order with the stream's times", () => {
    fake();
    const out: unknown[] = [];
    const d = new StreamDecoder(
      "vp8",
      (p) => out.push(p),
      () => {},
    );
    d.push(bytes(0x11), 1); // a delta frame first: nothing to start from
    expect(FakeDecoder.made.length).toBe(0);
    d.push(bytes(0x10), 2);
    d.push(bytes(0x11), 3);
    const dec = FakeDecoder.made[0]!;
    expect(dec.configured).toMatchObject({ codec: "vp8", optimizeForLatency: true });
    expect(dec.chunks.map((c) => [c.type, c.timestamp])).toEqual([
      ["key", 2000],
      ["delta", 3000],
    ]);
  });

  it("hands on the pictures, and closes one that comes after the stream is closed", () => {
    fake();
    const out: unknown[] = [];
    const d = new StreamDecoder(
      "vp8",
      (p) => out.push(p),
      () => {},
    );
    d.push(bytes(0x10), 1);
    const dec = FakeDecoder.made[0]!;
    const closed = vi.fn();
    dec.init.output({ close: closed });
    expect(out.length).toBe(1);
    d.close();
    dec.init.output({ close: closed });
    expect(closed).toHaveBeenCalledTimes(1);
    expect(out.length).toBe(1);
  });

  it("a decoder error is told once, and ends the stream", () => {
    fake();
    const fail = vi.fn();
    const d = new StreamDecoder("vp8", () => {}, fail);
    d.push(bytes(0x10), 1);
    const dec = FakeDecoder.made[0]!;
    dec.init.error(new Error("bad"));
    dec.init.error(new Error("worse"));
    expect(fail).toHaveBeenCalledTimes(1);
    expect(fail).toHaveBeenCalledWith("bad");
    d.push(bytes(0x10), 2);
    expect(dec.chunks.length).toBe(1);
    expect(dec.state).toBe("closed");
  });

  it("a decoder that is far behind ends the stream", () => {
    fake();
    const fail = vi.fn();
    const d = new StreamDecoder("vp8", () => {}, fail);
    d.push(bytes(0x10), 1);
    FakeDecoder.made[0]!.decodeQueueSize = 500;
    d.push(bytes(0x11), 2);
    expect(fail).toHaveBeenCalledTimes(1);
  });

  it("a codec the browser refuses ends the stream", () => {
    fake();
    vi.stubGlobal(
      "VideoDecoder",
      class extends FakeDecoder {
        configure(): void {
          throw new Error("no such codec");
        }
      },
    );
    const fail = vi.fn();
    new StreamDecoder("vp8", () => {}, fail).push(bytes(0x10), 1);
    expect(fail).toHaveBeenCalledWith("no such codec");
  });
});

describe("the codecs said to the server", () => {
  it("are those the browser says it can decode, best first, with MJPEG last", async () => {
    fake();
    vi.stubGlobal("createImageBitmap", () => Promise.resolve({}));
    expect(await supportedCodecs()).toEqual(["vp8", "h264", "mjpeg"]);
  });
  it("are none without a decoder of any kind", async () => {
    vi.stubGlobal("VideoDecoder", undefined);
    vi.stubGlobal("createImageBitmap", undefined);
    expect(await supportedCodecs()).toEqual([]);
  });
});

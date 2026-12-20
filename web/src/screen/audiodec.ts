// The machine's sound in the worker: raw S16 or Opus (WebCodecs) in, Float32 out for the page's AudioWorklet.
// Bounded: an Opus decoder with more than MAX_QUEUE packets waiting loses the new ones, a packet over MAX_PACKET bytes is
// dropped, and nothing of the sound is logged.
import { s16ToFloat } from "./audioring";
import type { AudioMsg } from "./protocol";

const MODE_RAW = 1;
const MODE_OPUS = 3;
const MAX_QUEUE = 12;
const MAX_PACKET = 64 << 10;

/** What this browser can play, for the client to say to the machine: raw always, Opus where WebCodecs decodes it. */
export async function supportedAudioModes(): Promise<string[]> {
  const modes = ["raw"];
  try {
    const AD = (globalThis as any).AudioDecoder as
      | { isConfigSupported(c: object): Promise<{ supported?: boolean }> }
      | undefined;
    if (
      AD &&
      (
        await AD.isConfigSupported({
          codec: "opus",
          sampleRate: 48000,
          numberOfChannels: 2,
        })
      ).supported
    )
      modes.push("opus");
  } catch {
    // no Opus: raw it is
  }
  return modes;
}

type Emit = (m: AudioMsg, transfer: Transferable[]) => void;

export class AudioFromMachine {
  private mode = MODE_RAW;
  private channels = 2;
  private dec: any;
  private ts = 0;
  private vol = 1;
  /** Packets lost to a full decoder queue or a bad packet (counted, for the stats). */
  lost = 0;

  constructor(
    private readonly emit: Emit,
    private readonly log: (m: string) => void,
  ) {}

  start(channels: number, rate: number, mode: number) {
    this.closeDecoder();
    this.channels = channels;
    this.mode = mode;
    if (mode === MODE_OPUS) {
      const AD = (globalThis as any).AudioDecoder;
      const dec = new AD({
        output: (d: any) => {
          if (this.dec !== dec) return d.close();
          try {
            const n = d.numberOfFrames * d.numberOfChannels;
            const out = new Float32Array(n);
            d.copyTo(out, { planeIndex: 0, format: "f32" });
            if (d.numberOfChannels !== this.channels) {
              this.channels = d.numberOfChannels;
              this.emit({ op: "start", channels: this.channels, rate: d.sampleRate }, []);
            }
            this.emit({ op: "pcm", samples: out }, [out.buffer]);
          } finally {
            d.close();
          }
        },
        error: (e: Error) => this.log(`audio decoder: ${String(e.message ?? e).slice(0, 120)}`),
      });
      dec.configure({
        codec: "opus",
        sampleRate: rate,
        numberOfChannels: channels,
      });
      this.dec = dec;
    }
    this.emit({ op: "start", channels, rate, opus: mode === MODE_OPUS }, []);
  }

  data(b: Uint8Array) {
    if (b.byteLength === 0 || b.byteLength > MAX_PACKET) {
      this.lost++;
      return;
    }
    if (this.mode === MODE_OPUS) {
      const dec = this.dec;
      if (!dec || dec.state !== "configured") return;
      if (dec.decodeQueueSize > MAX_QUEUE) {
        this.lost++;
        return;
      }
      const AEC = (globalThis as any).EncodedAudioChunk;
      dec.decode(
        new AEC({
          type: "key",
          timestamp: (this.ts += 20000),
          data: b.slice(),
        }),
      );
      return;
    }
    const samples = s16ToFloat(b);
    this.emit({ op: "pcm", samples }, [samples.buffer]);
  }

  stop() {
    this.closeDecoder();
    this.emit({ op: "stop" }, []);
  }

  volume(v: number[]) {
    this.vol = v.length ? Math.max(...v) / 65535 : 1;
    this.emit({ op: "level", gain: this.vol }, []);
  }

  mute(m: boolean) {
    this.emit({ op: "mute", mute: m }, []);
  }

  private closeDecoder() {
    const d = this.dec;
    this.dec = undefined;
    try {
      if (d && d.state !== "closed") d.close();
    } catch {
      // already closed
    }
  }
}

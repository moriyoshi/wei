// Plays the machine's sound in the page: an AudioContext with the worklet of audio-worklet.ts (the jitter buffer is there),
// a gain for the person's volume and mute and the machine's own. Created when the person turns Sound on (that press is the
// gesture a browser wants), closed when it is turned off. Nothing is stored and nothing is recorded.
import workletUrl from "./audio-worklet.ts?worker&url";
import type { RingStats } from "./audioring";
import type { AudioMsg } from "./protocol";

/** What the page keeps for the person: the volume (0 to 1) of the next session, and whether it is muted. */
export interface SoundStats extends RingStats {
  /** The context's state, and its rate. */
  state: string;
  rate: number;
  /** The worklet's frames, as the test hooks read them. */
  enabled: boolean;
}

export class SoundPlayer {
  private ctx?: AudioContext;
  private node?: AudioWorkletNode;
  private gain?: GainNode;
  private ready: Promise<void> | undefined;
  private pending: AudioMsg[] = [];
  private volume = 1;
  private muted = false;
  private machineGain = 1;
  private machineMute = false;
  private last: RingStats = {
    received: 0,
    dropped: 0,
    played: 0,
    underruns: 0,
    bufferedMs: 0,
    peak: 0,
  };
  private fmt: { channels: number; rate: number } | undefined;

  constructor(
    private readonly onError: (message: string) => void,
    private readonly onStats?: (s: RingStats) => void,
  ) {}

  get enabled(): boolean {
    return !!this.ctx;
  }

  /** Must be called from the person's press. */
  enable(): Promise<void> {
    if (this.ready) return this.ready;
    this.ready = (async () => {
      try {
        const Ctx = (globalThis as any).AudioContext as typeof AudioContext | undefined;
        if (!Ctx || !("audioWorklet" in Ctx.prototype))
          throw new Error("This browser can't play sound from a page (no AudioWorklet).");
        const ctx = new Ctx({ latencyHint: "interactive" });
        this.ctx = ctx;
        await ctx.audioWorklet.addModule(workletUrl);
        const node = new AudioWorkletNode(ctx, "machine-sound", {
          numberOfInputs: 0,
          outputChannelCount: [2],
        });
        node.port.onmessage = (ev: MessageEvent) => {
          if (ev.data?.op === "stats") {
            this.last = ev.data.stats;
            this.onStats?.(this.last);
          }
        };
        const gain = ctx.createGain();
        node.connect(gain).connect(ctx.destination);
        this.node = node;
        this.gain = gain;
        this.applyGain();
        if (this.fmt) node.port.postMessage({ op: "start", ...this.fmt });
        for (const m of this.pending.splice(0)) this.feed(m);
        await ctx.resume();
      } catch (e) {
        this.close();
        const msg = e instanceof Error ? e.message : String(e);
        this.onError(`Sound could not be started: ${msg.slice(0, 160)}`);
      }
    })();
    return this.ready;
  }

  close() {
    this.ready = undefined;
    this.pending = [];
    try {
      this.node?.disconnect();
      void this.ctx?.close();
    } catch {
      // already closed
    }
    this.node = undefined;
    this.ctx = undefined;
    this.gain = undefined;
  }

  feed(m: AudioMsg) {
    switch (m.op) {
      case "level":
        this.machineGain = m.gain;
        this.applyGain();
        return;
      case "mute":
        this.machineMute = m.mute;
        this.applyGain();
        return;
      case "start":
        this.fmt = { channels: m.channels, rate: m.rate };
        break;
      case "stop":
        this.fmt = undefined;
        break;
    }
    if (!this.node) {
      if (this.ctx && this.pending.length < 64) this.pending.push(m); // the worklet is still loading
      return;
    }
    if (m.op === "pcm") this.node.port.postMessage(m, [m.samples.buffer]);
    else this.node.port.postMessage(m);
  }

  setVolume(v: number) {
    this.volume = Math.min(Math.max(v, 0), 1);
    this.applyGain();
  }

  setMuted(m: boolean) {
    this.muted = m;
    this.applyGain();
  }

  private applyGain() {
    if (!this.gain) return;
    const g = this.muted || this.machineMute ? 0 : this.volume * this.machineGain;
    this.gain.gain.value = g * g; // a squared curve: a slider's middle sounds like the middle
  }

  stats(): SoundStats {
    return {
      ...this.last,
      state: this.ctx?.state ?? "none",
      rate: this.ctx?.sampleRate ?? 0,
      enabled: this.enabled,
    };
  }
}

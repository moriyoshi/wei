// The AudioWorklet that plays the machine's sound. It runs on the audio thread and holds the jitter buffer (audioring.ts).
// What it is sent: {op:"start",channels,rate}, {op:"pcm",samples:Float32Array} (interleaved), {op:"stop"}, {op:"stats"}.
import { AudioRing } from "./audioring";

declare const sampleRate: number;
declare function registerProcessor(name: string, ctor: new (opts?: unknown) => unknown): void;
declare class AudioWorkletProcessor {
  readonly port: MessagePort;
}

class MachineSound extends AudioWorkletProcessor {
  private ring = new AudioRing(sampleRate);
  private sinceReport = 0;
  constructor() {
    super();
    this.port.onmessage = (ev: MessageEvent) => {
      const m = ev.data;
      if (m.op === "start") this.ring.start(m.channels, m.rate);
      else if (m.op === "pcm") this.ring.push(m.samples);
      else if (m.op === "stop") this.ring.stop();
    };
  }
  process(_in: Float32Array[][], out: Float32Array[][]): boolean {
    const o = out[0]!;
    this.ring.pull(o[0]!, o[1] ?? o[0]!);
    this.sinceReport += o[0]!.length;
    if (this.sinceReport >= sampleRate / 4) {
      this.sinceReport = 0;
      this.port.postMessage({ op: "stats", stats: this.ring.stats() });
    }
    return true;
  }
}
registerProcessor("machine-sound", MachineSound);

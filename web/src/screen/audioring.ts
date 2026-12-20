// The jitter buffer of the machine's sound: pure logic, used by the AudioWorklet (audio-worklet.ts) and tested without one.
//
// Frames arrive as interleaved Float32 at the machine's rate and come out as stereo at the context's rate (linear
// interpolation). Bounded: past `maxMs` buffered, the oldest sound is dropped down to `targetMs` (and counted), so a page
// that was in the background for a while does not play a late backlog. A stream starts playing once `targetMs` is
// buffered, and goes back to buffering (silence) when it runs dry.

export interface RingStats {
  /** Frames taken in, dropped for overflow, and played; underruns are the times it ran dry. */
  received: number;
  dropped: number;
  played: number;
  underruns: number;
  bufferedMs: number;
  /** The loudest output sample since the last report (0 to 1): how a test knows that sound, and not silence, was played. */
  peak: number;
}

export class AudioRing {
  private buf: Float32Array = new Float32Array(0);
  private ch = 2;
  private srcRate = 48000;
  private head = 0; // index in frames of the first unplayed frame
  private len = 0; // frames held
  private pos = 0; // fractional position inside frame `head`
  private playing = false;
  received = 0;
  dropped = 0;
  played = 0;
  underruns = 0;
  private peak = 0;

  constructor(
    private readonly outRate: number,
    readonly targetMs = 120,
    readonly maxMs = 300,
  ) {}

  /** A new stream (or a changed format): what is buffered of the old one goes. */
  start(channels: number, rate: number) {
    this.ch = Math.min(Math.max(channels | 0, 1), 8);
    this.srcRate = Math.min(Math.max(rate | 0, 8000), 192000);
    this.buf = new Float32Array(Math.ceil(((this.srcRate * this.maxMs) / 1000) * 1.25) * this.ch);
    this.head = this.len = 0;
    this.pos = 0;
    this.playing = false;
  }

  stop() {
    this.head = this.len = 0;
    this.pos = 0;
    this.playing = false;
  }

  private cap() {
    return this.buf.length / this.ch;
  }

  /** Interleaved frames at the stream's rate. */
  push(samples: Float32Array) {
    const cap = this.cap();
    if (cap === 0) return;
    const maxFrames = Math.floor((this.srcRate * this.maxMs) / 1000);
    let n = Math.floor(samples.length / this.ch);
    let from = 0;
    this.received += n;
    if (n > maxFrames) {
      this.dropped += n - maxFrames;
      from = n - maxFrames;
      n = maxFrames;
    }
    const targetFrames = Math.floor((this.srcRate * this.targetMs) / 1000);
    if (this.len + n > maxFrames) {
      // drop the oldest: keep the target's worth of the old plus all the new
      const keep = Math.max(0, Math.min(this.len, targetFrames - n));
      const drop = this.len - keep;
      this.dropped += drop;
      this.head = (this.head + drop) % cap;
      this.len = keep;
      this.pos = 0;
    }
    for (let i = 0; i < n; i++) {
      const at = ((this.head + this.len + i) % cap) * this.ch;
      const src = (from + i) * this.ch;
      for (let c = 0; c < this.ch; c++) this.buf[at + c] = samples[src + c]!;
    }
    this.len += n;
  }

  bufferedMs(): number {
    return (this.len * 1000) / this.srcRate;
  }

  /** Fills `left` and `right` (the same length) with the next sound, or silence. */
  pull(left: Float32Array, right: Float32Array) {
    const n = left.length;
    const cap = this.cap();
    if (!this.playing && cap > 0 && this.bufferedMs() >= this.targetMs) this.playing = true;
    if (!this.playing) {
      left.fill(0);
      right.fill(0);
      return;
    }
    const step = this.srcRate / this.outRate;
    for (let i = 0; i < n; i++) {
      if (this.len < 2) {
        // dry: silence from here, and buffer again before the next sound
        this.underruns++;
        this.playing = false;
        for (let j = i; j < n; j++) left[j] = right[j] = 0;
        return;
      }
      const a = this.head * this.ch;
      const b = ((this.head + 1) % cap) * this.ch;
      const f = this.pos;
      const r = this.ch > 1 ? 1 : 0;
      left[i] = this.buf[a]! * (1 - f) + this.buf[b]! * f;
      right[i] = this.buf[a + r]! * (1 - f) + this.buf[b + r]! * f;
      const m = Math.max(Math.abs(left[i]!), Math.abs(right[i]!));
      if (m > this.peak) this.peak = m;
      this.pos += step;
      const whole = Math.floor(this.pos);
      if (whole > 0) {
        const adv = Math.min(whole, this.len);
        this.head = (this.head + adv) % cap;
        this.len -= adv;
        this.pos -= whole;
      }
    }
    this.played += n;
  }

  stats(): RingStats {
    const peak = this.peak;
    this.peak = 0;
    return {
      received: this.received,
      dropped: this.dropped,
      played: this.played,
      underruns: this.underruns,
      bufferedMs: this.bufferedMs(),
      peak,
    };
  }
}

/** Interleaved S16LE bytes to Float32. A trailing partial sample is ignored. */
export function s16ToFloat(b: Uint8Array): Float32Array {
  const n = b.byteLength >> 1;
  const out = new Float32Array(n);
  const dv = new DataView(b.buffer, b.byteOffset, n * 2);
  for (let i = 0; i < n; i++) out[i] = dv.getInt16(i * 2, true) / 32768;
  return out;
}

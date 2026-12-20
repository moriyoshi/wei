import { describe, expect, it } from "vitest";
import { AudioRing, s16ToFloat } from "../src/screen/audioring";

const ramp = (frames: number, ch = 2, v = 0.5) => new Float32Array(frames * ch).fill(v);
const pull = (r: AudioRing, n: number) => {
  const l = new Float32Array(n);
  const rr = new Float32Array(n);
  r.pull(l, rr);
  return { l, r: rr };
};

describe("AudioRing", () => {
  it("plays silence until the target is buffered, then the sound", () => {
    const r = new AudioRing(48000, 100, 300);
    r.start(2, 48000);
    r.push(ramp(2400)); // 50 ms: not yet
    expect(pull(r, 128).l.every((x) => x === 0)).toBe(true);
    r.push(ramp(2800)); // 108 ms in all
    expect(pull(r, 128).l.every((x) => Math.abs(x - 0.5) < 1e-6)).toBe(true);
  });

  it("runs dry into silence, counts it, and buffers again before playing", () => {
    const r = new AudioRing(48000, 20, 300);
    r.start(2, 48000);
    r.push(ramp(960));
    pull(r, 960);
    const out = pull(r, 128);
    expect(out.l.every((x) => x === 0)).toBe(true);
    expect(r.underruns).toBe(1);
    r.push(ramp(300)); // under the target: still silent
    expect(pull(r, 64).l.every((x) => x === 0)).toBe(true);
  });

  it("is bounded: past the maximum the oldest sound is dropped, down to the target", () => {
    const r = new AudioRing(48000, 100, 300);
    r.start(2, 48000);
    for (let i = 0; i < 100; i++) r.push(ramp(480)); // 1 s of sound pushed with nothing played
    expect(r.bufferedMs()).toBeLessThanOrEqual(300);
    expect(r.dropped).toBeGreaterThan(0);
    expect(r.received).toBe(48000);
  });

  it("a packet larger than the whole buffer keeps its end and never overflows", () => {
    const r = new AudioRing(48000, 100, 300);
    r.start(2, 48000);
    r.push(ramp(48000 * 10));
    expect(r.bufferedMs()).toBeLessThanOrEqual(300);
  });

  it("resamples to the context's rate", () => {
    const r = new AudioRing(48000, 20, 300);
    r.start(1, 24000);
    r.push(new Float32Array(6000).fill(0.25)); // 250 ms
    const out = pull(r, 4800); // 100 ms at 48 kHz take 100 ms of the stream either way
    expect(out.l.every((x) => Math.abs(x - 0.25) < 1e-6)).toBe(true);
    expect(r.bufferedMs()).toBeCloseTo(250 - 100, 0);
    expect(out.r[10]).toBeCloseTo(0.25); // a mono stream is on both sides
  });

  it("reports the loudest output sample since the last report, so silence and sound can be told apart", () => {
    const r = new AudioRing(48000, 20, 300);
    r.start(2, 48000);
    r.push(ramp(2000, 2, 0.25));
    pull(r, 512);
    expect(r.stats().peak).toBeCloseTo(0.25);
    expect(r.stats().peak).toBe(0); // reset by the report
  });

  it("ignores a hostile format: channels and rate are clamped", () => {
    const r = new AudioRing(48000);
    r.start(1000, 1e9);
    r.push(new Float32Array(1000));
    expect(() => pull(r, 128)).not.toThrow();
  });

  it("s16ToFloat reads little-endian samples and ignores a trailing byte", () => {
    const f = s16ToFloat(new Uint8Array([0x00, 0x80, 0xff, 0x7f, 0x01]));
    expect(Array.from(f)).toEqual([-1, 32767 / 32768]);
  });
});

import { describe, expect, it } from "vitest";
import { PaintScheduler } from "../src/screen/scheduler";

/** A clock, a display with a fixed beat, and a task queue, driven by hand. */
function rig(refresh = 16.7) {
  let now = 1000;
  const tasks: (() => void)[] = [];
  const frames: ((t: number) => void)[] = [];
  const paints: number[] = [];
  const s: PaintScheduler = new PaintScheduler({
    now: () => now,
    raf: (f) => frames.push(f),
    defer: (f) => tasks.push(f),
    paint: () => paints.push(now),
  });
  let nextFrame = now + 5;
  return {
    s,
    paints,
    at: (t: number) => (now = t),
    drain() {
      while (tasks.length) tasks.shift()!();
    },
    /** the display's beat up to time t: runs the frame callbacks that were asked for */
    beat(t: number) {
      while (nextFrame <= t) {
        now = nextFrame;
        const f = frames.splice(0);
        f.forEach((g) => g(now));
        nextFrame += refresh;
      }
      now = t;
    },
    queued: () => tasks.length + frames.length,
  };
}

describe("paint scheduler", () => {
  it("paints a burst once, after its last message", () => {
    const r = rig();
    r.s.damage();
    r.s.damage();
    r.s.damage();
    expect(r.paints).toEqual([]); // not on the first message
    r.drain();
    expect(r.paints.length).toBe(1);
  });

  it("paints a still screen at once, and does not paint without damage", () => {
    const r = rig();
    r.s.damage();
    r.drain();
    expect(r.paints.length).toBe(1);
    r.at(5000);
    r.drain();
    r.beat(5100);
    expect(r.paints.length).toBe(1);
  });

  it("holds a second burst in the same refresh for the next frame, which is at most a refresh away", () => {
    const r = rig();
    r.beat(1010);
    r.s.damage();
    r.drain();
    const first = r.paints[0]!;
    r.at(first + 1);
    r.s.damage();
    r.drain();
    expect(r.paints.length).toBe(1); // a paint has been made since the last frame
    r.beat(first + 1 + 17);
    expect(r.paints.length).toBe(2);
    expect(r.paints[1]! - (first + 1)).toBeLessThanOrEqual(16.7);
  });

  it("paints at the end of a burst when this refresh has had no paint", () => {
    const r = rig();
    r.beat(1010); // a frame has passed, with nothing to paint
    r.s.damage();
    r.beat(1012);
    r.drain();
    expect(r.paints).toEqual([1012]);
  });

  it("paints once per refresh at most, with damage all the time", () => {
    const r = rig();
    for (let t = 1000; t < 1500; t += 2) {
      r.beat(t);
      r.s.damage();
      r.drain();
    }
    expect(r.paints.length).toBeLessThanOrEqual(500 / 16.7 + 2);
    expect(r.paints.length).toBeGreaterThan(25);
    // not two in one refresh: at most one between two frame beats (1005 + n * 16.7)
    const per = new Map<number, number>();
    for (const p of r.paints) {
      const k = Math.floor((p - 1005) / 16.7);
      per.set(k, (per.get(k) ?? 0) + 1);
    }
    for (const n of per.values()) expect(n).toBeLessThanOrEqual(1);
  });

  it("never leaves damage for more than a refresh", () => {
    const r = rig();
    let worst = 0;
    for (let t = 1000; t < 2000; t += 21.3) {
      r.beat(t);
      r.s.damage();
      r.drain();
      const asked = t;
      r.beat(t + 16.7);
      r.drain();
      expect(r.paints[r.paints.length - 1]).toBeGreaterThanOrEqual(asked);
      worst = Math.max(worst, r.paints[r.paints.length - 1]! - asked);
    }
    expect(worst).toBeLessThanOrEqual(16.7 + 0.01);
  });

  it("keeps the refresh it learned when the damage comes at half the rate of it", () => {
    const r = rig(16.7);
    for (let t = 1000; t < 3000; t += 33.4) {
      r.beat(t);
      r.s.damage();
      r.drain();
    }
    expect(r.s.interval).toBeLessThan(18);
    // every burst is painted at once: nothing waits for a frame
    expect(r.paints.length).toBeGreaterThanOrEqual(58);
  });

  it("stops asking for frame callbacks when the screen is still", () => {
    const r = rig();
    r.s.damage();
    r.drain();
    r.beat(1400);
    expect(r.queued()).toBe(0);
  });

  it("asks for one frame callback at a time", () => {
    const r = rig();
    r.s.damage();
    r.drain();
    r.at(1003);
    for (let i = 0; i < 10; i++) {
      r.s.damage();
      r.drain();
    }
    expect(r.queued()).toBe(1);
  });

  it("learns the refresh from the frame callbacks", () => {
    const r = rig(6.94); // 144 Hz
    for (let t = 1000; t < 1300; t += 1) {
      r.beat(t);
      r.s.damage();
      r.drain();
    }
    expect(r.s.interval).toBeGreaterThan(6.5);
    expect(r.s.interval).toBeLessThan(7.5);
  });
});

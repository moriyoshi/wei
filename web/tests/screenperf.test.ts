import { describe, expect, it } from "vitest";
import { PaintPerf, percentile, Ring } from "../src/screen/perf";
import { SOFTWARE_RENDERER } from "../src/screen/painter";
import { painterChoice } from "../src/screen/controller";

describe("the painter's numbers", () => {
  it("keeps only the newest values of a ring, oldest first", () => {
    const r = new Ring(3);
    for (let i = 1; i <= 5; i++) r.push(i);
    expect(r.values()).toEqual([3, 4, 5]);
    expect(r.size).toBe(3);
  });

  it("takes percentiles by rank, and 0 of nothing", () => {
    expect(percentile([], 0.5)).toBe(0);
    const v = Array.from({ length: 100 }, (_, i) => i + 1);
    expect(percentile(v, 0.5)).toBe(50);
    expect(percentile(v, 0.95)).toBe(95);
    expect(percentile([7], 0.95)).toBe(7);
  });

  it("reports rates over the last seconds, and counts what was joined", () => {
    const p = new PaintPerf();
    p.painter = "2d";
    for (let i = 0; i < 31; i++) p.damage();
    for (let i = 0; i < 11; i++) p.frame(1000 + i * 100, 0.2, 0.1, 1000);
    const r = p.report(2100, { damagedMsgs: 40, decodeNanos: 80e6, lz4Nanos: 40e6 });
    expect(r.fps).toBeCloseTo(10, 5);
    expect(r.paints).toBe(11);
    expect(r.coalesced).toBe(20);
    expect(r.uploadP50).toBeCloseTo(0.2);
    expect(r.intervalP50).toBeCloseTo(100);
    expect(r.uploadMBps).toBeCloseTo((11 * 1000 * 4) / 1.0 / 1e6, 5);
    expect(r.decodeAvg).toBeCloseTo(2);
    expect(r.lz4Share).toBeCloseTo(0.5);
    expect(r.paintMsTotal).toBeCloseTo(3.3);
  });

  it("forgets frames older than the window, and starts over on reset with the client's counters as the base", () => {
    const p = new PaintPerf();
    for (let i = 0; i < 5; i++) p.frame(i * 100, 1, 0, 10);
    expect(p.report(60_000, {}).fps).toBe(0);
    p.reset({ damagedMsgs: 10, decodeNanos: 10e6, lz4Nanos: 0 });
    const r = p.report(0, { damagedMsgs: 14, decodeNanos: 18e6, lz4Nanos: 0 });
    expect(r.paints).toBe(0);
    expect(r.messages).toBe(4);
    expect(r.decodeAvg).toBeCloseTo(2);
  });
});

describe("choosing the painter", () => {
  it("recognises the renderers that run on the CPU", () => {
    for (const r of [
      "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)",
      "llvmpipe (LLVM 15.0.7, 256 bits)",
      "Microsoft Basic Render Driver",
    ])
      expect(SOFTWARE_RENDERER.test(r), r).toBe(true);
    for (const r of [
      "ANGLE (NVIDIA, NVIDIA GeForce RTX 3060 Direct3D11 vs_5_0 ps_5_0, D3D11)",
      "ANGLE (Intel, Intel(R) UHD Graphics 620 Direct3D11 vs_5_0 ps_5_0, D3D11)",
      "Apple M2",
    ])
      expect(SOFTWARE_RENDERER.test(r), r).toBe(false);
  });

  it("is automatic unless a developer forces one", () => {
    localStorage.removeItem("wei.screen-painter");
    expect(painterChoice()).toBe("auto");
    localStorage.setItem("wei.screen-painter", "2d");
    expect(painterChoice()).toBe("2d");
    localStorage.setItem("wei.screen-painter", "webgl2");
    expect(painterChoice()).toBe("webgl2");
    localStorage.setItem("wei.screen-painter", "nonsense");
    expect(painterChoice()).toBe("auto");
    localStorage.removeItem("wei.screen-painter");
  });
});

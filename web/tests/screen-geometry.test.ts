import { describe, expect, it } from "vitest";
import {
  clipText,
  displaySize,
  MAX_TEXT_BYTES,
  spiceButton,
  toGuest,
  utf8Offset,
  wantedGuestSize,
  wheelSteps,
} from "../src/screen/geometry";

describe("displaySize", () => {
  it("fits the picture in the box without changing its shape", () => {
    expect(displaySize(1024, 768, 800, 600, "scale")).toEqual({ w: 800, h: 600 });
    expect(displaySize(1920, 1080, 800, 800, "scale")).toEqual({ w: 800, h: 450 });
    expect(displaySize(1000, 1000, 500, 800, "resize")).toEqual({ w: 500, h: 500 });
  });
  it("enlarges a small picture to the box", () => {
    expect(displaySize(640, 480, 1280, 960, "scale")).toEqual({ w: 1280, h: 960 });
  });
  it("shows it 1:1 for none, whatever the box", () => {
    expect(displaySize(1024, 768, 100, 100, "none")).toEqual({ w: 1024, h: 768 });
  });
  it("has nothing to show before there is a picture, and survives an empty box", () => {
    expect(displaySize(0, 0, 800, 600, "scale")).toEqual({ w: 0, h: 0 });
    expect(displaySize(640, 480, 0, 0, "scale")).toEqual({ w: 640, h: 480 });
  });
});

describe("toGuest", () => {
  const rect = { left: 100, top: 50, width: 800, height: 600 };
  it("scales into guest pixels", () => {
    expect(toGuest(500, 350, rect, 1024, 768)).toEqual([512, 384]);
  });
  it("clamps to the picture", () => {
    expect(toGuest(0, 0, rect, 1024, 768)).toEqual([0, 0]);
    expect(toGuest(5000, 5000, rect, 1024, 768)).toEqual([1023, 767]);
  });
  it("does not divide by zero", () => {
    expect(toGuest(1, 1, { left: 0, top: 0, width: 0, height: 0 }, 640, 480)).toEqual([0, 0]);
  });
});

describe("wantedGuestSize", () => {
  it("is even and at least the smallest size a guest takes", () => {
    expect(wantedGuestSize(801.7, 601.2)).toEqual({ w: 800, h: 600 });
    expect(wantedGuestSize(300, 180)).toEqual({ w: 320, h: 200 }); // never below the minimum, in either dimension
    expect(wantedGuestSize(900, 150)).toEqual({ w: 900, h: 200 });
    expect(wantedGuestSize(1366, 650)).toEqual({ w: 1366, h: 650 }); // an ordinary laptop's stage is asked for as it is
    expect(wantedGuestSize(390, 445)).toEqual({ w: 390, h: 444 });
  });
});

describe("pointer and wheel", () => {
  it("maps buttons to SPICE's numbers and drops the others", () => {
    expect([0, 1, 2, 3, 4].map(spiceButton)).toEqual([1, 2, 3, 0, 0]);
  });
  it("turns wheel deltas into steps, in the right direction", () => {
    expect(wheelSteps(100, 0)).toBe(1);
    expect(wheelSteps(-100, 0)).toBe(-1);
    expect(wheelSteps(10, 0)).toBe(1);
    expect(wheelSteps(350, 0)).toBe(4);
    expect(wheelSteps(3, 1)).toBe(3);
    expect(wheelSteps(0, 0)).toBe(0);
  });
});

describe("text", () => {
  it("counts UTF-8 bytes of the first characters", () => {
    expect(utf8Offset("にほん", 0)).toBe(0);
    expect(utf8Offset("にほん", 2)).toBe(6);
    expect(utf8Offset("a日", 2)).toBe(4);
  });
  it("cuts at a character, never in one, at the limit", () => {
    const s = "あ".repeat(2000); // 6000 bytes
    const c = clipText(s);
    expect(new TextEncoder().encode(c).length).toBeLessThanOrEqual(MAX_TEXT_BYTES);
    expect(new TextEncoder().encode(c).length).toBe(3999); // 1333 characters
    expect([...c].every((ch) => ch === "あ")).toBe(true);
    expect(clipText("short")).toBe("short");
  });
});

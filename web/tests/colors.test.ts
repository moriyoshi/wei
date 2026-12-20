import { describe, expect, it } from "vitest";
import { downgradeSgrParams, nearest256, TrueColorFilter } from "../src/lib/colors";
import { sanitizeLine } from "../src/lib/sanitize";

const enc = (s: string) => new TextEncoder().encode(s);
const dec = (b: Uint8Array) => new TextDecoder().decode(b);

describe("true colour is mapped to the 256 palette", () => {
  it("leaves ordinary and 256-colour sequences alone", () => {
    expect(downgradeSgrParams("1;31")).toBe("1;31");
    expect(downgradeSgrParams("38;5;208")).toBe("38;5;208");
  });
  it("rewrites 38;2 and 48;2", () => {
    expect(downgradeSgrParams("38;2;255;0;0")).toBe("38;5;196");
    expect(downgradeSgrParams("1;48;2;0;0;255;4")).toBe("1;48;5;21;4");
    expect(nearest256(128, 128, 128)).toBeGreaterThanOrEqual(232);
  });
  it("drops underline colour in true colour and colon forms", () => {
    expect(downgradeSgrParams("58;2;1;2;3")).toBeUndefined();
    expect(downgradeSgrParams("1;58;2;1;2;3")).toBe("1");
    expect(downgradeSgrParams("38:2::255:0:0")).toBeUndefined();
  });
  it("applies to sanitised log lines", () => {
    expect(sanitizeLine("\x1b[38;2;255;0;0mhi")).toBe("\x1b[38;5;196mhi\x1b[0m");
  });
});

describe("TrueColorFilter", () => {
  it("rewrites only colour sequences and keeps UTF-8 intact", () => {
    const f = new TrueColorFilter();
    expect(dec(f.push(enc("\x1b[38;2;0;255;0m日本\x1b[0m \x1b[2J")))).toBe("\x1b[38;5;46m日本\x1b[0m \x1b[2J");
  });
  it("holds a sequence that is cut at the end of a chunk", () => {
    const f = new TrueColorFilter();
    expect(dec(f.push(enc("ab\x1b[38;2;255;")))).toBe("ab");
    expect(dec(f.push(enc("0;0mcd")))).toBe("\x1b[38;5;196mcd");
  });
  it("lets a lone escape through once it is clearly not a sequence", () => {
    const f = new TrueColorFilter();
    expect(dec(f.push(enc("x\x1b")))).toBe("x");
    expect(dec(f.push(enc("]0;t\x07")))).toBe("\x1b]0;t\x07");
  });
});

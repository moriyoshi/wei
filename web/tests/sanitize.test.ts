import { describe, expect, it } from "vitest";
import { newSgrState, sanitizeLine, stripAnsi } from "../src/lib/sanitize";

describe("sanitizeLine", () => {
  it("keeps plain text and colour codes", () => {
    expect(sanitizeLine("hello")).toBe("hello");
    expect(sanitizeLine("\x1b[31mred\x1b[0m")).toBe("\x1b[31mred\x1b[0m\x1b[0m");
  });

  it("drops OSC 52 clipboard writes, with BEL or ST terminators", () => {
    expect(stripAnsi(sanitizeLine("a\x1b]52;c;cHduZWQ=\x07b"))).toBe("ab");
    expect(stripAnsi(sanitizeLine("a\x1b]52;c;cHduZWQ=\x1b\\b"))).toBe("ab");
  });

  it("drops OSC 8 hyperlinks but keeps the visible text", () => {
    expect(sanitizeLine("\x1b]8;;https://evil.example/\x07Invoice\x1b]8;;\x07")).toBe("Invoice");
  });

  it("drops an unterminated OSC to the end of the line", () => {
    expect(sanitizeLine("ok\x1b]0;title never ends")).toBe("ok");
  });

  it("drops cursor movement, screen clearing and alternate screen", () => {
    const s = sanitizeLine("a\x1b[2J\x1b[H\x1b[5A\x1b[2K\x1b[?1049hb");
    expect(s).toBe("ab");
  });

  it("drops DCS, APC and other escapes", () => {
    expect(sanitizeLine("a\x1bPq#0;2;0;0;0\x1b\\b\x1b_apc\x1b\\c\x1bcd")).toBe("abcd");
  });

  it("drops control characters but keeps tabs", () => {
    expect(sanitizeLine("a\x07b\bc\0d\te\x7f")).toBe("abcd\te");
  });

  it("drops C1 controls, which some terminals treat as 8-bit escapes", () => {
    // The C1 byte goes; the "2J" after it is then just text.
    expect(sanitizeLine("a\u009b2Jb\u0090x")).toBe("a2Jbx");
  });

  it("drops bidirectional overrides", () => {
    expect(sanitizeLine("a‮b⁦c")).toBe("abc");
  });

  it("does not allow smuggling a non-SGR sequence through the m final byte", () => {
    expect(sanitizeLine("\x1b[?25m")).toBe("");
    expect(sanitizeLine("\x1b[1;2 mx")).toBe("x");
  });

  it("carries colours into the next line and resets at line end", () => {
    const st = newSgrState();
    const a = sanitizeLine("\x1b[1;31mstart", st);
    const b = sanitizeLine("still red", st);
    expect(a.endsWith("\x1b[0m")).toBe(true);
    expect(b.startsWith("\x1b[1;31m")).toBe(true);
    const c = sanitizeLine("\x1b[0mplain", st);
    expect(sanitizeLine("next", st)).toBe("next");
    expect(c).toContain("plain");
  });

  it("copes with a lone ESC at the end", () => {
    expect(sanitizeLine("x\x1b")).toBe("x");
    expect(sanitizeLine("x\x1b[")).toBe("x");
  });
});

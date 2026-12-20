import { describe, expect, it } from "vitest";
import {
  behindWords,
  countControls,
  droppedWords,
  lostWords,
  filtersFrom,
  filtersToParams,
  filtersToQuery,
  fitsView,
  marginWords,
  NO_FILTERS,
  pieces,
  pieceText,
  reachesNow,
} from "../src/lib/logs";
import { safeJSON } from "../src/components/logs/LogDetails";
import type { LogRecord } from "../src/api/types";

const rec = (r: Partial<LogRecord>): LogRecord => ({
  id: "1",
  kind: "entry",
  time: "2026-12-17T10:00:00Z",
  received_at: "2026-12-17T10:00:00Z",
  ...r,
});

describe("text from a machine", () => {
  it("leaves ordinary text as it is, markup included: it is text", () => {
    expect(pieces("<img src=x onerror=alert(1)> &amp; ok")).toEqual([
      { text: "<img src=x onerror=alert(1)> &amp; ok" },
    ]);
  });
  it("makes control characters and bidirectional overrides visible marks, and none of them stays", () => {
    const ps = pieces("a\u001b[2Jb‮gnp.exe⁦x⁩\u0000​\u007f\u0085");
    const marks = ps.filter((p) => p.mark).map((p) => p.text);
    expect(marks).toEqual(["‹ESC›", "‹RLO›", "‹LRI›", "‹PDI›", "‹NUL›", "‹ZWSP›", "‹DEL›", "‹U+0085›"]);
    expect(/[\u0000-\u001f\u007f-\u009f​-‏‪-‮⁦-⁩]/.test(pieceText(ps))).toBe(false);
    expect(countControls("a\u001bb‮")).toBe(2);
  });
  it("makes a line break a mark in a row and keeps it in the details", () => {
    expect(pieces("a\nb\tc", { newline: "mark" }).map((p) => p.text)).toEqual(["a", "↵", "b", "⇥", "c"]);
    expect(pieces("a\nb\tc", { newline: "keep" })).toEqual([{ text: "a\nb\tc" }]);
    expect(
      pieces("a\r\nb", { newline: "keep" })
        .filter((p) => p.mark)
        .map((p) => p.text),
    ).toEqual(["‹CR›"]);
  });
  it("looks at no more than it is asked to", () => {
    expect(pieceText(pieces("x".repeat(100_000), { newline: "mark", max: 400 })).length).toBe(400);
  });
  it("keeps surrogate pairs, combining marks and Japanese as they are", () => {
    expect(pieces("😀 ログイン Z͡a")).toEqual([{ text: "😀 ログイン Z͡a" }]);
  });
  it("copies as JSON without any character that must not act", () => {
    const j = safeJSON(rec({ message: "x\u001b‮y​z" }));
    expect(/[\u0000-\u0008\u000b-\u001f‮​]/.test(j)).toBe(false);
    expect(JSON.parse(j).message).toBe("x\u001b‮y​z");
  });
});

describe("rows that are not lines", () => {
  it("says a gap, a drop, a restore and a start in words", () => {
    expect(
      marginWords(
        rec({
          kind: "gap",
          gap: { reason: "the journal was vacuumed", from: "2026-12-17T08:55:00Z", to: "2026-12-17T09:20:00Z" },
        }),
      ),
    ).toMatch(/no longer had the lines from .* to .*: the journal was vacuumed\. They are missing here\./);
    expect(marginWords(rec({ kind: "dropped", dropped: { rate: 5300, control: 1 } }))).toBe(
      "5,300 lines came too fast and were not kept; 1 line had control characters, shown as marks.",
    );
    expect(marginWords(rec({ kind: "restored" }))).toMatch(/restored to an earlier state/);
    expect(marginWords(rec({ kind: "started" }))).toMatch(/Following began here/);
  });
  it("says what the limits left out, singular and plural", () => {
    expect(droppedWords({ oversize: 1, truncated: 2, store: 1 })).toEqual([
      "1 line did not fit in the store and was not kept",
      "1 very large line was cut to 16 KiB",
      "2 long lines were cut at 64 KiB",
    ]);
    expect(lostWords({ rate: 5300, control: 3, truncated: 1 })).toEqual([
      "5,300 lines came too fast and were not kept",
    ]);
    expect(droppedWords(undefined)).toEqual([]);
  });
  it("says how far behind in the unit that fits", () => {
    expect([behindWords(0), behindWords(40), behindWords(540), behindWords(7200), behindWords(400000)]).toEqual([
      "a moment",
      "40 seconds",
      "9 minutes",
      "2 hours",
      "5 days",
    ]);
  });
});

describe("the view in the address", () => {
  it("round trips what is set and leaves out what is not", () => {
    const f = filtersFrom({ q: "timed out", severity: "warning", unit: "sshd.service", range: "24h", boot: "0A1B2C" });
    expect(f).toEqual({
      ...NO_FILTERS,
      q: "timed out",
      severity: "warning",
      unit: "sshd.service",
      range: "24h",
      boot: "0a1b2c",
    });
    expect(filtersToParams(f)).toEqual({
      q: "timed out",
      severity: "warning",
      unit: "sshd.service",
      range: "24h",
      since: undefined,
      until: undefined,
      boot: "0a1b2c",
    });
    expect(filtersToParams(NO_FILTERS)).toEqual({
      q: undefined,
      severity: undefined,
      unit: undefined,
      range: undefined,
      since: undefined,
      until: undefined,
      boot: undefined,
    });
  });
  it("is not fooled by an address that says anything", () => {
    expect(
      filtersFrom({ severity: "nonsense", boot: "zz", since: "never", range: "<b>", q: "x".repeat(1000) }),
    ).toEqual({ ...NO_FILTERS, q: "x".repeat(256) });
    expect(filtersFrom({ q: ["a", "b"] }).q).toBe("a");
    expect(filtersFrom({ range: "custom" }).range).toBe("");
  });
  it("makes a custom stretch of two times, and a relative one of the clock", () => {
    const f = filtersFrom({ since: "2026-12-17T08:00:00.000Z", until: "2026-12-17T09:00:00.000Z" });
    expect(f.range).toBe("custom");
    expect(filtersToQuery(f, 0)).toMatchObject({
      since: "2026-12-17T08:00:00.000Z",
      until: "2026-12-17T09:00:00.000Z",
    });
    const now = Date.parse("2026-12-17T10:00:00Z");
    expect(filtersToQuery(filtersFrom({ range: "1h" }), now).since).toBe("2026-12-17T09:00:00.000Z");
    expect(filtersToQuery(filtersFrom({ range: "7d" }), now).until).toBeUndefined();
  });
  it("follows only a view that reaches the present", () => {
    expect(reachesNow(filtersFrom({ range: "1h" }))).toBe(true);
    expect(reachesNow(filtersFrom({ since: "2026-12-17T08:00:00Z", until: "2026-12-17T09:00:00Z" }))).toBe(false);
    expect(reachesNow(filtersFrom({ since: "2026-12-17T08:00:00Z" }))).toBe(true);
  });
  it("keeps a live line out of a view that starts later than it", () => {
    const f = filtersFrom({ since: "2026-12-17T11:00:00Z" });
    expect(fitsView(rec({ received_at: "2026-12-17T10:00:00Z" }), f)).toBe(false);
    expect(fitsView(rec({ received_at: "2026-12-17T12:00:00Z" }), f)).toBe(true);
  });
});

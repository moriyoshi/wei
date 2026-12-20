import { describe, expect, it } from "vitest";
import { arrivalFrom, PaintPerf, type ArrivalPerf } from "../src/screen/perf";
import { verdict, type RelayNumbers } from "../src/screen/verdict";

const browser = (o: Partial<ArrivalPerf> = {}): ArrivalPerf => ({
  windowS: 10,
  messages: 600,
  bytes: 1e6,
  bytesPerSec: 1e5,
  drawMsgs: 580,
  otherMsgs: 20,
  gapP50: 16,
  gapP95: 20,
  gapMax: 30,
  over33: 0,
  over50: 0,
  over100: 0,
  idle: 0,
  burstP50: 1,
  burstP95: 2,
  toPaintP50: 5,
  toPaintP95: 10,
  toPaintMax: 12,
  ...o,
});
const daemon = (o: Partial<RelayNumbers> = {}): RelayNumbers => ({
  window_seconds: 10,
  chunks: 600,
  wait_over_50ms: 0,
  relay_p95_ms: 0.2,
  slow_writes: 0,
  ...o,
});

describe("where gaps first appear", () => {
  it("says nothing until there are messages to judge", () => {
    expect(verdict(undefined, daemon()).kind).toBe("collecting");
    expect(verdict(browser({ messages: 10, over50: 9 }), daemon()).kind).toBe("collecting");
  });
  it("finds nothing wrong when the browser sees no gaps, and points at drawing", () => {
    const v = verdict(browser({ over50: 2 }), daemon({ wait_over_50ms: 40, relay_p95_ms: 90 }));
    expect(v.kind).toBe("even");
    expect(v.text).toContain("drawing");
  });
  it("blames the machine when the daemon waits for it as often as the browser sees gaps", () => {
    expect(verdict(browser({ over50: 30, over100: 4 }), daemon({ wait_over_50ms: 28 })).kind).toBe("machine");
    expect(verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 15 })).kind).toBe("machine");
  });
  it("puts the machine before the daemon when both show", () => {
    expect(
      verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 30, relay_p95_ms: 80, slow_writes: 20 })).kind,
    ).toBe("machine");
  });
  it("blames the daemon for slow relay when the machine is steady", () => {
    expect(verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 1, relay_p95_ms: 70 })).kind).toBe("daemon");
    expect(verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 0, slow_writes: 5 })).kind).toBe("daemon");
  });
  it("blames what is after the daemon when only the browser sees the gaps", () => {
    const v = verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 2, relay_p95_ms: 0.4 }));
    expect(v.kind).toBe("network");
    expect(v.text).toContain("network or WebSocket");
  });
  it("does not guess without the daemon's numbers", () => {
    expect(verdict(browser({ over50: 30 }), undefined).kind).toBe("browser-only");
    expect(verdict(browser({ over50: 30 }), daemon({ chunks: 3 })).kind).toBe("browser-only");
  });
  it("compares rates, not counts, when the windows differ", () => {
    // the daemon was asked twice as long: 20 waits in 20 s is the browser's 10 gaps in 10 s
    expect(verdict(browser({ over50: 10, windowS: 10 }), daemon({ wait_over_50ms: 10, window_seconds: 20 })).kind).toBe(
      "machine",
    );
    expect(verdict(browser({ over50: 10, windowS: 10 }), daemon({ wait_over_50ms: 4, window_seconds: 20 })).kind).toBe(
      "network",
    );
  });
  it("says when the viewer itself is busy", () => {
    expect(verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 30 }), 0.95).text).toContain("busy (95%)");
    expect(verdict(browser({ over50: 30 }), daemon({ wait_over_50ms: 30 }), 0.3).text).not.toContain("busy");
  });
});

describe("the viewer's arrival numbers", () => {
  it("are absent while the client is not recording", () => {
    expect(arrivalFrom({})).toBeUndefined();
    expect(arrivalFrom({ "arr:on": 0, "arr:chunks": 4 })).toBeUndefined();
    const p = new PaintPerf();
    expect(p.report(1000, {}).arrival).toBeUndefined();
  });
  it("turn microseconds into milliseconds and bytes into a rate", () => {
    const a = arrivalFrom({
      "arr:on": 1,
      "arr:windowMs": 4000,
      "arr:chunks": 200,
      "arr:bytes": 400000,
      "arr:draws": 190,
      "arr:others": 12,
      "arr:gapP50us": 16400,
      "arr:gapP95us": 52300,
      "arr:gapMaxUs": 130000,
      "arr:over33": 9,
      "arr:over50": 6,
      "arr:over100": 1,
      "arr:idle": 2,
      "arr:burstP50": 1,
      "arr:burstP95": 4,
      "arr:toPaintP50us": 800,
      "arr:toPaintP95us": 17000,
      "arr:toPaintMaxUs": 40000,
    })!;
    expect(a.windowS).toBe(4);
    expect(a.bytesPerSec).toBe(100000);
    expect(a.gapP95).toBeCloseTo(52.3);
    expect(a.gapMax).toBe(130);
    expect([a.over33, a.over50, a.over100, a.idle, a.drawMsgs, a.otherMsgs]).toEqual([9, 6, 1, 2, 190, 12]);
    expect(a.toPaintP95).toBe(17);
  });
  it("ride in the report that the panel copies", () => {
    const p = new PaintPerf();
    const r = p.report(1000, { "arr:on": 1, "arr:windowMs": 1000, "arr:chunks": 5 });
    expect(r.arrival?.messages).toBe(5);
  });
});

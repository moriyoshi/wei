import { describe, expect, it } from "vitest";
import { backoff, keepAlive, type LinkState } from "../src/api/reconnect";

describe("backoff", () => {
  it("grows and is capped", () => {
    const mid = () => 0.5;
    expect([0, 1, 2, 3].map((n) => backoff(n, mid))).toEqual([500, 1000, 2000, 4000]);
    expect(backoff(20, mid)).toBe(15000);
  });
  it("jitters by 20 percent", () => {
    expect(backoff(1, () => 0)).toBe(800);
    expect(backoff(1, () => 1)).toBe(1200);
  });
});

describe("keepAlive", () => {
  const tick = () => new Promise((r) => setTimeout(r, 0));

  it("reconnects after failures, with growing attempts, and resets after a good connection", async () => {
    const delays: number[] = [];
    const states: LinkState[] = [];
    let n = 0;
    const k = keepAlive({
      onState: (s) => states.push(s),
      delay: (a) => {
        delays.push(a);
        return 0;
      },
      sleep: async () => {
        await tick();
      },
      run: async (_s, opened) => {
        n++;
        if (n === 3) opened();
        if (n === 5) return "stop";
        throw new Error("down");
      },
    });
    while (states.at(-1) !== "stopped") await tick();
    k.stop();
    expect(n).toBe(5);
    // attempts 0,1 before the good connection, then reset to 0, 1 afterwards... 3 opened, then fail -> attempt 0
    expect(delays).toEqual([0, 1, 0, 1]);
    expect(states).toContain("live");
    expect(states).toContain("reconnecting");
  });

  it("stops at once on a fatal error", async () => {
    const states: LinkState[] = [];
    keepAlive({
      onState: (s) => states.push(s),
      isFatal: () => true,
      sleep: async () => {},
      run: async () => {
        throw new Error("401");
      },
    });
    await tick();
    expect(states.at(-1)).toBe("stopped");
  });

  it("stop() aborts the running connection", async () => {
    let aborted = false;
    const k = keepAlive({
      sleep: async () => {},
      run: (signal) =>
        new Promise((_r, rej) =>
          signal.addEventListener("abort", () => {
            aborted = true;
            rej(new Error("aborted"));
          }),
        ),
    });
    await tick();
    k.stop();
    await tick();
    expect(aborted).toBe(true);
  });
});

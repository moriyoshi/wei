import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DesktopWindows } from "../src/api/types";
import { LONG_POLL_MS, SLOW_POLL_MS, startWindowPoll } from "../src/lib/windowpoll";

const list = (revision?: number): DesktopWindows => ({
  width: 1,
  height: 1,
  windows: [],
  ...(revision ? { revision } : {}),
});

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

function rig(fetch: (o: { after?: number; waitMs: number; signal: AbortSignal }) => Promise<DesktopWindows>) {
  let visible = true;
  const watchers = new Set<() => void>();
  const lists: DesktopWindows[] = [];
  const problems: [unknown, number][] = [];
  const poll = startWindowPoll({
    fetch,
    visible: () => visible,
    onList: (l) => lists.push(l),
    onProblem: (e, n) => problems.push([e, n]),
    onVisibility: (f) => (watchers.add(f), () => watchers.delete(f)),
  });
  return {
    poll,
    lists,
    problems,
    setVisible(v: boolean) {
      visible = v;
      watchers.forEach((f) => f());
    },
  };
}
const tick = (ms = 0) => vi.advanceTimersByTimeAsync(ms);

describe("startWindowPoll", () => {
  it("asks for the list, then holds a long request for each change, one at a time", async () => {
    const asked: (number | undefined)[] = [];
    let inflight = 0;
    let maxInflight = 0;
    const waiters: ((l: DesktopWindows) => void)[] = [];
    const r = rig(({ after, waitMs }) => {
      asked.push(after);
      expect(waitMs).toBe(LONG_POLL_MS);
      inflight++;
      maxInflight = Math.max(maxInflight, inflight);
      if (after === undefined) return Promise.resolve(list(1)).finally(() => inflight--);
      return new Promise<DesktopWindows>((ok) => waiters.push((l) => (inflight--, ok(l))));
    });
    await tick();
    expect(asked).toEqual([undefined, 1]);
    waiters.shift()!(list(2));
    await tick();
    expect(asked).toEqual([undefined, 1, 2]);
    expect(r.lists.map((l) => l.revision)).toEqual([1, 2]);
    expect(maxInflight).toBe(1);
    r.poll.stop();
  });

  it("polls slowly when the agent answers at once with no revision", async () => {
    let n = 0;
    const r = rig(async () => (n++, list()));
    await tick();
    expect(n).toBe(1);
    await tick(SLOW_POLL_MS - 100);
    expect(n).toBe(1);
    await tick(200);
    expect(n).toBe(2);
    r.poll.stop();
  });

  it("does not spin when a held request comes back at once with the same revision", async () => {
    let n = 0;
    const r = rig(async () => (n++, list(5)));
    await tick(10);
    expect(n).toBeLessThanOrEqual(2);
    await tick(10_000);
    expect(n).toBeLessThan(15);
    r.poll.stop();
  });

  it("backs off after errors, tells the page, and tells it when it works again", async () => {
    let fail = true;
    let n = 0;
    const r = rig(async () => {
      n++;
      if (fail) throw new Error("down");
      return list(1);
    });
    await tick();
    expect(n).toBe(1);
    await tick(1000);
    expect(n).toBe(2); // after 1 s
    await tick(2000);
    expect(n).toBe(3); // then 2 s
    await tick(3999);
    expect(n).toBe(3); // then 4 s
    await tick(2);
    expect(n).toBe(4);
    expect(r.problems.map(([, k]) => k)).toEqual([1, 2, 3, 4]);
    fail = false;
    await tick(8000);
    expect(r.lists).toHaveLength(1); // the same revision again is not news
    expect(r.problems.at(-1)).toEqual([undefined, 0]);
    r.poll.stop();
  });

  it("caps the wait after errors", async () => {
    let n = 0;
    const r = rig(async () => {
      n++;
      throw new Error("down");
    });
    await tick(5 * 60_000);
    const before = n;
    await tick(60_000);
    expect(n - before).toBeLessThanOrEqual(3); // one in at most 30 s
    expect(n - before).toBeGreaterThanOrEqual(1);
    r.poll.stop();
  });

  it("asks nothing while the page is hidden, cuts the request that was held, and asks again when it is shown", async () => {
    const signals: AbortSignal[] = [];
    let n = 0;
    const r = rig(({ after, signal }) => {
      n++;
      signals.push(signal);
      if (after === undefined) return Promise.resolve(list(1));
      return new Promise<DesktopWindows>((_ok, no) =>
        signal.addEventListener("abort", () => no(new DOMException("aborted", "AbortError"))),
      );
    });
    await tick();
    expect(n).toBe(2);
    r.setVisible(false);
    await tick();
    expect(signals[1]!.aborted).toBe(true);
    await tick(120_000);
    expect(n).toBe(2);
    r.setVisible(true);
    await tick();
    expect(n).toBeGreaterThanOrEqual(3);
    expect(r.problems).toEqual([]); // a cut request is not an error
    r.poll.stop();
  });

  it("looks again at once when asked to, without the revision", async () => {
    const asked: (number | undefined)[] = [];
    const r = rig(({ after, signal }) => {
      asked.push(after);
      if (after === undefined) return Promise.resolve(list(1));
      return new Promise<DesktopWindows>((_ok, no) =>
        signal.addEventListener("abort", () => no(new DOMException("aborted", "AbortError"))),
      );
    });
    await tick();
    expect(asked).toEqual([undefined, 1]);
    r.poll.refresh();
    await tick();
    expect(asked).toEqual([undefined, 1, undefined, 1]);
    r.poll.stop();
  });

  it("stops for good: no request after stop, and the held one is cut", async () => {
    let n = 0;
    let sig: AbortSignal | undefined;
    const r = rig(({ after, signal }) => {
      n++;
      sig = signal;
      return after === undefined
        ? Promise.resolve(list(1))
        : new Promise<DesktopWindows>((_o, no) =>
            signal.addEventListener("abort", () => no(new DOMException("a", "AbortError"))),
          );
    });
    await tick();
    r.poll.stop();
    await tick(120_000);
    expect(sig!.aborted).toBe(true);
    expect(n).toBe(2);
  });
});

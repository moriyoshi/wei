import type { DesktopWindows } from "../api/types";

/** How long the daemon holds a request for a changed list. */
export const LONG_POLL_MS = 15_000;
/** An agent that can't hold a request is asked this often. */
export const SLOW_POLL_MS = 4_000;
/** A request that came back unchanged sooner than this is not asked again at once. */
const TOO_FAST_MS = 1_000;
const BACKOFF_MIN = 1_000;
const BACKOFF_MAX = 30_000;

export interface PollOptions {
  fetch: (o: { after?: number; waitMs: number; signal: AbortSignal }) => Promise<DesktopWindows>;
  /** The page is shown: while it isn't, nothing is asked. */
  visible: () => boolean;
  onList: (l: DesktopWindows) => void;
  /** A request failed (`failures` in a row); `undefined` when one worked again. */
  onProblem: (e: unknown, failures: number) => void;
  /** Tells the loop to look again when `visible()` may have changed. */
  onVisibility: (f: () => void) => () => void;
}

export interface Poll {
  /** Ask again now (after something was done to a window). */
  refresh(): void;
  stop(): void;
}

/**
 * Keeps the list of windows up to date with one request at a time: a long poll while the agent supports it, a slow
 * poll when it doesn't (it answers at once with no revision), nothing while the page is hidden or after `stop()`, and
 * a growing wait after each failure. The waits can be cut short by `refresh()`.
 */
export function startWindowPoll(o: PollOptions): Poll {
  let stopped = false;
  let ctl: AbortController | undefined;
  let wake: (() => void) | undefined;

  const sleep = (ms: number) =>
    new Promise<void>((ok) => {
      const t = setTimeout(done, ms);
      function done() {
        clearTimeout(t);
        wake = undefined;
        ok();
      }
      wake = done;
    });
  const nudge = () => {
    ctl?.abort();
    wake?.();
  };
  const unwatch = o.onVisibility(() => {
    if (!o.visible()) ctl?.abort();
    wake?.();
  });

  void (async () => {
    let rev: number | undefined;
    let failures = 0;
    while (!stopped) {
      if (!o.visible()) {
        rev = undefined; // what was held may be stale when the page comes back
        await sleep(60_000);
        continue;
      }
      const mine = (ctl = new AbortController());
      const began = Date.now();
      try {
        const l = await o.fetch({
          after: rev,
          waitMs: LONG_POLL_MS,
          signal: mine.signal,
        });
        if (stopped) break;
        if (failures > 0) o.onProblem(undefined, 0);
        failures = 0;
        if (!l.revision) {
          o.onList(l);
          rev = undefined;
          await sleep(SLOW_POLL_MS);
        } else {
          const same = rev === l.revision;
          if (!same) o.onList(l); // an answer to a held request that ran out of time has nothing new in it
          rev = l.revision;
          if (same && Date.now() - began < TOO_FAST_MS) await sleep(TOO_FAST_MS);
        }
      } catch (e) {
        if (stopped) break;
        if (mine.signal.aborted) {
          // Cut short on purpose: by refresh(), or because the page was hidden. A refresh asks for the list again
          // without the revision, so that the answer is at once.
          rev = undefined;
          continue;
        }
        failures++;
        o.onProblem(e, failures);
        rev = undefined;
        await sleep(Math.min(BACKOFF_MAX, BACKOFF_MIN * 2 ** (failures - 1)));
      }
    }
  })();

  return {
    refresh: nudge,
    stop() {
      stopped = true;
      unwatch();
      nudge();
    },
  };
}

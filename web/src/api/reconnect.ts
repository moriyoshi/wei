export type LinkState = "connecting" | "live" | "reconnecting" | "stopped";

export interface KeepAliveOptions {
  /**
   * Run one connection. Call `opened()` once data flows, so the backoff
   * restarts. Resolve "stop" to end for good; resolve "retry", or throw, to
   * connect again after a pause.
   */
  run: (signal: AbortSignal, opened: () => void) => Promise<"stop" | "retry">;
  onState?: (s: LinkState) => void;
  /** Return true if the failure is final (for example, a 401). */
  isFatal?: (e: unknown) => boolean;
  delay?: (attempt: number) => number;
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>;
}

export function backoff(attempt: number, random: () => number = Math.random): number {
  const base = Math.min(15_000, 500 * 2 ** attempt);
  return Math.round(base * (0.8 + random() * 0.4));
}

export function abortableSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) return resolve();
    const t = setTimeout(done, ms);
    function done() {
      clearTimeout(t);
      signal.removeEventListener("abort", done);
      resolve();
    }
    signal.addEventListener("abort", done);
  });
}

/** Keeps a stream connected, with exponential backoff, until stopped. */
export function keepAlive(o: KeepAliveOptions): { stop(): void } {
  const ctl = new AbortController();
  const sleep = o.sleep ?? abortableSleep;
  const delay = o.delay ?? backoff;
  let attempt = 0;
  let everLive = false;

  (async () => {
    o.onState?.("connecting");
    while (!ctl.signal.aborted) {
      try {
        const r = await o.run(ctl.signal, () => {
          attempt = 0;
          everLive = true;
          o.onState?.("live");
        });
        if (r === "stop") break;
      } catch (e) {
        if (ctl.signal.aborted) break;
        if (o.isFatal?.(e)) break;
      }
      if (ctl.signal.aborted) break;
      o.onState?.(everLive ? "reconnecting" : "connecting");
      await sleep(delay(attempt++), ctl.signal);
    }
    o.onState?.("stopped");
  })();

  return { stop: () => ctl.abort() };
}

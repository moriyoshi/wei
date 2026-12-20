// Where a delay in the picture's arrival begins, from the browser's numbers and the daemon's.
import type { ArrivalPerf } from "./perf";

/** What the daemon reports (GET .../screens/{id}/stats), as far as the verdict needs. */
export interface RelayNumbers {
  window_seconds: number;
  chunks: number;
  wait_over_50ms: number;
  relay_p95_ms: number;
  slow_writes: number;
}

export type VerdictKind = "collecting" | "even" | "machine" | "daemon" | "network" | "browser-only";

export interface Verdict {
  kind: VerdictKind;
  text: string;
}

/** A gap is a pause between two messages of more than this, in ms (three frames at 60 Hz). */
export const GAP_MS = 50;
/** Fewest messages before anything is said. */
export const MIN_MESSAGES = 50;
/** Gaps in the window before it is said that there are some. */
export const MIN_GAPS = 3;
/** The daemon's relay is slow when its 95th percentile is over this many ms, or this many writes took 20 ms or more. */
export const RELAY_SLOW_MS = 20;
export const SLOW_WRITES = 3;

/**
 * The first link of the chain where gaps show, going from the machine to the browser:
 *  - the daemon's own waits for the machine already have gaps (at half the browser's rate or more): from the machine (QEMU or the guest);
 *  - else the daemon was slow to write to the browser: in the daemon's relay (it waited for the browser's connection to take the data, or was starved itself);
 *  - else the gaps are only in the browser: after the daemon, in the network or the WebSocket.
 * `busy` is how much of the time the viewer's worker was decoding and painting (0 to 1); a busy worker notices arrivals late.
 */
export function verdict(b: ArrivalPerf | undefined, d: RelayNumbers | undefined, busy = 0): Verdict {
  if (!b || b.messages < MIN_MESSAGES)
    return {
      kind: "collecting",
      text: `Collecting: needs ${MIN_MESSAGES} messages on the display channel before it says anything.`,
    };
  const rate = (n: number, s: number) => (s > 0 ? n / s : 0);
  const note =
    busy > 0.85
      ? ` The viewer itself is busy (${Math.round(busy * 100)}%), which makes arrivals look later than they were.`
      : "";
  const bRate = rate(b.over50, b.windowS);
  if (b.over50 < MIN_GAPS) {
    return {
      kind: "even",
      text: `No gaps over ${GAP_MS} ms in what arrives (${b.over50} of ${b.messages} messages). If the picture still looks slow, look at the numbers for drawing above.${note}`,
    };
  }
  if (!d || d.chunks < MIN_MESSAGES) {
    return {
      kind: "browser-only",
      text: `${b.over50} gaps over ${GAP_MS} ms arrive at the browser, and the daemon's numbers are not there (yet), so the link is not known.${note}`,
    };
  }
  const dRate = rate(d.wait_over_50ms, d.window_seconds);
  if (d.wait_over_50ms >= MIN_GAPS && dRate >= 0.5 * bRate) {
    return {
      kind: "machine",
      text: `From the machine (QEMU or the guest): the daemon already waits more than ${GAP_MS} ms for it (${d.wait_over_50ms} times), as often as the browser sees the gaps.${note}`,
    };
  }
  if (d.relay_p95_ms > RELAY_SLOW_MS || d.slow_writes >= SLOW_WRITES) {
    return {
      kind: "daemon",
      text: `In the daemon: it was slow to pass the data on (95th percentile ${d.relay_p95_ms.toFixed(1)} ms, ${d.slow_writes} writes of 20 ms or more). It waits for the browser's connection to take the data, or it is starved of CPU itself.${note}`,
    };
  }
  return {
    kind: "network",
    text: `After the daemon (network or WebSocket): the daemon neither waits for the machine nor for its own writes, and the browser still sees ${b.over50} gaps over ${GAP_MS} ms.${note}`,
  };
}

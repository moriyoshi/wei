import { createSignal } from "solid-js";

const [now, setNow] = createSignal(Date.now());
let timer: ReturnType<typeof setInterval> | undefined;

/** A shared once-a-second-ish clock so relative times stay fresh. */
export function useNow() {
  if (timer === undefined && typeof window !== "undefined") {
    timer = setInterval(() => setNow(Date.now()), 15_000);
  }
  return now;
}

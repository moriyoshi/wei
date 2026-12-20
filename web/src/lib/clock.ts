import { createSignal, onCleanup } from "solid-js";

const [now, setNow] = createSignal(Date.now());
let timer: ReturnType<typeof setInterval> | undefined;

/** A shared once-a-second-ish clock so relative times stay fresh. */
export function useNow() {
  if (timer === undefined && typeof window !== "undefined") {
    timer = setInterval(() => setNow(Date.now()), 15_000);
  }
  return now;
}

const [second, setSecond] = createSignal(Date.now());
let secondTimer: ReturnType<typeof setInterval> | undefined;
let secondUsers = 0;
/** A clock that ticks every second while something uses it (a countdown). Nothing runs when nothing does. */
export function useSecond() {
  setSecond(Date.now());
  if (secondUsers++ === 0) secondTimer = setInterval(() => setSecond(Date.now()), 1000);
  onCleanup(() => {
    if (--secondUsers === 0) {
      clearInterval(secondTimer);
      secondTimer = undefined;
    }
  });
  return second;
}

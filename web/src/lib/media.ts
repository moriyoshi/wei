import { createSignal, onCleanup, type Accessor } from "solid-js";

/** Whether a media query matches now, kept up to date while the component lives. True where there is no `matchMedia` (tests). */
export function createMatch(query: string): Accessor<boolean> {
  if (typeof matchMedia !== "function") return () => true;
  const mq = matchMedia(query);
  const [on, setOn] = createSignal(mq.matches);
  const f = (e: MediaQueryListEvent) => setOn(e.matches);
  mq.addEventListener("change", f);
  onCleanup(() => mq.removeEventListener("change", f));
  return on;
}

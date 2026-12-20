import { createSignal, type Accessor } from "solid-js";

/** What the four charts and the strip of events share: one crosshair, one place where the pointer or the focus is. */
export interface Shared {
  /** the time (seconds since 1970) of the step that is pointed at, not its index: the figures move on as new ones arrive */
  cursor: Accessor<number | undefined>;
  setCursor(t: number | undefined): void;
  /** the chart (or "events") that the pointer or the keyboard is in */
  active: Accessor<string | undefined>;
  setActive(id: string | undefined): void;
  /** the cursor is moved by keys: what it says is announced */
  keys: Accessor<boolean>;
  setKeys(on: boolean): void;
}

export function createShared(): Shared {
  const [cursor, setCursor] = createSignal<number | undefined>();
  const [active, setActive] = createSignal<string | undefined>();
  const [keys, setKeys] = createSignal(false);
  return { cursor, setCursor, active, setActive, keys, setKeys };
}

/** The room round a plot: labels of the axis on the left, a little air on the right. */
export const GUTTER_L = 54;
export const GUTTER_R = 10;
export const PAD_T = 8;
export const PAD_B = 3;

/**
 * A length for a `style` object. Always through a call: a value that the compiler can see is constant is written into the
 * page's markup as a `style` attribute, which the page's content security policy refuses (`style-src-attr 'none'`).
 */
export const px = (n: number): string => `${Math.round(n * 10) / 10}px`;

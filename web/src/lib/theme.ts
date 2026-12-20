import "./migrate-storage"; // the keys of the name before wei, copied first (see there)
import { createSignal } from "solid-js";

export type ThemeChoice = "system" | "light" | "dark";
const KEY = "wei.theme";

function read(): ThemeChoice {
  try {
    const v = localStorage.getItem(KEY);
    if (v === "light" || v === "dark") return v;
  } catch {
    // Storage can be unavailable; follow the system.
  }
  return "system";
}

const [choice, setChoice] = createSignal<ThemeChoice>(read());
export { choice as themeChoice };

const mq = typeof matchMedia === "function" ? matchMedia("(prefers-color-scheme: dark)") : undefined;
const [systemDark, setSystemDark] = createSignal(mq?.matches ?? false);
mq?.addEventListener("change", (e) => setSystemDark(e.matches));

/** The theme in effect: used by xterm, which can't read CSS variables for its palette. */
export const effectiveTheme = (): "light" | "dark" => {
  const c = choice();
  return c === "system" ? (systemDark() ? "dark" : "light") : c;
};

export function applyTheme() {
  const c = choice();
  if (c === "system") document.documentElement.removeAttribute("data-theme");
  else document.documentElement.setAttribute("data-theme", c);
}

export function setTheme(c: ThemeChoice) {
  setChoice(c);
  try {
    if (c === "system") localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, c);
  } catch {
    // Not fatal: the choice still applies to this page.
  }
  applyTheme();
}

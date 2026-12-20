import "@xterm/xterm/css/xterm.css";
import type { ITerminalOptions, Terminal } from "@xterm/xterm";

const light = {
  background: "#fbfaf7",
  foreground: "#1b2220",
  cursor: "#1b2220",
  selectionBackground: "#b7d3f5",
  black: "#1b2220",
  red: "#b0241c",
  green: "#176a35",
  yellow: "#835400",
  blue: "#1a559e",
  magenta: "#8a2f7a",
  cyan: "#0b6670",
  white: "#5f6a67",
  brightBlack: "#565e5b",
  brightRed: "#c0392b",
  brightGreen: "#1f7d3f",
  brightYellow: "#946000",
  brightBlue: "#2a67b5",
  brightMagenta: "#9c3d8b",
  brightCyan: "#0d7580",
  brightWhite: "#3a4240",
};
const dark = {
  background: "#0c0f0f",
  foreground: "#e5eae8",
  cursor: "#e5eae8",
  selectionBackground: "#2d4f7c",
  black: "#6f7b79",
  red: "#ff8f86",
  green: "#62d08a",
  yellow: "#e6b94d",
  blue: "#84b4f0",
  magenta: "#d79ae0",
  cyan: "#58c8d6",
  white: "#e5eae8",
  brightBlack: "#8a9693",
  brightRed: "#ffb0a9",
  brightGreen: "#8be3a8",
  brightYellow: "#f2cd78",
  brightBlue: "#a9cbf7",
  brightMagenta: "#e5b8ec",
  brightCyan: "#85dde8",
  brightWhite: "#ffffff",
};

export const xtermTheme = (mode: "light" | "dark") => (mode === "dark" ? dark : light);

export const FONT = 'ui-monospace, "Cascadia Mono", "SF Mono", Menlo, Consolas, "Liberation Mono", monospace';

export function baseOptions(mode: "light" | "dark"): ITerminalOptions {
  return {
    fontFamily: FONT,
    fontSize: 13,
    lineHeight: 1.25,
    theme: xtermTheme(mode),
    cursorBlink: false,
    allowProposedApi: false,
  };
}

/** Escape sequences that could act outside the terminal are swallowed, whatever sent them. */
export function neutralizeSideEffects(term: Terminal) {
  for (const code of [0, 1, 2, 4, 7, 8, 9, 10, 11, 12, 52, 104, 133, 777, 1337]) {
    term.parser.registerOscHandler(code, () => true);
  }
}

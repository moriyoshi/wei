import type { Machine, ScreenInfo, ScreenKind } from "../api/types";
import { wantedGuestSize } from "../screen/geometry";

// Everything a desktop reports about its programs comes from the guest, which is untrusted. It is shown
// as text only (Solid never turns it into markup), and before that it is reduced to one short line:
// no control characters, no bidirectional overrides that could reorder what is around it, no invisible
// characters, no runs of blanks, and a length limit.

// Written as numbers so that no invisible character sits in this source file.
const cls = (ranges: [number, number?][]) =>
  new RegExp(
    `[${ranges.map(([a, b]) => `${String.fromCharCode(a)}${b ? `-${String.fromCharCode(b)}` : ""}`).join("")}]`,
    "g",
  );
// Soft hyphen, Arabic letter mark, Hangul fillers, Mongolian and zero-width characters, direction marks and
// overrides, line and paragraph separators, word joiner and invisible operators, variation selectors, the
// byte order mark, a Hangul filler and the interlinear annotation characters.
const INVISIBLE = cls([
  [0xad],
  [0x61c],
  [0x115f, 0x1160],
  [0x17b4, 0x17b5],
  [0x180b, 0x180e],
  [0x200b, 0x200f],
  [0x2028, 0x202e],
  [0x2060, 0x206f],
  [0x3164],
  [0xfe00, 0xfe0f],
  [0xfeff],
  [0xffa0],
  [0xfff9, 0xfffb],
]);
const CONTROLS = cls([
  [0x00, 0x1f],
  [0x7f, 0x9f],
]);

/** One line of untrusted text, at most `max` characters (code points), with an ellipsis when it was cut. */
export function cleanText(input: unknown, max = 80): string {
  if (typeof input !== "string") return "";
  // Cut before work is done on it: a guest could send megabytes.
  const s = input
    .slice(0, max * 8)
    .replace(CONTROLS, " ")
    .replace(INVISIBLE, "")
    .replace(/\s+/g, " ")
    .trim();
  const chars = Array.from(s);
  return chars.length > max
    ? `${chars
        .slice(0, max - 1)
        .join("")
        .trimEnd()}…`
    : s;
}

/**
 * What the daemon gives as a reason is a phrase ("the machine stopped"): this makes a sentence of it, with a
 * capital letter and a full stop unless it ends with one, after the same cleaning as any untrusted text.
 */
export function sentence(input: unknown, max = 200): string {
  const s = cleanText(input, max);
  if (!s) return "";
  const first = Array.from(s)[0]!;
  const cap = first.toLocaleUpperCase() + s.slice(first.length);
  return /[.!?…]$/.test(cap) ? cap : `${cap}.`;
}

/** "The terminal ended: the machine stopped." The reason is the daemon's, as a phrase. */
export function withReason(lead: string, input: unknown, max = 200): string {
  const s = cleanText(input, max);
  if (!s) return `${lead}.`;
  return /[.!?…]$/.test(s) ? `${lead}: ${s}` : `${lead}: ${s}.`;
}

export const KIND_LABEL: Record<ScreenKind, string> = {
  console: "Console",
  desktop: "Desktop",
};

export const KIND_ABOUT: Record<ScreenKind, string> = {
  console: "The virtual machine's own display: the firmware, the boot, a text console or whatever the machine draws.",
  desktop: "A graphical session inside the machine, for programs started from its list of apps or from the terminal.",
};

export const VIEWER_LOADING =
  "Loading the screen viewer. It is a WebAssembly program that is downloaded the first time you open a screen.";

export const availableKinds = (list: readonly ScreenInfo[] | undefined) =>
  (list ?? []).filter((s) => s.available).map((s) => s.kind);

export type ScreenLinkState =
  | { show: false }
  | { show: true; enabled: true }
  | { show: true; enabled: false; reason: string };

/** Whether "Open screen" is offered: only for a machine that runs, and disabled, with the reason, when neither screen can open. */
export function screenLinkState(m: Pick<Machine, "state">, list: readonly ScreenInfo[] | undefined): ScreenLinkState {
  if (m.state !== "running" || !list) return { show: false };
  if (availableKinds(list).length > 0) return { show: true, enabled: true };
  const why = list.map((s) => cleanText(s.reason, 160)).find(Boolean);
  return {
    show: true,
    enabled: false,
    reason: why || "Neither screen is available.",
  };
}

/**
 * Splits a command into its arguments the way a person types it: blanks separate, quotes keep blanks
 * together. It is an argument list for the daemon, which runs it without a shell, so there are no pipes
 * or variables; the dialog says so.
 */
export function splitCommand(line: string): { args: string[]; error?: string } {
  const args: string[] = [];
  let cur = "";
  let started = false;
  let quote: "'" | '"' | "" = "";
  for (let i = 0; i < line.length; i++) {
    const c = line[i]!;
    if (quote) {
      if (c === quote) quote = "";
      else if (c === "\\" && quote === '"' && i + 1 < line.length && (line[i + 1] === '"' || line[i + 1] === "\\"))
        cur += line[++i];
      else cur += c;
    } else if (c === "'" || c === '"') {
      quote = c;
      started = true;
    } else if (c === "\\" && i + 1 < line.length) {
      cur += line[++i];
      started = true;
    } else if (/\s/.test(c)) {
      if (started) args.push(cur);
      cur = "";
      started = false;
    } else {
      cur += c;
      started = true;
    }
  }
  if (quote)
    return {
      args,
      error: `A ${quote === '"' ? "double" : "single"} quote isn't closed.`,
    };
  if (started) args.push(cur);
  if (args.length === 0) return { args, error: "Give a command to run." };
  if (args.length > 64) return { args, error: "A command can have at most 64 arguments." };
  if (args.some((a) => a.length > 4096)) return { args, error: "An argument can be at most 4096 characters." };
  return { args };
}

export function screenshotName(machine: string, kind: ScreenKind, when = new Date()): string {
  const p = (n: number) => String(n).padStart(2, "0");
  const stamp = `${when.getFullYear()}${p(when.getMonth() + 1)}${p(when.getDate())}-${p(when.getHours())}${p(when.getMinutes())}${p(when.getSeconds())}`;
  return `${machine.replace(/[^A-Za-z0-9_.-]/g, "_")}-${kind}-${stamp}.png`;
}

/**
 * The browser's language as a locale for the desktop, such as `ja_JP.UTF-8` for `ja-JP`, or undefined when
 * it names no region (a bare `en` doesn't say which locale to use, and the guest keeps its own then).
 */
export function localeFromLanguage(lang: string | undefined): string | undefined {
  const m = /^([A-Za-z]{2,3})[-_]([A-Za-z]{2}|[0-9]{3})(?:[-_@.].*)?$/.exec(lang ?? "");
  return m ? `${m[1]!.toLowerCase()}_${m[2]!.toUpperCase()}.UTF-8` : undefined;
}

/**
 * The size a desktop that is started is asked for: the viewer's rectangle, as the screen's frame has it (the frame is on show from
 * the press of Open, so the rectangle is measured, not worked out), by the formula the viewer itself uses for the same box when it
 * asks for a resize. A desktop that is started at this size does not start at its default and jump when the viewer asks. Within the
 * API's limits; undefined only when there is no area (nothing is laid out yet). Under 320x200 in a dimension, that dimension is the minimum.
 */
export function stageSize(boxW: number, boxH: number): { width: number; height: number } | undefined {
  if (!(boxW >= 1 && boxH >= 1)) return undefined;
  const w = wantedGuestSize(boxW, boxH);
  return { width: Math.min(8192, w.w), height: Math.min(8192, w.h) };
}

/** Run in a shell that was open before the desktop was enabled, to give it the variables that put programs on the desktop; `script` is what the daemon says (`ScreenInfo.profile_script`). */
export const loadDesktopCommand = (script: string) => `. ${script}`;

/** Whether the desktop says D-Bus is missing from the machine. */
export const lacksDBus = (info: Pick<ScreenInfo, "missing"> | undefined) => !!info?.missing?.includes("dbus");

/** Whether programs started in a terminal appear on the desktop: while it is enabled (running, when the daemon doesn't say). */
export const desktopEnabled = (info: Pick<ScreenInfo, "enabled" | "running"> | undefined) =>
  !!(info?.enabled ?? info?.running);

/** Whether the screen has windows to list and act on: the engine says so (`windows`), it is not a matter of kind. */
export const screenHasWindows = (info: Pick<ScreenInfo, "windows"> | undefined) => !!info?.windows;

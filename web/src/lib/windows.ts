import type { DesktopApp, DesktopClosed, DesktopOpened, DesktopWindow } from "../api/types";
import { cleanText } from "./screen";

// The windows of a desktop, as a person sees them in the switcher. Everything the guest says (titles, application
// ids, process names) is untrusted: it is cleaned here (cleanText takes out control characters, bidirectional
// controls and invisible characters, and cuts it short) before anything shows it, and Solid only ever shows it as text.

export const TITLE_MAX = 80;
export const APP_MAX = 40;
/** More than this many windows are not drawn; a desktop that has more is odd, and the list says so. */
export const WINDOWS_SHOWN = 100;
const DEPTH_MAX = 4;

export interface WinRow {
  id: number;
  /** The program's own name for the application, or what we know of it: short and clean. */
  app: string;
  title: string;
  /** What a screen reader and a tooltip say: the application and the title. */
  label: string;
  focused: boolean;
  modal: boolean;
  /** Dialogs of this window, each with its own. */
  children: WinRow[];
}

export interface AppNames {
  /** The menu's name for an application id. */
  byId: ReadonlyMap<string, string>;
}

export function appNames(apps: readonly Pick<DesktopApp, "id" | "name">[] | undefined): AppNames {
  const byId = new Map<string, string>();
  for (const a of apps ?? [])
    if (typeof a.id === "string" && a.id) byId.set(a.id, cleanText(a.name, APP_MAX) || cleanText(a.id, APP_MAX));
  return { byId };
}

/** The name of the application a window belongs to: the menu's, else what the window says, else its process. */
export function appOf(w: DesktopWindow, names: AppNames): string {
  const fromMenu = w.app ? names.byId.get(w.app) : undefined;
  return fromMenu || cleanText(w.app_id, APP_MAX) || cleanText(w.process, APP_MAX) || "Program";
}

/**
 * The windows as a tree: dialogs under their window. The order is stable: by window id, which names a window while
 * it exists and is never reused, so a window keeps its place when another is raised (the daemon's own order is the
 * stacking order, which changes with every click). A dialog whose parent is not listed stands by itself.
 */
export function windowTree(
  windows: readonly DesktopWindow[] | undefined,
  names: AppNames,
): { rows: WinRow[]; shown: number; hidden: number } {
  const list = [...(windows ?? [])].filter((w) => Number.isInteger(w.id) && w.id > 0).sort((a, b) => a.id - b.id);
  const ids = new Set(list.map((w) => w.id));
  const kids = new Map<number, DesktopWindow[]>();
  const tops: DesktopWindow[] = [];
  for (const w of list) {
    const p = w.parent_id;
    if (p && p !== w.id && ids.has(p)) kids.set(p, [...(kids.get(p) ?? []), w]);
    else tops.push(w);
  }
  let shown = 0;
  const seen = new Set<number>();
  const make = (w: DesktopWindow, depth: number): WinRow | undefined => {
    if (seen.has(w.id) || shown >= WINDOWS_SHOWN) return undefined;
    seen.add(w.id);
    shown++;
    const app = appOf(w, names);
    const title = cleanText(w.title, TITLE_MAX);
    const row: WinRow = {
      id: w.id,
      app,
      title,
      label: title && title !== app ? `${app}: ${title}` : app,
      focused: !!w.focused,
      modal: !!w.modal,
      children: [],
    };
    if (depth < DEPTH_MAX)
      for (const c of kids.get(w.id) ?? []) {
        const r = make(c, depth + 1);
        if (r) row.children.push(r);
      }
    return row;
  };
  const rows = tops.map((w) => make(w, 0)).filter((r): r is WinRow => !!r);
  // Windows that name each other as parents are reached from no top window: they are listed by themselves, not lost.
  for (const w of list) {
    if (seen.has(w.id)) continue;
    const r = make(w, 0);
    if (r) rows.push(r);
  }
  return { rows, shown, hidden: Math.max(0, list.length - shown) };
}

/** The window that has the keyboard, wherever it is in the tree. */
export function focusedRow(rows: readonly WinRow[]): WinRow | undefined {
  for (const r of rows) {
    if (r.focused) return r;
    const c = focusedRow(r.children);
    if (c) return c;
  }
  return undefined;
}

/** A few lines of what a program printed, as guest text: line breaks stay, anything else that could mislead goes. */
export function cleanOutput(input: unknown, maxLines = 6, maxLine = 120): string {
  if (typeof input !== "string") return "";
  return input
    .slice(0, 4000)
    .split(/\r?\n/)
    .map((l) => cleanText(l, maxLine))
    .filter((l) => l !== "")
    .slice(0, maxLines)
    .join("\n");
}

export interface Note {
  tone: "info" | "warn";
  text: string;
  /** What a program printed (guest text, cleaned). */
  output?: string;
}

/** What the daemon says became of a start, for a person. `name` is already clean. */
export function launchNote(o: DesktopOpened, name: string): Note {
  switch (o.outcome) {
    case "window":
      return { tone: "info", text: `${name} opened a window.` };
    case "existing":
      return {
        tone: "info",
        text: `${name} was already open: its window is shown.`,
      };
    case "nothing":
      return {
        tone: "warn",
        text: `No window appeared for ${name} in the time given. It may still be starting, or it may be asking something: look at the screen. It was not started again.`,
      };
    default: {
      const how = o.signal
        ? `was ended by ${cleanText(o.signal, 20)}`
        : `ended with status ${Number.isInteger(o.exit_code) ? o.exit_code : "unknown"}`;
      return {
        tone: "warn",
        text: `${name} ${how} before it showed a window.`,
        output: cleanOutput(o.output) || undefined,
      };
    }
  }
}

/** What the daemon says became of a close, for a person. `label` is already clean. */
export function closeNote(c: DesktopClosed, label: string): Note | undefined {
  if (c.outcome === "closed") return undefined;
  return {
    tone: "warn",
    text:
      c.outcome === "dialog"
        ? `${label} may be asking something, such as whether to save: look at the screen. Its dialog is listed under it. The request to close was not repeated.`
        : `${label} did not close yet. The program may be asking something or busy: look at the screen. The request to close was not repeated, and nothing was forced.`,
  };
}

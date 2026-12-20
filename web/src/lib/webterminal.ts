import type { WebTerminal } from "../api/types";
import { count } from "./words";

/** The daemon's default, `ui.terminals.detach_minutes`. */
export const DEFAULT_KEEP_MINUTES = 10;

const KEY = (env: string, machine: string) => `wei.web-terminal:${env}/${machine}`;

/** The session this browser tab uses for a machine. sessionStorage is per tab and survives a reload. */
export function rememberedSession(env: string, machine: string): string | undefined {
  try {
    return sessionStorage.getItem(KEY(env, machine)) ?? undefined;
  } catch {
    return undefined;
  }
}
export function rememberSession(env: string, machine: string, id: string | undefined): void {
  try {
    if (id) sessionStorage.setItem(KEY(env, machine), id);
    else sessionStorage.removeItem(KEY(env, machine));
  } catch {
    // Storage is off: the page then starts a new shell each time.
  }
}

const minutes = (n: number) => count(n, "minute");

/** The hint under the terminal. `known` is the daemon's `detach_minutes`; an older daemon doesn't say, and the default is told with a caveat. */
export function keptHint(known: number | undefined): string {
  const n = known && known > 0 ? known : DEFAULT_KEEP_MINUTES;
  return `Your shell is kept on the machine for ${minutes(n)} after you leave this page${known && known > 0 ? "" : " (unless the daemon is set otherwise)"}, with what it printed, and is here again when you come back. Press Shift+Escape to move focus out of the terminal.`;
}

/** What to tell a person about a session that has ended, in words. `reason` is the daemon's, which is text from the daemon. */
export function endedWords(reason: string | undefined): string {
  const r = (reason ?? "").trim();
  if (r === "ended by a person") return "This session was ended by a person.";
  if (r === "the machine stopped") return "The machine stopped, which ends the shells in it.";
  if (r === "the daemon is stopping") return "The daemon was stopped, which ends the shells it keeps.";
  const quiet = /^nobody came back in (\d+) minutes?$/.exec(r);
  if (quiet) return `Nobody came back within ${minutes(Number(quiet[1]))}, so the shell was ended.`;
  return r ? `This session ended: ${r}.` : "This session ended.";
}

export const exitWords = (code: number) => `The shell exited with status ${code}.`;

export type Control =
  | { viewers: number }
  | { size: { cols: number; rows: number } }
  | { lost: number }
  | { exit: number }
  | { ended: string };

/** A text message of the attach WebSocket, or undefined for one that isn't known. */
export function parseControl(text: string): Control | undefined {
  let m: Record<string, unknown>;
  try {
    const v: unknown = JSON.parse(text);
    if (!v || typeof v !== "object") return undefined;
    m = v as Record<string, unknown>;
  } catch {
    return undefined;
  }
  if (typeof m.viewers === "number") return { viewers: m.viewers };
  if (typeof m.lost === "number") return { lost: m.lost };
  if (typeof m.exit === "number") return { exit: m.exit };
  if (typeof m.ended === "string") return { ended: m.ended };
  const s = m.size as { cols?: unknown; rows?: unknown } | undefined;
  if (s && typeof s.cols === "number" && typeof s.rows === "number") return { size: { cols: s.cols, rows: s.rows } };
  return undefined;
}

/** Sessions of this machine other than `mine` that someone could pick up. */
export const pickUp = (list: readonly WebTerminal[] | undefined, mine: string | undefined) =>
  (list ?? []).filter((t) => t.id !== mine && t.state === "running");

/** Waits before the n-th automatic reattach (counting from 0), or undefined when it is time to stop trying. */
export function retryDelay(n: number): number | undefined {
  return [500, 1000, 2000, 4000, 8000][n];
}

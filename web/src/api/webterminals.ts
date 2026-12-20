import { ApiError, api } from "./client";
import type { WebTerminal, WebTerminalList } from "./types";

const enc = encodeURIComponent;
const base = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}/web-terminals`;

/**
 * The terminals the daemon keeps for this machine, oldest first, and how many minutes it keeps one that nobody looks at
 * (`detach_minutes`; an older daemon doesn't say). A daemon without them answers 404 (see `isMissing`).
 */
export const listWebTerminals = (env: string, machine: string, signal?: AbortSignal) =>
  api<Partial<WebTerminalList> & { terminals: WebTerminal[] }>("GET", base(env, machine), { signal });

export const createWebTerminal = (env: string, machine: string, size: { cols: number; rows: number }) =>
  api<WebTerminal>("POST", base(env, machine), {
    body: { cols: clamp(size.cols), rows: clamp(size.rows) },
  });

export const getWebTerminal = (env: string, machine: string, id: string) =>
  api<WebTerminal>("GET", `${base(env, machine)}/${enc(id)}`);

/** Ends the shell and removes the session. A session that is already gone is as good as ended. */
export const endWebTerminal = (env: string, machine: string, id: string) =>
  api<null>("DELETE", `${base(env, machine)}/${enc(id)}`).then(
    () => undefined,
    (e) => {
      if (e instanceof ApiError && e.status === 404) return undefined;
      throw e;
    },
  );

/** The WebSocket of one session. The ticket is the one of `createTerminalTicket`, spent once: fetch a new one for every attach. */
export function webTerminalURL(
  env: string,
  machine: string,
  id: string,
  ticket: string,
  cols: number,
  rows: number,
): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const q = new URLSearchParams({
    ticket,
    cols: String(clamp(cols)),
    rows: String(clamp(rows)),
  });
  return `${proto}//${location.host}/wei/1.0${base(env, machine)}/${enc(id)}/attach?${q}`;
}

/** The daemon accepts 1 to 1000. */
const clamp = (n: number) => Math.min(1000, Math.max(1, Math.round(n) || 1));

/** An older daemon has no such routes: the old terminal is used then. */
export const isMissing = (e: unknown) => e instanceof ApiError && e.status === 404;

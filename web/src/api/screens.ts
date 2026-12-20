import { started } from "./actions";
import { api, authHeaders, BASE } from "./client";
import { session } from "./session";
import type {
  KeyboardLayoutList,
  DesktopApp,
  DesktopClosed,
  DesktopLaunch,
  DesktopOpened,
  DesktopSwitched,
  DesktopWindows,
  Operation,
  ScreenInfo,
  ScreenRelayStats,
  ScreenRequest,
  ScreenSessionInfo,
} from "./types";

const enc = encodeURIComponent;
const base = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}`;

export const listScreens = (env: string, machine: string, signal?: AbortSignal) =>
  api<{ screens: ScreenInfo[] }>("GET", `${base(env, machine)}/screens`, {
    signal,
  }).then((r) => r.screens);

export const openScreen = (env: string, machine: string, body: ScreenRequest) =>
  api<ScreenSessionInfo>("POST", `${base(env, machine)}/screens`, { body });

/** Has the daemon type the machine's sign-in password on the console of this session. Nothing of the password comes back. */
export const typeSignInPassword = (env: string, machine: string, id: string) =>
  api<{ typed: boolean }>("POST", `${base(env, machine)}/screens/${enc(id)}/type-password`, { body: {} });

/**
 * What the daemon saw of the session's display channel. Asking is what makes it record: the first answer is empty, and it stops
 * about 10 seconds after the last request. `reset` starts the numbers over.
 */
export const getScreenStats = (env: string, machine: string, id: string, reset = false, signal?: AbortSignal) =>
  api<ScreenRelayStats>("GET", `${base(env, machine)}/screens/${enc(id)}/stats`, {
    signal,
    query: { reset: reset ? "true" : undefined },
  });

export const closeScreen = (env: string, machine: string, id: string) =>
  api<null>("DELETE", `${base(env, machine)}/screens/${enc(id)}`);

/**
 * Closes a session while the page is going away. A request made then is cut off unless it is
 * `keepalive`, and the session would otherwise hold the console until its channels time out.
 */
export function closeScreenOnExit(env: string, machine: string, id: string): void {
  try {
    void fetch(`${BASE}${base(env, machine)}/screens/${enc(id)}`, {
      method: "DELETE",
      headers: authHeaders(),
      keepalive: true,
      cache: "no-store",
      credentials: session.credentials(),
    }).catch(() => {});
  } catch {
    // Nothing else can be done on the way out.
  }
}

/** The channel address of a session: relative, with its ticket, which is a secret and goes nowhere else. */
export const channelURL = (env: string, machine: string, s: Pick<ScreenSessionInfo, "id" | "ticket">) =>
  `${BASE}${base(env, machine)}/screens/${enc(s.id)}/channel?ticket=${enc(s.ticket)}`;

export interface AppsAnswer {
  apps: DesktopApp[];
  /** How many matched before the limit; absent when the guest's agent does not search (it then lists every app and ignores `q`). */
  total?: number;
}

/** The apps of the desktop's menu; with `q` the guest searches (running ones first), with `running` only those that have a window. */
export const desktopApps = (
  env: string,
  machine: string,
  o: {
    q?: string;
    running?: boolean;
    limit?: number;
    signal?: AbortSignal;
  } = {},
) =>
  api<AppsAnswer>("GET", `${base(env, machine)}/desktop/apps`, {
    signal: o.signal,
    query: {
      q: o.q || undefined,
      running: o.running ? "true" : undefined,
      limit: o.limit,
    },
  });

/** Starts an app or a command and waits for its window: the answer says what became of it. */
export const launchDesktop = (env: string, machine: string, body: DesktopLaunch) =>
  api<DesktopOpened>("POST", `${base(env, machine)}/desktop/:launch`, { body });

/**
 * The desktop's windows. With `after` (the revision of the list the caller holds) the daemon holds the request until the
 * list changes or `waitMs` has passed; an agent that can't answers at once, with no revision.
 */
export const desktopWindows = (
  env: string,
  machine: string,
  o: { after?: number; waitMs?: number; signal?: AbortSignal } = {},
) =>
  api<DesktopWindows>("GET", `${base(env, machine)}/desktop/windows`, {
    signal: o.signal,
    query: {
      after: o.after,
      wait_ms: o.after !== undefined ? o.waitMs : undefined,
    },
  });

export const switchDesktopWindow = (env: string, machine: string, window: number) =>
  api<DesktopSwitched>("POST", `${base(env, machine)}/desktop/:switch`, {
    body: { window },
  });

/** Asks the program to close the window, as its own close button does; nothing is killed. */
export const closeDesktopWindow = (env: string, machine: string, window: number) =>
  api<DesktopClosed>("POST", `${base(env, machine)}/desktop/:close`, {
    body: { window },
  });

/** Every keyboard layout and variant a desktop can have (the same for every machine). */
export const listKeyboardLayouts = (signal?: AbortSignal) =>
  api<KeyboardLayoutList>("GET", "/keyboard-layouts", { signal });

/** Applies a keyboard layout to the desktop that runs, without ending its sessions. */
export const setDesktopKeymap = (env: string, machine: string, keymap: string) =>
  api<ScreenInfo>("POST", `${base(env, machine)}/desktop/:keymap`, {
    body: { keymap },
  });

export const stopDesktop = (env: string, machine: string) =>
  api<null>("POST", `${base(env, machine)}/desktop/:stop`, { body: {} });

/** Installs what the desktop lacks (D-Bus), as an operation. Only ever done because a person asked. */
export const installDesktopDeps = (env: string, machine: string) =>
  api<Operation>("POST", `${base(env, machine)}/desktop/:install-deps`, {
    body: {},
  }).then(started);

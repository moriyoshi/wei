import "../lib/migrate-storage"; // the keys of the name before wei, copied first (see there)
import { createSignal } from "solid-js";

const STORAGE_KEY = "wei.session";
const BASE = "/wei/1.0";

export type SignedOutReason =
  | "none"
  | "expired"
  | "bad-link"
  | "logged-out"
  | "unreachable"
  // The daemon's request rules refused the page (error codes of the web listener).
  | "host-not-allowed"
  | "origin-not-allowed"
  | "wrong-origin"
  // Something in front of the daemon (a proxy, a tunnel) answered 401 or 403 itself.
  | "proxy-refused"
  // The proxy's own sign-in ended (it redirected the call to its identity provider).
  | "proxy-signin";
/** `detail` is what the daemon said, for the sign-in page to show next to its own explanation. */
export type AuthState = { signedIn: true } | { signedIn: false; reason: SignedOutReason; detail?: string };

/**
 * Whether API calls carry the page's cookies. The daemon neither sets nor reads cookies, and on a loopback name browsers
 * share cookies between ports (a guest's forwarded port), so there they are left out. On any other name a proxy or tunnel
 * in front of the daemon may authenticate the browser with a cookie of its own (a private dev tunnel does), and a call
 * without it is refused by that proxy, so same-origin cookies go along; the daemon ignores them.
 */
export function credentialsFor(hostname: string): RequestCredentials {
  return onLoopback(hostname) ? "omit" : "same-origin";
}

export function onLoopback(hostname: string): boolean {
  const h = hostname.toLowerCase().replace(/^\[|\]$/g, "");
  return h === "localhost" || h.endsWith(".localhost") || h === "::1" || /^127\.\d+\.\d+\.\d+$/.test(h);
}

/**
 * The header that carries the session token away from loopback. An identity-aware proxy reads `Authorization` as its own
 * credential and refuses or strips one it doesn't know; a custom header passes. The daemon accepts either.
 */
export const TOKEN_HEADER = "X-Wei-Token";

/**
 * Sent with every call: where this page is (`location.origin`). A same-origin GET carries no Origin header, and a tunnel that
 * rewrites Host to the loopback address (a VS Code or Microsoft dev tunnel) hides the public address from the daemon; this
 * says it. The daemon believes it only for an address it lists.
 */
export const ORIGIN_HEADER = "X-Wei-Origin";

/** The error codes that say which of the daemon's request rules refused, and the reason each one shows. */
const CODE_REASON: Record<string, SignedOutReason> = {
  host_not_allowed: "host-not-allowed",
  origin_not_allowed: "origin-not-allowed",
  token_origin_mismatch: "wrong-origin",
  login_expired: "bad-link",
  login_used: "bad-link",
  login_unknown: "bad-link",
};

export function reasonForCode(code: unknown): SignedOutReason | undefined {
  return typeof code === "string" ? CODE_REASON[code] : undefined;
}

export interface SessionDeps {
  storage: Pick<Storage, "getItem" | "setItem" | "removeItem">;
  location: Pick<Location, "hash" | "pathname" | "search" | "hostname"> & { origin?: string };
  history: Pick<History, "replaceState" | "state">;
  fetch: typeof fetch;
}

function browserDeps(): SessionDeps {
  return {
    storage: sessionStorage,
    location,
    history,
    fetch: (...a) => fetch(...a),
  };
}

/** Holds the session token in this tab's sessionStorage and nowhere else. */
export function createSessionStore(deps: SessionDeps = browserDeps()) {
  const initial = deps.storage.getItem(STORAGE_KEY);
  let current = initial;
  const [auth, setAuth] = createSignal<AuthState>(initial ? { signedIn: true } : { signedIn: false, reason: "none" });

  function signOut(reason: SignedOutReason, detail?: string) {
    current = null;
    deps.storage.removeItem(STORAGE_KEY);
    setAuth(detail ? { signedIn: false, reason, detail } : { signedIn: false, reason });
  }

  /**
   * The daemon refused with one of its request-rule codes: show which rule on the sign-in page.
   * Returns whether the code was one of them.
   */
  function refused(code: unknown, message?: string): boolean {
    const reason = reasonForCode(code);
    if (!reason) return false;
    signOut(reason, message);
    return true;
  }

  /**
   * If the address has `#login=TOKEN`, remove it from the address bar and
   * history first, then swap it for a session token. Safe to call when there
   * is no fragment.
   */
  async function consumeLoginFragment(): Promise<void> {
    const m = /^#login=([^&]+)/.exec(deps.location.hash);
    if (!m) return;
    const token = decodeURIComponent(m[1]!);
    deps.history.replaceState(deps.history.state, "", deps.location.pathname + deps.location.search);
    try {
      const res = await deps.fetch(`${BASE}/sessions`, {
        method: "POST",
        headers: { "Content-Type": "application/json", ...originHeader() },
        body: JSON.stringify({ login_token: token }),
        cache: "no-store",
        credentials: credentials(),
        redirect: "manual",
      });
      if (res.type === "opaqueredirect") return proxyRedirect();
      if (!res.ok) {
        const err = (await res.json().catch(() => null)) as {
          type?: string;
          error?: string;
          metadata?: { code?: string };
        } | null;
        if (res.status === 401 || res.status === 403) {
          if (foreign(res, err)) return;
        }
        if (refused(err?.metadata?.code, err?.error)) return;
        if (res.status === 401 || res.status === 403) return signOut("bad-link", err?.error);
        return signOut(
          "unreachable",
          `The server answered ${res.status}${res.statusText ? " " + res.statusText : ""}, not the daemon's JSON.`,
        );
      }
      const body = (await res.json()) as { metadata?: { token?: string } };
      const t = body.metadata?.token;
      if (!t) return signOut("bad-link");
      current = t;
      deps.storage.setItem(STORAGE_KEY, t);
      setAuth({ signedIn: true });
    } catch {
      signOut("unreachable");
    }
  }

  async function logOut(): Promise<void> {
    const t = current;
    signOut("logged-out");
    if (!t) return;
    try {
      await deps.fetch(`${BASE}/sessions/current`, {
        method: "DELETE",
        headers: authFor(t),
        credentials: credentials(),
        redirect: "manual",
      });
    } catch {
      // The token is already forgotten here; the daemon drops it after 12 hours.
    }
  }

  const credentials = () => credentialsFor(deps.location.hostname);

  /** The header that authenticates a call with this session token (see TOKEN_HEADER). */
  const originHeader = (): Record<string, string> =>
    deps.location.origin ? { [ORIGIN_HEADER]: deps.location.origin } : {};
  const authFor = (t: string): Record<string, string> => ({
    ...(onLoopback(deps.location.hostname) ? { Authorization: `Bearer ${t}` } : { [TOKEN_HEADER]: t }),
    ...originHeader(),
  });

  /**
   * Something in front of the daemon refused or redirected a call. Shows why on the sign-in page and keeps the session
   * token: the daemon did not end it, and it works again once the proxy lets the browser through.
   */
  function pause(reason: SignedOutReason, detail?: string) {
    setAuth(detail ? { signedIn: false, reason, detail } : { signedIn: false, reason });
  }

  /** The proxy answered with a redirect (to its identity provider): its own sign-in has ended. */
  function proxyRedirect() {
    pause("proxy-signin", "The call was redirected to the proxy's sign-in page instead of reaching the daemon.");
  }
  /**
   * A 401 or 403 that the daemon did not write (its errors are JSON with `type: "error"`): a proxy or tunnel in front of
   * it refused the request. Says so, with what it asked for. Returns whether it was one.
   */
  function foreign(res: Pick<Response, "status" | "headers">, body: { type?: string } | null | undefined): boolean {
    if (body?.type === "error") return false;
    const asks = res.headers.get("www-authenticate");
    pause(
      "proxy-refused",
      `The answer was ${res.status}${asks ? ` and asked for: ${asks}` : ""}, and it did not come from the daemon.`,
    );
    return true;
  }

  return {
    auth,
    token: () => current,
    /** The headers that authenticate a call with the current session ({} when there is none). */
    authHeaders: (): Record<string, string> => (current ? authFor(current) : originHeader()),
    credentials,
    authFor,
    originHeader,
    proxyRedirect,
    foreign,
    refused,
    consumeLoginFragment,
    /** The API answered 401: show the login screen, keep the current page. */
    expire: () => {
      if (current !== null || auth().signedIn) signOut("expired");
    },
    logOut,
  };
}

export type SessionStore = ReturnType<typeof createSessionStore>;

export const session = createSessionStore();

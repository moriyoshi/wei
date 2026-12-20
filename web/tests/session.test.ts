import { describe, expect, it, vi } from "vitest";
import { createSessionStore, type SessionDeps } from "../src/api/session";

function deps(hash: string, fetchImpl?: typeof fetch, stored?: string) {
  const store = new Map<string, string>(stored ? [["wei.session", stored]] : []);
  const replaceState = vi.fn();
  const d: SessionDeps = {
    storage: {
      getItem: (k) => store.get(k) ?? null,
      setItem: (k, v) => void store.set(k, v),
      removeItem: (k) => void store.delete(k),
    },
    location: { hash, pathname: "/environments/shop", search: "?x=1", hostname: "localhost" },
    history: { replaceState, state: { s: 1 } },
    fetch: fetchImpl ?? ((async () => new Response("{}", { status: 500 })) as unknown as typeof fetch),
  };
  return { d, store, replaceState };
}
const ok = (token: string) =>
  (async () =>
    new Response(JSON.stringify({ type: "sync", metadata: { token, expires_at: "x" } }), {
      status: 200,
    })) as unknown as typeof fetch;

describe("session store", () => {
  it("starts signed out without a stored token", () => {
    const { d } = deps("");
    expect(createSessionStore(d).auth()).toEqual({ signedIn: false, reason: "none" });
  });

  it("restores a token from sessionStorage", () => {
    const { d } = deps("", undefined, "tok");
    const s = createSessionStore(d);
    expect(s.auth()).toEqual({ signedIn: true });
    expect(s.token()).toBe("tok");
  });

  it("removes the fragment from the address bar before the request is made", async () => {
    const order: string[] = [];
    const f = (async () => {
      order.push("fetch");
      return new Response(JSON.stringify({ metadata: { token: "sess" } }), { status: 200 });
    }) as unknown as typeof fetch;
    const { d, replaceState } = deps("#login=abc123", f);
    replaceState.mockImplementation(() => order.push("replace"));
    await createSessionStore(d).consumeLoginFragment();
    expect(order).toEqual(["replace", "fetch"]);
    expect(replaceState).toHaveBeenCalledWith({ s: 1 }, "", "/environments/shop?x=1");
  });

  it("swaps the login token for a session token and keeps only that in sessionStorage", async () => {
    const calls: { url: string; init: RequestInit }[] = [];
    const f = (async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      return new Response(JSON.stringify({ metadata: { token: "sess-1" } }), { status: 200 });
    }) as unknown as typeof fetch;
    const { d, store } = deps("#login=abc%2B123", f);
    const s = createSessionStore(d);
    await s.consumeLoginFragment();
    expect(calls[0]?.url).toBe("/wei/1.0/sessions");
    expect(JSON.parse(calls[0]!.init.body as string)).toEqual({ login_token: "abc+123" });
    expect(s.token()).toBe("sess-1");
    expect(s.auth()).toEqual({ signedIn: true });
    expect([...store.values()]).toEqual(["sess-1"]);
  });

  it("does nothing without a fragment", async () => {
    const f = vi.fn();
    const { d, replaceState } = deps("", f as unknown as typeof fetch);
    await createSessionStore(d).consumeLoginFragment();
    expect(f).not.toHaveBeenCalled();
    expect(replaceState).not.toHaveBeenCalled();
  });

  it("shows a bad-link state when the daemon refuses the token", async () => {
    const f = (async () =>
      new Response(JSON.stringify({ type: "error", error: "invalid or expired login token", error_code: 401 }), {
        status: 401,
      })) as unknown as typeof fetch;
    const { d, store } = deps("#login=used", f);
    const s = createSessionStore(d);
    await s.consumeLoginFragment();
    expect(s.auth()).toMatchObject({ signedIn: false, reason: "bad-link" });
    expect(store.size).toBe(0);
  });

  it("shows an unreachable state when the request fails", async () => {
    const f = (async () => {
      throw new TypeError("network");
    }) as unknown as typeof fetch;
    const s = createSessionStore(deps("#login=x", f).d);
    await s.consumeLoginFragment();
    expect(s.auth()).toEqual({ signedIn: false, reason: "unreachable" });
  });

  it("expire() forgets the token and says the session ended", () => {
    const { d, store } = deps("", undefined, "tok");
    const s = createSessionStore(d);
    s.expire();
    expect(s.token()).toBeNull();
    expect(s.auth()).toEqual({ signedIn: false, reason: "expired" });
    expect(store.size).toBe(0);
  });

  it("logOut() forgets the token first, then tells the daemon", async () => {
    const f = vi.fn(async () => new Response("{}", { status: 200 }));
    const { d, store } = deps("", f as unknown as typeof fetch, "tok");
    const s = createSessionStore(d);
    await s.logOut();
    expect(store.size).toBe(0);
    expect(f).toHaveBeenCalledWith(
      "/wei/1.0/sessions/current",
      expect.objectContaining({ method: "DELETE", headers: { Authorization: "Bearer tok" } }),
    );
    expect(s.auth()).toEqual({ signedIn: false, reason: "logged-out" });
  });

  it("works with a fresh login after being signed out", async () => {
    const { d } = deps("#login=n", ok("new"), "old");
    const s = createSessionStore(d);
    s.expire();
    await s.consumeLoginFragment();
    expect(s.auth()).toEqual({ signedIn: true });
    expect(s.token()).toBe("new");
  });

  const refuse = (status: number, code: string, error = "no") =>
    (async () =>
      new Response(JSON.stringify({ type: "error", error, error_code: status, metadata: { code } }), {
        status,
      })) as unknown as typeof fetch;

  it.each([
    ["host_not_allowed", 403, "host-not-allowed"],
    ["origin_not_allowed", 403, "origin-not-allowed"],
    ["token_origin_mismatch", 401, "wrong-origin"],
    ["login_expired", 401, "bad-link"],
  ])("says which rule refused the login link: %s", async (code, status, reason) => {
    const s = createSessionStore(deps("#login=x", refuse(status, code, "the daemon says so")).d);
    await s.consumeLoginFragment();
    expect(s.auth()).toEqual({ signedIn: false, reason, detail: "the daemon says so" });
  });

  it("tells a proxy's own answer from the daemon's", async () => {
    const f = (async () =>
      new Response("<html>Bad Gateway</html>", { status: 502, statusText: "Bad Gateway" })) as unknown as typeof fetch;
    const s = createSessionStore(deps("#login=x", f).d);
    await s.consumeLoginFragment();
    const a = s.auth();
    expect(a).toMatchObject({ signedIn: false, reason: "unreachable" });
    expect((a as { detail?: string }).detail).toContain("502");
  });

  it("refused() signs out for the daemon's codes and ignores others", () => {
    const { d, store } = deps("", undefined, "tok");
    const s = createSessionStore(d);
    expect(s.refused("screen_in_use", "x")).toBe(false);
    expect(s.auth()).toEqual({ signedIn: true });
    expect(s.refused("origin_not_allowed", "Origin is wrong")).toBe(true);
    expect(s.auth()).toEqual({ signedIn: false, reason: "origin-not-allowed", detail: "Origin is wrong" });
    expect(s.token()).toBeNull();
    expect(store.size).toBe(0);
  });

  it("sends same-origin cookies away from loopback, for a tunnel that authenticates the browser with its own", async () => {
    const seen: (RequestCredentials | undefined)[] = [];
    const f = (async (_u: string, init: RequestInit) => {
      seen.push(init.credentials);
      return new Response(JSON.stringify({ metadata: { token: "t" } }), { status: 200 });
    }) as unknown as typeof fetch;
    for (const hostname of [
      "localhost",
      "127.0.0.1",
      "[::1]",
      "x.localhost",
      "cq98w0hc-8460.jpe1.devtunnels.ms",
      "192.168.1.5",
      "devbox.example.ts.net",
    ]) {
      const { d } = deps("#login=x", f);
      d.location = { ...d.location, hostname };
      const s = createSessionStore(d);
      await s.consumeLoginFragment();
      await s.logOut();
    }
    expect(seen).toEqual([
      "omit",
      "omit",
      "omit",
      "omit",
      "omit",
      "omit",
      "omit",
      "omit",
      "same-origin",
      "same-origin",
      "same-origin",
      "same-origin",
      "same-origin",
      "same-origin",
    ]);
  });

  it("says a proxy answered when a 401 or 403 is not the daemon's own JSON error", async () => {
    const relay = (async () =>
      new Response(null, { status: 401, headers: { "www-authenticate": "tunnel" } })) as unknown as typeof fetch;
    const s = createSessionStore(deps("#login=x", relay).d);
    await s.consumeLoginFragment();
    expect(s.auth()).toEqual({
      signedIn: false,
      reason: "proxy-refused",
      detail: "The answer was 401 and asked for: tunnel, and it did not come from the daemon.",
    });
    // The daemon's own 401 is not taken for a proxy's.
    const ours = (async () =>
      new Response(JSON.stringify({ type: "error", error: "missing or expired session", error_code: 401 }), {
        status: 401,
      })) as unknown as typeof fetch;
    const s2 = createSessionStore(deps("#login=y", ours).d);
    await s2.consumeLoginFragment();
    expect(s2.auth()).toMatchObject({ signedIn: false, reason: "bad-link" });
  });

  it("sends the token in a custom header away from loopback, where a proxy reads Authorization as its own", () => {
    const loop = createSessionStore(deps("", undefined, "tok").d);
    expect(loop.authHeaders()).toEqual({ Authorization: "Bearer tok" });
    const { d } = deps("", undefined, "tok");
    d.location = { ...d.location, hostname: "cq98w0hc-8460.jpe1.devtunnels.ms" };
    const s = createSessionStore(d);
    expect(s.authHeaders()).toEqual({ "X-Wei-Token": "tok" });
    expect(s.authHeaders()).not.toHaveProperty("Authorization");
  });

  it("a redirect of the login call to the proxy's sign-in says so and does not follow it", async () => {
    const seen: RequestInit[] = [];
    const f = (async (_u: string, init: RequestInit) => {
      seen.push(init);
      return { type: "opaqueredirect", status: 0, ok: false, headers: new Headers() } as unknown as Response;
    }) as unknown as typeof fetch;
    const s = createSessionStore(deps("#login=x", f).d);
    await s.consumeLoginFragment();
    expect(seen[0]!.redirect).toBe("manual");
    expect(s.auth()).toMatchObject({ signedIn: false, reason: "proxy-signin" });
  });

  it("a proxy's refusal keeps the daemon's session for when the proxy lets the browser through", () => {
    const { d, store } = deps("", undefined, "tok");
    const s = createSessionStore(d);
    s.foreign({ status: 401, headers: new Headers({ "www-authenticate": "tunnel" }) }, null);
    expect(s.auth()).toMatchObject({ signedIn: false, reason: "proxy-refused" });
    expect(store.get("wei.session")).toBe("tok");
    expect(s.token()).toBe("tok");
  });

  it("declares the page's own origin on every call, for a tunnel that rewrites Host", async () => {
    const seen: Record<string, string>[] = [];
    const f = (async (_u: string, init: RequestInit) => {
      seen.push(init.headers as Record<string, string>);
      return new Response(JSON.stringify({ metadata: { token: "t" } }), { status: 200 });
    }) as unknown as typeof fetch;
    const { d } = deps("#login=x", f);
    d.location = { ...d.location, hostname: "x-8460.devtunnels.ms", origin: "https://x-8460.devtunnels.ms" };
    const s = createSessionStore(d);
    await s.consumeLoginFragment();
    await s.logOut();
    expect(seen.map((h) => h["X-Wei-Origin"])).toEqual([
      "https://x-8460.devtunnels.ms",
      "https://x-8460.devtunnels.ms",
    ]);
    d.storage.setItem("wei.session", "tok");
    expect(createSessionStore(d).authHeaders()).toEqual({
      "X-Wei-Token": "tok",
      "X-Wei-Origin": "https://x-8460.devtunnels.ms",
    });
  });
});

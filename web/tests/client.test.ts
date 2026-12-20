import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, describeError, fieldError } from "../src/api/client";
import { session } from "../src/api/session";

afterEach(() => vi.unstubAllGlobals());

async function signIn(token = "tok") {
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ metadata: { token } }), { status: 200 }));
  history.replaceState(null, "", "/#login=x");
  await session.consumeLoginFragment();
}
const reply = (status: number, body: unknown) =>
  vi.fn(async (_url: string, _init?: RequestInit) => new Response(JSON.stringify(body), { status }));

describe("api()", () => {
  it("sends the bearer token and returns the metadata", async () => {
    await signIn("abc");
    const f = reply(200, { type: "sync", metadata: { hi: 1 } });
    vi.stubGlobal("fetch", f);
    expect(await api("GET", "/environments")).toEqual({ hi: 1 });
    const init = f.mock.calls[0]![1]!;
    expect(init.headers).toMatchObject({ Authorization: "Bearer abc" });
    expect(init.credentials).toBe("omit");
  });

  it("an identity-aware proxy redirecting to its sign-in is reported, not followed, and keeps the session", async () => {
    await signIn("abc");
    const f = vi.fn(
      async (_u: string, _i?: RequestInit) =>
        ({ type: "opaqueredirect", status: 0, ok: false, headers: new Headers() }) as unknown as Response,
    );
    vi.stubGlobal("fetch", f);
    await expect(api("GET", "/boxes")).rejects.toMatchObject({
      status: 0,
      message: expect.stringContaining("sign in again"),
    });
    expect(f.mock.calls[0]![1]!.redirect).toBe("manual");
    expect(session.auth()).toMatchObject({ signedIn: false, reason: "proxy-signin" });
    expect(session.token()).toBe("abc");
  });

  it("says the proxy refused when a 401 is not the daemon's own error", async () => {
    await signIn();
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status: 401, headers: { "www-authenticate": "tunnel" } })),
    );
    await expect(api("GET", "/boxes")).rejects.toMatchObject({ status: 401 });
    expect(session.auth()).toMatchObject({
      signedIn: false,
      reason: "proxy-refused",
      detail: expect.stringContaining("asked for: tunnel"),
    });
  });

  it("shows the login screen on 401 and keeps the page", async () => {
    await signIn();
    history.replaceState(null, "", "/environments/shop");
    vi.stubGlobal("fetch", reply(401, { type: "error", error: "Missing or expired session.", error_code: 401 }));
    await expect(api("GET", "/boxes")).rejects.toMatchObject({ status: 401 });
    expect(session.auth()).toEqual({ signedIn: false, reason: "expired" });
    expect(location.pathname).toBe("/environments/shop");
  });

  it("doesn't call the daemon at all when signed out", async () => {
    session.expire();
    const f = vi.fn();
    vi.stubGlobal("fetch", f);
    await expect(api("GET", "/boxes")).rejects.toBeInstanceOf(ApiError);
    expect(f).not.toHaveBeenCalled();
  });

  it("keeps 400 field errors", async () => {
    await signIn();
    vi.stubGlobal(
      "fetch",
      reply(400, {
        type: "error",
        error: "The box request is invalid.",
        error_code: 400,
        metadata: { fields: [{ pointer: "/url", reason: "Must be https." }] },
      }),
    );
    const e = (await api("POST", "/boxes", { body: {} }).catch((x: ApiError) => x)) as ApiError;
    expect(fieldError(e, "/url")).toBe("Must be https.");
    expect(fieldError(e, "/name")).toBeUndefined();
    expect(describeError(e)).toBe("The box request is invalid. /url: Must be https.");
  });

  it("keeps the blocking operation of a 409", async () => {
    await signIn();
    vi.stubGlobal(
      "fetch",
      reply(409, { type: "error", error: "web is busy.", error_code: 409, metadata: { operation: "op-9" } }),
    );
    const e = (await api("POST", "/environments/s/:halt", { body: {} }).catch((x: ApiError) => x)) as ApiError;
    expect(e.status).toBe(409);
    expect(e.operation).toBe("op-9");
  });

  it("explains an unreachable daemon", async () => {
    await signIn();
    vi.stubGlobal("fetch", async () => {
      throw new TypeError("Failed to fetch");
    });
    const e = (await api("GET", "/").catch((x: ApiError) => x)) as ApiError;
    expect(e.status).toBe(0);
    expect(e.message).toMatch(/Can't reach the daemon/);
  });
});

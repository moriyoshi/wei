import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../src/api/client";
import { session } from "../src/api/session";
import { exportVolume, importVolume, volumeArchiveName, volumeExportURL } from "../src/api/volumes";

afterEach(() => {
  vi.unstubAllGlobals();
});

async function signIn() {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ metadata: { token: "tok" } }), {
        status: 200,
      }),
  );
  history.replaceState(null, "", "/#login=x");
  await session.consumeLoginFragment();
}

describe("volume archives", () => {
  it("names the file as the daemon does", () => {
    expect(volumeArchiveName("shop", "data")).toBe("wei-volume-shop-data.tar.gz");
  });

  it("asks for a token with the session and gives the link to follow, with the token in its query and not the session", async () => {
    await signIn();
    const f = vi.fn(
      async (_u: string, _i?: RequestInit) =>
        new Response(
          JSON.stringify({
            type: "sync",
            metadata: { token: "T0k-en_x", expires_at: "2026-01-01T00:01:00Z" },
          }),
          {
            status: 200,
          },
        ),
    );
    vi.stubGlobal("fetch", f);
    const followed: [string, string][] = [];
    const name = await exportVolume("shop", "da ta", (u, n) => followed.push([u, n]));
    expect(name).toBe("wei-volume-shop-da ta.tar.gz");
    // The token is asked for with the session...
    expect(f).toHaveBeenCalledTimes(1);
    expect(f.mock.calls[0]![0]).toContain("/environments/shop/volumes/da%20ta/:export-token");
    expect(f.mock.calls[0]![1]!.method).toBe("POST");
    expect(f.mock.calls[0]![1]!.headers).toMatchObject({
      Authorization: "Bearer tok",
    });
    // ...and the link is followed by the browser, which saves it to disk: nothing is fetched into the page.
    expect(followed).toEqual([["/wei/1.0/environments/shop/volumes/da%20ta/export?token=T0k-en_x", name]]);
    expect(volumeExportURL("a", "b", "t&=")).toBe("/wei/1.0/environments/a/volumes/b/export?token=t%26%3D");
    expect(followed[0]![0]).not.toContain("tok&");
  });

  it("says what the daemon refused, before any link is followed", async () => {
    await signIn();
    vi.stubGlobal(
      "fetch",
      async () =>
        new Response(
          JSON.stringify({
            type: "error",
            error: "volume tok is a secret volume",
            metadata: { code: "volume_no_export" },
          }),
          { status: 409 },
        ),
    );
    const follow = vi.fn();
    const e = await exportVolume("shop", "tok", follow).catch((x) => x);
    expect(e).toBeInstanceOf(ApiError);
    expect(e).toMatchObject({ status: 409, code: "volume_no_export" });
    expect(follow).not.toHaveBeenCalled();
  });

  it("sends the file itself as the body of an import, with the name in the query", async () => {
    await signIn();
    const f = vi.fn(
      async (_u: string, _i?: RequestInit) =>
        new Response(
          JSON.stringify({
            type: "sync",
            metadata: { name: "copy", kind: "shared" },
          }),
          { status: 200 },
        ),
    );
    vi.stubGlobal("fetch", f);
    const file = new File(["x"], "data.tar.gz");
    expect(await importVolume("shop", file, "copy")).toMatchObject({
      name: "copy",
    });
    expect(f.mock.calls[0]![0]).toContain("/environments/shop/volume-import?name=copy");
    expect(f.mock.calls[0]![1]!.method).toBe("POST");
    expect(f.mock.calls[0]![1]!.body).toBe(file);
    await importVolume("shop", file);
    expect(f.mock.calls[1]![0]).not.toContain("name=");
  });
});

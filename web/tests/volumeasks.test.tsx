import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { VolumeAsk } from "../src/api/types";
import { lingeringRequests, resetRequestsWindow } from "../src/lib/requests";
import { VolumeAskCard } from "../src/components/VolumeRequests";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const ask = (o: Partial<VolumeAsk> = {}): VolumeAsk => ({
  id: "vr_1f",
  environment: "shop",
  machine: "web",
  volume: "data",
  kind: "shared",
  path: "/srv/data",
  state: "waiting",
  attempts: 1,
  created_at: new Date().toISOString(),
  last_at: new Date().toISOString(),
  expires_at: new Date(Date.now() + 90_000).toISOString(),
  ...o,
});
const overview = (requests: VolumeAsk[]) => ({
  volumes: [],
  requests,
  settings: { ask_nonmembers: true, max_total_bytes: 0, total_bytes: 0 },
});
const decisions = (calls: { url: string; init: RequestInit }[]) =>
  calls
    .filter((c) => c.url.includes("/volume-requests/"))
    .map((c) => ({ url: c.url, body: JSON.parse(String(c.init.body)) }));

describe("VolumeAskCard", () => {
  it("allows once, read-only by default, and says what each answer does", async () => {
    await signIn();
    const calls = stubApi(
      (url) => (url === "/wei/1.0/volumes" ? sync(overview([ask()])) : undefined),
      (url, init) =>
        url.endsWith("/volume-requests/vr_1f") && init.method === "POST" ? sync(ask({ state: "allowed" })) : undefined,
    );
    renderApp(() => <VolumeAskCard ask={ask()} />);
    expect(await screen.findByText("web")).toBeTruthy();
    expect(screen.getByText(/use the volume data at \/srv\/data/)).toBeTruthy();
    expect((screen.getByLabelText("Access") as HTMLSelectElement).value).toBe("ro");
    await userEvent.click(screen.getByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(decisions(calls)).toHaveLength(1));
    expect(decisions(calls)[0]).toEqual({
      url: "/wei/1.0/environments/shop/volume-requests/vr_1f",
      body: { decision: "allow", scope: "once", access: "ro" },
    });
  });

  it("allows as a member with the access that was chosen, and denies with nothing else", async () => {
    await signIn();
    const calls = stubApi(
      (url) => (url === "/wei/1.0/volumes" ? sync(overview([ask()])) : undefined),
      (url, init) =>
        url.includes("/volume-requests/") && init.method === "POST" ? sync(ask({ state: "allowed" })) : undefined,
    );
    renderApp(() => <VolumeAskCard ask={ask()} />);
    await userEvent.selectOptions(await screen.findByLabelText("Access"), "rw");
    await userEvent.click(screen.getByRole("button", { name: "Allow as a member" }));
    await waitFor(() => expect(decisions(calls)).toHaveLength(1));
    expect(decisions(calls)[0]!.body).toEqual({ decision: "allow", scope: "member", access: "rw" });
    await userEvent.click(screen.getByRole("button", { name: "Deny" }));
    await waitFor(() => expect(decisions(calls)).toHaveLength(2));
    expect(decisions(calls)[1]!.body).toEqual({ decision: "deny" });
  });

  it("has no access to choose for a config or a secret volume, and never asks for read-write", async () => {
    await signIn();
    const calls = stubApi(
      (url) => (url === "/wei/1.0/volumes" ? sync(overview([])) : undefined),
      (url, init) =>
        url.includes("/volume-requests/") && init.method === "POST" ? sync(ask({ state: "allowed" })) : undefined,
    );
    renderApp(() => <VolumeAskCard ask={ask({ kind: "secret", volume: "tok" })} />);
    expect(await screen.findByText(/This volume holds secrets/)).toBeTruthy();
    expect(screen.queryByLabelText("Access")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Allow as a member" }));
    await waitFor(() => expect(decisions(calls)).toHaveLength(1));
    expect(decisions(calls)[0]!.body).toEqual({ decision: "allow", scope: "member", access: "ro" });
  });

  it("shows what the machine says as text, with nothing that reorders it", async () => {
    await signIn();
    stubApi((url) => (url === "/wei/1.0/volumes" ? sync(overview([])) : undefined));
    const { container } = renderApp(() => (
      <VolumeAskCard
        ask={ask({
          path: "/srv/<img src=x onerror=alert(1)>‮gpj.exe",
          program: { name: "<script>window.__pwned=1</script>‮", pid: 7, user: "root\u0000" },
        })}
      />
    ));
    await screen.findByText("web");
    expect(container.querySelector("img, script")).toBeNull();
    expect(container.textContent).not.toMatch(/[‮\u0000]/);
    expect(container.textContent).toContain("<img src=x");
  });

  it("says so, and keeps no buttons, when another window answered first", async () => {
    await signIn();
    stubApi(
      (url) => (url === "/wei/1.0/volumes" ? sync(overview([ask({ state: "denied" })])) : undefined),
      (url, init) =>
        url.includes("/volume-requests/") && init.method === "POST"
          ? fail(409, "the request was answered already (denied)", { code: "already_decided" })
          : undefined,
    );
    renderApp(() => <VolumeAskCard ask={ask()} />);
    resetRequestsWindow();
    await userEvent.click(await screen.findByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(lingeringRequests().map((l) => l.item.id)).toEqual(["vr_1f"]));
    expect(lingeringRequests()[0]!.note).toBe("Already denied in another window");
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

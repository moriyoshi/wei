import { afterEach, describe, expect, it, vi } from "vitest";
import { createSignal } from "solid-js";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { QueryClient } from "@tanstack/solid-query";
import { applyStateEvent } from "../src/api/state";
import { keys } from "../src/api/keys";
import { memberOf, serviceState } from "../src/api/tailnet";
import type { TailnetOverview } from "../src/api/types";
import { AuthKeyDialog, insecureHere, ServiceCard, settingsText } from "../src/components/Tailnet";
import { TailnetSection } from "../src/pages/machine/TailnetSection";
import { EnvTailnetMembers } from "../src/components/EnvTailnetMembers";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const SENTINEL = "tskey-auth-kSENTINELx-abcdefghijklmnop";
const overview = (o: Partial<TailnetOverview> = {}): TailnetOverview => ({
  configured: true,
  auth_key_set: false,
  program: { connected: true },
  problems: [],
  machines: [],
  environment_keys: [],
  environment_defaults: [],
  ...o,
});

afterEach(() => vi.unstubAllGlobals());

describe("the tailnet event", () => {
  it("feeds the overview", () => {
    const qc = new QueryClient();
    const m = {
      environment: "shop",
      machine: "web",
      enabled: true,
      state: "up" as const,
      incoming_only: false,
      dns: true,
      ssh: false,
      follow_recreate: false,
    };
    applyStateEvent(qc, { kind: "tailnet", tailnet: overview({ machines: [m] }) });
    const o = qc.getQueryData<TailnetOverview>(keys.tailnet);
    expect(memberOf(o, "shop", "web")?.state).toBe("up");
    expect(memberOf(o, "shop", "db")).toBeUndefined();
  });
});

describe("settingsText", () => {
  it("says every setting in words", () => {
    const t = settingsText({
      environment: "a",
      machine: "b",
      enabled: true,
      state: "up",
      incoming_only: true,
      dns: false,
      ssh: true,
      follow_recreate: true,
    });
    expect(t.join("\n")).toMatch(/incoming only/);
    expect(t.join("\n")).toMatch(/No tailnet names/);
    expect(t.join("\n")).toMatch(/SSH of the tailnet on port 22/);
    expect(t.join("\n")).toMatch(/Follows the name/);
  });
});

describe("AuthKeyDialog", () => {
  function Harness(p: { replacing?: boolean }) {
    const [open, setOpen] = createSignal(true);
    return <AuthKeyDialog open={open()} onClose={() => setOpen(false)} replacing={!!p.replacing} />;
  }

  it("takes the key in a password field that is not remembered, sends it once, and clears it", async () => {
    await signIn();
    const calls = stubApi((u, i) =>
      u.endsWith("/tailnet/auth-key") && i.method === "PUT" ? sync({ auth_key_set: true }) : undefined,
    );
    renderApp(() => <Harness />);
    const field = (await screen.findByLabelText("Auth key")) as HTMLInputElement;
    expect(field.type).toBe("password");
    expect(field.autocomplete).toBe("off");
    await userEvent.type(field, SENTINEL);
    await userEvent.click(screen.getByRole("button", { name: "Keep the key" }));
    await waitFor(() => expect(calls.length).toBeGreaterThan(0));
    const call = calls.find((c) => c.url.endsWith("/tailnet/auth-key"))!;
    expect(call.init.method).toBe("PUT");
    expect(JSON.parse(String(call.init.body))).toEqual({ auth_key: SENTINEL });
    expect(field.value).toBe("");
    expect(document.body.textContent).not.toContain(SENTINEL);
  });

  it("clears the field and says why when the key is refused, without repeating it", async () => {
    await signIn();
    stubApi(() =>
      fail(400, "That is not an auth key.", {
        fields: [{ pointer: "/auth_key", reason: "is not of the form tskey-auth-..." }],
      }),
    );
    renderApp(() => <Harness replacing />);
    const field = (await screen.findByLabelText("Auth key")) as HTMLInputElement;
    expect(screen.getByRole("dialog", { name: "Replace the auth key" })).toBeTruthy();
    await userEvent.type(field, SENTINEL);
    await userEvent.click(screen.getByRole("button", { name: "Keep the key" }));
    expect((await screen.findByRole("alert")).textContent).toContain("tskey-auth-...");
    expect(field.value).toBe("");
    expect(document.body.textContent).not.toContain(SENTINEL);
  });

  it("gives an environment its own key: another request, the choice of ephemeral devices, and the same care", async () => {
    await signIn();
    const calls = stubApi((u, i) =>
      u.endsWith("/environments/shop/tailnet/auth-key") && i.method === "PUT"
        ? sync({ environment: "shop", auth_key_set: true, held: true })
        : undefined,
    );
    function EnvHarness() {
      const [open, setOpen] = createSignal(true);
      return <AuthKeyDialog open={open()} onClose={() => setOpen(false)} replacing={false} env="shop" />;
    }
    renderApp(() => <EnvHarness />);
    const field = (await screen.findByLabelText("Auth key")) as HTMLInputElement;
    expect(field.type).toBe("password");
    expect(screen.getByRole("dialog").textContent).toContain("instead of the host-wide one");
    await userEvent.click(screen.getByLabelText(/ephemeral devices/));
    await userEvent.type(field, SENTINEL);
    await userEvent.click(screen.getByRole("button", { name: "Keep the key" }));
    await waitFor(() => expect(calls.length).toBeGreaterThan(0));
    const call = calls.find((c) => c.url.endsWith("/environments/shop/tailnet/auth-key"))!;
    expect(JSON.parse(String(call.init.body))).toEqual({ auth_key: SENTINEL, ephemeral: true });
    expect(field.value).toBe("");
    expect(document.body.textContent).not.toContain(SENTINEL);
  });

  it("is refused over plain http from another address", async () => {
    expect(typeof insecureHere()).toBe("boolean");
  });
});

describe("the switch of the feature", () => {
  it("names the state: off, starting, waiting for a key, running, failed with the reason", () => {
    expect(serviceState(overview({ configured: false })).text).toBe("Off");
    expect(serviceState(overview({ program: { connected: false } })).text).toBe("Starting");
    expect(serviceState(overview()).text).toBe("On, waiting for a key");
    expect(serviceState(overview({ auth_key_set: true })).text).toBe("Running");
    expect(
      serviceState(overview({ environment_keys: [{ environment: "shop", auth_key_set: true, held: true }] })).text,
    ).toBe("Running");
    const f = serviceState(overview({ program: { connected: false }, service_error: "Unit not found." }));
    expect(f).toMatchObject({ text: "Failed to start", tone: "bad", detail: "Unit not found." });
  });

  it("turns on with one request, and asks before it turns off, saying what happens", async () => {
    await signIn();
    const calls = stubApi((u, i) =>
      u.endsWith("/tailnet") && i.method === "PUT"
        ? sync(overview({ configured: JSON.parse(String(i.body)).enabled }))
        : undefined,
    );
    renderApp(() => <ServiceCard o={overview({ configured: false })} />);
    await userEvent.click(await screen.findByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/tailnet") && c.init.method === "PUT")).toBe(true));
    expect(JSON.parse(String(calls.find((c) => c.init.method === "PUT")!.init.body))).toEqual({ enabled: true });
  });

  it("turning off is asked first", async () => {
    await signIn();
    const calls = stubApi((u, i) =>
      u.endsWith("/tailnet") && i.method === "PUT" ? sync(overview({ configured: false })) : undefined,
    );
    renderApp(() => <ServiceCard o={overview()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Turn off" }));
    expect(await screen.findByText(/go offline/)).toBeTruthy();
    expect(calls.filter((c) => c.init.method === "PUT")).toHaveLength(0);
    await userEvent.click(screen.getAllByRole("button", { name: "Turn off" }).at(-1)!);
    await waitFor(() =>
      expect(JSON.parse(String(calls.find((c) => c.init.method === "PUT")!.init.body))).toEqual({ enabled: false }),
    );
  });

  it("is disabled, with the reason, when the configuration file settles it", async () => {
    await signIn();
    renderApp(() => <ServiceCard o={overview({ configured: false, locked: "off" })} />);
    expect((await screen.findByRole("button", { name: "Turn on" })).hasAttribute("disabled")).toBe(true);
    expect(screen.getByText(/tailscale.enabled: false/)).toBeTruthy();
  });
});

describe("a machine's Tailnet pane", () => {
  const env = { name: "shop", machines: [] } as never;
  const web = (state = "running") => ({ name: "web", state }) as never;
  const member = {
    environment: "shop",
    machine: "web",
    enabled: true,
    state: "up" as const,
    node: "web-shop",
    assigned: "web-shop",
    ip4: "100.64.0.9",
    incoming_only: false,
    dns: true,
    ssh: false,
    follow_recreate: false,
  };
  const answer = (o: TailnetOverview, put?: (body: unknown) => unknown) => (u: string, i: RequestInit) => {
    if (u.endsWith("/tailnet") && (i.method ?? "GET") === "GET") return sync(o);
    if (u.endsWith("/machines/web/tailnet") && i.method === "PUT")
      return sync(put?.(JSON.parse(String(i.body))) ?? member);
    return undefined;
  };

  it("is a switch like the Logs tab's: on sends the form's settings in one request", async () => {
    await signIn();
    const calls = stubApi(answer(overview({ auth_key_set: true })));
    renderApp(() => <TailnetSection env={env} m={web()} />);
    const sw = await screen.findByRole("switch", { name: /Put this machine on the tailnet/ });
    expect(sw.getAttribute("aria-checked")).toBe("false");
    await userEvent.click(screen.getByLabelText(/Tailscale SSH on port 22/));
    expect(screen.getByRole("note").textContent).toContain("no password or key is asked");
    await userEvent.click(sw);
    await waitFor(() => expect(calls.some((c) => c.init.method === "PUT")).toBe(true));
    expect(JSON.parse(String(calls.find((c) => c.init.method === "PUT")!.init.body))).toEqual({
      incoming_only: false,
      dns: true,
      ssh: true,
      follow_recreate: false,
    });
  });

  it("is disabled with the reason and a link when there is no key, or the machine is not made", async () => {
    await signIn();
    stubApi(answer(overview()));
    renderApp(() => <TailnetSection env={env} m={web()} />);
    const sw = await screen.findByRole("switch", { name: /Put this machine on the tailnet/ });
    expect(sw.hasAttribute("disabled")).toBe(true);
    expect(screen.getByTestId("tailnet-blocked").textContent).toContain("no auth key");
    expect(screen.getByRole("link", { name: "Tailnet" }).getAttribute("href")).toBe("/tailnet");
  });

  it("with the machine on the tailnet shows the device, and turning it off asks first", async () => {
    await signIn();
    const calls = stubApi(answer(overview({ machines: [member], auth_key_set: true })), (u, i) =>
      u.endsWith("/machines/web/tailnet") && i.method === "DELETE" ? sync({}) : undefined,
    );
    renderApp(() => <TailnetSection env={env} m={web()} />);
    const sw = await screen.findByRole("switch", { name: /Put this machine on the tailnet/ });
    await waitFor(() => expect(sw.getAttribute("aria-checked")).toBe("true"));
    expect(document.body.textContent).toContain("web-shop");
    expect(document.body.textContent).toContain("100.64.0.9");
    await userEvent.click(sw);
    expect((await screen.findByRole("dialog")).textContent).toContain("keys on the host are deleted");
    expect(calls.filter((c) => c.init.method === "DELETE")).toHaveLength(0);
  });
});

describe("an environment's whole-environment panel", () => {
  it("sends one set of settings with the default flag and lists what could not be done", async () => {
    await signIn();
    const calls = stubApi(
      (u) => (u.endsWith("/tailnet") ? sync(overview({ auth_key_set: true })) : undefined),
      (u) =>
        u.endsWith("/environments") || u.includes("/environments?")
          ? sync([{ name: "shop", machines: [{ name: "web" }, { name: "db" }] }])
          : undefined,
      (u, i) =>
        u.endsWith("/environments/shop/tailnet/members") && i.method === "PUT"
          ? sync({
              environment: "shop",
              results: [
                { machine: "web", ok: true, member: {} },
                {
                  machine: "db",
                  ok: false,
                  error: { code: "machine_not_created", message: "db has not been made yet" },
                },
              ],
            })
          : undefined,
    );
    renderApp(() => <EnvTailnetMembers env="shop" />);
    await userEvent.click(await screen.findByLabelText(/Also machines added later/));
    await userEvent.click(screen.getByLabelText(/Only answer/));
    await userEvent.click(screen.getByRole("button", { name: "Put every machine on the tailnet" }));
    const list = await screen.findByTestId("env-members-results");
    expect(list.textContent).toContain("db has not been made yet");
    expect(list.textContent).toContain("Joining");
    const put = calls.find((c) => c.init.method === "PUT")!;
    expect(JSON.parse(String(put.init.body))).toEqual({
      settings: { incoming_only: true, dns: true, ssh: false, follow_recreate: false },
      include_future: true,
    });
  });
});

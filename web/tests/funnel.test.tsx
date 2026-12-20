import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { TailnetFunnelAsk, TailnetMachine, TailnetOverview } from "../src/api/types";
import {
  FUNNEL_NOTICE,
  publicMachines,
  publicSummary,
  sameFunnelUrl,
  shownUrl,
  waitingFunnelAsks,
} from "../src/lib/funnel";
import { FunnelAskCard, FunnelOpenDialog, FunnelSection, PublicBadge, PublicBanner } from "../src/components/Funnel";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const URL443 = "https://web-shop.tail1234.ts.net/";
type Rule = NonNullable<TailnetMachine["funnel"]>[number];
const rule = (o: Partial<Rule> = {}): Rule => ({
  public_port: 443,
  machine_port: 8080,
  state: "up",
  source: "person",
  url: URL443,
  ...o,
});
const member = (o: Partial<TailnetMachine> = {}): TailnetMachine => ({
  environment: "shop",
  machine: "web",
  enabled: true,
  state: "up",
  incoming_only: false,
  dns: true,
  ssh: false,
  follow_recreate: false,
  ...o,
});
const overview = (o: Partial<TailnetOverview> = {}): TailnetOverview => ({
  configured: true,
  auth_key_set: true,
  program: { connected: true },
  problems: [],
  machines: [],
  environment_keys: [],
  environment_defaults: [],
  ...o,
});
const ask = (o: Partial<TailnetFunnelAsk> = {}): TailnetFunnelAsk => ({
  environment: "shop",
  machine: "web",
  public_port: 443,
  machine_port: 8080,
  state: "pending",
  ...o,
});

afterEach(() => vi.unstubAllGlobals());

describe("the typed address", () => {
  it("is the address, with case and one trailing slash not mattering, and nothing else", () => {
    expect(sameFunnelUrl(URL443, URL443)).toBe(true);
    expect(sameFunnelUrl("  HTTPS://web-shop.tail1234.ts.net  ", URL443)).toBe(true);
    for (const t of ["", "yes", "web-shop.tail1234.ts.net", "https://web-shop.tail1234.ts.net:8443/", `${URL443}x`]) {
      expect(sameFunnelUrl(t, URL443), t).toBe(false);
    }
    expect(sameFunnelUrl(URL443, undefined)).toBe(false);
    expect(sameFunnelUrl("", "")).toBe(false);
  });
});

describe("what is public", () => {
  it("lists the machines with a rule, and the asks that wait", () => {
    const o = overview({
      machines: [member({ funnel: [rule()] }), member({ machine: "db" })],
      funnel_requests: [ask(), ask({ state: "declined", public_port: 8443 })],
    });
    expect(publicMachines(o)).toEqual([{ env: "shop", machine: "web", rules: [rule()] }]);
    expect(waitingFunnelAsks(o)).toHaveLength(1);
    expect(publicSummary(publicMachines(o))).toBe("1 service on 1 machine is public on the internet");
    expect(shownUrl(URL443)).toBe("https://web-shop.tail1234.ts.net");
    expect(publicMachines(undefined)).toEqual([]);
  });
});

describe("the badge and the banner", () => {
  it("say Public wherever the overview says a rule is open, and nothing otherwise", async () => {
    await signIn();
    stubApi((u) => (u.endsWith("/tailnet") ? sync(overview({ machines: [member({ funnel: [rule()] })] })) : undefined));
    renderApp(() => (
      <>
        <PublicBadge env="shop" machine="web" />
        <PublicBadge env="shop" machine="db" />
        <PublicBanner />
      </>
    ));
    const badge = await screen.findByTestId("public-badge");
    expect(badge.textContent).toContain("Public");
    expect(badge.getAttribute("title")).toContain(FUNNEL_NOTICE);
    expect(screen.getAllByTestId("public-badge")).toHaveLength(1);
    const banner = await screen.findByTestId("public-banner");
    expect(banner.textContent).toContain("1 service on 1 machine is public on the internet");
    expect(banner.textContent).toContain(FUNNEL_NOTICE);
    expect(banner.querySelector("a")?.getAttribute("href")).toBe("/environments/shop/machines/web#tailnet");
  });

  it("are not there while nothing is public", async () => {
    await signIn();
    const calls = stubApi((u) => (u.endsWith("/tailnet") ? sync(overview({ machines: [member()] })) : undefined));
    renderApp(() => (
      <>
        <PublicBadge env="shop" machine="web" />
        <PublicBanner />
      </>
    ));
    await waitFor(() => expect(calls.length).toBeGreaterThan(0));
    await new Promise((r) => setTimeout(r, 30));
    expect(screen.queryByTestId("public-badge")).toBeNull();
    expect(screen.queryByTestId("public-banner")).toBeNull();
  });
});

describe("the dialog that makes a port public", () => {
  const info = { environment: "shop", machine: "web", public_port: 443, url: URL443, notice: FUNNEL_NOTICE };
  const handlers = (put?: (body: unknown) => { status?: number; body: unknown }) => (u: string, i: RequestInit) => {
    if (u.endsWith("/tailnet/funnel/443") && (i.method ?? "GET") === "GET") return sync(info);
    if (u.endsWith("/tailnet/funnel/443") && i.method === "PUT")
      return put ? put(JSON.parse(String(i.body))) : sync(rule());
    return undefined;
  };

  it("says the sentence and the address, and the button stays off until the address is typed", async () => {
    await signIn();
    const calls = stubApi(handlers());
    renderApp(() => <FunnelOpenDialog env="shop" machine="web" port={443} machinePort={8080} onClose={() => {}} />);
    expect((await screen.findByTestId("funnel-notice")).textContent).toBe(FUNNEL_NOTICE);
    expect((await screen.findByTestId("funnel-url")).textContent).toBe(URL443);
    const go = screen.getByRole("button", { name: "Make it public" }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    const field = screen.getByLabelText(/Type the address above/);
    await userEvent.type(field, "https://web-shop.tail1234.ts.net");
    expect(go.disabled).toBe(false); // a trailing slash does not matter
    await userEvent.type(field, "x");
    expect(go.disabled).toBe(true);
    expect(calls.some((c) => c.init.method === "PUT")).toBe(false);
  });

  it("sends the machine's port and the address as typed, in one request", async () => {
    await signIn();
    const calls = stubApi(handlers());
    renderApp(() => <FunnelOpenDialog env="shop" machine="web" port={443} machinePort={8080} onClose={() => {}} />);
    await screen.findByTestId("funnel-url");
    await userEvent.type(screen.getByLabelText(/Type the address above/), URL443.toUpperCase());
    await userEvent.click(screen.getByRole("button", { name: "Make it public" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "PUT")).toBe(true));
    expect(JSON.parse(String(calls.find((c) => c.init.method === "PUT")!.init.body))).toEqual({
      machine_port: 8080,
      confirm_url: URL443.toUpperCase(),
    });
  });

  it("says what the daemon refuses next to the field", async () => {
    await signIn();
    stubApi(
      handlers(() =>
        fail(400, "confirm_url is not the public address", {
          fields: [{ pointer: "/confirm_url", reason: `must be the public address, ${URL443}` }],
        }),
      ),
    );
    renderApp(() => <FunnelOpenDialog env="shop" machine="web" port={443} machinePort={8080} onClose={() => {}} />);
    await screen.findByTestId("funnel-url");
    await userEvent.type(screen.getByLabelText(/Type the address above/), URL443);
    await userEvent.click(screen.getByRole("button", { name: "Make it public" }));
    expect((await screen.findAllByRole("alert")).map((a) => a.textContent).join(" ")).toContain(
      "must be the public address",
    );
  });

  it("says so when the address is not known yet, and cannot be confirmed", async () => {
    await signIn();
    stubApi((u) => (u.includes("/funnel/") ? sync({ ...info, url: undefined }) : undefined));
    renderApp(() => <FunnelOpenDialog env="shop" machine="web" port={443} machinePort={8080} onClose={() => {}} />);
    expect((await screen.findByRole("status")).textContent).toContain("not known yet");
    await userEvent.type(screen.getByLabelText(/Type the address above/), "x");
    expect((screen.getByRole("button", { name: "Make it public" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("a machine's Funnel section", () => {
  it("lists what is open with Close, and offers the free ports, each through the dialog", async () => {
    await signIn();
    const calls = stubApi((u, i) => {
      if (u.endsWith("/funnel/443") && i.method === "DELETE") return sync({});
      if (u.endsWith("/funnel/8443"))
        return sync({ environment: "shop", machine: "web", public_port: 8443, notice: FUNNEL_NOTICE });
      return undefined;
    });
    renderApp(() => (
      <FunnelSection
        env="shop"
        machine="web"
        enabled
        rules={[rule()]}
        forbidden={false}
        asks={[ask({ public_port: 10000, machine_port: 22 })]}
      />
    ));
    expect(screen.getByTestId("funnel-rule").textContent).toContain("https://web-shop.tail1234.ts.net");
    expect(screen.getByTestId("funnel-ask").textContent).toContain("public port 10000 to reach port 22");
    expect(screen.queryByTestId("funnel-open-443")).toBeNull();
    await userEvent.click(screen.getByTestId("funnel-open-8443"));
    expect(await screen.findByRole("dialog")).toBeTruthy();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await userEvent.click(await screen.findByRole("button", { name: /Close/ }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
  });

  it("offers nothing when the daemon forbids Funnel, and says so", () => {
    renderApp(() => <FunnelSection env="shop" machine="web" enabled rules={[]} forbidden asks={[]} />);
    expect(screen.getByTestId("funnel-forbidden").textContent).toContain("tailscale.funnel: forbid");
    expect(screen.queryByTestId("funnel-open-443")).toBeNull();
  });
});

describe("an ask in the tray", () => {
  it("is answered by Allow, which wants the address, or Decline", async () => {
    await signIn();
    const calls = stubApi((u, i) => {
      if (u.endsWith("/funnel/443/decline") && i.method === "POST") return sync({});
      if (u.endsWith("/funnel/443"))
        return sync({ environment: "shop", machine: "web", public_port: 443, url: URL443, notice: FUNNEL_NOTICE });
      return undefined;
    });
    renderApp(() => <FunnelAskCard ask={ask()} />);
    const card = screen.getByTestId("funnel-ask-card");
    expect(card.textContent).toContain(FUNNEL_NOTICE);
    expect(card.textContent).toContain("port 8080 public on the internet, at public port 443");
    await userEvent.click(screen.getByRole("button", { name: /Allow/ }));
    expect(await screen.findByLabelText(/Type the address above/)).toBeTruthy();
    expect(calls.some((c) => c.init.method === "PUT")).toBe(false);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await userEvent.click(await screen.findByRole("button", { name: /Decline/ }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/decline"))).toBe(true));
  });
});

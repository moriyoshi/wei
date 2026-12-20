import { describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { Plugin } from "../src/api/types";
import { EnableDialog } from "../src/components/EnvPlugins";
import { offRequirements, PLUGIN_REQUIRES } from "../src/lib/plugins";
import { renderApp, signIn, stubApi, sync } from "./helpers";

// Turning Gossip on while certs is off offers "Turn on certs too": certs' own dialog (its own manifest, accepted by its own hash). Nothing turns
// certs on by itself, and Gossip can be turned on without it.

const manifest = (hash: string) => ({
  hash,
  memory_mib: 64,
  cpus: 1,
  image: { kind: "embedded", needs_programs: [] },
  volumes: [],
  egress: [],
  callbacks: [],
  permissions: [{ id: "p", summary: `Permission of ${hash}.` }],
  endpoints: [],
});
const plugin = (name: string, title: string, hash: string, enabled = false) =>
  ({
    name,
    title,
    description: `${title}.`,
    enabled,
    state: enabled ? "running" : "off",
    manifest: manifest(hash),
  }) as unknown as Plugin;
const gossip = plugin("gossip", "Gossip", "hg");
const certs = plugin("certs", "Certificate manager", "hc");
const certsOn = plugin("certs", "Certificate manager", "hc", true);

const LIST = "/wei/1.0/environments/shop/plugins";
const puts = (calls: { url: string; init: RequestInit }[]) =>
  calls.filter((c) => c.init.method === "PUT").map((c) => ({ url: c.url, body: JSON.parse(String(c.init.body)) }));

describe("what a plugin needs another plugin for", () => {
  it("says gossip needs certs, and offers it only while certs is listed and off", () => {
    expect(PLUGIN_REQUIRES["gossip"]!.map((x) => x.plugin)).toEqual(["certs"]);
    expect(offRequirements("gossip", [gossip, certs]).map((x) => x.plugin.name)).toEqual(["certs"]);
    expect(offRequirements("gossip", [gossip, certsOn])).toEqual([]);
    expect(offRequirements("gossip", [gossip])).toEqual([]);
    expect(offRequirements("gossip", undefined)).toEqual([]);
    expect(offRequirements("certs", [gossip, certs])).toEqual([]);
  });
});

describe("the offer to turn certs on too", () => {
  it("shows the notice, opens certs' own dialog, accepts its hash apart, and the notice goes away", async () => {
    await signIn();
    let list = [gossip, certs];
    const calls = stubApi((url, init) => {
      if (url === LIST && init.method !== "PUT") return sync(list);
      if (url === `${LIST}/certs` && init.method === "PUT") {
        list = [gossip, certsOn];
        return sync(certsOn);
      }
      return undefined;
    });
    renderApp(() => <EnableDialog env="shop" plugin={gossip} open={true} onClose={() => {}} />);
    const notice = await screen.findByTestId("plugin-requires-certs");
    expect(notice.textContent).toContain("HTTPS certificate");
    expect(notice.textContent).toContain("certificate pending");
    // Nothing was sent: the notice turns nothing on.
    expect(puts(calls)).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Turn on certs too" }));
    const second = await screen.findByRole("dialog", {
      name: "Turn on Certificate manager?",
    });
    expect(within(second).getByTestId("plugin-permissions").textContent).toContain("Permission of hc.");
    await userEvent.click(within(second).getByRole("button", { name: "Accept and turn on" }));
    await waitFor(() => expect(screen.queryByTestId("plugin-requires-certs")).toBeNull());
    // certs' own hash, and gossip was not turned on by it
    expect(puts(calls)).toEqual([{ url: `${LIST}/certs`, body: { enabled: true, accept: "hc" } }]);
  });

  it("lets the person turn Gossip on without certs, with Gossip's own hash", async () => {
    await signIn();
    const calls = stubApi((url, init) => {
      if (url === LIST && init.method !== "PUT") return sync([gossip, certs]);
      if (url === `${LIST}/gossip` && init.method === "PUT")
        return sync({ ...gossip, enabled: true, state: "starting" });
      return undefined;
    });
    const onEnabled = vi.fn();
    renderApp(() => <EnableDialog env="shop" plugin={gossip} open={true} onClose={() => {}} onEnabled={onEnabled} />);
    await screen.findByTestId("plugin-requires-certs");
    await userEvent.click(screen.getByRole("button", { name: "Accept and turn on" }));
    await waitFor(() => expect(onEnabled).toHaveBeenCalledTimes(1));
    expect(puts(calls)).toEqual([{ url: `${LIST}/gossip`, body: { enabled: true, accept: "hg" } }]);
  });

  it("has no notice when certs is already on, and none in the dialog of a plugin that needs nothing", async () => {
    await signIn();
    const calls = stubApi((url, init) => (url === LIST && init.method !== "PUT" ? sync([gossip, certsOn]) : undefined));
    const r = renderApp(() => <EnableDialog env="shop" plugin={gossip} open={true} onClose={() => {}} />);
    await screen.findByText("Turn on Gossip?");
    await waitFor(() => expect(calls.some((c) => c.url === LIST)).toBe(true));
    await new Promise((res) => setTimeout(res, 20));
    expect(screen.queryByTestId("plugin-requires-certs")).toBeNull();
    r.unmount();
    renderApp(() => <EnableDialog env="shop" plugin={certs} open={true} onClose={() => {}} />);
    await screen.findByText("Turn on Certificate manager?");
    expect(screen.queryByTestId("plugin-requires-certs")).toBeNull();
  });
});

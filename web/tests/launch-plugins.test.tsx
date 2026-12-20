import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { LaunchDialog } from "../src/components/LaunchDialog";
import { pluginProblems } from "../src/lib/launch";
import type { Box, Environment, ShippedPlugin } from "../src/api/types";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

// The launch dialog turns plugins on in the environment it makes: a collapsed section lists the plugins that ship with the daemon, ticking one
// shows what it may do, and launching then accepts exactly the manifests that were shown.

const T = "2026-01-01T00:00:00Z";
const box: Box = {
  id: "a".repeat(64),
  name: "images:debian/13/cloud",
  type: "container",
  size_bytes: 1048576,
  added_at: T,
};
const opReply = sync({ id: "op1", action: "up", status: "running", created_at: T }, 202);

const shipped = (name: string, title: string, hash: string, permission: string): ShippedPlugin =>
  ({
    name,
    title,
    description: `${title} keeps something for the environment.`,
    source: { kind: "builtin" },
    manifest: {
      hash,
      memory_mib: 64,
      cpus: 1,
      image: { kind: "embedded", needs_programs: [] },
      volumes: [],
      egress: [],
      callbacks: [],
      permissions: [{ id: `p-${name}`, kind: "volume", summary: permission, class: "standard" }],
      endpoints: [],
    },
  }) as unknown as ShippedPlugin;
const certs = shipped("certs", "Certificate manager", "hash-certs", "Keeps its data in wei-plugin-certs.");
const gossip = shipped("gossip", "Gossip", "hash-gossip", "Serves a Git repository to the machines.");

const SHIPPED = "/wei/1.0/plugins/shipped";
const listing = (list: ShippedPlugin[] | "off" = [certs, gossip]) => [
  (u: string) => (u === "/wei/1.0/environments" ? sync([] as Environment[]) : undefined),
  (u: string) => (u === "/wei/1.0/boxes" ? sync([box]) : undefined),
  (u: string) =>
    u === SHIPPED
      ? list === "off"
        ? fail(409, "this daemon has no plugin service", { code: "plugins_unavailable" })
        : sync(list)
      : undefined,
];
const launchCall = (calls: { url: string; init: RequestInit }[]) => calls.find((c) => c.url.endsWith("/:launch"));
const launched = (calls: { url: string; init: RequestInit }[]) => JSON.parse(launchCall(calls)!.init.body as string);

beforeEach(async () => {
  await signIn();
});

describe("the plugins of a launch", () => {
  it("is a collapsed section; nothing is ticked, and a launch that ticks none says Launch and sends no plugins", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    const section = (await screen.findByTestId("launch-plugins")) as HTMLDetailsElement;
    expect(section.open).toBe(false);
    await userEvent.click(within(section).getByText("Plugins"));
    for (const b of within(section).getAllByRole("checkbox")) expect((b as HTMLInputElement).checked).toBe(false);
    expect(screen.queryByTestId("launch-plugin-certs-manifest")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(launched(calls)).toEqual({ name: "debian-13-cloud" });
  });

  it("shows the permissions of a plugin when it is ticked, says Accept and launch, and sends the hash that was shown", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await userEvent.click(within(await screen.findByTestId("launch-plugins")).getByText("Plugins"));
    expect(screen.queryByRole("button", { name: "Accept and launch" })).toBeNull();
    await userEvent.click(screen.getByRole("checkbox", { name: /Certificate manager/ }));
    // What it may do, in the daemon's words, and what launching means.
    const manifest = screen.getByTestId("launch-plugin-certs-manifest");
    expect(within(manifest).getByTestId("plugin-permission").textContent).toBe("Keeps its data in wei-plugin-certs.");
    expect(screen.getByTestId("launch-plugins-accept-note").textContent).toContain("accepts the permissions");
    expect(screen.queryByRole("button", { name: "Launch" })).toBeNull();
    // The scope of a built-in plugin is every machine of the environment, which has one: there is nothing to choose, and nothing is sent.
    expect(within(manifest).queryByText(/machines/i, { selector: "label" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Accept and launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(launched(calls)).toEqual({ name: "debian-13-cloud", plugins: [{ name: "certs", accept: "hash-certs" }] });
  });

  it("offers certs for gossip and never turns it on by itself; ticking it shows its own manifest apart", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await userEvent.click(within(await screen.findByTestId("launch-plugins")).getByText("Plugins"));
    await userEvent.click(screen.getByRole("checkbox", { name: /Gossip/ }));
    const offer = screen.getByTestId("launch-plugin-requires-certs");
    expect(offer.textContent).toContain("Gossip gets its HTTPS certificate from Certificate manager");
    expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(false);
    expect(screen.queryByTestId("launch-plugin-certs-manifest")).toBeNull();
    // Gossip alone is a launch of its own: certs is the person's to turn on.
    await userEvent.click(screen.getByTestId("launch-plugin-requires-certs-tick"));
    expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(true);
    expect(screen.getByTestId("launch-plugin-certs-manifest").textContent).toContain(
      "Keeps its data in wei-plugin-certs.",
    );
    expect(screen.queryByTestId("launch-plugin-requires-certs")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Accept and launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    // In the order the daemon lists them, each with its own hash.
    expect(launched(calls).plugins).toEqual([
      { name: "certs", accept: "hash-certs" },
      { name: "gossip", accept: "hash-gossip" },
    ]);
  });

  it("launches with gossip and without certs when the person leaves certs off", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await userEvent.click(within(await screen.findByTestId("launch-plugins")).getByText("Plugins"));
    await userEvent.click(screen.getByRole("checkbox", { name: /Gossip/ }));
    await userEvent.click(screen.getByRole("button", { name: "Accept and launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(launched(calls).plugins).toEqual([{ name: "gossip", accept: "hash-gossip" }]);
  });

  it("forgets a plugin that is unticked, and starts clean for another box", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await userEvent.click(within(await screen.findByTestId("launch-plugins")).getByText("Plugins"));
    const tick = screen.getByRole("checkbox", { name: /Certificate manager/ });
    await userEvent.click(tick);
    await userEvent.click(tick);
    expect(screen.queryByTestId("launch-plugin-certs-manifest")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(launched(calls).plugins).toBeUndefined();
  });

  it("has no section where the daemon has no plugin service", async () => {
    stubApi(serverReady, runningOps(), ...listing("off"));
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await waitFor(() => expect(screen.getByRole("button", { name: "Launch" })).toBeTruthy());
    expect(screen.queryByTestId("launch-plugins")).toBeNull();
  });

  it("shows the daemon's refusal at the plugin it names, opens the section, and launches nothing", async () => {
    stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST"
        ? fail(400, "invalid request: /plugins/1/accept: is not the hash of this plugin's manifest", {
            fields: [
              {
                pointer: "/plugins/1/accept",
                reason: "is not the hash of this plugin's manifest (it changed since it was shown)",
              },
            ],
          })
        : undefined,
    );
    renderApp(() => <LaunchDialog box={box} onClose={() => {}} />);
    await userEvent.click(within(await screen.findByTestId("launch-plugins")).getByText("Plugins"));
    await userEvent.click(screen.getByRole("checkbox", { name: /Certificate manager/ }));
    await userEvent.click(screen.getByRole("checkbox", { name: /Gossip/ }));
    await userEvent.click(screen.getByRole("button", { name: "Accept and launch" }));
    // Entry 1 of what was sent is gossip (certs came first).
    const gossipBox = await screen.findByRole("checkbox", { name: /Gossip/ });
    await waitFor(() => expect(gossipBox.getAttribute("aria-invalid")).toBe("true"));
    expect(document.getElementById(gossipBox.getAttribute("aria-describedby")!)?.textContent).toContain(
      "changed since it was shown",
    );
    expect(screen.getByRole("checkbox", { name: /Certificate manager/ }).getAttribute("aria-invalid")).toBeNull();
    // The message is not repeated above the buttons when every problem is shown where it belongs.
    expect(screen.getAllByRole("alert").some((a) => a.textContent?.includes("Some fields need another value"))).toBe(
      true,
    );
  });
});

describe("what the daemon says about the plugins of a launch", () => {
  const sent = ["certs", "gossip"];
  it("names the plugin by its place in what was sent", () => {
    expect(
      pluginProblems(
        [
          { pointer: "/plugins/1/accept", reason: "stale." },
          { pointer: "/plugins/1/machines", reason: "no." },
          { pointer: "/plugins/0/name", reason: "twice." },
          { pointer: "/forwarded_ports/0/host", reason: "not mine." },
        ],
        sent,
      ),
    ).toEqual({ gossip: "stale. no.", certs: "twice." });
  });
  it("puts an entry that names no plugin under the empty name", () => {
    expect(pluginProblems([{ pointer: "/plugins", reason: "too many." }], sent)).toEqual({ "": "too many." });
    expect(pluginProblems([{ pointer: "/plugins/7/name", reason: "?" }], sent)).toEqual({ "": "?" });
  });
});

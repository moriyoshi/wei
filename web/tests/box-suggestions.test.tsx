import { beforeEach, describe, expect, it } from "vitest";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { Route, Router } from "@solidjs/router";
import { LaunchDialog } from "../src/components/LaunchDialog";
import { BoxesPage } from "../src/pages/Boxes";
import { BoxPage } from "../src/pages/Box";
import { keys } from "../src/api/keys";
import { suggestedLine } from "../src/components/SuggestedPlugins";
import type { Box, Environment, ShippedPlugin } from "../src/api/types";
import { fail, renderApp, runningOps, serverInfo, serverReady, signIn, stubApi, sync } from "./helpers";

// A box suggests plugins; nothing is turned on by it. Add a box chooses them, the card and the box's page show them (and the page changes them),
// and the launch dialog opens with them ticked, each still with its permissions and the person's word: only what is ticked is sent.

const T = "2026-01-01T00:00:00Z";
const box = (o: Partial<Box> = {}): Box => ({
  id: "a".repeat(64),
  name: "images:debian/13/cloud",
  type: "container",
  size_bytes: 1048576,
  added_at: T,
  ...o,
});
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

const listing = (boxes: Box[], list: ShippedPlugin[] | "off" = [certs, gossip]) => [
  (u: string) => (u === "/wei/1.0/environments" ? sync([] as Environment[]) : undefined),
  (u: string) => (u === "/wei/1.0/boxes" ? sync(boxes) : undefined),
  (u: string) =>
    u === "/wei/1.0/plugins/shipped"
      ? list === "off"
        ? fail(409, "this daemon has no plugin service", { code: "plugins_unavailable" })
        : sync(list)
      : undefined,
  (u: string) =>
    u === "/wei/1.0/box-catalog" ? sync([]) : u === "/wei/1.0/box-catalog/problems" ? sync([]) : undefined,
];
type Calls = { url: string; init: RequestInit }[];
const launched = (calls: Calls) => JSON.parse(calls.find((c) => c.url.endsWith("/:launch"))!.init.body as string);

beforeEach(async () => {
  await signIn();
});

describe("a launch from a box that suggests plugins", () => {
  it("opens the Plugins section with the suggestions ticked, each with its permissions, and sends only what is ticked", async () => {
    const b = box({ suggested_plugins: ["certs"] });
    const calls = stubApi(serverReady, runningOps(), ...listing([b]), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    const section = (await screen.findByTestId("launch-plugins")) as HTMLDetailsElement;
    expect(section.open).toBe(true);
    await waitFor(() =>
      expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(true),
    );
    expect((screen.getByRole("checkbox", { name: /Gossip/ }) as HTMLInputElement).checked).toBe(false);
    // The permissions are in front of the person, and the button asks for their word.
    expect(
      within(screen.getByTestId("launch-plugin-certs-manifest")).getByTestId("plugin-permission").textContent,
    ).toBe("Keeps its data in wei-plugin-certs.");
    expect(screen.getByTestId("launch-plugin-certs-suggested").textContent).toContain("suggested by this box");
    expect(screen.queryByTestId("launch-plugin-gossip-suggested")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Accept and launch" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:launch"))).toBe(true));
    expect(launched(calls)).toEqual({ name: "debian-13-cloud", plugins: [{ name: "certs", accept: "hash-certs" }] });
  });

  it("lets the person untick a suggestion: the launch then carries no plugin and the button says Launch", async () => {
    const b = box({ suggested_plugins: ["certs", "gossip"] });
    const calls = stubApi(serverReady, runningOps(), ...listing([b]), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    const tick = await screen.findByRole("checkbox", { name: /Certificate manager/ });
    await waitFor(() => expect((tick as HTMLInputElement).checked).toBe(true));
    await userEvent.click(tick);
    await userEvent.click(screen.getByRole("checkbox", { name: /Gossip/ }));
    expect(screen.queryByRole("button", { name: "Accept and launch" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:launch"))).toBe(true));
    expect(launched(calls).plugins).toBeUndefined();
  });

  it("shows a suggestion of a plugin the daemon doesn't have as unavailable, not as an error, and doesn't send it", async () => {
    const b = box({ suggested_plugins: ["nosuch", "certs"] });
    const calls = stubApi(serverReady, runningOps(), ...listing([b]), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    const note = await screen.findByTestId("launch-plugins-unavailable");
    expect(note.textContent).toContain("nosuch");
    expect(note.textContent).toContain("unavailable");
    expect(screen.queryAllByRole("alert").filter((a) => a.textContent?.includes("nosuch"))).toEqual([]);
    await userEvent.click(await screen.findByRole("button", { name: "Accept and launch" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:launch"))).toBe(true));
    expect(launched(calls).plugins).toEqual([{ name: "certs", accept: "hash-certs" }]);
  });

  it("offers certs for gossip as it does without suggestions: never ticked on its own", async () => {
    const b = box({ suggested_plugins: ["gossip"] });
    stubApi(serverReady, runningOps(), ...listing([b]));
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    expect(await screen.findByTestId("launch-plugin-requires-certs")).toBeTruthy();
    expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(false);
  });

  it("is closed, with nothing ticked, for a box that suggests nothing", async () => {
    const b = box();
    stubApi(serverReady, runningOps(), ...listing([b]));
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    const section = (await screen.findByTestId("launch-plugins")) as HTMLDetailsElement;
    expect(section.open).toBe(false);
    expect(screen.queryByTestId("launch-plugins-suggested")).toBeNull();
  });

  it("tells everything is unavailable where the daemon has no plugin service", async () => {
    const b = box({ suggested_plugins: ["certs"] });
    stubApi(serverReady, runningOps(), ...listing([b], "off"));
    renderApp(() => <LaunchDialog box={b} onClose={() => {}} />);
    expect((await screen.findByTestId("launch-plugins-unavailable")).textContent).toContain("certs");
    await waitFor(() => expect(screen.getByRole("button", { name: "Launch" })).toBeTruthy());
  });
});

describe("the Boxes page", () => {
  it("shows what a box suggests on its row, by title, and marks a name the daemon doesn't ship", async () => {
    stubApi(serverReady, runningOps(), ...listing([box({ suggested_plugins: ["certs", "nosuch"] })]));
    renderApp(() => <BoxesPage />);
    const line = await screen.findByTestId("box-suggests");
    await waitFor(() => expect(line.textContent).toContain("Certificate manager, nosuch (unavailable)"));
  });

  it("sends the plugins chosen in Add a box, and names the refused one", async () => {
    const calls = stubApi(
      serverReady,
      runningOps(),
      (u, i) =>
        u === "/wei/1.0/boxes" && i.method === "POST"
          ? fail(400, "invalid request", {
              fields: [
                { pointer: "/suggested_plugins/0", reason: "gossip is not a plugin that ships with this daemon" },
              ],
            })
          : undefined,
      ...listing([]),
    );
    renderApp(() => <BoxesPage />);
    await userEvent.click(await screen.findByRole("button", { name: /Add box/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Add an image or a box from a URL/ }));
    await userEvent.type(await screen.findByLabelText("Name"), "images:debian/13/cloud");
    const group = (await screen.findByTestId("box-suggest-plugins")) as HTMLDetailsElement;
    expect(group.open).toBe(false);
    await userEvent.click(within(group).getByText(/Suggested plugins/));
    await userEvent.click(within(group).getByRole("checkbox", { name: /Gossip/ }));
    await userEvent.click(screen.getByRole("button", { name: "Add box" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
    const sent = JSON.parse(calls.find((c) => c.init.method === "POST")!.init.body as string);
    expect(sent).toEqual({ name: "images:debian/13/cloud", type: "container", suggested_plugins: ["gossip"] });
    expect(await within(group).findByRole("alert")).toBeTruthy();
    expect(group.open).toBe(true);
  });
});

describe("the box's page", () => {
  function renderBoxRoute(b: Box) {
    history.replaceState(null, "", `/boxes/${b.id}`);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(keys.server, serverInfo());
    return render(() => (
      <QueryClientProvider client={qc}>
        <Router>
          <Route path="/boxes/:id" component={BoxPage} />
        </Router>
      </QueryClientProvider>
    ));
  }

  it("changes the suggestions: Save sends the whole list", async () => {
    const b = box({ suggested_plugins: ["certs"] });
    const calls = stubApi(serverReady, runningOps(), ...listing([b]), (u, i) =>
      u === `/wei/1.0/boxes/${b.id}/suggested-plugins` && i.method === "PUT"
        ? sync({ ...b, suggested_plugins: ["certs", "gossip"] })
        : undefined,
    );
    renderBoxRoute(b);
    const card = await screen.findByTestId("box-suggestions");
    const save = within(card).getByRole("button", { name: "Save suggestions" }) as HTMLButtonElement;
    await waitFor(() =>
      expect((within(card).getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(
        true,
      ),
    );
    expect(save.disabled).toBe(true);
    await userEvent.click(within(card).getByRole("checkbox", { name: /Gossip/ }));
    expect(save.disabled).toBe(false);
    await userEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.init.method === "PUT")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.init.method === "PUT")!.init.body as string)).toEqual({
      suggested_plugins: ["certs", "gossip"],
    });
    expect((await screen.findAllByText("Saved.")).length).toBeGreaterThan(0);
  });

  it("shows an unavailable suggestion, ticked, so that it can be dropped", async () => {
    const b = box({ suggested_plugins: ["nosuch"] });
    stubApi(serverReady, runningOps(), ...listing([b]));
    renderBoxRoute(b);
    const card = await screen.findByTestId("box-suggestions");
    expect(within(card).getByTestId("box-suggest-unavailable-nosuch").textContent).toContain("unavailable");
  });
});

describe("the words for what a box suggests", () => {
  it("is titles for what the daemon ships, and the name marked for the rest", () => {
    expect(suggestedLine([certs, gossip], ["gossip", "x"])).toBe("Gossip, x (unavailable)");
    expect(suggestedLine([certs], undefined)).toBe("");
  });
});

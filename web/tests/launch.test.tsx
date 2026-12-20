import { beforeEach, describe, expect, it } from "vitest";
import { Route, Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { LaunchDialog } from "../src/components/LaunchDialog";
import { BoxPage } from "../src/pages/Box";
import type { Box, Environment, Machine } from "../src/api/types";
import { keys } from "../src/api/keys";
import { fail, renderApp, runningOps, serverInfo, serverReady, signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
const box = (o: Partial<Box> = {}): Box => ({
  id: "a".repeat(64),
  name: "images:debian/13/cloud",
  type: "container",
  size_bytes: 1048576,
  added_at: T,
  ...o,
});
const machine = (name: string, o: Partial<Machine> = {}): Machine => ({
  name,
  state: "running",
  type: "container",
  box: "images:debian/13/cloud",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  ...o,
});
const env = (name: string, machines: Machine[], o: Partial<Environment> = {}): Environment => ({
  name,
  spec_updated_at: T,
  host_steps: false,
  machines,
  ...o,
});
const opReply = sync({ id: "op1", action: "up", status: "running", created_at: T }, 202);

const envs = [
  env("shop", [machine("web"), machine("vmbox", { type: "vm" }), machine("other", { box: "team/other" })], {
    project_path: "/home/dev/shop",
  }),
  env("scratch", [machine("scratch")], {
    launched_from: "images:debian/13/cloud",
  }),
];
const listing = (b: Box[] = [box()], e: Environment[] = envs) => [
  (u: string) => (u === "/wei/1.0/environments" ? sync(e) : undefined),
  (u: string) => (u === "/wei/1.0/boxes" ? sync(b) : undefined),
];
const launchCall = (calls: { url: string; init: RequestInit }[]) => calls.find((c) => c.url.endsWith("/:launch"));

beforeEach(async () => {
  await signIn();
});

describe("launch dialog", () => {
  it("is prefilled with a free, valid name and sends only the name by default", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const name = (await screen.findByLabelText("Name")) as HTMLInputElement;
    // "debian-13-cloud" is free; the existing environment is called "scratch".
    await waitFor(() => expect(name.value).toBe("debian-13-cloud"));
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(launchCall(calls)!.url).toContain(`/boxes/${"a".repeat(64)}/:launch`);
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "debian-13-cloud",
    });
  });

  it("refuses the image of a plugin when it is opened anyway, with the reason, and sends nothing", async () => {
    const entry = {
      name: "gossip-image",
      box: "wei/gossip-image",
      plugin_image: "gossip",
    };
    const calls = stubApi(
      serverReady,
      runningOps(),
      ...listing(),
      (u) => (u === "/wei/1.0/box-catalog" ? sync([entry]) : undefined),
      (u, i) => (i.method === "POST" ? opReply : undefined),
    );
    const plugin = box({
      name: "wei/gossip-image",
      catalog: { entry: "gossip-image", recipe_hash: "a".repeat(64) },
    });
    renderApp(() => <LaunchDialog box={plugin} onClose={() => {}} />);
    expect(
      await screen.findByText(/can't be launched from wei\/gossip-image: it is the image of the plugin gossip/),
    ).toBeTruthy();
    const go = screen.getByRole("button", {
      name: "Launch",
    }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    await userEvent.click(go);
    expect(launchCall(calls)).toBeUndefined();
  });

  it("skips a name that an environment already has", async () => {
    stubApi(serverReady, runningOps(), ...listing([box({ name: "scratch" })]));
    renderApp(() => <LaunchDialog box={box({ name: "scratch" })} onClose={() => {}} />);
    await waitFor(() => expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe("scratch-2"));
  });

  it("checks the fields before asking, and puts the messages at the fields", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing());
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const name = await screen.findByLabelText("Name");
    await userEvent.clear(name);
    await userEvent.type(name, "bad name");
    await userEvent.click(screen.getByText("More options"));
    await userEvent.type(screen.getByLabelText("CPUs"), "0");
    await userEvent.click(screen.getByRole("button", { name: "Add a port" }));
    await userEvent.type(screen.getByLabelText("Machine port"), "99999");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    expect(launchCall(calls)).toBeUndefined();
    expect(name.getAttribute("aria-invalid")).toBe("true");
    expect(document.getElementById(name.getAttribute("aria-describedby")!)?.textContent).toContain(
      "Use letters, digits",
    );
    expect(screen.getByLabelText("CPUs").getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByLabelText("Machine port").getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByLabelText("Host port").getAttribute("aria-invalid")).toBe("true");
  });

  it("sends the options and ports", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await userEvent.click(await screen.findByText("More options"));
    await userEvent.type(screen.getByLabelText("CPUs"), "2");
    await userEvent.type(screen.getByLabelText("Memory (MiB)"), "512");
    await userEvent.type(screen.getByLabelText("Disk (GiB)"), "10");
    await userEvent.click(screen.getByRole("button", { name: "Add a port" }));
    await userEvent.type(screen.getByLabelText("Machine port"), "80");
    await userEvent.type(screen.getByLabelText("Host port"), "8080");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "debian-13-cloud",
      cpus: 2,
      memory_mib: 512,
      disk_gib: 10,
      forwarded_ports: [{ type: "forwarded_port", guest: 80, host: 8080 }],
    });
  });

  it("shows the daemon's field errors at their fields", async () => {
    stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST"
        ? fail(400, "The request is invalid.", {
            fields: [
              {
                pointer: "/memory_mib",
                reason: "Memory must be a whole number of at least 64.",
              },
            ],
          })
        : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await userEvent.click(await screen.findByRole("button", { name: "Launch" }));
    const mem = await screen.findByLabelText("Memory (MiB)");
    await waitFor(() => expect(mem.getAttribute("aria-invalid")).toBe("true"));
    expect(document.getElementById(mem.getAttribute("aria-describedby")!)?.textContent).toContain("at least 64");
    // The message is not repeated above the buttons when every problem is shown at its field.
    expect(screen.getByRole("alert").textContent).toContain("Some fields need another value");
  });

  it("isolates the machine when asked, leaves the default way out to the daemon, and sends the destinations", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await userEvent.click(screen.getByText("Network"));
    // normal first: no way out to choose
    expect((screen.getByRole("radio", { name: /^Normal/ }) as HTMLInputElement).checked).toBe(true);
    expect(screen.queryByText("How it reaches the internet")).toBeNull();
    await userEvent.click(screen.getByRole("radio", { name: /^Isolated, alone/ }));
    expect((screen.getByRole("radio", { name: /^Proxy/ }) as HTMLInputElement).checked).toBe(true);
    expect((screen.getByRole("radio", { name: /^Transparent/ }) as HTMLInputElement).disabled).toBe(true);
    await userEvent.type(screen.getByLabelText("Allowed destinations"), "archive.ubuntu.com:80,443");
    await userEvent.click(screen.getByLabelText("Ask me when something else is needed"));
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "debian-13-cloud",
      egress: {
        isolation: "alone",
        ask: false,
        allow: [{ host: "archive.ubuntu.com", ports: [80, 443] }],
      },
    });
  });

  const egressOverview =
    (o: Record<string, unknown> = {}) =>
    (u: string) =>
      u === "/wei/1.0/egress"
        ? sync({
            enabled: true,
            helper: { state: "ok" },
            settings: {
              force_isolation: "none",
              allow_open_peers: true,
              allow_via: ["proxy", "transparent"],
              ask: true,
              hold_seconds: 120,
              once_seconds: 300,
              inspect_wait_seconds: 30,
              spec_rules: "honor",
              cap_set: false,
              ...o,
            },
            pending: [],
            authorities: [],
            upstream_requests: [],
            rules_revision: 0,
          })
        : undefined;

  it("offers the peers' network under peers only: filtered by default and not sent, open with its warning and sent", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), egressOverview(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await userEvent.click(screen.getByText("Network"));
    expect(screen.queryByRole("radiogroup", { name: "Peers' network" })).toBeNull();
    await userEvent.click(screen.getByRole("radio", { name: /^Isolated, alone/ }));
    expect(screen.queryByRole("radiogroup", { name: "Peers' network" })).toBeNull();
    await userEvent.click(
      screen.getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      }),
    );
    expect(
      (
        screen.getByRole("radio", {
          name: /^Filtered \(recommended\)/,
        }) as HTMLInputElement
      ).checked,
    ).toBe(true);
    expect(screen.queryByTestId("launch-peers-open-warning")).toBeNull();
    await userEvent.click(screen.getByRole("radio", { name: /^Open/ }));
    expect(screen.getByTestId("launch-peers-open-warning").textContent).toContain("not only their DNS");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "debian-13-cloud",
      egress: { isolation: "peers", peer_network: "open" },
    });
  });

  it("offers routed peers as an opt-in, with what they cost, and sends it", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(), egressOverview(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await userEvent.click(screen.getByText("Network"));
    await userEvent.click(
      screen.getByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      }),
    );
    // Not the default, and nothing said about it until it is chosen.
    expect((screen.getByRole("radio", { name: /^Routed/ }) as HTMLInputElement).checked).toBe(false);
    expect(screen.queryByTestId("launch-peers-routed-note")).toBeNull();
    await userEvent.click(screen.getByRole("radio", { name: /^Routed/ }));
    const note = screen.getByTestId("launch-peers-routed-note").textContent ?? "";
    expect(note).toContain("Broadcast and multicast discovery");
    expect(note).toContain("slower");
    expect(note).toContain("agent");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "debian-13-cloud",
      egress: { isolation: "peers", peer_network: "routed" },
    });
  });

  it("offers only filtered where the daemon forbids open peers, and shows the reason", async () => {
    stubApi(serverReady, runningOps(), ...listing(), egressOverview({ allow_open_peers: false }));
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await userEvent.click(screen.getByText("Network"));
    await userEvent.click(
      await screen.findByRole("radio", {
        name: /^Isolated, the machines of the environment/,
      }),
    );
    await waitFor(() =>
      expect(screen.getByTestId("launch-peers-open-off").textContent).toContain("egress.allow_open_peers"),
    );
    expect(screen.queryByRole("radio", { name: /^Open/ })).toBeNull();
    expect((screen.getByRole("radio", { name: /^Filtered/ }) as HTMLInputElement).checked).toBe(true);
  });

  it("points at the line of a destination that is wrong, before and after asking, and opens the part that holds it", async () => {
    const calls = stubApi(
      serverReady,
      runningOps(),
      ...listing(),
      (u, i) =>
        u.endsWith("/:launch") && i.method === "POST" && JSON.stringify(i.body).includes("10.0.0.5")
          ? fail(400, "invalid request: /egress/allow/1/host: private", {
              fields: [
                {
                  pointer: "/egress/allow/1/host",
                  reason: "10.0.0.5 can never be reached",
                },
              ],
            })
          : undefined,
      (u, i) => (i.method === "POST" ? opReply : undefined),
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    await userEvent.click(screen.getByText("Network"));
    await userEvent.click(screen.getByRole("radio", { name: /^Isolated, the machines/ }));
    const text = screen.getByLabelText("Allowed destinations");
    await userEvent.type(text, "ok.example.com{Enter}bad host");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    expect(await screen.findByText(/^Line 2:/)).toBeTruthy();
    expect(launchCall(calls)).toBeUndefined();
    await userEvent.clear(text);
    await userEvent.type(text, "# the registry{Enter}ok.example.com{Enter}10.0.0.5:22");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    expect(await screen.findByText("Line 3: 10.0.0.5 can never be reached")).toBeTruthy();
    expect(screen.getByText("Some fields need another value. They are marked above.")).toBeTruthy();
  });

  it("says that a VM's first start takes longer, and offers no UDP", async () => {
    stubApi(serverReady, runningOps(), ...listing());
    renderApp(() => <LaunchDialog box={box({ type: "vm" })} onClose={() => {}} />);
    expect(await screen.findByText(/first time: the image restarts itself once/)).toBeTruthy();
    await userEvent.click(screen.getByText("More options"));
    await userEvent.click(screen.getByRole("button", { name: "Add a port" }));
    expect(screen.queryByLabelText("Protocol")).toBeNull();
  });

  it("keeps a name that already exists from being sent, and shows a 409 from the daemon", async () => {
    stubApi(serverReady, runningOps(), ...listing(), (u, i) =>
      i.method === "POST" ? fail(409, "An environment called taken already exists.") : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const name = await screen.findByLabelText("Name");
    await userEvent.clear(name);
    await userEvent.type(name, "other-name");
    await userEvent.click(screen.getByRole("button", { name: "Launch" }));
    expect((await screen.findByRole("alert")).textContent).toContain("already exists");
  });
});

/** The page reads its id from the route, so it needs one. */
function renderBoxRoute(id: string, server = serverInfo()) {
  history.replaceState(null, "", `/boxes/${id}`);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(keys.server, server);
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router>
        <Route path="/boxes/:id" component={BoxPage} />
      </Router>
    </QueryClientProvider>
  ));
}

describe("box page", () => {
  const renderBox = (b: Box, e = envs, server = serverInfo()) => {
    stubApi(serverReady, runningOps(), ...listing([b], e), (u, i) => (i.method === "POST" ? opReply : undefined));
    return renderBoxRoute(b.id, server);
  };

  it("lists machines from every environment whose box name and type match", async () => {
    renderBox(box());
    const table = await screen.findByRole("table", {
      name: "Machines from this box",
    });
    const names = within(table)
      .getAllByRole("row")
      .slice(1)
      .map((r) => r.querySelector("a")?.textContent);
    expect(names).toEqual(["web", "scratch"]);
    expect(within(table).queryByText("vmbox")).toBeNull();
    expect(within(table).queryByText("other")).toBeNull();
  });

  it("explains what a box is and shows the details", async () => {
    renderBox(box({ description: "Debian 13" }));
    expect(await screen.findByText(/A box is an image that machines are created from/)).toBeTruthy();
    expect(screen.getByText("a".repeat(64))).toBeTruthy();
    expect(screen.getByText("Debian 13")).toBeTruthy();
  });

  it("tells a launched machine's environment goes away when it is terminated", async () => {
    renderBox(box());
    await userEvent.click(await screen.findByRole("button", { name: "Terminate scratch" }));
    const d = await screen.findByRole("dialog", { name: "Terminate scratch?" });
    expect(d.textContent).toContain("same as Destroy");
    expect(d.textContent).toContain("files and all its snapshots");
    expect(d.textContent).toContain("its environment scratch goes away with it");
  });

  it("names the project, and says up would create the machine again", async () => {
    renderBox(box());
    await userEvent.click(await screen.findByRole("button", { name: "Terminate web" }));
    const d = await screen.findByRole("dialog", { name: "Terminate web?" });
    expect(d.textContent).toContain("project shop at /home/dev/shop");
    expect(d.textContent).toContain("next up creates the machine again");
  });

  it("offers Start for a stopped machine and Stop for a running one", async () => {
    renderBox(box(), [
      env("a", [machine("m1", { state: "poweroff" }), machine("m2")], {
        project_path: "/p",
      }),
    ]);
    expect(await screen.findByRole("button", { name: "Start m1" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop m2" })).toBeTruthy();
  });

  it("turns launching off for a VM box on a host without VMs, with the reason", async () => {
    const s = serverInfo();
    s.features.vm = false;
    renderBox(box({ type: "vm" }), envs, s);
    expect(await screen.findByText(/Launching is unavailable: this host can't run virtual machines/)).toBeTruthy();
    expect(
      (
        screen.getAllByRole("button", {
          name: /Launch a machine/,
        })[0] as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });

  it("says so when the box is gone", async () => {
    stubApi(serverReady, runningOps(), ...listing([]));
    renderBoxRoute("b".repeat(64));
    expect(await screen.findByRole("heading", { name: "That box doesn't exist" })).toBeTruthy();
  });
});

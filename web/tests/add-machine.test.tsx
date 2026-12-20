import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { ActionBar } from "../src/components/ActionBar";
import { addMachineBlocker, addMachineBody, checkAddMachine, listedPlugins, servingAll } from "../src/lib/addmachine";
import type { Box, Environment, Machine, Plugin } from "../src/api/types";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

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
const launched = env("scratch", [machine("scratch")], { launched_from: "images:debian/13/cloud" });
const project = env("shop", [machine("web")], { project_path: "/home/dev/shop" });
const plugin = (name: string, o: Partial<Plugin> = {}) =>
  ({
    name,
    title: name,
    description: name,
    enabled: true,
    state: "running",
    ...o,
  }) as unknown as Plugin;

const opReply = sync({ id: "op1", action: "up", status: "running", created_at: T }, 202);
const listing = (e: Environment, boxes: Box[] = [box()], plugins: Plugin[] = []) => [
  (u: string) => (u === "/wei/1.0/environments" ? sync([e]) : undefined),
  (u: string) => (u === "/wei/1.0/boxes" ? sync(boxes) : undefined),
  (u: string) => (u === `/wei/1.0/environments/${e.name}/plugins` ? sync(plugins) : undefined),
];
const addCall = (calls: { url: string; init: RequestInit }[]) => calls.find((c) => c.url.endsWith("/:add-machine"));
const open = async () => {
  await userEvent.click(await screen.findByRole("button", { name: "Add a machine..." }));
  return screen.findByRole("dialog");
};

beforeEach(async () => {
  await signIn();
});

describe("the add-a-machine button", () => {
  it("is in the environment's actions, and opens a dialog with the box it was launched from and a free name", async () => {
    stubApi(serverReady, runningOps(), ...listing(launched));
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    expect(within(dialog).getByRole("heading", { name: "Add a machine to scratch" })).toBeTruthy();
    const name = within(dialog).getByLabelText("Name") as HTMLInputElement;
    // scratch is taken by the machine that is there
    await waitFor(() => expect(name.value).toBe("debian-13-cloud"));
    expect((within(dialog).getByLabelText("Box") as HTMLSelectElement).selectedOptions[0]!.textContent).toBe(
      "images:debian/13/cloud (container)",
    );
  });

  it("is off for an environment of a Vagrantfile, with the reason beside it, and opens nothing", async () => {
    stubApi(serverReady, runningOps(), ...listing(project));
    renderApp(() => <ActionBar env={project} />);
    const b = await screen.findByRole("button", { name: "Add a machine..." });
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.hasAttribute("disabled")).toBe(false);
    const why = document.getElementById(b.getAttribute("aria-describedby")!)!;
    expect(why.textContent).toBe("Its machines come from its Vagrantfile. Add the machine there and run wei up.");
    expect(why.className).toContain("hint");
    await userEvent.click(b);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("offers the machine boxes only, not the image of a plugin", async () => {
    const image = box({
      id: "b".repeat(64),
      name: "wei/gossip-image",
      catalog: { entry: "gossip-image", recipe_hash: "c" },
    });
    stubApi(serverReady, runningOps(), ...listing(launched, [box(), image]), (u) =>
      u === "/wei/1.0/box-catalog"
        ? sync([{ name: "gossip-image", box: "wei/gossip-image", plugin_image: "gossip" }])
        : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    await waitFor(() => expect(within(dialog).getAllByRole("option").length).toBe(1));
    expect(within(dialog).queryByRole("option", { name: /gossip-image/ })).toBeNull();
  });
});

describe("the add-a-machine dialog", () => {
  it("sends the box by its id and the name, and shows the progress", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(launched), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    await waitFor(() =>
      expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("debian-13-cloud"),
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    await waitFor(() => expect(addCall(calls)).toBeTruthy());
    expect(addCall(calls)!.url).toContain("/environments/scratch/:add-machine");
    expect(JSON.parse(addCall(calls)!.init.body as string)).toEqual({ box: "a".repeat(64), name: "debian-13-cloud" });
    expect(await screen.findByText("Starting...")).toBeTruthy();
  });

  it("refuses a name that a machine of the environment has, before asking", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(launched));
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    const name = within(dialog).getByLabelText("Name");
    await userEvent.clear(name);
    await userEvent.type(name, "scratch");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    expect(addCall(calls)).toBeUndefined();
    expect(name.getAttribute("aria-invalid")).toBe("true");
    expect(document.getElementById(name.getAttribute("aria-describedby")!)?.textContent).toContain(
      "has a machine called scratch already",
    );
  });

  it("sends the options of a launch", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing(launched), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    await userEvent.click(within(dialog).getByText("More options"));
    await userEvent.type(within(dialog).getByLabelText("CPUs"), "2");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add a port" }));
    await userEvent.type(within(dialog).getByLabelText("Machine port"), "80");
    await userEvent.type(within(dialog).getByLabelText("Host port"), "8080");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    await waitFor(() => expect(addCall(calls)).toBeTruthy());
    expect(JSON.parse(addCall(calls)!.init.body as string)).toEqual({
      box: "a".repeat(64),
      name: "debian-13-cloud",
      cpus: 2,
      forwarded_ports: [{ type: "forwarded_port", guest: 80, host: 8080 }],
    });
  });

  it("puts the daemon's message at the field", async () => {
    stubApi(serverReady, runningOps(), ...listing(launched), (u, i) =>
      i.method === "POST"
        ? fail(400, "The request is invalid.", {
            fields: [{ pointer: "/name", reason: "scratch already has a machine named x." }],
          })
        : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    const name = within(dialog).getByLabelText("Name");
    await waitFor(() => expect(name.getAttribute("aria-invalid")).toBe("true"));
    expect(document.getElementById(name.getAttribute("aria-describedby")!)?.textContent).toContain(
      "already has a machine",
    );
  });

  it("lists the plugins that serve every machine as on, and asks about the ones with a list, unticked", async () => {
    const all = plugin("certs");
    const listed = plugin("pgbackup", {
      machines: { all: false, names: ["scratch"] },
      source: { kind: "package", digest: "d".repeat(64), publisher: "Acme" } as never,
    });
    const calls = stubApi(serverReady, runningOps(), ...listing(launched, [box()], [all, listed]), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    expect((await within(dialog).findByTestId("add-machine-plugins-on")).textContent).toContain("certs");
    const join = (await within(dialog).findByTestId("add-machine-join-pgbackup")) as HTMLInputElement;
    expect(join.checked).toBe(false);
    // untouched: the machine is not added to the list
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    await waitFor(() => expect(addCall(calls)).toBeTruthy());
    expect(JSON.parse(addCall(calls)!.init.body as string)).not.toHaveProperty("plugin_machines");
  });

  it("sends the plugins that the person ticks, and shows a refusal at the one it names", async () => {
    const listed = plugin("pgbackup", { machines: { all: false, names: ["scratch"] } });
    const calls = stubApi(serverReady, runningOps(), ...listing(launched, [box()], [listed]), (u, i) =>
      i.method === "POST"
        ? fail(409, "The request conflicts.", {
            fields: [{ pointer: "/plugin_machines/0", reason: "The pool can't hold another quota." }],
          })
        : undefined,
    );
    renderApp(() => <ActionBar env={launched} />);
    const dialog = await open();
    await userEvent.click(await within(dialog).findByTestId("add-machine-join-pgbackup"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Add machine" }));
    await waitFor(() => expect(addCall(calls)).toBeTruthy());
    expect(JSON.parse(addCall(calls)!.init.body as string).plugin_machines).toEqual(["pgbackup"]);
    expect(await within(dialog).findByText("The pool can't hold another quota.")).toBeTruthy();
  });
});

describe("the rules of the add-a-machine form", () => {
  it("blocks a Vagrantfile environment, an environment that no launch made, and says nothing otherwise", () => {
    expect(addMachineBlocker(project, true)).toMatch(/Vagrantfile/);
    expect(addMachineBlocker(env("x", [], {}), true)).toMatch(/launching a box/);
    expect(addMachineBlocker(launched, true)).toBeUndefined();
    expect(addMachineBlocker(launched, false)).toMatch(/Incus/);
  });
  it("checks a name against the machines, not the environments", () => {
    const f = { name: "scratch", cpus: "", memory: "", disk: "", ports: [] };
    expect(checkAddMachine(f, launched)["/name"]).toMatch(/has a machine called scratch/);
    expect(checkAddMachine({ ...f, name: "other" }, launched)).toEqual({});
  });
  it("builds the body from the box id, and sends plugin_machines only when there are some", () => {
    const f = { name: "n", cpus: "", memory: "", disk: "", ports: [] };
    expect(addMachineBody(f, box(), [])).toEqual({ box: "a".repeat(64), name: "n" });
    expect(addMachineBody(f, box(), ["p"])).toEqual({ box: "a".repeat(64), name: "n", plugin_machines: ["p"] });
  });
  it("splits the plugins into those with a list and those that serve every machine", () => {
    const a = plugin("a");
    const b = plugin("b", { machines: { all: false, names: [] } });
    const c = plugin("c", { machines: { all: true, names: [] } });
    const d = plugin("d", { enabled: false });
    expect(listedPlugins([a, b, c, d]).map((x) => x.name)).toEqual(["b"]);
    expect(servingAll([a, b, c, d]).map((x) => x.name)).toEqual(["a", "c"]);
  });
});

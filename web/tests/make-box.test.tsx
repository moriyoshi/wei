import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { ActionBar, MachineActions, OtherActions } from "../src/components/ActionBar";
import type { Environment, Machine, Plugin, ShippedPlugin } from "../src/api/types";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

// Making a box from a machine that runs (.agents/docs/design/box-from-environment.md): "Make a box..." on the environment, "Package as a box..." on
// the machine. Both ask how a running machine is copied, say plainly that a copy while it runs is crash-consistent, and offer the plugins that are
// on in the environment as the box's suggestions, to untick.

const T = "2026-01-01T00:00:00Z";
const machine = (o: Partial<Machine>): Machine => ({
  name: "web",
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  instance: "shop-web",
  ...o,
});
const env = (machines: Machine[]): Environment => ({
  name: "shop",
  project_path: "/p",
  spec_updated_at: T,
  host_steps: false,
  machines,
});
const shipped = (name: string, title: string): ShippedPlugin =>
  ({ name, title, description: `${title} does something.`, source: { kind: "builtin" } }) as unknown as ShippedPlugin;
const plug = (name: string, enabled: boolean, kind = "builtin"): Plugin =>
  ({ name, environment: "shop", enabled, source: { kind } }) as unknown as Plugin;
const SHIPPED = [shipped("certs", "Certificate manager"), shipped("gossip", "Gossip"), shipped("logs", "Logs")];
const ENV_PLUGINS = [plug("certs", true), plug("gossip", false), plug("logs", true), plug("mine", true, "package")];

const opReply = sync({ id: "op1", action: "package", status: "running", created_at: T }, 202);
const backend = (
  extra: (u: string, i: RequestInit) => ReturnType<typeof sync> | ReturnType<typeof fail> | undefined = () => undefined,
) => [
  serverReady,
  runningOps(),
  extra,
  (u: string) => (u === "/wei/1.0/plugins/shipped" ? sync(SHIPPED) : undefined),
  (u: string) => (u === "/wei/1.0/environments/shop/plugins" ? sync(ENV_PLUGINS) : undefined),
  (u: string, i: RequestInit) => (u.endsWith("/:package") && i.method === "POST" ? opReply : undefined),
];
const sent = (calls: { url: string; init: RequestInit }[]) =>
  JSON.parse(calls.find((c) => c.url.endsWith("/:package"))!.init.body as string);

beforeEach(async () => {
  await signIn();
});

describe("Make a box on the environment", () => {
  it("offers the machine, says a copy while it runs is crash-consistent, and ticks the plugins that are on (built in only)", async () => {
    const calls = stubApi(...backend());
    renderApp(() => <ActionBar env={env([machine({}), machine({ name: "db", state: "poweroff" })])} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Make a box..." }));
    const dialog = await screen.findByRole("dialog", { name: "Make a box" });
    // More than one machine: a choice, with the first (running) one chosen.
    const sel = (await screen.findByLabelText("Machine")) as HTMLSelectElement;
    expect(sel.value).toBe("web");
    expect(dialog.textContent).toMatch(/crash-consistent/);
    expect(dialog.textContent).toMatch(/Stop it first/);
    await waitFor(() =>
      expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(true),
    );
    expect((screen.getByRole("checkbox", { name: /Gossip/ }) as HTMLInputElement).checked).toBe(false);
    expect((screen.getByRole("checkbox", { name: /Logs/ }) as HTMLInputElement).checked).toBe(true);
    await userEvent.type(screen.getByLabelText("Box name"), "team/web");
    // A person unticks one.
    await userEvent.click(screen.getByRole("checkbox", { name: /Logs/ }));
    await userEvent.click(screen.getByRole("button", { name: "Make the box" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:package"))).toBe(true));
    expect(calls.find((c) => c.url.endsWith("/:package"))!.url).toContain("/environments/shop/machines/web/:package");
    expect(sent(calls)).toEqual({ box: "team/web", live: true, suggested_plugins: ["certs"] });
  });

  it("with Stop it first chosen, asks for a clean copy and not a live one", async () => {
    const calls = stubApi(...backend());
    renderApp(() => <ActionBar env={env([machine({})])} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Make a box..." }));
    await screen.findByRole("dialog", { name: "Make a box" });
    // One machine: no choice, and its name is said.
    expect(screen.queryByLabelText("Machine")).toBeNull();
    expect(screen.getByTestId("make-box-machine").textContent).toContain("web");
    await userEvent.click(screen.getByRole("radio", { name: /Stop it first/ }));
    await userEvent.type(screen.getByLabelText("Box name"), "team/web");
    await userEvent.click(screen.getByRole("button", { name: "Make the box" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:package"))).toBe(true));
    const body = sent(calls);
    expect(body.stop_first).toBe(true);
    expect(body.live).toBeUndefined();
  });

  it("a halted machine has no question about running and sends neither flag", async () => {
    const calls = stubApi(...backend());
    renderApp(() => <ActionBar env={env([machine({ state: "poweroff" })])} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Make a box..." }));
    const dialog = await screen.findByRole("dialog", { name: "Make a box" });
    expect(dialog.textContent).not.toMatch(/The machine is running/);
    await userEvent.type(screen.getByLabelText("Box name"), "team/web");
    await userEvent.click(screen.getByRole("button", { name: "Make the box" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:package"))).toBe(true));
    const body = sent(calls);
    expect(body.live).toBeUndefined();
    expect(body.stop_first).toBeUndefined();
  });

  it("shows what the daemon refuses, naming the field", async () => {
    stubApi(
      ...backend((u, i) =>
        u.endsWith("/:package") && i.method === "POST"
          ? fail(400, "invalid", { fields: [{ pointer: "/box", reason: "box names are lower case" }] })
          : undefined,
      ),
    );
    renderApp(() => <ActionBar env={env([machine({})])} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Make a box..." }));
    await screen.findByRole("dialog", { name: "Make a box" });
    await userEvent.type(screen.getByLabelText("Box name"), "Team/Web");
    await userEvent.click(screen.getByRole("button", { name: "Make the box" }));
    expect(await screen.findByText("box names are lower case")).toBeTruthy();
  });

  it("is off, with its reason, when no machine can be packaged", async () => {
    stubApi(...backend());
    renderApp(() => <ActionBar env={env([machine({ state: "saved" })])} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    const item = await screen.findByRole("menuitem", { name: /Make a box/ });
    expect(item.getAttribute("aria-disabled")).toBe("true");
    expect(item.textContent).toContain("Resume or halt it first.");
  });
});

describe("Package as a box on the machine", () => {
  it("asks how a running machine is copied, and sends the plugins that are on", async () => {
    const calls = stubApi(...backend());
    renderApp(() => (
      <MachineActions env={env([machine({})])} machine="web">
        <OtherActions />
      </MachineActions>
    ));
    await userEvent.click(screen.getByRole("button", { name: "Package as a box..." }));
    const dialog = await screen.findByRole("dialog", { name: "Package as a box" });
    expect(dialog.textContent).toMatch(/crash-consistent/);
    await waitFor(() =>
      expect((screen.getByRole("checkbox", { name: /Certificate manager/ }) as HTMLInputElement).checked).toBe(true),
    );
    await userEvent.type(screen.getByLabelText("Box name"), "mine");
    await userEvent.click(screen.getByRole("button", { name: "Package" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:package"))).toBe(true));
    expect(sent(calls)).toEqual({ box: "mine", live: true, suggested_plugins: ["certs", "logs"] });
  });

  it("a Windows machine can only be stopped first", async () => {
    const calls = stubApi(...backend());
    const win = machine({
      console_sign_in: { state: "on", user: "u", has_password: true },
    } as unknown as Partial<Machine>);
    renderApp(() => (
      <MachineActions env={env([win])} machine="web">
        <OtherActions />
      </MachineActions>
    ));
    await userEvent.click(screen.getByRole("button", { name: "Package as a box..." }));
    await screen.findByRole("dialog", { name: "Package as a box" });
    expect((screen.getByRole("radio", { name: /Copy it while it runs/ }) as HTMLInputElement).disabled).toBe(true);
    await userEvent.type(screen.getByLabelText("Box name"), "mine");
    await userEvent.click(screen.getByRole("button", { name: "Package" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:package"))).toBe(true));
    expect(sent(calls).stop_first).toBe(true);
    expect(sent(calls).live).toBeUndefined();
  });
});

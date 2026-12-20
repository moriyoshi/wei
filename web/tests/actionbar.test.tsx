import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { ActionBar } from "../src/components/ActionBar";
import type { Environment, Machine } from "../src/api/types";
import { fail, renderApp, runningOps, serverInfo, serverReady, signIn, stubApi, sync } from "./helpers";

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
  spec_updated_at: "2026-01-01T00:00:00Z",
  host_steps: false,
  machines,
});

beforeEach(async () => {
  await signIn();
});

describe("ActionBar for one machine", () => {
  it("shows only the buttons that fit the state, with no permanent explanations", () => {
    stubApi(serverReady, runningOps());
    renderApp(() => <ActionBar env={env([machine({})])} only="web" />);
    const names = screen.getAllByRole("button").map((b) => b.textContent?.trim());
    expect(names).toEqual(["Halt", "Reload", "Provision", "More"]);
    expect(screen.queryByText(/Already running/)).toBeNull();
    expect(screen.queryByLabelText("Unavailable actions")).toBeNull();
    expect(document.querySelector(".btn.primary")).toBeNull(); // nothing filled on a running machine
  });

  it("makes Up the primary button for a stopped machine and Resume for a suspended one", () => {
    stubApi(serverReady, runningOps());
    const stopped = renderApp(() => <ActionBar env={env([machine({ state: "poweroff" })])} only="web" />);
    expect(screen.getByRole("button", { name: "Up" }).className).toContain("primary");
    expect(screen.queryByRole("button", { name: "Halt" })).toBeNull();
    stopped.unmount();
    renderApp(() => <ActionBar env={env([machine({ state: "saved" })])} only="web" />);
    expect(screen.getByRole("button", { name: "Resume" }).className).toContain("primary");
    expect(screen.queryByRole("button", { name: "Up" })).toBeNull();
  });

  it("keeps the reasons for hidden actions in the More menu, reachable with the keyboard", async () => {
    stubApi(serverReady, runningOps());
    renderApp(() => <ActionBar env={env([machine({})])} only="web" />);
    const more = screen.getByRole("button", { name: /More/ });
    more.focus();
    await userEvent.keyboard("{Enter}");
    const up = await screen.findByRole("menuitem", { name: /^Up\b.*Already running\./ });
    expect(up.getAttribute("aria-disabled")).toBe("true");
    expect(screen.getByRole("menuitem", { name: /Resume.*It isn't suspended\./ })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: /Package as a box.*Halt it first\./ })).toBeTruthy();
    // The keyboard can land on an item that is off, so its reason is read out.
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement?.getAttribute("role")).toBe("menuitem");
  });

  it("turns the buttons off and says why in one line while the machine is busy", async () => {
    stubApi(serverReady, runningOps([{ id: "op1", action: "up", status: "running", created_at: "x" }]));
    renderApp(() => <ActionBar env={env([machine({ operation: "op1" })])} only="web" />);
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Busy: up is running."));
    expect((screen.getByRole("button", { name: "Halt" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows one line when Incus isn't ready", () => {
    stubApi(serverReady, runningOps());
    renderApp(() => <ActionBar env={env([machine({})])} only="web" />, { server: serverInfo(false) });
    expect(screen.getByRole("status").textContent).toContain("Incus isn't ready");
  });

  it("starts a halt for just that machine", async () => {
    const calls = stubApi(serverReady, runningOps(), (url, _init) =>
      url.endsWith("/:halt") ? sync({ id: "op2", action: "halt", status: "running", created_at: "x" }, 202) : undefined,
    );
    renderApp(() => <ActionBar env={env([machine({}), machine({ name: "db" })])} only="web" />);
    await userEvent.click(screen.getByRole("button", { name: "Halt" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:halt"))).toBe(true));
    const c = calls.find((x) => x.url.endsWith("/:halt"))!;
    expect(c.url).toBe("/wei/1.0/environments/shop/:halt");
    expect(JSON.parse(c.init.body as string)).toEqual({ machines: ["web"] });
  });

  it("asks before destroying, names the machine and instance, and sends nothing until confirmed", async () => {
    const calls = stubApi(serverReady, runningOps(), (url) =>
      url.endsWith("/:destroy")
        ? sync({ id: "op3", action: "destroy", status: "running", created_at: "x" }, 202)
        : undefined,
    );
    renderApp(() => <ActionBar env={env([machine({})])} only="web" />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Destroy/ }));
    const dialog = await screen.findByRole("dialog", { name: "Destroy web?" });
    expect(dialog.textContent).toContain("shop-web");
    expect(calls.some((c) => c.url.endsWith("/:destroy"))).toBe(false);
    await userEvent.click(screen.getByRole("button", { name: "Destroy" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:destroy"))).toBe(true));
    expect(JSON.parse(calls.find((x) => x.url.endsWith("/:destroy"))!.init.body as string)).toEqual({
      machines: ["web"],
    });
  });

  it("shows the 409 and the link when the machine became busy meanwhile", async () => {
    stubApi(serverReady, runningOps(), (url) =>
      url.endsWith("/:destroy") ? fail(409, "web is busy with another operation.", { operation: "op-77" }) : undefined,
    );
    renderApp(() => <ActionBar env={env([machine({})])} only="web" />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Destroy/ }));
    await userEvent.click(await screen.findByRole("button", { name: "Destroy" }));
    expect((await screen.findByRole("link", { name: /operation in the way/i })).getAttribute("href")).toBe(
      "/activity/op-77",
    );
  });
});

describe("ActionBar for an environment", () => {
  it("destroying everything lists each machine and needs the environment name typed", async () => {
    const calls = stubApi(serverReady, runningOps(), (url) =>
      url.endsWith("/:destroy")
        ? sync({ id: "o", action: "destroy", status: "running", created_at: "x" }, 202)
        : undefined,
    );
    const e = env([
      machine({ name: "web" }),
      machine({ name: "db", instance: "shop-db" }),
      machine({ name: "new", state: "not_created", instance: undefined }),
    ]);
    renderApp(() => <ActionBar env={e} />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Destroy all/ }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("shop-web");
    expect(dialog.textContent).toContain("shop-db");
    expect(dialog.textContent).toMatch(/Not included:\s*new/);
    const btn = screen.getByRole("button", { name: "Destroy" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    await userEvent.type(screen.getByLabelText(/Type/), "shop");
    await userEvent.click(btn);
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/:destroy"))).toBe(true));
    expect(JSON.parse(calls.find((x) => x.url.endsWith("/:destroy"))!.init.body as string)).toEqual({
      machines: ["web", "db"],
    });
  });

  it("warns that CLI-only steps are skipped in the options dialog", async () => {
    stubApi(serverReady, runningOps(), (url) =>
      url.endsWith("/spec")
        ? sync({
            project_path: "/p",
            owner: { uid: 1, gid: 1 },
            machines: [],
            host_steps: [{ description: "trigger before :up" }],
          })
        : undefined,
    );
    renderApp(() => <ActionBar env={{ ...env([machine({})]), host_steps: true }} only="web" />);
    await userEvent.click(screen.getByRole("button", { name: /More/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Reload with options/ }));
    expect((await screen.findByRole("dialog")).textContent).toContain("run only from the CLI");
    await waitFor(() => expect(screen.getByRole("dialog").textContent).toContain("trigger before :up"));
  });
});

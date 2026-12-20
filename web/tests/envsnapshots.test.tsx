import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { EnvSnapshots } from "../src/components/EnvSnapshots";
import type { Environment, EnvironmentSnapshot, Machine } from "../src/api/types";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

const machine = (name: string, o: Partial<Machine> = {}): Machine => ({
  name,
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  instance: `shop-${name}`,
  ...o,
});
const env = (machines: Machine[]): Environment => ({
  name: "shop",
  project_path: "/p",
  spec_updated_at: "2026-01-01T00:00:00Z",
  host_steps: false,
  machines,
});
const T = "2026-01-01T00:00:00Z";
const snap = (name: string, on: string[], complete: boolean): EnvironmentSnapshot => ({
  name,
  created_at: T,
  complete,
  machines: on.map((n) => ({ name: n, created_at: T })),
});
const list = [snap("baseline", ["web", "db", "worker"], true), snap("before-migration", ["web", "db"], false)];
const three = () => env([machine("web"), machine("db"), machine("worker")]);
const opReply = sync({ id: "o1", action: "snapshot_save", status: "running", created_at: T }, 202);

const isList = (u: string) => u.endsWith("/environments/shop/snapshots");
const listHandler =
  (items = list) =>
  (u: string, i: RequestInit) =>
    isList(u) && (i.method ?? "GET") === "GET" ? sync(items) : undefined;
const mutation = (calls: { url: string; init: RequestInit }[], method: string) =>
  calls.find((c) => c.init.method === method && c.url.includes("/environments/shop/snapshots/"));
const bodyOf = (c?: { init: RequestInit }) => JSON.parse(c!.init.body as string);

beforeEach(async () => {
  await signIn();
});

describe("environment snapshots", () => {
  it("lists them with their machines and marks the incomplete ones", async () => {
    stubApi(serverReady, runningOps(), listHandler());
    renderApp(() => <EnvSnapshots env={three()} />);
    const row = (await screen.findByText("before-migration")).closest("tr")!;
    expect(row.textContent).toContain("web and db");
    expect(row.textContent).toContain("Incomplete");
    expect(row.textContent).toContain("Not on worker");
    const full = screen.getByText("baseline").closest("tr")!;
    expect(full.textContent).not.toContain("Incomplete");
    expect(full.textContent).toContain("web, db and worker");
  });

  it("says that snapshots hold files, not running programs", async () => {
    stubApi(serverReady, runningOps(), listHandler([]));
    renderApp(() => <EnvSnapshots env={three()} />);
    expect(await screen.findByText(/holds files, not running programs/)).toBeTruthy();
    expect(await screen.findByText("No snapshots yet.")).toBeTruthy();
  });

  it("pauses by default and sends the choice", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "PUT" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    const pause = (await screen.findByLabelText(
      "Pause machines while saving, so they all show the same moment",
    )) as HTMLInputElement;
    expect(pause.checked).toBe(true);
    await userEvent.type(screen.getByLabelText("Name"), "fresh");
    await userEvent.click(screen.getByRole("button", { name: "Save snapshot" }));
    await waitFor(() => expect(mutation(calls, "PUT")).toBeTruthy());
    expect(mutation(calls, "PUT")!.url).toContain("/snapshots/fresh");
    expect(bodyOf(mutation(calls, "PUT"))).toEqual({ force: false, pause: true });
  });

  it("can save without pausing", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "PUT" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.click(await screen.findByLabelText(/Pause machines/));
    await userEvent.type(screen.getByLabelText("Name"), "fresh");
    await userEvent.click(screen.getByRole("button", { name: "Save snapshot" }));
    await waitFor(() => expect(bodyOf(mutation(calls, "PUT"))).toEqual({ force: false, pause: false }));
  });

  it("offers to replace a name that is taken, and only then saves", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "PUT" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.type(await screen.findByLabelText("Name"), "baseline");
    const save = screen.getByRole("button", { name: "Save snapshot" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    await userEvent.click(screen.getByLabelText(/Replace it/));
    expect(save.disabled).toBe(false);
    await userEvent.click(save);
    await waitFor(() => expect(bodyOf(mutation(calls, "PUT"))).toEqual({ force: true, pause: true }));
  });

  it("refuses reserved names before asking the daemon", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler());
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.type(await screen.findByLabelText("Name", { exact: true }), "provision-tmp-x");
    expect(screen.getByText(/Names starting with provision-tmp- are reserved/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save snapshot" }) as HTMLButtonElement).disabled).toBe(true);
    expect(calls.some((c) => c.init.method === "PUT")).toBe(false);
  });

  it("describes the name field with its rules", async () => {
    stubApi(serverReady, runningOps(), listHandler());
    renderApp(() => <EnvSnapshots env={three()} />);
    const input = await screen.findByLabelText("Name", { exact: true });
    expect(document.getElementById(input.getAttribute("aria-describedby")!)?.textContent).toContain("Letters, digits");
  });

  it("shows what the daemon refuses", async () => {
    stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "PUT" ? fail(409, "Snapshot x already exists on web.") : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.type(await screen.findByLabelText("Name"), "x");
    await userEvent.click(screen.getByRole("button", { name: "Save snapshot" }));
    expect((await screen.findByRole("alert")).textContent).toContain("already exists on web");
  });

  it("restores a complete set on all its machines, naming them", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Restore baseline" }));
    const d = await screen.findByRole("dialog", { name: "Restore baseline?" });
    expect(d.textContent).toContain("web, db and worker");
    expect(d.textContent).toContain("Changes made since then are lost");
    expect(d.textContent).toContain("Shared folders aren't rolled back");
    expect(d.textContent).toContain("starts them again");
    expect(d.textContent).not.toContain("left as");
    expect(mutation(calls, "POST")).toBeUndefined();
    await userEvent.click(within(d).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(mutation(calls, "POST")).toBeTruthy());
    expect(mutation(calls, "POST")!.url).toContain("/snapshots/baseline/:restore");
    expect(bodyOf(mutation(calls, "POST"))).toEqual({ machines: ["web", "db", "worker"], start: true });
  });

  it("restores an incomplete set on the machines that have it and says which stay as they are", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "POST" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Restore before-migration" }));
    const d = await screen.findByRole("dialog", { name: "Restore before-migration?" });
    expect(d.textContent).toContain("worker has no snapshot with this name and is left as it is");
    await userEvent.click(within(d).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(bodyOf(mutation(calls, "POST"))).toEqual({ machines: ["web", "db"], start: true }));
  });

  it("deletes after confirmation, naming the machines", async () => {
    const calls = stubApi(serverReady, runningOps(), listHandler(), (u, i) =>
      i.method === "DELETE" ? opReply : undefined,
    );
    renderApp(() => <EnvSnapshots env={three()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Delete before-migration" }));
    const d = await screen.findByRole("dialog", { name: "Delete before-migration?" });
    expect(d.textContent).toContain("from web and db");
    expect(mutation(calls, "DELETE")).toBeUndefined();
    await userEvent.click(within(d).getByRole("button", { name: "Delete snapshot" }));
    await waitFor(() => expect(mutation(calls, "DELETE")!.url).toContain("/snapshots/before-migration"));
  });

  it("explains why saving is off when no machine exists", async () => {
    stubApi(serverReady, runningOps(), listHandler([]));
    renderApp(() => <EnvSnapshots env={env([machine("web", { state: "not_created" })])} />);
    expect(await screen.findByText(/Saving is unavailable: No machine exists yet/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save snapshot" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByLabelText("Name") as HTMLInputElement).disabled).toBe(true);
  });

  it("turns off saving and the affected rows while a machine is busy, with a link to the operation", async () => {
    stubApi(serverReady, runningOps(), listHandler());
    renderApp(() => (
      <EnvSnapshots env={env([machine("web"), machine("db", { operation: "op-9" }), machine("worker")])} />
    ));
    const note = await screen.findByText(/Saving is unavailable: db is busy with another operation/);
    expect(note.querySelector("a")?.getAttribute("href")).toBe("/activity/op-9");
    await screen.findByText("before-migration");
    expect((screen.getByRole("button", { name: "Restore baseline" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Delete before-migration" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Restore baseline" }) as HTMLButtonElement).title).toContain(
      "db is busy",
    );
  });

  it("leaves a snapshot alone when only a machine outside it is busy", async () => {
    stubApi(serverReady, runningOps(), listHandler());
    renderApp(() => (
      <EnvSnapshots env={env([machine("web"), machine("db"), machine("worker", { operation: "op-9" })])} />
    ));
    await screen.findByText("before-migration");
    expect((screen.getByRole("button", { name: "Restore before-migration" }) as HTMLButtonElement).disabled).toBe(
      false,
    );
    expect((screen.getByRole("button", { name: "Restore baseline" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

import { beforeEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { BoxesPage } from "../src/pages/Boxes";
import { EmptyEnvironments } from "../src/pages/Environments";
import { Snapshots } from "../src/pages/machine/Snapshots";
import { Overview } from "../src/pages/machine/Overview";
import { MachineRow } from "../src/components/EnvironmentCard";
import { LoginScreen } from "../src/components/LoginScreen";
import type { Environment, Machine } from "../src/api/types";
import { renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

const machine = (o: Partial<Machine> = {}): Machine => ({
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
const opReply = (id = "o") => sync({ id, action: "snapshot_save", status: "running", created_at: "x" }, 202);

beforeEach(async () => {
  await signIn();
});

describe("empty state", () => {
  it("offers launching from a box and names the CLI command", () => {
    renderApp(() => <EmptyEnvironments />);
    expect(screen.getByText("No environments yet")).toBeTruthy();
    expect(screen.getByText("wei up")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Launch from a box" }).getAttribute("href")).toBe("/boxes");
    expect(document.body.textContent).not.toContain("vagrant");
  });
});

describe("login screen", () => {
  it("tells the user which command to run", () => {
    renderApp(() => <LoginScreen reason="expired" />);
    expect(screen.getByRole("heading", { name: "Your session ended" })).toBeTruthy();
    expect(screen.getByText("weid ui")).toBeTruthy();
    expect(document.body.textContent).toContain("opens the page in the host's browser when one is configured");
  });
});

describe("login screen diagnostics", () => {
  it.each([
    ["host-not-allowed", "The daemon doesn't accept this address", true],
    ["origin-not-allowed", "The daemon refused this page's origin", true],
    ["wrong-origin", "That login was made for another address", false],
    ["proxy-refused", "A proxy or tunnel in front of the daemon refused the request", false],
  ] as const)("%s names the page's origin, what the daemon said and what to do", (reason, headline, allowCmd) => {
    renderApp(() => <LoginScreen reason={reason} detail="unexpected Origin header: https://x" />);
    expect(screen.getByRole("heading", { name: headline })).toBeTruthy();
    const diag = screen.getByTestId("login-diagnostics").textContent ?? "";
    expect(diag).toContain(location.origin);
    expect(diag).toContain("unexpected Origin header: https://x");
    const body = document.body.textContent ?? "";
    expect(body.includes(`sudo weid ui --public-url ${location.origin}`)).toBe(allowCmd);
    if (reason === "wrong-origin") expect(body).toContain(`weid ui --url ${location.origin}`);
  });

  it("shows nothing diagnostic for a plain sign-in", () => {
    renderApp(() => <LoginScreen reason="none" />);
    expect(screen.queryByTestId("login-diagnostics")).toBeNull();
  });
});

describe("snapshots", () => {
  const snaps = [{ name: "clean", created_at: "2026-01-01T00:00:00Z", stateful: false }];

  it("restore names the snapshot and machine and waits for confirmation", async () => {
    const calls = stubApi(
      serverReady,
      runningOps(),
      (u) => (u.endsWith("/snapshots") ? sync(snaps) : undefined),
      (u) => (u.endsWith("/:restore") ? opReply() : undefined),
    );
    renderApp(() => <Snapshots env={env([machine()])} m={machine()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Restore clean" }));
    const d = await screen.findByRole("dialog", { name: "Restore clean?" });
    expect(d.textContent).toContain("snapshot clean");
    expect(d.textContent).toContain("web");
    expect(calls.some((c) => c.url.endsWith("/:restore"))).toBe(false);
    await userEvent.click(within(d).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/snapshots/clean/:restore"))).toBe(true));
    expect(JSON.parse(calls.find((c) => c.url.endsWith("/:restore"))!.init.body as string)).toEqual({
      start: true,
      provision: "auto",
    });
  });

  it("delete names the snapshot and sends DELETE only after confirmation", async () => {
    const calls = stubApi(
      serverReady,
      runningOps(),
      (u) => (u.endsWith("/snapshots") ? sync(snaps) : undefined),
      (u, i) => (i.method === "DELETE" ? opReply() : undefined),
    );
    renderApp(() => <Snapshots env={env([machine()])} m={machine()} />);
    await userEvent.click(await screen.findByRole("button", { name: "Delete clean" }));
    const d = await screen.findByRole("dialog", { name: "Delete clean?" });
    expect(calls.some((c) => c.init.method === "DELETE")).toBe(false);
    await userEvent.click(within(d).getByRole("button", { name: "Delete snapshot" }));
    await waitFor(() =>
      expect(calls.some((c) => c.init.method === "DELETE" && c.url.endsWith("/snapshots/clean"))).toBe(true),
    );
  });

  it("explains why saving is off for a machine that isn't created", async () => {
    stubApi(serverReady, runningOps(), (u) => (u.endsWith("/snapshots") ? sync([]) : undefined));
    renderApp(() => <Snapshots env={env([machine({ state: "not_created" })])} m={machine({ state: "not_created" })} />);
    expect(await screen.findByText(/Saving is unavailable: It doesn't exist yet\./)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save snapshot" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("boxes", () => {
  const box = {
    id: "a".repeat(64),
    name: "team/web",
    type: "container",
    size_bytes: 1048576,
    added_at: "2026-01-01T00:00:00Z",
    description: "<b>hi</b>",
  };

  it("shows the description as text and confirms removal naming the box", async () => {
    const calls = stubApi(
      serverReady,
      runningOps(),
      (u, i) => (u === "/wei/1.0/boxes" && i.method === "GET" ? sync([box]) : undefined),
      (u, i) =>
        i.method === "DELETE"
          ? sync({ id: "o", action: "box_remove", status: "running", created_at: "x" }, 202)
          : undefined,
    );
    renderApp(() => <BoxesPage />);
    expect(await screen.findByText("<b>hi</b>")).toBeTruthy();
    expect(document.querySelector("b")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Remove team/web" }));
    const d = await screen.findByRole("dialog", { name: "Remove team/web?" });
    expect(calls.some((c) => c.init.method === "DELETE")).toBe(false);
    await userEvent.click(within(d).getByRole("button", { name: "Remove box" }));
    await waitFor(() =>
      expect(calls.some((c) => c.init.method === "DELETE" && c.url.endsWith(`/boxes/${box.id}`))).toBe(true),
    );
  });
});

describe("machine details", () => {
  it("surfaces spec_pending, orphaned, outdated agent and corrected ports", () => {
    stubApi(serverReady, runningOps());
    const m = machine({
      spec_pending: true,
      orphaned: true,
      agent: { version: "0.1", current: false },
      ports: [
        { guest: 3000, host: 3001, host_ip: "127.0.0.1", protocol: "tcp", corrected: true, requested_host: 3000 },
      ],
    });
    renderApp(() => <MachineRow env={env([m])} m={m} />);
    expect(screen.getByText(/Spec changed\. Reload to apply it/)).toBeTruthy();
    expect(screen.getByText(/Not in the spec any more/)).toBeTruthy();
    expect(screen.getByText(/Outdated agent \(0\.1\)/)).toBeTruthy();
    expect(screen.getByText(/corrected, asked for 3000/)).toBeTruthy();
  });

  it("shows the notes of a machine, such as an optional folder it could not mount", () => {
    stubApi(serverReady, runningOps());
    const m = machine({
      notes: [
        "The synced folder C:\\vagrant (from /p) is not mounted, and the machine goes on without it: install WinFsp",
      ],
    });
    renderApp(() => <MachineRow env={env([m])} m={m} />);
    expect(screen.getByText(/goes on without it: install WinFsp/)).toBeTruthy();
  });

  it("links only tcp ports, over http(s), to the reported host", () => {
    stubApi(serverReady, runningOps(), (u) =>
      u.endsWith("/spec") ? sync({ project_path: "/p", owner: { uid: 1, gid: 1 }, machines: [] }) : undefined,
    );
    const m = machine({
      ports: [
        { guest: 80, host: 8080, host_ip: "127.0.0.1", protocol: "tcp", corrected: false, requested_host: 8081 },
        { guest: 53, host: 5353, host_ip: "127.0.0.1", protocol: "udp", corrected: false, requested_host: 8081 },
        {
          guest: 81,
          host: 8081,
          host_ip: "javascript:alert(1)//",
          protocol: "tcp",
          corrected: false,
          requested_host: 8081,
        },
      ],
    });
    renderApp(() => <Overview env={env([m])} m={m} />);
    const links = screen.getAllByRole("link").filter((a) => a.getAttribute("target") === "_blank");
    expect(links.map((a) => a.getAttribute("href"))).toEqual(["http://127.0.0.1:8080/"]);
    expect(links[0]?.getAttribute("rel")).toBe("noopener noreferrer");
    expect(screen.getByText("127.0.0.1:5353").closest("a")).toBeNull();
    expect(screen.getByText("javascript:alert(1)//:8081").closest("a")).toBeNull();
  });

  it("shows host:port with a copy button, not a link, for database and shell ports", async () => {
    stubApi(serverReady, runningOps());
    const m = machine({
      ports: [
        { guest: 5432, host: 5432, host_ip: "127.0.0.1", protocol: "tcp", corrected: false, requested_host: 5432 },
      ],
    });
    renderApp(() => <Overview env={env([m])} m={m} />);
    expect(screen.queryAllByRole("link").filter((a) => a.getAttribute("target") === "_blank")).toHaveLength(0);
    const copy = screen.getByRole("button", { name: "Copy 127.0.0.1:5432" });
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    await userEvent.click(copy);
    expect(writeText).toHaveBeenCalledWith("127.0.0.1:5432");
  });

  it("renders names and errors as text, never as HTML", () => {
    stubApi(serverReady, runningOps());
    const m = machine({ name: '<img src=x onerror="window.__pwned=1">', error: "<script>window.__pwned=1</script>" });
    renderApp(() => <MachineRow env={env([m])} m={m} />);
    expect(document.querySelector("img")).toBeNull();
    expect(document.querySelector("script")).toBeNull();
    expect(screen.getByText(m.name)).toBeTruthy();
    expect(screen.getByText(/<script>window/)).toBeTruthy();
  });
});

import { describe, expect, it } from "vitest";
import { createSignal } from "solid-js";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { Environment, Volume } from "../src/api/types";
import { RemoveEnvironmentDialog, removeBlockReason } from "../src/components/RemoveEnvironment";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const env = (states: string[]) =>
  ({
    name: "scratch",
    machines: states.map((state, i) => ({ name: `m${i}`, state })),
  }) as unknown as Environment;

const vol = (name: string, kind: Volume["kind"] = "shared", extra: Partial<Volume> = {}) =>
  ({
    name,
    environment: "scratch",
    kind,
    source: "person",
    size_bytes: 2 * 2 ** 30,
    members: [],
    attachments: [],
    ...extra,
  }) as Volume;

function Harness(p: { env: Environment }) {
  const [open, setOpen] = createSignal(true);
  return <RemoveEnvironmentDialog env={p.env} open={open()} onClose={() => setOpen(false)} />;
}

describe("when an environment can be removed", () => {
  it("is allowed with every machine not created, and says which machines stop it otherwise", () => {
    expect(removeBlockReason(env([]))).toBeUndefined();
    expect(removeBlockReason(env(["not_created", "not_created"]))).toBeUndefined();
    expect(removeBlockReason(env(["running", "not_created"]))).toBe("1 machine still exists (m0). Destroy it first.");
    expect(removeBlockReason(env(["running", "poweroff", "error", "saved", "running"]))).toBe(
      "5 machines still exist (m0, m1, m2 and 2 more). Destroy them first.",
    );
  });
});

describe("RemoveEnvironmentDialog", () => {
  it("with no volume asks for nothing and sends no choice", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET" ? sync([]) : undefined,
      (url, init) => (url === "/wei/1.0/environments/scratch" && init.method === "DELETE" ? sync(null) : undefined),
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    expect(await screen.findByRole("dialog", { name: "Remove the environment scratch?" })).toBeTruthy();
    expect(screen.getByText(/egress rules, SSH-agent policy and introspection grants are forgotten/i)).toBeTruthy();
    await waitFor(() => expect(screen.queryByTestId("remove-env-volumes")).toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Remove the environment" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe("/wei/1.0/environments/scratch");
  });

  it("lists the volumes, makes no choice for the person, and sends the one that was made", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
          ? sync([vol("data"), vol("app", "config", { files: [{ key: "a", size_bytes: 1, set: true }] })])
          : undefined,
      (url, init) =>
        url.startsWith("/wei/1.0/environments/scratch?") && init.method === "DELETE" ? sync(null) : undefined,
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    const list = await screen.findByTestId("remove-env-volumes");
    expect(list.textContent).toContain("data (shared, 2.0 GiB)");
    expect(list.textContent).toContain("app (config, 1 file)");
    const go = screen.getByRole("button", { name: "Remove the environment" }) as HTMLButtonElement;
    expect((screen.getByTestId("remove-env-keep") as HTMLInputElement).checked).toBe(false);
    expect((screen.getByTestId("remove-env-delete") as HTMLInputElement).checked).toBe(false);
    expect(go.disabled).toBe(true);
    await userEvent.click(screen.getByTestId("remove-env-keep"));
    expect(go.disabled).toBe(false);
    await userEvent.click(go);
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe("/wei/1.0/environments/scratch?volumes=keep");
  });

  it("wants the environment's name typed before it deletes the volumes", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
          ? sync([vol("data")])
          : undefined,
      (url, init) =>
        url.startsWith("/wei/1.0/environments/scratch?") && init.method === "DELETE" ? sync(null) : undefined,
    );
    renderApp(() => <Harness env={env([])} />);
    await userEvent.click(await screen.findByTestId("remove-env-delete"));
    const go = screen.getByRole("button", { name: "Remove and delete the volumes" }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    await userEvent.type(screen.getByLabelText(/Type/), "scratc");
    expect(go.disabled).toBe(true);
    await userEvent.type(screen.getByLabelText(/Type/), "h");
    expect(go.disabled).toBe(false);
    await userEvent.click(go);
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe("/wei/1.0/environments/scratch?volumes=delete");
  });

  it("stays open and says what the daemon refused", async () => {
    await signIn();
    stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
          ? sync([vol("data")])
          : undefined,
      (url, init) =>
        url.startsWith("/wei/1.0/environments/scratch?") && init.method === "DELETE"
          ? fail(409, 'machine "m0" still exists; destroy it first')
          : undefined,
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    await userEvent.click(await screen.findByTestId("remove-env-keep"));
    await userEvent.click(screen.getByRole("button", { name: "Remove the environment" }));
    expect(await screen.findByText(/still exists/)).toBeTruthy();
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("says which plugin's data is deleted, leaves it out of the question, and sends the choice about the person's volumes", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
          ? sync([vol("data"), vol("wei-plugin-certs", "shared", { source: "plugin:certs" })])
          : undefined,
      (url, init) =>
        url.startsWith("/wei/1.0/environments/scratch?") && init.method === "DELETE" ? sync(null) : undefined,
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    const list = await screen.findByTestId("remove-env-volumes");
    // The question is about the person's volume alone; the plugin's is not a line of it and there is no way to keep it.
    expect(list.textContent).toContain("data (shared, 2.0 GiB)");
    expect(list.textContent).not.toContain("wei-plugin-certs");
    expect(screen.getByText(/What becomes of its 1 volume\?/)).toBeTruthy();
    const note = screen.getByTestId("remove-env-plugins");
    expect(note.textContent).toContain("The data of the plugin certs is deleted with the environment");
    expect(note.textContent).toContain("it is not yours to keep");
    await userEvent.click(screen.getByTestId("remove-env-keep"));
    await userEvent.click(screen.getByRole("button", { name: "Remove the environment" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe("/wei/1.0/environments/scratch?volumes=keep");
  });

  it("asks nothing when the only volume is a plugin's, and sends no choice", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
          ? sync([
              vol("wei-plugin-certs", "shared", { source: "plugin:certs" }),
              vol("wei-plugin-gossip", "shared", { source: "plugin:gossip" }),
            ])
          : undefined,
      (url, init) => (url === "/wei/1.0/environments/scratch" && init.method === "DELETE" ? sync(null) : undefined),
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    const note = await screen.findByTestId("remove-env-plugins");
    expect(note.textContent).toContain("The data of the plugins certs, gossip is deleted");
    expect(screen.queryByTestId("remove-env-volumes")).toBeNull();
    expect(screen.queryByTestId("remove-env-keep")).toBeNull();
    const go = screen.getByRole("button", { name: "Remove the environment" }) as HTMLButtonElement;
    expect(go.disabled).toBe(false);
    await userEvent.click(go);
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe("/wei/1.0/environments/scratch");
  });

  it("treats the catalog's credentials volume as the person's", async () => {
    await signIn();
    stubApi((url, init) =>
      url === "/wei/1.0/environments/scratch/volumes" && (init.method ?? "GET") === "GET"
        ? sync([vol("db-credentials", "secret", { source: "plugin:catalog" })])
        : undefined,
    );
    renderApp(() => <Harness env={env(["not_created"])} />);
    expect((await screen.findByTestId("remove-env-volumes")).textContent).toContain("db-credentials");
    expect(screen.queryByTestId("remove-env-plugins")).toBeNull();
  });
});

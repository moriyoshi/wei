import { describe, expect, it } from "vitest";
import { QueryClient } from "@tanstack/solid-query";
import { applyStateEvent } from "../src/api/state";
import { keys } from "../src/api/keys";
import type { Environment, Operation, Server } from "../src/api/types";

const server = (ready: boolean): Server => ({
  version: "1",
  api_version: "1.0",
  features: { vm: true, incusos_api: false },
  host: { os_name: "x", incus_version: "7", incus_ready: ready, cpus: 1, memory_total_bytes: 1, memory_used_bytes: 0 },
});
const env = (name: string, extra: Partial<Environment> = {}): Environment => ({
  name,
  project_path: "/p",
  spec_updated_at: "x",
  host_steps: false,
  machines: [],
  ...extra,
});
const op = (id: string, status: Operation["status"], o: Partial<Operation> = {}): Operation => ({
  id,
  action: "up",
  status,
  created_at: "x",
  ...o,
});

describe("applyStateEvent", () => {
  it("replaces everything on a snapshot, sorted by name", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, {
      kind: "snapshot",
      server: server(true),
      environments: [env("b"), env("a")],
      operations: [op("1", "running")],
    });
    expect(qc.getQueryData<Environment[]>(keys.environments)?.map((e) => e.name)).toEqual(["a", "b"]);
    expect(qc.getQueryData<Operation[]>(keys.runningOps)).toHaveLength(1);
  });

  it("keeps server info from the snapshot and from server events", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "snapshot", server: server(false), environments: [], operations: [] });
    expect(qc.getQueryData<Server>(keys.server)?.host.incus_ready).toBe(false);
    applyStateEvent(qc, { kind: "server", server: server(true) });
    expect(qc.getQueryData<Server>(keys.server)?.host.incus_ready).toBe(true);
  });

  it("keeps the list and its objects when the same environment is said again", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "snapshot", server: server(true), environments: [env("a"), env("b")], operations: [] });
    const before = qc.getQueryData<Environment[]>(keys.environments)!;
    for (let i = 0; i < 5; i++) applyStateEvent(qc, { kind: "environment", environment: env("a") });
    const after = qc.getQueryData<Environment[]>(keys.environments)!;
    expect(after).toBe(before);
    expect(after[0]).toBe(before[0]);
  });

  it("inserts and replaces an environment, and removes one", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "snapshot", server: server(true), environments: [env("a")], operations: [] });
    applyStateEvent(qc, { kind: "environment", environment: env("b") });
    applyStateEvent(qc, { kind: "environment", environment: env("a", { project_path: "/new" }) });
    const list = qc.getQueryData<Environment[]>(keys.environments)!;
    expect(list.map((e) => [e.name, e.project_path])).toEqual([
      ["a", "/new"],
      ["b", "/p"],
    ]);
    applyStateEvent(qc, { kind: "environment_removed", name: "a" });
    expect(qc.getQueryData<Environment[]>(keys.environments)?.map((e) => e.name)).toEqual(["b"]);
  });

  it("tracks running operations and reports the one that finished", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "snapshot", server: server(true), environments: [], operations: [] });
    expect(applyStateEvent(qc, { kind: "operation", operation: op("1", "running") }).finished).toBeUndefined();
    expect(qc.getQueryData<Operation[]>(keys.runningOps)).toHaveLength(1);
    const r = applyStateEvent(qc, { kind: "operation", operation: op("1", "failed", { error: "x" }) });
    expect(r.finished?.id).toBe("1");
    expect(qc.getQueryData<Operation[]>(keys.runningOps)).toHaveLength(0);
  });

  it("doesn't report operations it never saw running", () => {
    const qc = new QueryClient();
    expect(applyStateEvent(qc, { kind: "operation", operation: op("9", "succeeded") }).finished).toBeUndefined();
  });

  it("refreshes every snapshot list of the environment when a snapshot operation ends", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.snapshots("e", "m"), []);
    qc.setQueryData(keys.snapshots("e", "other"), []);
    qc.setQueryData(keys.envSnapshots("e"), []);
    qc.setQueryData(keys.snapshots("x", "m"), []);
    qc.setQueryData(keys.envSnapshots("x"), []);
    const o = { action: "snapshot_save" as const, environment: "e", machines: ["m", "other"] };
    applyStateEvent(qc, { kind: "operation", operation: op("1", "running", o) });
    expect(qc.getQueryState(keys.envSnapshots("e"))?.isInvalidated).toBe(false);
    applyStateEvent(qc, { kind: "operation", operation: op("1", "succeeded", o) });
    expect(qc.getQueryState(keys.snapshots("e", "m"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.snapshots("e", "other"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.envSnapshots("e"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.snapshots("x", "m"))?.isInvalidated).toBe(false);
    expect(qc.getQueryState(keys.envSnapshots("x"))?.isInvalidated).toBe(false);
  });

  it("doesn't refresh the lists of an environment that was forgotten meanwhile", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.environments, [env("other")]);
    qc.setQueryData(keys.envSnapshots("gone"), []);
    applyStateEvent(qc, {
      kind: "operation",
      operation: op("1", "succeeded", { action: "destroy", environment: "gone", machines: ["gone"] }),
    });
    expect(qc.getQueryState(keys.envSnapshots("gone"))?.isInvalidated).toBe(false);
  });

  it("drops the queries of a forgotten environment", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.environments, [env("gone")]);
    qc.setQueryData(keys.envSnapshots("gone"), []);
    qc.setQueryData(keys.snapshots("gone", "m"), []);
    qc.setQueryData(keys.spec("gone"), {});
    applyStateEvent(qc, { kind: "environment_removed", name: "gone" });
    expect(qc.getQueryData(keys.envSnapshots("gone"))).toBeUndefined();
    expect(qc.getQueryData(keys.snapshots("gone", "m"))).toBeUndefined();
    expect(qc.getQueryData(keys.spec("gone"))).toBeUndefined();
    expect(qc.getQueryData<unknown[]>(keys.environments)).toEqual([]);
  });

  it("refreshes failed and cancelled snapshot operations too, and snapshot lists after a resync", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.envSnapshots("e"), []);
    applyStateEvent(qc, {
      kind: "operation",
      operation: op("1", "failed", { action: "snapshot_restore", environment: "e", machines: ["m"] }),
    });
    expect(qc.getQueryState(keys.envSnapshots("e"))?.isInvalidated).toBe(true);
    qc.setQueryData(keys.envSnapshots("e"), []);
    qc.setQueryData(keys.snapshots("e", "m"), []);
    applyStateEvent(qc, { kind: "snapshot", server: server(true), environments: [], operations: [] });
    expect(qc.getQueryState(keys.envSnapshots("e"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.snapshots("e", "m"))?.isInvalidated).toBe(true);
  });

  it("invalidates boxes on the boxes event", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.boxes, []);
    applyStateEvent(qc, { kind: "boxes" });
    expect(qc.getQueryState(keys.boxes)?.isInvalidated).toBe(true);
  });
});

import { describe, expect, it } from "vitest";
import { QueryClient, QueryObserver } from "@tanstack/solid-query";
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

describe("the egress event", () => {
  const overview = (ids: string[]) =>
    ({
      enabled: true,
      helper: { state: "ok" },
      settings: {
        force_isolation: "none",
        allow_open_peers: true,
        allow_via: ["proxy"],
        ask: true,
        hold_seconds: 120,
        once_seconds: 300,
        spec_rules: "honor",
        cap_set: false,
      },
      pending: ids.map((id) => ({ id })),
    }) as never;

  it("puts the overview in the cache, keeps the object when it is said again, and refreshes what an environment shows", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "egress", egress: overview(["a"]) });
    const first = qc.getQueryData(keys.egress);
    expect(first).toBeTruthy();
    applyStateEvent(qc, { kind: "egress", egress: overview(["a"]) });
    expect(qc.getQueryData(keys.egress)).toBe(first);
    applyStateEvent(qc, { kind: "egress", egress: overview(["a", "b"]) });
    expect(qc.getQueryData<{ pending: unknown[] }>(keys.egress)?.pending).toHaveLength(2);
  });
  it("marks an environment's egress queries stale, and forgets them with the environment", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.egressEnv("shop"), { rules: [] });
    qc.setQueryData(keys.egressLog("shop"), { entries: [] });
    applyStateEvent(qc, { kind: "egress", egress: overview([]) });
    expect(qc.getQueryState(keys.egressEnv("shop"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.egressLog("shop"))?.isInvalidated).toBe(true);
    applyStateEvent(qc, { kind: "environment_removed", name: "shop" });
    expect(qc.getQueryData(keys.egressEnv("shop"))).toBeUndefined();
    expect(qc.getQueryData(keys.egressLog("shop"))).toBeUndefined();
  });
});

describe("the ssh_agent event", () => {
  const overview = (ids: string[]) =>
    ({
      enabled: true,
      global: { configured: true, state: "ok" },
      confirm_seconds: 60,
      max_grant_minutes: 60,
      pending: ids.map((id) => ({ id })),
    }) as never;

  it("puts the overview in the cache and keeps the object when it is said again", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "ssh_agent", ssh_agent: overview(["a"]) });
    const first = qc.getQueryData(keys.sshAgent);
    expect(first).toBeTruthy();
    applyStateEvent(qc, { kind: "ssh_agent", ssh_agent: overview(["a"]) });
    expect(qc.getQueryData(keys.sshAgent)).toBe(first);
    applyStateEvent(qc, { kind: "ssh_agent", ssh_agent: overview(["a", "b"]) });
    expect(qc.getQueryData<{ pending: unknown[] }>(keys.sshAgent)?.pending).toHaveLength(2);
  });
  it("marks the machine and log queries stale, and forgets them with the environment", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.sshAgentMachine("shop", "web"), {});
    qc.setQueryData(keys.sshAgentLog("shop"), { entries: [] });
    applyStateEvent(qc, { kind: "ssh_agent", ssh_agent: overview([]) });
    expect(qc.getQueryState(keys.sshAgentMachine("shop", "web"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.sshAgentLog("shop"))?.isInvalidated).toBe(true);
    applyStateEvent(qc, { kind: "environment_removed", name: "shop" });
    expect(qc.getQueryData(keys.sshAgentMachine("shop", "web"))).toBeUndefined();
    expect(qc.getQueryData(keys.sshAgentLog("shop"))).toBeUndefined();
  });
});

describe("the introspection event", () => {
  const overview = (n: number) =>
    ({
      enabled: true,
      spec_policy: "propose",
      max_scope: "environment",
      groups: [],
      never_grantable: [],
      machines: Array.from({ length: n }, (_, i) => ({ environment: "shop", machine: `m${i}` })),
    }) as never;

  it("puts the overview in the cache and keeps the object when it is said again", () => {
    const qc = new QueryClient();
    applyStateEvent(qc, { kind: "introspection", introspection: overview(1) });
    const first = qc.getQueryData(keys.introspection);
    expect(first).toBeTruthy();
    applyStateEvent(qc, { kind: "introspection", introspection: overview(1) });
    expect(qc.getQueryData(keys.introspection)).toBe(first);
    applyStateEvent(qc, { kind: "introspection", introspection: overview(2) });
    expect(qc.getQueryData<{ machines: unknown[] }>(keys.introspection)?.machines).toHaveLength(2);
  });
  it("marks the machines' queries stale, and forgets them with the environment", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.introspectionMachine("shop", "web"), {});
    qc.setQueryData(keys.introspectionLog("shop", "web"), { entries: [] });
    applyStateEvent(qc, { kind: "introspection", introspection: overview(0) });
    expect(qc.getQueryState(keys.introspectionMachine("shop", "web"))?.isInvalidated).toBe(true);
    applyStateEvent(qc, { kind: "environment_removed", name: "shop" });
    expect(qc.getQueryData(keys.introspectionMachine("shop", "web"))).toBeUndefined();
    expect(qc.getQueryData(keys.introspectionLog("shop", "web"))).toBeUndefined();
  });
});

describe("the change log's event", () => {
  it("makes every list of the log ask again, and no other query", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.changes({}), { entries: [] });
    qc.setQueryData(keys.changes({ environment: "shop", kind: "volume" }), { entries: [] });
    qc.setQueryData(keys.environments, []);
    applyStateEvent(qc, { kind: "changes", latest: "12" });
    expect(qc.getQueryState(keys.changes({}))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.changes({ environment: "shop", kind: "volume" }))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.environments)?.isInvalidated).toBe(false);
  });
});

describe("the volumes event", () => {
  const overview = (...names: string[]) =>
    ({ volumes: names.map((name) => ({ environment: "shop", name, kind: "shared" })), asks: [] }) as never;
  /** A page that shows a volume's snapshots: an observer that asks for them and counts the asks. */
  const watch = (qc: QueryClient, volume: string) => {
    let asked = 0;
    const o = new QueryObserver(qc, {
      queryKey: keys.volumeSnapshots("shop", volume),
      queryFn: async () => ++asked,
      staleTime: Infinity,
    });
    const off = o.subscribe(() => {});
    return { asked: () => asked, off };
  };
  const settle = () => new Promise((r) => setTimeout(r, 20));

  it("asks again for the snapshots of a volume that is still there", async () => {
    const qc = new QueryClient();
    const w = watch(qc, "data");
    await settle();
    expect(w.asked()).toBe(1);
    applyStateEvent(qc, { kind: "volumes", volumes: overview("data") });
    await settle();
    expect(w.asked()).toBe(2);
    w.off();
  });
  it("does not ask for the snapshots of a volume that the event no longer lists, though its card is still shown", async () => {
    const qc = new QueryClient();
    const w = watch(qc, "scratch");
    const other = watch(qc, "data");
    await settle();
    expect(w.asked()).toBe(1);
    qc.setQueryData(keys.volumesEnv("shop"), [{ name: "scratch" }, { name: "data" }]);
    applyStateEvent(qc, { kind: "volumes", volumes: overview("data") });
    await settle();
    expect(w.asked()).toBe(1);
    expect(qc.getQueryData(keys.volumeSnapshots("shop", "scratch"))).toBeUndefined();
    expect(other.asked()).toBe(2);
    w.off();
    other.off();
  });
  it("drops a gone volume's files the same way", async () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.volumeFiles("shop", "scratch"), { files: [] });
    applyStateEvent(qc, { kind: "volumes", volumes: overview("data") });
    expect(qc.getQueryData(keys.volumeFiles("shop", "scratch"))).toBeUndefined();
  });
});

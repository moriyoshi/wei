import { beforeEach, describe, expect, it } from "vitest";
import { QueryClient } from "@tanstack/solid-query";
import { applyStateEvent, fetchUnlessFed, setStreamLive } from "../src/api/state";
import { keys } from "../src/api/keys";
import type { Environment, Operation, StateEvent } from "../src/api/types";

const env = (name: string, busy = false): Environment =>
  ({
    name,
    spec_updated_at: "t",
    host_steps: [],
    machines: [{ name: "web", ...(busy ? { operation: "op1" } : {}) }],
  }) as unknown as Environment;
const op = (status: string): Operation =>
  ({ id: "op1", action: "provision", status, environment: "shop", created_at: "t" }) as unknown as Operation;
const snapshot = (envs: Environment[], ops: Operation[] = []) =>
  ({ kind: "snapshot", server: {}, environments: envs, operations: ops }) as unknown as StateEvent;
const envEvent = (e: Environment) => ({ kind: "environment", environment: e }) as unknown as StateEvent;
const opEvent = (o: Operation) => ({ kind: "operation", operation: o }) as unknown as StateEvent;

/** A request that is answered when the test says so. */
function slowFetch<T>() {
  let answer!: (v: T) => void;
  const promise = new Promise<T>((r) => (answer = r));
  return { promise, answer };
}

beforeEach(() => setStreamLive(true));

describe("a list that is fetched while the state stream feeds it", () => {
  it("keeps what the stream said when the older answer arrives after it", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Environment[]>();
    const fetching = fetchUnlessFed(qc, keys.environments, () => f.promise);
    applyStateEvent(qc, snapshot([env("shop", true)]));
    applyStateEvent(qc, envEvent(env("shop", false))); // the operation ended while the request was on its way
    f.answer([env("shop", true)]); // served before it ended, arrives after
    expect((await fetching)[0]!.machines[0]!.operation).toBeUndefined();
  });

  it("uses the answer when the stream said nothing meanwhile, and when there is no data yet (the first load)", async () => {
    const qc = new QueryClient();
    expect(qc.getQueryData(keys.environments)).toBeUndefined();
    const got = await fetchUnlessFed(qc, keys.environments, async () => [env("shop", true)]);
    expect(got[0]!.machines[0]!.operation).toBe("op1");
  });

  it("uses the answer when the cache is still empty although the count changed", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Environment[]>();
    const fetching = fetchUnlessFed(qc, keys.environments, () => f.promise);
    applyStateEvent(qc, { kind: "environment_removed", name: "gone" } as unknown as StateEvent); // sets an empty list
    qc.removeQueries({ queryKey: keys.environments });
    f.answer([env("shop")]);
    expect((await fetching).map((e) => e.name)).toEqual(["shop"]);
  });

  it("the answer wins when the stream is down at that moment (events may have been missed), and the reconnect's snapshot settles it", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Environment[]>();
    const fetching = fetchUnlessFed(qc, keys.environments, () => f.promise);
    applyStateEvent(qc, snapshot([env("shop", true)]));
    setStreamLive(false); // the connection dropped; the end of the operation was never delivered
    f.answer([env("shop", false), env("blog")]);
    const got = await fetching;
    expect(got.map((e) => e.name)).toEqual(["shop", "blog"]);
    qc.setQueryData(keys.environments, got);
    setStreamLive(true);
    applyStateEvent(qc, snapshot([env("shop", false), env("blog")])); // the reconnect
    expect(qc.getQueryData<Environment[]>(keys.environments)!.map((e) => e.name)).toEqual(["blog", "shop"]);
  });

  it("an event about one environment does not lose another that only the answer has: the stream delivers it next, and it is never lost", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Environment[]>();
    const fetching = fetchUnlessFed(qc, keys.environments, () => f.promise);
    applyStateEvent(qc, snapshot([env("a")]));
    applyStateEvent(qc, envEvent(env("a", true)));
    f.answer([env("a", true), env("b")]); // b was made after the snapshot: its own event is on the way
    qc.setQueryData(keys.environments, await fetching);
    applyStateEvent(qc, envEvent(env("b")));
    expect(qc.getQueryData<Environment[]>(keys.environments)!.map((e) => e.name)).toEqual(["a", "b"]);
  });

  it("a steady flow of events does not keep a fetch from landing, and a fetch after the flow gets its own answer", async () => {
    const qc = new QueryClient();
    applyStateEvent(qc, snapshot([env("shop", true)]));
    const f = slowFetch<Environment[]>();
    const fetching = qc.fetchQuery({
      queryKey: keys.environments,
      staleTime: 0,
      queryFn: () => fetchUnlessFed(qc, keys.environments, () => f.promise),
    });
    for (let i = 0; i < 300; i++) applyStateEvent(qc, envEvent(env("shop", i < 299)));
    f.answer([env("shop", true)]);
    expect((await fetching)[0]!.machines[0]!.operation).toBeUndefined(); // it landed, with what the stream left
    const later = await fetchUnlessFed(qc, keys.environments, async () => [env("shop", true), env("new")]);
    expect(later.map((e) => e.name)).toEqual(["shop", "new"]); // nothing fed it meanwhile
  });

  it("does the same for the running operations", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Operation[]>();
    const fetching = fetchUnlessFed(qc, keys.runningOps, () => f.promise);
    applyStateEvent(qc, opEvent(op("cancelled")));
    f.answer([op("running")]);
    expect(await fetching).toEqual([]);
  });

  it("does the same for one operation's own page", async () => {
    const qc = new QueryClient();
    const f = slowFetch<Operation>();
    const fetching = fetchUnlessFed(qc, keys.operation("op1"), () => f.promise);
    applyStateEvent(qc, opEvent(op("succeeded")));
    f.answer(op("running"));
    expect((await fetching).status).toBe("succeeded");
  });
});

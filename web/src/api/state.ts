import type { QueryClient } from "@tanstack/solid-query";
import type { Environment, Operation, StateEvent } from "./types";
import { keys } from "./keys";

function byName(a: { name: string }, b: { name: string }) {
  return a.name.localeCompare(b.name);
}

export interface ApplyResult {
  /** An operation that just left `running`. */
  finished?: Operation;
}

/** Feeds one /events message into the query cache. */
export function applyStateEvent(qc: QueryClient, ev: StateEvent): ApplyResult {
  switch (ev.kind) {
    case "snapshot":
      noteFed(keys.environments);
      noteFed(keys.runningOps);
      qc.setQueryData(keys.server, ev.server);
      qc.setQueryData(keys.environments, [...ev.environments].sort(byName));
      qc.setQueryData(keys.runningOps, ev.operations);
      // Operations may have ended while the stream was down.
      void qc.invalidateQueries({ queryKey: ["snapshots"] });
      void qc.invalidateQueries({ queryKey: ["env-snapshots"] });
      return {};
    case "environment":
      noteFed(keys.environments);
      qc.setQueryData<Environment[]>(keys.environments, (old = []) => {
        // The same state again (the daemon may say it more than once) changes nothing: the list and its objects stay, so that the
        // rows and cards that show them are not made anew, which would take the link under a person's pointer out of the page.
        const had = old.find((e) => e.name === ev.environment.name);
        if (had && JSON.stringify(had) === JSON.stringify(ev.environment)) return old;
        return [...old.filter((e) => e.name !== ev.environment.name), ev.environment].sort(byName);
      });
      return {};
    case "environment_removed":
      noteFed(keys.environments);
      qc.setQueryData<Environment[]>(keys.environments, (old = []) => old.filter((e) => e.name !== ev.name));
      // Nothing of a forgotten environment can be fetched any more, and asking would only fail.
      for (const queryKey of [
        keys.spec(ev.name),
        keys.envSnapshots(ev.name),
        ["snapshots", ev.name],
        ["ssh", ev.name],
      ]) {
        void qc.cancelQueries({ queryKey });
        qc.removeQueries({ queryKey });
      }
      return {};
    case "server":
      qc.setQueryData(keys.server, ev.server);
      return {};
    case "boxes":
      void qc.invalidateQueries({ queryKey: keys.boxes });
      return {};
    case "tailnet":
      noteFed(keys.tailnet);
      qc.setQueryData(keys.tailnet, ev.tailnet);
      return {};
    case "operation": {
      const op = ev.operation;
      noteFed(keys.runningOps);
      const wasRunning = (qc.getQueryData<Operation[]>(keys.runningOps) ?? []).some((o) => o.id === op.id);
      qc.setQueryData<Operation[]>(keys.runningOps, (old = []) => {
        const rest = old.filter((o) => o.id !== op.id);
        return op.status === "running" ? [op, ...rest] : rest;
      });
      noteFed(keys.operation(op.id));
      qc.setQueryData(keys.operation(op.id), op);
      void qc.invalidateQueries({ queryKey: ["operations", "recent"] });
      if (op.status === "running") return {};
      const known = qc.getQueryData<Environment[]>(keys.environments);
      const forgotten = !!known && !known.some((e) => e.name === op.environment);
      if ((op.action.startsWith("snapshot_") || op.action === "destroy") && !forgotten && op.environment) {
        // Environment-wide operations touch several machines, so refresh every list of the environment.
        void qc.invalidateQueries({ queryKey: ["snapshots", op.environment] });
        void qc.invalidateQueries({ queryKey: keys.envSnapshots(op.environment) });
      }
      if (op.action.startsWith("box_")) void qc.invalidateQueries({ queryKey: keys.boxes });
      return wasRunning ? { finished: op } : {};
    }
  }
}

// A list that is fetched while the state stream feeds it must not be overwritten by the older answer: the request may have
// been answered before an event the stream then delivered (an operation ended, a machine was removed), and arrive after it.
// The page would show the old state until a reload (a form locked by an operation that ended). So the stream counts what it
// puts into a list, and a fetch that finds the count changed returns what the stream left there instead of its own answer.
//
// Why that loses nothing the answer has: every connection of the stream starts with a `snapshot` of the whole state, and what
// happens after it comes as events, in order, until the connection ends. What the answer knows and the cache does not is
// therefore either in the snapshot, or still on its way as an event that is applied when it arrives (a machine made between
// the snapshot and the answer shows up a moment later, never not at all). If the stream is down when the answer arrives,
// events may have been missed, so the answer wins; the reconnect's snapshot follows and settles it. A steady flow of events
// does not keep a fetch from landing: the fetch always ends, with the stream's data, which is at least as new.
const fed = new Map<string, number>();
const feedKey = (key: readonly unknown[]) => JSON.stringify(key);
let streamLive = false;
/** Told by the stream's keeper: the stream is connected and delivering. */
export function setStreamLive(live: boolean) {
  streamLive = live;
}
function noteFed(key: readonly unknown[]) {
  const k = feedKey(key);
  fed.set(k, (fed.get(k) ?? 0) + 1);
}
export async function fetchUnlessFed<T>(
  qc: QueryClient,
  key: readonly unknown[],
  fetcher: () => Promise<T>,
): Promise<T> {
  const before = fed.get(feedKey(key)) ?? 0;
  const answer = await fetcher();
  if ((fed.get(feedKey(key)) ?? 0) === before || !streamLive) return answer;
  return qc.getQueryData<T>(key) ?? answer;
}

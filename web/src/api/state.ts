import type { QueryClient } from "@tanstack/solid-query";
import type {
  EgressOverview,
  Environment,
  IntrospectionOverview,
  PluginsOverview,
  Operation,
  SSHAgentOverview,
  StateEvent,
  Volume,
  VolumesOverview,
} from "./types";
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
        keys.egressEnv(ev.name),
        ["ssh-agent-machine", ev.name],
        keys.sshAgentLog(ev.name),
        ["introspection-machine", ev.name],
        ["introspection-log", ev.name],
        keys.volumesEnv(ev.name),
        ["volume-files", ev.name],
        ["volume-snapshots", ev.name],
        ["machine-volumes", ev.name],
        ["machine-usb", ev.name],
        ["gossip", ev.name],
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
      // Which boxes of the catalog are built follows the boxes.
      void qc.invalidateQueries({ queryKey: keys.boxCatalog });
      return {};
    case "tailnet":
      noteFed(keys.tailnet);
      qc.setQueryData(keys.tailnet, ev.tailnet);
      return {};
    case "egress":
      // The overview is the event's own payload (the questions that wait, the daemon's settings). What it does not carry (an
      // environment's rules, machines and log) is asked for again, but only by what is open: a question that was decided
      // changes the rules, and a machine's state changes the chips.
      noteFed(keys.egress);
      // The same questions again change nothing, so the cards (and a person's pointer on one) stay as they are.
      qc.setQueryData<EgressOverview>(keys.egress, (old) =>
        old && JSON.stringify(old) === JSON.stringify(ev.egress) ? old : ev.egress,
      );
      void qc.invalidateQueries({ queryKey: ["egress-env"] });
      return {};
    case "ssh_agent":
      // The overview is the event's own payload: every signature that waits (and those answered in the last ten minutes), and the daemon's
      // settings. What it does not carry (a machine's policy and counters, the log with the grants that were made) is asked for again, but
      // only by what is open: an answer changes the log, a policy that changed ends the grants.
      noteFed(keys.sshAgent);
      // The same questions again change nothing, so the cards (and a person's pointer on one) stay as they are.
      qc.setQueryData<SSHAgentOverview>(keys.sshAgent, (old) =>
        old && JSON.stringify(old) === JSON.stringify(ev.ssh_agent) ? old : ev.ssh_agent,
      );
      void qc.invalidateQueries({ queryKey: ["ssh-agent-machine"] });
      void qc.invalidateQueries({ queryKey: ["ssh-agent-log"] });
      return {};
    case "introspection":
      // The overview is the event's own payload (the table of what can be granted, and a line for each machine that has an endpoint, a
      // grant or a proposal). A machine's own page asks again for what the line does not carry: its grants and proposals.
      noteFed(keys.introspection);
      qc.setQueryData<IntrospectionOverview>(keys.introspection, (old) =>
        old && JSON.stringify(old) === JSON.stringify(ev.introspection) ? old : ev.introspection,
      );
      void qc.invalidateQueries({ queryKey: ["introspection-machine"] });
      return {};
    case "volumes": {
      // The overview is every environment's volumes (their keys and sizes, never a secret's value) and how each stands on each machine.
      // Each environment page that has asked is fed from it; one that has no volumes any more is emptied. What the event does not carry
      // (a config file's contents, the audit, a machine's own list) is asked for again, but only by what is open.
      noteFed(keys.volumesOverview);
      // The same cards again change nothing, so a person's pointer on one stays where it is.
      qc.setQueryData<VolumesOverview>(keys.volumesOverview, (old) =>
        old && JSON.stringify(old) === JSON.stringify(ev.volumes) ? old : ev.volumes,
      );
      const byEnv = new Map<string, Volume[]>();
      for (const v of ev.volumes.volumes) byEnv.set(v.environment, [...(byEnv.get(v.environment) ?? []), v]);
      for (const q of qc.getQueryCache().findAll({ queryKey: ["volumes-env"] })) {
        const env = String(q.queryKey[1]);
        const next = byEnv.get(env) ?? [];
        noteFed(keys.volumesEnv(env));
        qc.setQueryData<Volume[]>(keys.volumesEnv(env), (old) =>
          old && JSON.stringify(old) === JSON.stringify(next) ? old : next,
        );
      }
      // A volume that the event no longer lists is gone: what the page asked of it (files, snapshots) is dropped, not asked again. The
      // card that shows it is still mounted when this runs (the list above is only now handed to it), so an invalidation would send
      // the request at once and get a 404 for a volume that was deleted.
      const listed = (env: string, volume: string) => (byEnv.get(env) ?? []).some((v) => v.name === volume);
      for (const prefix of ["volume-files", "volume-snapshots"]) {
        for (const q of qc.getQueryCache().findAll({ queryKey: [prefix] })) {
          const [, env, volume] = q.queryKey as [string, string, string];
          if (listed(env, volume)) {
            void qc.invalidateQueries({ queryKey: q.queryKey, exact: true });
          } else {
            void qc.cancelQueries({ queryKey: q.queryKey, exact: true });
            qc.removeQueries({ queryKey: q.queryKey, exact: true });
          }
        }
      }
      void qc.invalidateQueries({ queryKey: ["machine-volumes"] });
      return {};
    }
    case "plugins":
      // The event carries the enabled plugins only; a page that lists the environment's plugins (the off ones too) asks again.
      void qc.invalidateQueries({ queryKey: ["plugins-env"] });
      // Which environments have a package on is in the list of packages.
      void qc.invalidateQueries({ queryKey: keys.pluginPackages });
      // The overview (the plugins that Vagrantfiles propose and wait for a person) is the event's own payload.
      noteFed(keys.pluginsOverview);
      qc.setQueryData<PluginsOverview>(keys.pluginsOverview, (old) =>
        old && JSON.stringify(old) === JSON.stringify(ev.plugins) ? old : ev.plugins,
      );
      // The certificate manager is a plugin: its overview (state, authority) follows.
      void qc.invalidateQueries({ queryKey: ["egress-env"], predicate: (q) => q.queryKey[2] === "certs" });
      return {};
    case "changes":
      // The change log has a new entry (an operation started or ended, a volume or a rule changed): every list of it asks again.
      void qc.invalidateQueries({ queryKey: ["changes"] });
      // A push that asks for a person, a remote that was fetched or changed, is a line of the change log: the Gossip lists ask again (the plugin's own status
      // is not in the log, and a person refreshes it).
      void qc.invalidateQueries({
        queryKey: ["gossip"],
        predicate: (q) => q.queryKey[2] === "pushes" || q.queryKey[2] === "remotes",
      });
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
        void qc.invalidateQueries({
          queryKey: keys.envSnapshots(op.environment),
        });
      }
      if (op.action.startsWith("box_")) {
        void qc.invalidateQueries({ queryKey: keys.boxes });
        void qc.invalidateQueries({ queryKey: keys.boxCatalog });
      }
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

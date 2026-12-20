import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { usePluginsOverview } from "./plugins";
import { useQuery } from "./query";
import { waitingPushes } from "../lib/gossip";
import { session } from "./session";
import type {
  GossipCredentialRequest,
  GossipDiff,
  GossipFetchResult,
  GossipLog,
  GossipPolicyDecision,
  GossipPolicyQuery,
  GossipPush,
  GossipPushDecision,
  GossipPushes,
  GossipPushRequest,
  GossipRemote,
  GossipRemoteSpec,
  GossipRemoteUpdate,
  GossipRemotes,
  GossipStatus,
} from "./types";

const enc = encodeURIComponent;
const base = (env: string) => `/environments/${enc(env)}/gossip`;
const remoteBase = (env: string, name: string) => `${base(env)}/remotes/${enc(name)}`;

/**
 * The plugin's own endpoints (status, log, diff), reached with the plugin call route as the person: the daemon applies the manifest, so a plugin
 * that is off is `409 plugin_off`. The answer is the plugin's, with the status it gave: an error of the plugin's own (`404`: no such ref) is thrown as
 * an `ApiError` with its words.
 */
async function pluginGet<T>(env: string, path: string, signal?: AbortSignal): Promise<T> {
  const res = await api<{ status: number; body?: string }>("POST", `/environments/${enc(env)}/plugins/gossip/:call`, {
    body: { method: "GET", path },
    signal,
  });
  let body: unknown;
  try {
    body = JSON.parse(res.body ?? "");
  } catch {
    body = undefined;
  }
  if (res.status !== 200) {
    const why = (body as { error?: string } | undefined)?.error;
    throw new ApiError(res.status, `Gossip says: ${why || `status ${res.status}`}`);
  }
  if (body === undefined) throw new ApiError(502, "Gossip's answer can't be read.");
  return body as T;
}

/** The repository's status: every machine's branches, and the certificate and the mount. Asked again when a person opens the section or presses Refresh. */
export function useGossipStatus(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.gossipStatus(env()),
    queryFn: ({ signal }) => pluginGet<GossipStatus>(env(), "/v1/status", signal),
    staleTime: 10_000,
    refetchInterval: 20_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** The commits of one branch of one machine (the plugin's `log`), asked for when a row is opened. */
export function useGossipLog(env: () => string, machine: () => string | undefined, ref: () => string | undefined) {
  return useQuery(() => ({
    queryKey: keys.gossipLog(env(), machine() ?? "", ref() ?? ""),
    queryFn: ({ signal }) =>
      pluginGet<GossipLog>(
        env(),
        `/v1/log?${new URLSearchParams({ machine: machine()!, ref: ref()!, limit: "30" })}`,
        signal,
      ),
    staleTime: 10_000,
    retry: false,
    enabled: session.auth().signedIn && !!machine() && !!ref(),
  }));
}

/** What a branch changes (the plugin's `diff`, cut by the plugin at its limit). */
export function useGossipDiff(env: () => string, machine: () => string | undefined, ref: () => string | undefined) {
  return useQuery(() => ({
    queryKey: keys.gossipDiff(env(), machine() ?? "", ref() ?? ""),
    queryFn: ({ signal }) =>
      pluginGet<GossipDiff>(env(), `/v1/diff?${new URLSearchParams({ machine: machine()!, ref: ref()! })}`, signal),
    staleTime: 10_000,
    retry: false,
    enabled: session.auth().signedIn && !!machine() && !!ref(),
  }));
}

/** The remotes of the environment, and the proposals of its Vagrantfile. The state stream's `changes` event refreshes them. */
export function useGossipRemotes(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.gossipRemotes(env()),
    queryFn: ({ signal }) => api<GossipRemotes>("GET", `${base(env())}/remotes`, { signal }),
    staleTime: 10_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** The pushes of the environment (the last 200) and how many cards wait. The `changes` event refreshes them: a card is asked for in the change log. */
export function useGossipPushes(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.gossipPushes(env()),
    queryFn: ({ signal }) => api<GossipPushes>("GET", `${base(env())}/pushes`, { signal }),
    staleTime: 10_000,
    refetchInterval: 30_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/**
 * The pushes that wait, in every environment that has Gossip on, for the tray: one query that asks each environment (the page of an environment
 * keeps its own list). A change of the log, or an answer given in this window, asks again; a failing environment shows nothing, so that one
 * environment that is down does not take the cards of the others away.
 */
export function useWaitingPushes(): (() => { env: string; push: GossipPush }[]) & { ready: () => boolean } {
  const envs = useGossipEnvironments();
  const q = useQuery(() => ({
    queryKey: keys.gossipWaiting(envs()),
    queryFn: async ({ signal }) => {
      const lists = await Promise.all(
        envs().map(async (env) => {
          try {
            const r = await api<GossipPushes>("GET", `${base(env)}/pushes`, { signal });
            return waitingPushes(r.pushes).map((push) => ({ env, push }));
          } catch {
            return [];
          }
        }),
      );
      return lists.flat();
    },
    staleTime: 10_000,
    refetchInterval: 30_000,
    retry: false,
    // The list of environments changes the key: what was known stays until the new answer comes, so that a card is not "new" again.
    placeholderData: (prev) => prev,
    enabled: session.auth().signedIn && envs().length > 0,
  }));
  const list = () => (envs().length > 0 ? (q.data ?? []) : []);
  /** True once the list is the daemon's answer (nothing is "new" in what was there before the window looked, and an empty list is not an answer). */
  const ready = () => envs().length === 0 || (q.isSuccess && !q.isPlaceholderData);
  return Object.assign(list, { ready });
}

export const addGossipRemote = (env: string, body: GossipRemoteSpec) =>
  api<GossipRemote>("POST", `${base(env)}/remotes`, { body });
export const setGossipRemote = (env: string, name: string, body: GossipRemoteUpdate) =>
  api<GossipRemote>("PUT", remoteBase(env, name), { body });
export const deleteGossipRemote = (env: string, name: string) => api<unknown>("DELETE", remoteBase(env, name));
export const setGossipCredential = (env: string, name: string, body: GossipCredentialRequest) =>
  api<GossipRemote>("PUT", `${remoteBase(env, name)}/credential`, { body });
export const deleteGossipCredential = (env: string, name: string) =>
  api<GossipRemote>("DELETE", `${remoteBase(env, name)}/credential`);
export const fetchGossipRemote = (env: string, name: string) =>
  api<GossipFetchResult>("POST", `${remoteBase(env, name)}/fetch`);
export const evaluateGossipPolicy = (env: string, name: string, body: GossipPolicyQuery) =>
  api<GossipPolicyDecision>("POST", `${remoteBase(env, name)}/policy`, { body });
export const confirmGossipProposal = (env: string, name: string, digest: string) =>
  api<GossipRemote>("POST", `${base(env)}/remotes/proposals/${enc(name)}`, { body: { digest } });
export const declineGossipProposal = (env: string, name: string) =>
  api<unknown>("DELETE", `${base(env)}/remotes/proposals/${enc(name)}`);
export const requestGossipPush = (env: string, body: GossipPushRequest) =>
  api<GossipPush>("POST", `${base(env)}/pushes`, { body });
export const decideGossipPush = (env: string, id: string, body: GossipPushDecision) =>
  api<GossipPush>("POST", `${base(env)}/pushes/${enc(id)}/decision`, { body });

/** What a change of the remotes or the pushes makes stale (the plugin's status too: a fetch changes the upstream's refs). */
export function useRefreshGossip() {
  const qc = useQueryClient();
  return (env: string) =>
    qc.invalidateQueries({
      queryKey: ["gossip"],
      predicate: (q) => q.queryKey[1] === env || q.queryKey[1] === "",
    });
}

/** Another window answered the card first (`409 gossip_push_not_waiting`). */
export const isNotWaiting = (e: unknown) => e instanceof ApiError && e.code === "gossip_push_not_waiting";
/** Gossip is not turned on in the environment (`409 plugin_off`). */
export const isGossipOff = (e: unknown) => e instanceof ApiError && e.code === "plugin_off";

/** The environments where Gossip is turned on (the plugins overview lists the enabled ones). The Gossip tab and the tray are of these and no others. */
export function useGossipEnvironments(): () => string[] {
  const overview = usePluginsOverview();
  return () =>
    (overview.data?.environments ?? [])
      .filter((e) => e.plugins.some((x) => x.name === "gossip" && x.enabled))
      .map((e) => e.environment);
}

/** True once the plugins overview has come and says Gossip is on in the environment. */
export function useGossipOn(env: () => string): () => boolean {
  const on = useGossipEnvironments();
  return () => on().includes(env());
}

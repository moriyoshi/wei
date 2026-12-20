import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  EgressCA,
  EgressDecision,
  EgressDecisionResult,
  EgressEnvironment,
  EgressForgotten,
  EgressInspectionSettings,
  EgressLog,
  EgressMachine,
  EgressOverview,
  EgressRule,
  EgressRuleRequest,
} from "./types";

const enc = encodeURIComponent;
const base = (env: string) => `/environments/${enc(env)}/egress`;

/** The overview (the feature's settings and every question that waits): the state stream feeds it, the request fills the first paint. */
export function useEgress() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.egress,
    queryFn: ({ signal }) => fetchUnlessFed(qc, keys.egress, () => api<EgressOverview>("GET", "/egress", { signal })),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** One environment's rules, questions and machines. The state stream says when it changed (see `applyStateEvent`). */
export function useEnvEgress(env: () => string) {
  return useQuery(() => ({
    queryKey: keys.egressEnv(env()),
    queryFn: ({ signal }) => api<EgressEnvironment>("GET", base(env()), { signal }),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** The audit lines the daemon keeps in memory, oldest first. Connections that are allowed raise no event, so this also polls. */
export function useEgressLog(env: () => string) {
  return useQuery(() => ({
    queryKey: keys.egressLog(env()),
    queryFn: ({ signal }) =>
      api<EgressLog>("GET", `${base(env())}/log`, {
        signal,
        query: { limit: 200 },
      }),
    staleTime: 5_000,
    refetchInterval: 10_000,
    enabled: session.auth().signedIn,
  }));
}

export const decideEgress = (env: string, id: string, body: EgressDecision) =>
  api<EgressDecisionResult>("POST", `${base(env)}/pending/${enc(id)}`, {
    body,
  });

export const addEgressRule = (env: string, body: EgressRuleRequest) =>
  api<EgressRule>("POST", `${base(env)}/rules`, { body });
export const updateEgressRule = (env: string, id: string, body: EgressRuleRequest) =>
  api<EgressRule>("PATCH", `${base(env)}/rules/${enc(id)}`, { body });
export const deleteEgressRule = (env: string, id: string) => api<unknown>("DELETE", `${base(env)}/rules/${enc(id)}`);
/**
 * A plugin's rules have routes of their own (`/plugins/{plugin}/egress/rules`): an environment's rule never reaches a plugin, and a destination
 * the plugin's manifest does not declare is refused (`400` `egress_not_declared`, naming `/host`).
 */
const pluginBase = (env: string, plugin: string) => `/environments/${enc(env)}/plugins/${enc(plugin)}/egress`;
export const addPluginEgressRule = (env: string, plugin: string, body: EgressRuleRequest) =>
  api<EgressRule>("POST", `${pluginBase(env, plugin)}/rules`, { body });
export const updatePluginEgressRule = (env: string, plugin: string, id: string, body: EgressRuleRequest) =>
  api<EgressRule>("PATCH", `${pluginBase(env, plugin)}/rules/${enc(id)}`, {
    body,
  });
export const deletePluginEgressRule = (env: string, plugin: string, id: string) =>
  api<unknown>("DELETE", `${pluginBase(env, plugin)}/rules/${enc(id)}`);
/** Removes every rule of the environment that a person made (the Vagrantfile's stay): one request, and the answer says how many. */
export const forgetEgressRules = (env: string) => api<EgressForgotten>("POST", `${base(env)}/forget`);
/** Makes the environment's CA again (a new key and certificate); the answer is the new one, without its key. */
export const rotateEgressCA = (env: string) => api<EgressCA>("POST", `${base(env)}/ca/rotate`);
/**
 * Whether the environment keeps carrying the names the host already has a certificate for while its certificate manager is not running (the
 * default), or refuses every inspected connection then (strict). Only a person decides it.
 */
export const setEgressInspection = (env: string, serveCachedLeaves: boolean) =>
  api<EgressInspectionSettings>("PUT", `${base(env)}/inspection`, {
    body: { serve_cached_leaves: serveCachedLeaves },
  });
export const adoptEgressRules = (env: string) => api<{ adopted: number }>("POST", `${base(env)}/adopt`);
export const unmuteMachineEgress = (env: string, machine: string) =>
  api<EgressMachine>("POST", `/environments/${enc(env)}/machines/${enc(machine)}/egress/unmute`);

/** Another window answered first (`409 already_decided`). */
export const isAlreadyDecided = (e: unknown) =>
  e instanceof ApiError && e.status === 409 && e.code === "already_decided";
/** The feature is off in the daemon's configuration (`409 egress_off`). */
export const isEgressOff = (e: unknown) => e instanceof ApiError && e.code === "egress_off";

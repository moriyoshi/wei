import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  IntrospectionGrant,
  IntrospectionLog,
  IntrospectionMachine,
  IntrospectionOverview,
  IntrospectionScope,
} from "./types";

const enc = encodeURIComponent;
const machinePath = (env: string, machine: string) =>
  `/environments/${enc(env)}/machines/${enc(machine)}/introspection`;

/** The overview (the table of what can be granted, and the machines that have an endpoint, a grant or a proposal): the state stream feeds it. */
export function useIntrospection() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.introspection,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.introspection, () => api<IntrospectionOverview>("GET", "/introspection", { signal })),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** One machine's endpoint, grants and proposals. The state stream says when it changed; the counters move without an event, so it also asks now and then. */
export function useMachineIntrospection(env: () => string, machine: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.introspectionMachine(env(), machine()),
    queryFn: ({ signal }) =>
      api<IntrospectionMachine>("GET", machinePath(env(), machine()), {
        signal,
      }),
    staleTime: 5_000,
    refetchInterval: 15_000,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** The calls the machine's AI agent made (the daemon keeps the last ones in memory), oldest first. Calls raise no event, so this polls. */
export function useIntrospectionLog(env: () => string, machine: () => string, enabled: () => boolean) {
  return useQuery(() => ({
    queryKey: keys.introspectionLog(env(), machine()),
    queryFn: ({ signal }) =>
      api<IntrospectionLog>("GET", "/introspection/log", {
        signal,
        query: { environment: env(), machine: machine(), limit: 50 },
      }),
    staleTime: 5_000,
    refetchInterval: 10_000,
    enabled: session.auth().signedIn && enabled(),
  }));
}

export const grantIntrospection = (env: string, machine: string, body: IntrospectionGrant) =>
  api<IntrospectionMachine>("POST", `${machinePath(env, machine)}/grants`, {
    body,
  });
export const revokeIntrospection = (env: string, machine: string, tool: string, scope?: IntrospectionScope) =>
  api<IntrospectionMachine>("DELETE", `${machinePath(env, machine)}/grants`, {
    query: { tool, scope },
  });
export const decideProposals = (env: string, machine: string, decision: "adopt" | "decline", id?: string) =>
  api<IntrospectionMachine>("POST", `${machinePath(env, machine)}/proposals`, {
    body: { decision, ...(id ? { id } : {}) },
  });
/** `null` goes back to what the Vagrantfile says. */
export const setIntrospectionEndpoint = (env: string, machine: string, enabled: boolean | null) =>
  api<IntrospectionMachine>("PUT", machinePath(env, machine), {
    body: { enabled },
  });

/** The daemon's feature is off (`409 introspection_off`). */
export const isIntrospectionOff = (e: unknown) => e instanceof ApiError && e.code === "introspection_off";
/** The daemon's caps do not allow the grant (`409 introspection_cap`). */
export const isIntrospectionCap = (e: unknown) => e instanceof ApiError && e.code === "introspection_cap";

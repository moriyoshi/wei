import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  SSHAgentAsked,
  SSHAgentDecision,
  SSHAgentLog,
  SSHAgentMachine,
  SSHAgentOverview,
  SSHAgentPolicy,
} from "./types";

const enc = encodeURIComponent;
const machinePath = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}/ssh-agent`;

/** The overview (the daemon's settings and every signature that waits): the state stream feeds it, the request fills the first paint. */
export function useSSHAgent() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.sshAgent,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.sshAgent, () => api<SSHAgentOverview>("GET", "/ssh-agent", { signal })),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/**
 * One machine's forwarding: the effective policy, whose it is, what its entries resolved to, and the counters. The counters change without
 * an event (a signature that needed no question), so this asks again now and then while it is on a page.
 */
export function useMachineSSHAgent(env: () => string, machine: () => string) {
  return useQuery(() => ({
    queryKey: keys.sshAgentMachine(env(), machine()),
    queryFn: ({ signal }) => api<SSHAgentMachine>("GET", machinePath(env(), machine()), { signal }),
    staleTime: 5_000,
    refetchInterval: 15_000,
    enabled: session.auth().signedIn,
  }));
}

/** The audit lines the daemon keeps in memory for the environment (the last 200), oldest first. */
export function useSSHAgentLog(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.sshAgentLog(env()),
    queryFn: ({ signal }) =>
      api<SSHAgentLog>("GET", `/environments/${enc(env())}/ssh-agent/log`, {
        signal,
      }),
    staleTime: 5_000,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** A person's policy for the machine. It wins over the Vagrantfile's until `resetSSHAgent`. */
export const putSSHAgent = (env: string, machine: string, body: SSHAgentPolicy) =>
  api<SSHAgentMachine>("PUT", machinePath(env, machine), { body });
/** Back to the Vagrantfile's policy (or none). */
export const resetSSHAgent = (env: string, machine: string) =>
  api<SSHAgentMachine>("DELETE", machinePath(env, machine));
export const decideSSHAgent = (env: string, id: string, body: SSHAgentDecision) =>
  api<SSHAgentAsked>("POST", `/environments/${enc(env)}/ssh-agent/pending/${enc(id)}`, { body });

/** Another window answered first (`409 already_decided`). */
export const isAlreadyDecided = (e: unknown) =>
  e instanceof ApiError && e.status === 409 && e.code === "already_decided";
/** The feature is off in the daemon's configuration (`409 ssh_agent_off`). */
export const isSSHAgentOff = (e: unknown) => e instanceof ApiError && e.code === "ssh_agent_off";

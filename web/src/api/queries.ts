import { createMemo } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { useQuery } from "./query";
import { fetchUnlessFed } from "./state";
import { api } from "./client";
import { keys } from "./keys";
import { listMcpScreens, listMcpTokens, listTerminalSessions } from "./ai";
import { listKeyboardLayouts, listScreens } from "./screens";
import { session } from "./session";
import type {
  Box,
  Environment,
  EnvironmentSpec,
  Machine,
  Operation,
  EnvironmentSnapshot,
  Server,
  Snapshot,
  SSHConfig,
  SSHKey,
} from "./types";

const enc = encodeURIComponent;
const signedIn = () => session.auth().signedIn;

/** Environments are fed by the state stream; the request only fills the first paint. */
export function useEnvironments() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.environments,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.environments, () => api<Environment[]>("GET", "/environments", { signal })),
    staleTime: Infinity,
    enabled: signedIn(),
  }));
}

export function useRunningOps() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.runningOps,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.runningOps, () =>
        api<Operation[]>("GET", "/operations", {
          signal,
          query: { limit: 100 },
        }).then((l) => l.filter((o) => o.status === "running")),
      ),
    staleTime: Infinity,
    enabled: signedIn(),
  }));
}

export function useEnvironment(name: () => string) {
  const q = useEnvironments();
  const env = createMemo(() => q.data?.find((e) => e.name === name()));
  return { query: q, env };
}

export function useMachine(envName: () => string, machine: () => string) {
  const { query, env } = useEnvironment(envName);
  const m = createMemo<Machine | undefined>(() => env()?.machines.find((x) => x.name === machine()));
  return { query, env, machine: m };
}

/** Server info (host metrics, `incus_ready`). The /events stream keeps it current; nothing polls. */
export function useServer() {
  return useQuery(() => ({
    queryKey: keys.server,
    queryFn: ({ signal }) => api<Server>("GET", "/", { signal }),
    // Never fetched on its own: the first /events message carries it.
    enabled: false,
  }));
}

export function useBoxes() {
  return useQuery(() => ({
    queryKey: keys.boxes,
    queryFn: ({ signal }) => api<Box[]>("GET", "/boxes", { signal }),
    staleTime: Infinity,
    enabled: signedIn(),
  }));
}

export function useSnapshots(env: () => string, machine: () => string) {
  return useQuery(() => ({
    queryKey: keys.snapshots(env(), machine()),
    queryFn: ({ signal }) =>
      api<Snapshot[]>("GET", `/environments/${enc(env())}/machines/${enc(machine())}/snapshots`, { signal }),
    staleTime: 30_000,
    enabled: signedIn(),
  }));
}

/** Snapshots of every machine, grouped by name. Refreshed when a snapshot operation ends. */
export function useEnvironmentSnapshots(env: () => string) {
  return useQuery(() => ({
    queryKey: keys.envSnapshots(env()),
    queryFn: ({ signal }) => api<EnvironmentSnapshot[]>("GET", `/environments/${enc(env())}/snapshots`, { signal }),
    staleTime: 30_000,
    enabled: signedIn(),
  }));
}

export function useSpec(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.spec(env()),
    queryFn: ({ signal }) =>
      api<EnvironmentSpec>("GET", `/environments/${enc(env())}/spec`, {
        signal,
      }),
    staleTime: 60_000,
    enabled: signedIn() && enabled(),
  }));
}

/** How to reach the machine's SSH server: host, port, user, host keys. No secret is in it; the key is `fetchSSHKey`. */
export function useSSHConfig(env: () => string, machine: () => string, enabled: () => boolean) {
  return useQuery(() => ({
    queryKey: keys.ssh(env(), machine()),
    queryFn: ({ signal }) =>
      api<SSHConfig>("GET", `/environments/${enc(env())}/machines/${enc(machine())}/ssh-config`, { signal }),
    staleTime: 0,
    retry: false,
    enabled: signedIn() && enabled(),
  }));
}

/**
 * The machine's private key, from `ssh-key`. A plain call, not a query: the answer must not stay in the query cache, so the
 * caller uses it (a download) and lets it go.
 */
export function fetchSSHKey(env: string, machine: string): Promise<string> {
  return api<SSHKey>("GET", `/environments/${enc(env)}/machines/${enc(machine)}/ssh-key`).then((k) => k.private_key);
}

/**
 * The last 100 operations of an environment, or, with `machine`, the last 100 that covered that machine (the daemon filters
 * before it cuts the list, so an old operation of a machine is found under any number of newer ones of the others).
 */
export function useRecentOperations(
  env: () => string | undefined,
  machine?: () => string | undefined,
  enabled: () => boolean = () => true,
) {
  return useQuery(() => ({
    queryKey: keys.recentOps(env() ?? "", machine?.() ?? ""),
    queryFn: ({ signal }) =>
      api<Operation[]>("GET", "/operations", {
        signal,
        query: { environment: env(), machine: machine?.(), limit: 100 },
      }),
    staleTime: 10_000,
    enabled: signedIn() && enabled(),
  }));
}

export function useOperation(id: () => string) {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.operation(id()),
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.operation(id()), () => api<Operation>("GET", `/operations/${enc(id())}`, { signal })),
    staleTime: 5_000,
    enabled: signedIn(),
  }));
}

import type { RuleContext } from "../lib/rules";

export function useRuleContext(): () => RuleContext {
  const server = useServer();
  const ops = useRunningOps();
  return () => ({
    incusReady: server.data?.host.incus_ready ?? true,
    incusError: server.data?.host.incus_error,
    runningOps: ops.data ?? [],
  });
}

/** The keyboard layouts a desktop can have: one list for every machine, fetched when a page first needs it and kept. */
export function useKeyboardLayouts(enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.keyboardLayouts,
    queryFn: ({ signal }) => listKeyboardLayouts(signal),
    enabled: signedIn() && enabled(),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: 1,
  }));
}

/** The screens a machine can show. Asking starts nothing. It is asked again when the machine's state or agent changes. */
export function useScreens(
  env: () => string,
  machine: () => string,
  opts: { enabled?: () => boolean; state?: () => string } = {},
) {
  return useQuery(() => ({
    queryKey: [...keys.screens(env(), machine()), opts.state?.() ?? ""] as const,
    queryFn: ({ signal }) => listScreens(env(), machine(), signal),
    enabled: signedIn() && (opts.enabled?.() ?? true),
    // The key changes with the machine's state, and the answer to the new one takes a moment: what was known meanwhile
    // stays, but only for this very machine, never another's.
    placeholderData: (prev, prevQuery) =>
      prevQuery && prevQuery.queryKey[1] === env() && prevQuery.queryKey[2] === machine() ? prev : undefined,
    staleTime: 0,
    refetchOnMount: "always" as const,
    retry: false,
  }));
}

/**
 * The terminals that AI clients hold. The daemon sends no event for them, so this asks again every few
 * seconds while the page is in view; the sidebar and the markers on machines read the same answer.
 */
export function useTerminalSessions() {
  return useQuery(() => ({
    queryKey: keys.terminalSessions,
    queryFn: ({ signal }) => listTerminalSessions(signal),
    enabled: signedIn(),
    refetchInterval: 5_000,
    staleTime: 2_000,
    retry: false,
  }));
}

/** The screens that AI clients hold, asked for like the terminals. */
export function useMcpScreens() {
  return useQuery(() => ({
    queryKey: keys.mcpScreens,
    queryFn: ({ signal }) => listMcpScreens(signal),
    enabled: signedIn(),
    refetchInterval: 5_000,
    staleTime: 2_000,
    retry: false,
  }));
}

export function useMcpTokens(enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.mcpTokens,
    queryFn: ({ signal }) => listMcpTokens(signal),
    enabled: signedIn() && enabled(),
    staleTime: 0,
    refetchOnMount: "always" as const,
    retry: false,
  }));
}

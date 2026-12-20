import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  BadgeTone,
  TailnetEnvDefault,
  TailnetFunnelPort,
  TailnetFunnelRequest,
  TailnetFunnelRule,
  TailnetEnvKey,
  TailnetMembersRequest,
  TailnetMembersResult,
  TailnetMachine,
  TailnetOverview,
  TailnetRequest,
} from "./types";

const enc = encodeURIComponent;
const machinePath = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}/tailnet`;

/** The overview of the Tailscale feature: the state stream feeds it (the `tailnet` event), the request fills the first paint. */
export function useTailnet() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.tailnet,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.tailnet, () => api<TailnetOverview>("GET", "/tailnet", { signal })),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** Turn the feature on or off in the running daemon (the host program's service starts or stops with it). */
export const setTailnetEnabled = (enabled: boolean) => api<TailnetOverview>("PUT", "/tailnet", { body: { enabled } });

/** The feature's own state, for the switch: what a person reads, and the tone of its badge. */
export function serviceState(o: TailnetOverview): {
  text: string;
  tone: BadgeTone;
  detail?: string;
} {
  if (!o.configured) return { text: "Off", tone: "" };
  if (o.service_error) return { text: "Failed to start", tone: "bad", detail: o.service_error };
  if (!o.program.connected) return { text: "Starting", tone: "info" };
  if (!o.auth_key_set && o.environment_keys.length === 0) return { text: "On, waiting for a key", tone: "warn" };
  return { text: "Running", tone: "ok" };
}

/** What the overview says about one machine; a machine that is not a member is `off`. */
export function memberOf(o: TailnetOverview | undefined, env: string, machine: string): TailnetMachine | undefined {
  return o?.machines.find((m) => m.environment === env && m.machine === machine);
}

export const enableTailnet = (env: string, machine: string, body: TailnetRequest) =>
  api<TailnetMachine>("PUT", machinePath(env, machine), { body });
export const disableTailnet = (env: string, machine: string) => api<unknown>("DELETE", machinePath(env, machine));

/** The key is write-only: it goes out in one request body and is not kept anywhere here. */
export const putAuthKey = (authKey: string) =>
  api<{ auth_key_set: boolean }>("PUT", "/tailnet/auth-key", {
    body: { auth_key: authKey },
  });
export const deleteAuthKey = () => api<{ auth_key_set: boolean }>("DELETE", "/tailnet/auth-key");

const envKeyPath = (env: string) => `/environments/${enc(env)}/tailnet/auth-key`;
/** An environment's own key: its machines join with it instead of the host-wide one. Also write-only. */
export const putEnvAuthKey = (env: string, authKey: string, ephemeral: boolean) =>
  api<TailnetEnvKey>("PUT", envKeyPath(env), {
    body: { auth_key: authKey, ephemeral },
  });
export const deleteEnvAuthKey = (env: string) => api<TailnetEnvKey>("DELETE", envKeyPath(env));
const membersPath = (env: string) => `/environments/${enc(env)}/tailnet/members`;
/** Every machine of an environment at once (one result per machine; some may fail), optionally as its default for machines made later. */
export const enableTailnetAll = (env: string, body: TailnetMembersRequest) =>
  api<TailnetMembersResult>("PUT", membersPath(env), { body });
export const disableTailnetAll = (env: string) => api<TailnetMembersResult>("DELETE", membersPath(env));
/** End the environment's default only: its machines stay as they are. */
export const deleteTailnetDefault = (env: string) =>
  api<unknown>("DELETE", `/environments/${enc(env)}/tailnet/default`);
export const envDefaultOf = (o: TailnetOverview | undefined, env: string): TailnetEnvDefault | undefined =>
  o?.environment_defaults.find((d) => d.environment === env);
/** What the overview says about an environment's key (not set: nothing of its own). */
export const envKeyOf = (o: TailnetOverview | undefined, env: string): TailnetEnvKey | undefined =>
  o?.environment_keys.find((k) => k.environment === env);

/** What a person should read for a state, in words (the daemon's `message` adds the particulars). */
export const STATE_TEXT: Record<TailnetMachine["state"], string> = {
  off: "Not on the tailnet",
  pending: "Joining",
  up: "On the tailnet",
  link_down: "Link is down",
  halted: "Machine is stopped",
  replaced: "Machine was made again",
  missing: "Machine is gone",
  program_away: "Host program is away",
  error: "Problem",
};
export const STATE_TONE: Record<TailnetMachine["state"], BadgeTone> = {
  off: "",
  pending: "info",
  up: "ok",
  link_down: "warn",
  halted: "warn",
  replaced: "warn",
  missing: "bad",
  program_away: "warn",
  error: "bad",
};

/** The feature is off in the daemon's configuration (a 409 `tailnet_off`). */
export const isOff = (e: unknown) => e instanceof ApiError && e.code === "tailnet_off";

const funnelPath = (env: string, machine: string, port: number) => `${machinePath(env, machine)}/funnel/${port}`;
/** What a machine's public address on a public port is, the sentence to say, and what stands there (GET). */
export const getFunnelPort = (env: string, machine: string, port: number) =>
  api<TailnetFunnelPort>("GET", funnelPath(env, machine, port));
/** Opens a rule. Only with the address typed by the person: the daemon refuses anything else. */
export const openFunnel = (env: string, machine: string, port: number, body: TailnetFunnelRequest) =>
  api<TailnetFunnelRule>("PUT", funnelPath(env, machine, port), { body });
export const closeFunnel = (env: string, machine: string, port: number) =>
  api<unknown>("DELETE", funnelPath(env, machine, port));
export const declineFunnel = (env: string, machine: string, port: number) =>
  api<unknown>("POST", `${funnelPath(env, machine, port)}/decline`);

import { api, ApiError } from "./client";
import type { IncusConfigDecision, IncusConfigState } from "./types";

const enc = encodeURIComponent;
const path = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}/incus-config`;

/** The keys are sent with the values that were shown: a Vagrantfile that changed since is `409 incus_config_changed`, and nothing changes. */
export const decideIncusConfig = (
  env: string,
  machine: string,
  decision: IncusConfigDecision["decision"],
  keys: IncusConfigDecision["keys"],
) =>
  api<IncusConfigState>("POST", `${path(env, machine)}/:decide`, {
    body: { decision, keys },
  });

/** The Vagrantfile changed between what was shown and the answer. */
export const incusConfigChanged = (e: unknown) => e instanceof ApiError && e.code === "incus_config_changed";

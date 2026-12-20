import { api } from "./client";
import type { QueryClient } from "@tanstack/solid-query";
import { keys } from "./keys";
import type { Box, BoxAdd, BoxLaunch, Operation, ProvisionMode } from "./types";
import { toast } from "../lib/toasts";
import { describeError, ApiError } from "./client";

const enc = encodeURIComponent;

export type EnvAction = "up" | "halt" | "reload" | "suspend" | "resume" | "destroy" | "provision";

export interface ActionBody {
  machines?: string[];
  provision?: ProvisionMode;
  only?: string[];
  parallel?: boolean;
  force?: boolean;
}

export const startedHere = new Set<string>();

export function started(op: Operation): Operation {
  startedHere.add(op.id);
  return op;
}

export function runEnvAction(env: string, action: EnvAction, body: ActionBody = {}): Promise<Operation> {
  return api<Operation>("POST", `/environments/${enc(env)}/:${action}`, { body }).then(started);
}

export function runMachineAction(env: string, machine: string, action: EnvAction, body: ActionBody = {}) {
  return runEnvAction(env, action, { ...body, machines: [machine] });
}

const snap = (env: string, m: string, s: string) => `/environments/${enc(env)}/machines/${enc(m)}/snapshots/${enc(s)}`;

export const saveSnapshot = (env: string, m: string, name: string, force: boolean) =>
  api<Operation>("PUT", snap(env, m, name), { body: { force } }).then(started);
export const deleteSnapshot = (env: string, m: string, name: string) =>
  api<Operation>("DELETE", snap(env, m, name)).then(started);
export const restoreSnapshot = (
  env: string,
  m: string,
  name: string,
  body: { start: boolean; provision?: ProvisionMode },
) => api<Operation>("POST", `${snap(env, m, name)}/:restore`, { body }).then(started);

const envSnap = (env: string, s: string) => `/environments/${enc(env)}/snapshots/${enc(s)}`;

export const saveEnvSnapshot = (env: string, name: string, body: { force: boolean; pause: boolean }) =>
  api<Operation>("PUT", envSnap(env, name), { body }).then(started);
export const deleteEnvSnapshot = (env: string, name: string) =>
  api<Operation>("DELETE", envSnap(env, name)).then(started);
export const restoreEnvSnapshot = (
  env: string,
  name: string,
  body: { machines: string[]; start: boolean; provision?: ProvisionMode },
) => api<Operation>("POST", `${envSnap(env, name)}/:restore`, { body }).then(started);

export const packageMachine = (env: string, m: string, box: string) =>
  api<Operation>("POST", `/environments/${enc(env)}/machines/${enc(m)}/:package`, { body: { box } }).then(started);

export const addBox = (body: BoxAdd) => api<Operation>("POST", "/boxes", { body }).then(started);
export const launchBox = (id: string, body: BoxLaunch) =>
  api<Operation>("POST", `/boxes/${enc(id)}/:launch`, { body }).then(started);
export const removeBox = (id: string) => api<Operation>("DELETE", `/boxes/${enc(id)}`).then(started);
export const cancelOperation = (id: string) => api<Operation>("DELETE", `/operations/${enc(id)}`);

export function createTerminalTicket(env: string, machine: string) {
  return api<{ token: string; expires_at: string }>(
    "POST",
    `/environments/${enc(env)}/machines/${enc(machine)}/:terminal-ticket`,
  );
}

export function terminalURL(env: string, machine: string, ticket: string, cols: number, rows: number): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const q = new URLSearchParams({ ticket, cols: String(cols), rows: String(rows) });
  return `${proto}//${location.host}/wei/1.0/environments/${enc(env)}/machines/${enc(machine)}/terminal?${q}`;
}

/** After adding a box: say nothing runs yet, and offer the next step on the newest box's page. */
export async function offerLaunch(qc: QueryClient) {
  let href = "/boxes";
  try {
    const list = await qc.fetchQuery({
      queryKey: keys.boxes,
      queryFn: () => api<Box[]>("GET", "/boxes"),
      staleTime: 0,
    });
    const newest = [...list].sort((a, b) => b.added_at.localeCompare(a.added_at))[0];
    if (newest) href = `/boxes/${newest.id}`;
  } catch {
    // The Boxes list still has a Launch button per row.
  }
  toast({ kind: "success", text: "The box was added. Nothing is running yet.", href, linkLabel: "Launch a machine" });
}

export function notifyStarted(what: string, op: Operation) {
  toast({ kind: "info", text: `${what} started.`, href: `/activity/${op.id}`, linkLabel: "View log" });
}

/** Runs an action and reports the outcome in a toast. Returns the operation, or undefined on failure. */
export async function reportAction(what: string, p: Promise<Operation>): Promise<Operation | undefined> {
  try {
    const op = await p;
    notifyStarted(what, op);
    return op;
  } catch (e) {
    toast({
      kind: "error",
      text: `${what} didn't start. ${describeError(e)}`,
      ...(e instanceof ApiError && e.operation
        ? { href: `/activity/${e.operation}`, linkLabel: "View the operation in the way" }
        : {}),
    });
    return undefined;
  }
}

export async function cancelWithToast(id: string) {
  try {
    await cancelOperation(id);
    toast({ kind: "info", text: "Cancelling. The operation ends once running provisioners have stopped." });
  } catch (e) {
    toast({ kind: "error", text: `Couldn't cancel. ${describeError(e)}` });
  }
}

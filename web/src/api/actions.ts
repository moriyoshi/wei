import { api } from "./client";
import type { QueryClient } from "@tanstack/solid-query";
import { keys } from "./keys";
import type { Box, BoxAdd, BoxLaunch, CatalogEntry, Operation, ProvisionMode, Server } from "./types";
import { pluginImagesOf } from "../lib/catalog";
import { addedBox, addedToast, launchBlocker } from "../lib/launch";
import type { MachineAddBody } from "../lib/addmachine";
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
  return api<Operation>("POST", `/environments/${enc(env)}/:${action}`, {
    body,
  }).then(started);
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

/**
 * Restarts the application inside a machine (`:restart-app`; the box's launcher, not the machine). The body is empty: the restart is its
 * own act, never part of saving a spec or of `up` (`ActionBody` has no field for it, on purpose).
 */
export const restartApp = (env: string, m: string) =>
  api<Operation>("POST", `/environments/${enc(env)}/machines/${enc(m)}/:restart-app`, { body: {} }).then(started);

/**
 * Waits until an operation is not running any more and answers it. A plain poll of `GET /operations/ID`: the tab's one operation stream
 * belongs to the log being read, and this must not take it. `signal` ends the wait (the operation goes on).
 */
export async function waitForOperation(id: string, signal?: AbortSignal, every = 600): Promise<Operation> {
  for (;;) {
    signal?.throwIfAborted();
    const op = await api<Operation>("GET", `/operations/${enc(id)}`, {
      signal,
    });
    if (op.status !== "running") return op;
    await new Promise<void>((resolve, reject) => {
      const t = setTimeout(resolve, every);
      signal?.addEventListener(
        "abort",
        () => {
          clearTimeout(t);
          reject(signal.reason);
        },
        { once: true },
      );
    });
  }
}

/** Makes a box from a machine: halted, or running with `live` (a snapshot of it; crash-consistent) or `stop_first` (halted cleanly first). */
export const packageMachine = (
  env: string,
  m: string,
  body: { box: string; live?: boolean; stop_first?: boolean; suggested_plugins?: string[] },
) => api<Operation>("POST", `/environments/${enc(env)}/machines/${enc(m)}/:package`, { body }).then(started);

/** What each box add asked for, by operation: the toast that ends it links the box of that name. */
export const addedHere = new Map<string, BoxAdd>();
export const addBox = (body: BoxAdd) =>
  api<Operation>("POST", "/boxes", { body })
    .then(started)
    .then((op) => (addedHere.set(op.id, body), op));
export const launchBox = (id: string, body: BoxLaunch) =>
  api<Operation>("POST", `/boxes/${enc(id)}/:launch`, { body }).then(started);
/** One more machine in an environment that a launch made (`POST /environments/{env}/:add-machine`): the operation is `up` for that machine. */
export const addMachine = (env: string, body: MachineAddBody) =>
  api<Operation>("POST", `/environments/${enc(env)}/:add-machine`, { body }).then(started);
/** What a box suggests turning on (`PUT /boxes/{id}/suggested-plugins`): the list replaces the old one; nothing is turned on by it. */
export const setBoxSuggestedPlugins = (id: string, suggested_plugins: string[]) =>
  api<Box>("PUT", `/boxes/${enc(id)}/suggested-plugins`, { body: { suggested_plugins } });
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
  const q = new URLSearchParams({
    ticket,
    cols: String(cols),
    rows: String(rows),
  });
  return `${proto}//${location.host}/wei/1.0/environments/${enc(env)}/machines/${enc(machine)}/terminal?${q}`;
}

/**
 * After adding a box: say nothing runs yet, and offer the next step on the page of the box that was added (found by the name asked for: the
 * operation doesn't say which box it made). A box that is the image of a plugin is not offered for a machine.
 */
export async function offerLaunch(qc: QueryClient, asked?: BoxAdd) {
  let box: Box | undefined;
  let plugin: string | undefined;
  let blocker: string | undefined;
  try {
    const list = await qc.fetchQuery({
      queryKey: keys.boxes,
      queryFn: () => api<Box[]>("GET", "/boxes"),
      staleTime: 0,
    });
    box = addedBox(list, asked);
    let images = new Map<string, string>();
    if (box?.catalog) {
      const entries = await qc.fetchQuery({
        queryKey: keys.boxCatalog,
        queryFn: () => api<CatalogEntry[]>("GET", "/box-catalog"),
        staleTime: Infinity,
      });
      images = pluginImagesOf(entries);
      plugin = images.get(box.catalog.entry);
    }
    if (box) blocker = launchBlocker(box, qc.getQueryData<Server>(keys.server), images);
  } catch {
    // The Boxes list still has a Launch button per row.
  }
  toast({ kind: "success", ...addedToast(box, blocker, plugin) });
}

export function notifyStarted(what: string, op: Operation) {
  toast({
    kind: "info",
    text: `${what} started.`,
    href: `/activity/${op.id}`,
    linkLabel: "View log",
  });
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
        ? {
            href: `/activity/${e.operation}`,
            linkLabel: "View the operation in the way",
          }
        : {}),
    });
    return undefined;
  }
}

export async function cancelWithToast(id: string) {
  try {
    await cancelOperation(id);
    toast({
      kind: "info",
      text: "Cancelling. The operation ends once running provisioners have stopped.",
    });
  } catch (e) {
    toast({ kind: "error", text: `Couldn't cancel. ${describeError(e)}` });
  }
}

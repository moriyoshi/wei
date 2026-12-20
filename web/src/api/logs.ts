import { onCleanup } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError, apiURL, authHeaders, handleStatus } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { keepAlive, type LinkState } from "./reconnect";
import { IDLE_TIMEOUT_MS, readSSE } from "./sse";
import { session } from "./session";
import type { EnvironmentLogStatus, LogPage, LogRecord, LogStatus, LogsDeleted } from "./types";

const enc = encodeURIComponent;
const path = (env: string, machine: string, rest = "") =>
  `/environments/${enc(env)}/machines/${enc(machine)}/logs${rest}`;

/** This daemon keeps no logs (a `501`). */
export const noLogs = (e: unknown) => e instanceof ApiError && e.status === 501;
/** The program that keeps the logs isn't running or can't be reached: the daemon says so with a 503. */
export const storeDown = (e: unknown) =>
  e instanceof ApiError && e.status === 503 && e.code === "log_store_unavailable";

const shown = () => typeof document === "undefined" || document.visibilityState !== "hidden";

/** Whether logs are kept for a machine, and how it goes: asked every ten seconds while the page is shown. */
export function useLogStatus(env: () => string, machine: () => string) {
  const qc = useQueryClient();
  const q = useQuery<LogStatus>(() => ({
    queryKey: keys.logStatus(env(), machine()),
    queryFn: ({ signal }) => api<LogStatus>("GET", path(env(), machine(), "/status"), { signal }),
    staleTime: 0,
    gcTime: 60_000,
    refetchInterval: (query) => (noLogs(query.state.error) ? false : 10_000),
    refetchIntervalInBackground: false,
    retry: (n, e) => !noLogs(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn,
    placeholderData: (prev: LogStatus | undefined) => prev,
  }));
  const g = () => shown() && void q.refetch();
  document.addEventListener("visibilitychange", g);
  onCleanup(() => document.removeEventListener("visibilitychange", g));
  return {
    q,
    set: (s: LogStatus) => qc.setQueryData(keys.logStatus(env(), machine()), s),
  };
}

/**
 * How many kept log lines a destroy takes with it, for the machines asked about: `undefined` while it isn't known (nothing is
 * said then), and when the daemon keeps no logs or the store can't be asked. Asked once, when the dialog that needs it is shown.
 */
export function useKeptLines(env: () => string, machines: () => string[]) {
  const q = useQuery<EnvironmentLogStatus>(() => ({
    queryKey: keys.envLogStatus(env()),
    queryFn: ({ signal }) => api<EnvironmentLogStatus>("GET", `/environments/${enc(env())}/logs/status`, { signal }),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    enabled: session.auth().signedIn,
  }));
  return () => {
    const d = q.data;
    if (!d) return undefined;
    const names = machines();
    return d.machines.filter((m) => names.includes(m.machine)).reduce((n, m) => n + (m.records ?? 0), 0);
  };
}

/** Switch logs on or off for a machine (`null`: forget the person's choice). */
export const setLogs = (env: string, machine: string, enabled: boolean | null, fromStart = false) =>
  api<LogStatus>("PUT", path(env, machine, "/settings"), {
    body: { enabled, ...(enabled && fromStart ? { from_start: true } : {}) },
  });

export const deleteLogs = (env: string, machine: string) => api<LogsDeleted>("DELETE", path(env, machine));

export interface LogQuery {
  q?: string;
  severity?: string;
  unit?: string;
  boot?: string;
  trace?: string | undefined;
  source?: string | undefined;
  since?: string;
  until?: string;
  order?: "asc" | "desc";
  limit?: number;
  page?: string;
}
export const fetchLogs = (env: string, machine: string, query: LogQuery, signal?: AbortSignal) =>
  api<LogPage>("GET", path(env, machine), {
    query: query as Record<string, string | number | undefined>,
    ...(signal ? { signal } : {}),
  });

export interface LogWatch {
  after?: string | undefined;
  q?: string | undefined;
  severity?: string | undefined;
  unit?: string | undefined;
  boot?: string | undefined;
  onRecords(rs: LogRecord[]): void;
  onStatus?(s: LogStatus): void;
  onState?(s: LinkState): void;
  /** The daemon cut the stream because the page reads too slowly: it comes back by itself from the last line it has. */
  onLagged?(): void;
}

/**
 * The lines as they arrive. The stream is read with fetch (an EventSource can't send the token), comes back after a
 * break from the last line it had (`after`, so that none is lost or twice), and hands lines over in batches: a flood is one
 * update of the page for every frame, not one for every line.
 */
export function followLogs(env: string, machine: string, w: LogWatch): () => void {
  let last = w.after;
  let batch: LogRecord[] = [];
  let timer: ReturnType<typeof setTimeout> | undefined;
  const flush = () => {
    timer = undefined;
    if (batch.length === 0) return;
    const rs = batch;
    batch = [];
    w.onRecords(rs);
  };
  const ka = keepAlive({
    onState: w.onState,
    isFatal: (e) => e instanceof Response && (e.status === 401 || e.status === 404 || e.status === 501),
    run: async (signal, opened) => {
      let lagged = false;
      try {
        await readSSE(
          apiURL(path(env, machine, "/follow"), {
            ...(last ? { after: last } : {}),
            ...(w.q ? { q: w.q } : {}),
            ...(w.severity ? { severity: w.severity } : {}),
            ...(w.unit ? { unit: w.unit } : {}),
            ...(w.boot ? { boot: w.boot } : {}),
          }),
          {
            headers: { ...authHeaders() },
            signal,
            onOpen: opened,
            idleTimeoutMs: IDLE_TIMEOUT_MS,
            onMessage: (m) => {
              if (m.event === "lagged") {
                lagged = true;
                return;
              }
              let v: unknown;
              try {
                v = JSON.parse(m.data);
              } catch {
                return;
              }
              if (m.event === "status") w.onStatus?.(v as LogStatus);
              else if (m.event === "record") {
                const r = v as LogRecord;
                last = r.id;
                batch.push(r);
                if (timer === undefined) timer = setTimeout(flush, 80);
              }
            },
          },
        );
      } catch (e) {
        if (e instanceof Response) handleStatus(e.status, e);
        throw e;
      }
      if (lagged) w.onLagged?.();
      return "retry";
    },
  });
  return () => {
    ka.stop();
    if (timer !== undefined) clearTimeout(timer);
  };
}

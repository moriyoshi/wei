import { onCleanup } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import type { AppMetricList, AppMetricRange, TelemetryStatus, Trace, TracePage } from "./types";

const enc = encodeURIComponent;
const path = (env: string, machine: string, rest: string) =>
  `/environments/${enc(env)}/machines/${enc(machine)}/telemetry/${rest}`;

/** This daemon takes no telemetry, or its log store keeps no traces and metrics (a `501`). */
export const noTelemetry = (e: unknown) => e instanceof ApiError && e.status === 501;
const shown = () => typeof document === "undefined" || document.visibilityState !== "hidden";

/** Whether telemetry is on for a machine and how it goes: asked every ten seconds while the page is shown. */
export function useTelemetryStatus(env: () => string, machine: () => string) {
  const qc = useQueryClient();
  const q = useQuery<TelemetryStatus>(() => ({
    queryKey: keys.telemetryStatus(env(), machine()),
    queryFn: ({ signal }) => api<TelemetryStatus>("GET", path(env(), machine(), "status"), { signal }),
    staleTime: 0,
    gcTime: 60_000,
    refetchInterval: (query) => (noTelemetry(query.state.error) ? false : 10_000),
    refetchIntervalInBackground: false,
    retry: (n, e) => !noTelemetry(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn,
    placeholderData: (prev: TelemetryStatus | undefined) => prev,
  }));
  const g = () => shown() && void q.refetch();
  document.addEventListener("visibilitychange", g);
  onCleanup(() => document.removeEventListener("visibilitychange", g));
  return {
    q,
    set: (s: TelemetryStatus) => qc.setQueryData(keys.telemetryStatus(env(), machine()), s),
  };
}

/** Turn telemetry on or off for a machine (`null`: forget the person's choice). */
export const setTelemetry = (env: string, machine: string, enabled: boolean | null) =>
  api<TelemetryStatus>("PUT", path(env, machine, "settings"), {
    body: { enabled },
  });

/** Turn eBPF tracing of the machine's services on or off (`null`: forget the person's choice). Turning it on while telemetry is off is a 400 for `/enabled`. */
export const setTelemetryEbpf = (env: string, machine: string, enabled: boolean | null) =>
  api<TelemetryStatus>("PUT", path(env, machine, "ebpf"), {
    body: { enabled },
  });

export interface TraceQuery {
  service?: string;
  name?: string;
  errors?: boolean;
  min_duration_ms?: number;
  since?: string;
  until?: string;
  limit?: number;
}
export const fetchTraces = (env: string, machine: string, q: TraceQuery, signal?: AbortSignal) =>
  api<TracePage>("GET", path(env, machine, "traces"), {
    query: { ...q, errors: q.errors ? "true" : undefined } as Record<string, string | number | undefined>,
    ...(signal ? { signal } : {}),
  });

export const fetchTrace = (env: string, machine: string, id: string, signal?: AbortSignal) =>
  api<Trace>("GET", path(env, machine, `traces/${enc(id)}`), signal ? { signal } : {});

export const fetchMetricList = (env: string, machine: string, signal?: AbortSignal) =>
  api<AppMetricList>("GET", path(env, machine, "metrics"), signal ? { signal } : {});

export interface MetricQuery {
  name: string;
  since?: string;
  until?: string;
  step_ms?: number;
  /** `key=value` */
  label?: string[];
}
export const fetchMetricRange = (env: string, machine: string, q: MetricQuery, signal?: AbortSignal) =>
  api<AppMetricRange>("GET", path(env, machine, "metrics/range"), {
    query: { ...q },
    ...(signal ? { signal } : {}),
  });

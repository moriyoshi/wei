import { onCleanup } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import type { MachineMetrics, MetricsTrend } from "./types";
import {
  fromAPI,
  mergeUsage,
  pollMs,
  rangeOf,
  TREND_SECONDS,
  TREND_STEP,
  wanted,
  type Range,
  type UsageModel,
} from "../lib/usage";

const enc = encodeURIComponent;
const signedIn = () => session.auth().signedIn;
const shown = () => typeof document === "undefined" || document.visibilityState !== "hidden";

/** Asked again when the page comes back from being hidden, so that it doesn't show the last figures for a whole interval. */
function onShown(f: () => void) {
  const g = () => shown() && f();
  document.addEventListener("visibilitychange", g);
  onCleanup(() => document.removeEventListener("visibilitychange", g));
}

/** This daemon does not keep metrics (a `501`): nothing is asked again, and the page says so. */
export const notKept = (e: unknown) => e instanceof ApiError && e.status === 501;

/**
 * What a machine used, for a window of an hour or a day. The first answer is the whole window; every later one is only the
 * new part (`since`), put onto what is kept. It is asked every interval the daemon states, and never while the page is hidden
 * (the query client's own timer pauses then; `onShown` asks once when it is shown again).
 */
export function useMachineUsage(
  env: () => string,
  machine: () => string,
  range: () => Range,
  enabled: () => boolean = () => true,
) {
  const qc = useQueryClient();
  const q = useQuery<UsageModel>(() => {
    const key = keys.usage(env(), machine(), range());
    return {
      queryKey: key,
      queryFn: async ({ signal }) => {
        const r = rangeOf(range());
        const prev = qc.getQueryData<UsageModel>(key);
        const w = wanted(prev, range(), Date.now() / 1000);
        const m = await api<MachineMetrics>("GET", `/environments/${enc(env())}/machines/${enc(machine())}/metrics`, {
          signal,
          query: { ...(w.since ? { since: w.since } : {}), step: w.step },
        });
        return mergeUsage(w.since ? prev : undefined, fromAPI(m), r.seconds);
      },
      staleTime: 0,
      gcTime: 120_000,
      // Another window is asked for while the figures of the first stay on the page (dimmed): no empty frame in between.
      placeholderData: (prev: UsageModel | undefined) => prev,
      refetchInterval: (query) => (notKept(query.state.error) ? false : pollMs(query.state.data)),
      refetchIntervalInBackground: false,
      retry: (n, e) => !notKept(e) && !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
      enabled: signedIn() && enabled(),
      structuralSharing: false,
    };
  });
  onShown(() => void q.refetch());
  return q;
}

/**
 * Processors and memory of the running machines of an environment over the last half hour, in one request for all of them: what
 * the small chart of each machine shows, and its figures now. It is asked every interval the daemon states, never while the page is
 * hidden, and a daemon that doesn't keep metrics (a `501`) is asked once.
 */
export function useEnvironmentTrend(env: () => string, enabled: () => boolean = () => true) {
  const q = useQuery<MetricsTrend>(() => ({
    queryKey: keys.envTrend(env()),
    queryFn: ({ signal }) =>
      api<MetricsTrend>("GET", `/environments/${enc(env())}/metrics/trend`, {
        signal,
        query: {
          since: new Date(Date.now() - TREND_SECONDS * 1000).toISOString(),
          step: TREND_STEP,
        },
      }),
    staleTime: 0,
    gcTime: 60_000,
    refetchInterval: (query) =>
      notKept(query.state.error) ? false : ((query.state.data?.sampling.interval_seconds ?? 15) || 15) * 1000,
    refetchIntervalInBackground: false,
    retry: (n, e) => !notKept(e) && n < 1,
    enabled: signedIn() && enabled(),
  }));
  onShown(() => enabled() && !notKept(q.error) && void q.refetch());
  return q;
}

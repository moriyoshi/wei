import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { usePluginsOverview } from "./plugins";
import { session } from "./session";
import type { JobMoveRequest, JobsStatus } from "./types";

const enc = encodeURIComponent;

/**
 * A call of the jobs plugin's own endpoints, made as the person through the plugin call route: the daemon applies the manifest, so a plugin that
 * is off is `409 plugin_off`. The plugin's own refusal (its status and `error`, with the `field` it names) is thrown as an `ApiError` with its words.
 */
async function pluginCall<T>(env: string, method: "GET" | "POST", path: string, body?: unknown, signal?: AbortSignal) {
  const res = await api<{ status: number; body?: string }>("POST", `/environments/${enc(env)}/plugins/jobs/:call`, {
    body: { method, path, ...(body === undefined ? {} : { body: JSON.stringify(body) }) },
    signal,
  });
  let parsed: unknown;
  try {
    parsed = JSON.parse(res.body ?? "");
  } catch {
    parsed = undefined;
  }
  if (res.status !== 200) {
    const e = parsed as { error?: string; field?: string } | undefined;
    const why = e?.error || `status ${res.status}`;
    throw new ApiError(res.status, `The job queue says: ${e?.field ? `${e.field}: ` : ""}${why}`);
  }
  if (parsed === undefined) throw new ApiError(502, "The job queue's answer can't be read.");
  return parsed as T;
}

/** The queue: the slots, the memory and every job. It is asked again every few seconds while the card is shown, and when a person acts. */
export function useJobs(env: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.jobs(env()),
    queryFn: ({ signal }) => pluginCall<JobsStatus>(env(), "GET", "/v1/jobs", undefined, signal),
    staleTime: 3_000,
    refetchInterval: 5_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** What a change of the queue makes stale. */
export function useRefreshJobs() {
  const qc = useQueryClient();
  return (env: string) => qc.invalidateQueries({ queryKey: keys.jobs(env) });
}

export const cancelJob = (env: string, id: string) =>
  pluginCall<{ id: string; released: boolean }>(env, "POST", "/v1/cancel", { id });
export const moveJob = (env: string, req: JobMoveRequest) => pluginCall<JobsStatus>(env, "POST", "/v1/move", req);

/** True once the plugins overview has come and says the job queue is on in the environment (the Jobs tab is there while it is). */
export function useJobsOn(env: () => string): () => boolean {
  const overview = usePluginsOverview();
  return () =>
    (overview.data?.environments ?? []).some(
      (e) => e.environment === env() && e.plugins.some((x) => x.name === "jobs" && x.enabled),
    );
}

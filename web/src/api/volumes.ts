import { useQueryClient } from "@tanstack/solid-query";
import { api, apiURL, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  MachineVolume,
  MachineVolumes,
  Volume,
  VolumeAsk,
  VolumeAskDecision,
  VolumeFileBody,
  VolumeFiles,
  VolumeMemberSpec,
  VolumePatch,
  VolumeRequest,
  VolumeSnapshot,
  VolumesOverview,
} from "./types";

const enc = encodeURIComponent;
const base = (env: string) => `/environments/${enc(env)}/volumes`;
const one = (env: string, volume: string) => `${base(env)}/${enc(volume)}`;

/**
 * Every environment's volumes, the requests of machines for a volume that they are not members of (those that wait, and those answered in
 * the last minutes) and the daemon's volume settings. The state stream's `volumes` event feeds it; the request fills the first paint.
 * `enabled` is false for a daemon that has no volumes feature (`409 volumes_unavailable`: it answers once and is not asked again).
 */
export function useVolumesOverview() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.volumesOverview,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.volumesOverview, () => api<VolumesOverview>("GET", "/volumes", { signal })),
    staleTime: Infinity,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/** A person's answer to a machine's request for a volume (the request's `id` is `vr_...`). */
export const decideVolumeRequest = (env: string, id: string, body: VolumeAskDecision) =>
  api<VolumeAsk>("POST", `/environments/${enc(env)}/volume-requests/${enc(id)}`, { body });

/** Another window answered first (`409 already_decided`). */
export const isAlreadyDecided = (e: unknown) =>
  e instanceof ApiError && e.status === 409 && e.code === "already_decided";
/** The request was given up before a person answered, so that "once" has nobody to give the volume to (`409 volume_request_expired`). */
export const isAskExpired = (e: unknown) => e instanceof ApiError && e.code === "volume_request_expired";

/**
 * Removes an environment whose machines are all gone. `volumes` says what becomes of its volumes ("keep" or "delete"); the daemon needs
 * it when the environment has any, and refuses naming \`volumes\` otherwise.
 */
export const removeEnvironment = (env: string, volumes?: "keep" | "delete") =>
  api<unknown>("DELETE", `/environments/${enc(env)}${volumes ? `?volumes=${volumes}` : ""}`);

/** One environment's volumes. The state stream's `volumes` event feeds it (see `applyStateEvent`); the request fills the first paint. */
export function useEnvVolumes(env: () => string) {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.volumesEnv(env()),
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.volumesEnv(env()), () => api<Volume[]>("GET", base(env()), { signal })),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** A config volume's files with their contents, or a secret volume's keys and sizes (never its values). Asked for only while a person looks. */
export function useVolumeFiles(env: () => string, volume: () => string, enabled: () => boolean) {
  return useQuery(() => ({
    queryKey: keys.volumeFiles(env(), volume()),
    queryFn: ({ signal }) => api<VolumeFiles>("GET", `${one(env(), volume())}/files`, { signal }),
    staleTime: Infinity,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** A shared or config volume's snapshots, newest first. Asked for only while the volume is shown (a secret volume has none). */
export function useVolumeSnapshots(env: () => string, volume: () => string) {
  return useQuery(() => ({
    queryKey: keys.volumeSnapshots(env(), volume()),
    queryFn: ({ signal }) =>
      api<VolumeSnapshot[]>("GET", `${one(env(), volume())}/snapshots`, {
        signal,
      }),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/** What one machine has: each volume it is a member of, where, and how it stands. */
export function useMachineVolumes(env: () => string, machine: () => string) {
  return useQuery(() => ({
    queryKey: keys.machineVolumes(env(), machine()),
    queryFn: ({ signal }) =>
      api<MachineVolumes>("GET", `/environments/${enc(env())}/machines/${enc(machine())}/volumes`, { signal }),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

export const createVolume = (env: string, body: VolumeRequest) => api<Volume>("POST", base(env), { body });
export const updateVolume = (env: string, volume: string, body: VolumePatch) =>
  api<Volume>("PATCH", one(env, volume), { body });
export const deleteVolume = (env: string, volume: string) => api<unknown>("DELETE", one(env, volume));
export const addVolumeMember = (env: string, volume: string, body: VolumeMemberSpec) =>
  api<Volume>("POST", `${one(env, volume)}/members`, { body });
export const removeVolumeMember = (env: string, volume: string, member: string) =>
  api<Volume>("DELETE", `${one(env, volume)}/members/${enc(member)}`);
export const setVolumeFile = (env: string, volume: string, key: string, body: VolumeFileBody) =>
  api<Volume>("PUT", `${one(env, volume)}/files/${enc(key)}`, { body });
export const removeVolumeFile = (env: string, volume: string, key: string) =>
  api<Volume>("DELETE", `${one(env, volume)}/files/${enc(key)}`);
export const mountVolume = (env: string, machine: string, volume: string, path?: string) =>
  api<MachineVolume>("PUT", `/environments/${enc(env)}/machines/${enc(machine)}/volumes/${enc(volume)}/mount`, {
    body: path ? { path } : {},
  });
export const unmountVolume = (env: string, machine: string, volume: string) =>
  api<unknown>("DELETE", `/environments/${enc(env)}/machines/${enc(machine)}/volumes/${enc(volume)}/mount`);
export const saveVolumeSnapshot = (env: string, volume: string, name: string) =>
  api<VolumeSnapshot>("POST", `${one(env, volume)}/snapshots`, {
    body: { name },
  });
export const restoreVolumeSnapshot = (env: string, volume: string, name: string) =>
  api<Volume>("POST", `${one(env, volume)}/snapshots/${enc(name)}/restore`);
export const deleteVolumeSnapshot = (env: string, volume: string, name: string) =>
  api<unknown>("DELETE", `${one(env, volume)}/snapshots/${enc(name)}`);

/** The name the daemon gives an export (`Content-Disposition`), which a download is saved under unless the person picks another. */
export const volumeArchiveName = (env: string, volume: string) => `wei-volume-${env}-${volume}.tar.gz`;

/**
 * Asks for the token with which the browser may download this volume's export (single use, about a minute, this volume only). The
 * daemon looks at the volume first, so a secret volume or one that is gone is an ApiError here, in the page.
 */
export const volumeExportToken = (env: string, volume: string) =>
  api<{ token: string; expires_at: string }>("POST", `${one(env, volume)}/:export-token`);

/** The link that downloads an export: the token stands in for the session header, which a link can't send. */
export const volumeExportURL = (env: string, volume: string, token: string) =>
  apiURL(`${one(env, volume)}/export`, { token });

/**
 * Downloads a volume's archive as an ordinary browser download, which the browser streams to disk as it arrives, whatever its size
 * (the page never holds it): a token is asked for with the session, and `start` is given the link and the name to follow it with. The
 * token is spent by the first request, so the link is not kept. Resolves to the name the file is saved under; what goes wrong before
 * the link is followed (a secret volume, a volume that is gone) is an ApiError.
 */
export async function exportVolume(env: string, volume: string, start: (url: string, name: string) => void) {
  const { token } = await volumeExportToken(env, volume);
  const name = volumeArchiveName(env, volume);
  start(volumeExportURL(env, volume, token), name);
  return name;
}

/**
 * Makes a volume from an archive that an export made. The file is the request's body, which the browser sends from the disk without
 * reading it into the page. `name` is the new volume's name (absent: the archive's own).
 */
export const importVolume = (env: string, file: Blob, name?: string) =>
  api<Volume>("POST", `/environments/${enc(env)}/volume-import`, {
    blob: file,
    query: { name: name || undefined },
  });

import { useQueryClient } from "@tanstack/solid-query";
import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { fetchUnlessFed } from "./state";
import type {
  BadgeTone,
  Plugin,
  PluginPackage,
  PluginFetchRequest,
  PluginPolicy,
  PluginSetRequest,
  PluginSkillText,
  PluginSource,
  PluginsOverview,
  PluginTrustKey,
  ShippedPlugin,
  PluginTrustRequest,
  PluginUpdateRequest,
} from "./types";
import { sourceOfPackage } from "../lib/plugins";

const enc = encodeURIComponent;
const base = (env: string) => `/environments/${enc(env)}/plugins`;

/** The plugins that ship with the daemon, as one environment has them (every plugin is listed, turned on or not). */
export function useEnvPlugins(env: () => string) {
  return useQuery(() => ({
    queryKey: keys.pluginsEnv(env()),
    queryFn: ({ signal }) => api<Plugin[]>("GET", base(env()), { signal }),
    staleTime: Infinity,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/**
 * The plugins that ship with the daemon, with the manifests a person reads, before any environment has them (the launch dialog turns some on in
 * the environment it makes). `409 plugins_unavailable` for a daemon without the service: the dialog then offers none.
 */
export function useShippedPlugins() {
  return useQuery(() => ({
    queryKey: keys.pluginsShipped,
    queryFn: ({ signal }) => api<ShippedPlugin[]>("GET", "/plugins/shipped", { signal }),
    staleTime: 60_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/**
 * One skill of a plugin with the text of its files, read when a person opens it (the review lists the skills; each is readable in full).
 * `digest` names the stored package of a third-party plugin ("" for the plugin the daemon offers under that name).
 */
export function usePluginSkill(
  plugin: () => string,
  skill: () => string,
  digest: () => string,
  enabled: () => boolean,
) {
  return useQuery(() => ({
    queryKey: keys.pluginSkill(plugin(), skill(), digest()),
    queryFn: ({ signal }) =>
      api<PluginSkillText>(
        "GET",
        `/plugins/${enc(plugin())}/skills/${enc(skill())}${digest() ? `?package=${enc(digest())}` : ""}`,
        { signal },
      ),
    staleTime: 60_000,
    retry: false,
    enabled: enabled() && session.auth().signedIn,
  }));
}

/**
 * The enabled plugins of every environment and the plugins that Vagrantfiles list and that wait for a person. The state stream's `plugins`
 * event feeds it; the request fills the first paint (`409 plugins_unavailable` for a daemon without the service: it is asked once).
 */
export function usePluginsOverview() {
  const qc = useQueryClient();
  return useQuery(() => ({
    queryKey: keys.pluginsOverview,
    queryFn: ({ signal }) =>
      fetchUnlessFed(qc, keys.pluginsOverview, () => api<PluginsOverview>("GET", "/plugins", { signal })),
    staleTime: Infinity,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/** Says no to the proposal of a Vagrantfile: the plugin stays off and is not offered again while the Vagrantfile lists it. */
export const declinePlugin = (env: string, name: string) => api<Plugin>("POST", `${base(env)}/${enc(name)}/:decline`);

/** Asks the plugin for its health now (the daemon asks every few seconds by itself, and makes at most one probe a second). */
export const probePlugin = (env: string, name: string) => api<Plugin>("POST", `${base(env)}/${enc(name)}/:probe`);

/** Turns a plugin on (with the hash of the manifest the person saw) or off. */
export const setPlugin = (env: string, name: string, body: PluginSetRequest) =>
  api<Plugin>("PUT", `${base(env)}/${enc(name)}`, { body });

/**
 * Stages a package beside the one a third-party plugin runs (no `accept`: the answer's `update` says what changes and nothing else does), or
 * makes it the one that runs (`accept` is the update's `hash` that the person saw; the data is kept).
 */
export const updatePlugin = (env: string, name: string, body: PluginUpdateRequest) =>
  api<Plugin>("POST", `${base(env)}/${enc(name)}/:update`, { body });

/** Drops the update that is staged beside a plugin; what runs does not change. */
export const discardPluginUpdate = (env: string, name: string) =>
  api<Plugin>("POST", `${base(env)}/${enc(name)}/:discard-update`);

/** Goes back to the package the plugin ran before its last update, with no new acceptance. The data is not rolled back. */
export const rollbackPlugin = (env: string, name: string) => api<Plugin>("POST", `${base(env)}/${enc(name)}/:rollback`);

/** Sets the typed settings of a third-party plugin that is on: `config` replaces what was set, and the plugin is restarted. */
export const setPluginSettings = (env: string, name: string, config: Record<string, string>) =>
  api<Plugin>("PUT", `${base(env)}/${enc(name)}/settings`, {
    body: { config },
  });

/**
 * Whether the data of a plugin may be deleted from the Volumes tab: the plugin is in the list and is off (the daemon refuses it while the
 * plugin is on, `volume_plugin_owned`). Not known (the list is not here yet, the daemon has no plugin service or doesn't ship that
 * plugin): no.
 */
export const dataDeletable = (list: Plugin[] | undefined, name: string) => {
  const p = list?.find((x) => x.name === name);
  return p !== undefined && !p.enabled;
};

/** The daemon has no plugin service (`409 plugins_unavailable`). */
export const pluginsUnavailable = (e: unknown) => e instanceof ApiError && e.code === "plugins_unavailable";

export const STATE_TEXT: Record<string, string> = {
  off: "Off",
  starting: "Starting",
  running: "Running",
  stopped: "Waiting for a running machine",
  error: "Failed",
};
export const STATE_TONE: Record<string, BadgeTone> = {
  off: "",
  starting: "info",
  running: "ok",
  stopped: "warn",
  error: "bad",
};

/** Callers of an endpoint, in words. */
export const CALLER_TEXT: Record<string, string> = {
  machine: "machines",
  person: "people",
  daemon: "the daemon",
  mcp: "AI agents",
};

export function useRefreshPlugins() {
  const qc = useQueryClient();
  return (env: string) => qc.invalidateQueries({ queryKey: keys.pluginsEnv(env) });
}

// ---- Third-party packages ---------------------------------------------------------------------------------------------------------------------

/** The packages the daemon holds, turned on somewhere or not (`409 plugins_unavailable` for a daemon without the service). */
export function usePluginPackages(enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.pluginPackages,
    queryFn: ({ signal }) => api<PluginPackage[]>("GET", "/plugin-packages", { signal }),
    staleTime: 30_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** What the daemon's policy allows for third-party plugins (`mode`: whether a package can be added at all, and the limits). */
export function usePluginPolicy() {
  return useQuery(() => ({
    queryKey: keys.pluginPolicy,
    queryFn: ({ signal }) => api<PluginPolicy>("GET", "/config/plugins", { signal }),
    staleTime: 60_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/**
 * Where each third-party plugin of this daemon comes from, by local name: what the places that show a plugin by its name only (the change log,
 * a volume's owner, a proposal) use to say "Third-party". `enabled` keeps a page from asking when it has no plugin to show. A name that is not
 * in the answer is built in, or not known (the list is not here yet, or the daemon has no plugin service).
 */
export function usePluginSources(enabled: () => boolean = () => true) {
  const q = usePluginPackages(enabled);
  return (name: string | undefined): PluginSource | undefined => {
    const p = name ? (q.data ?? []).find((x) => x.local_name === name) : undefined;
    return p ? sourceOfPackage(p) : undefined;
  };
}

/**
 * Sends a file to the daemon as the body of one request (a package is small: the daemon's limit is `max_package_mib`). `sha256` is the digest the
 * person expects, `as` the local name. The answer is the staged package with its review; `201` created or `200` the same bytes again.
 */
export const uploadPluginPackage = (file: Blob, o: { sha256?: string; as?: string } = {}) =>
  api<PluginPackage>("POST", "/plugin-packages", {
    blob: file,
    query: { sha256: o.sha256, as: o.as },
  });

/**
 * Has the daemon download a package from an address its configuration lists (`plugins.third_party.url_allow`) and stage it as an upload is staged.
 * `sha256` is required: the daemon keeps nothing that does not hash to it. `403 source_refused` for an address no pattern lists, `403 address_refused`
 * for one that is private.
 */
export const fetchPluginPackage = (body: PluginFetchRequest) =>
  api<PluginPackage>("POST", "/plugin-packages/:fetch", { body });

/** The publishers' keys a person trusts. */
export function useTrustList() {
  return useQuery(() => ({
    queryKey: keys.pluginTrust,
    queryFn: ({ signal }) => api<PluginTrustKey[]>("GET", "/plugin-trust", { signal }),
    staleTime: 30_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/** Puts a publisher's SSH public key (one line) on the trust list under a name. */
export const addTrustKey = (body: PluginTrustRequest) => api<PluginTrustKey>("POST", "/plugin-trust", { body });

/** Takes a key off the trust list. A plugin that runs from a package it signed stays on; the package shows an unlisted key from then on. */
export const removeTrustKey = (id: string) => api<unknown>("DELETE", `/plugin-trust/${enc(id)}`);

/** Removes a stored package; `409 plugin_in_use` (naming the environments) while any environment has it on. `deleteData` removes its volumes too. */
export const uninstallPluginPackage = (digest: string, deleteData: boolean) =>
  api<unknown>("DELETE", `/plugin-packages/${enc(digest)}`, {
    query: { delete_data: deleteData ? "true" : undefined },
  });

export function useRefreshPackages() {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: keys.pluginPackages });
}

/** What a change to the trust list changes: the list, and every place that says who signed (the packages, the plugins of every environment). */
export function useRefreshTrust() {
  const qc = useQueryClient();
  return () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: keys.pluginTrust }),
      qc.invalidateQueries({ queryKey: keys.pluginPackages }),
      qc.invalidateQueries({ queryKey: ["plugins-env"] }),
    ]);
}

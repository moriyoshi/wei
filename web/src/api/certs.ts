import { api, ApiError } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { usePluginsOverview } from "./plugins";
import { session } from "./session";
import { waitingGrantProposals } from "../lib/certs";
import type {
  CertGrant,
  CertGrantProposal,
  CertInternalList,
  CertIssueRequest,
  CertIssueResult,
  CertPolicy,
  CertAnchor,
  CertAnchorRequest,
  CertIssuedList,
  CertPin,
  CertPinRequest,
  CertRoot,
  CertsOverview,
  CertUpstreamDecision,
  CertUpstreamRequest,
  ClientCert,
  ClientCertRequest,
} from "./types";

const enc = encodeURIComponent;
const base = (env: string) => `/environments/${enc(env)}/certs`;

/**
 * One environment's certificate manager: the plugin's state, the authority, what is trusted, the requests that wait. The state stream's
 * `egress` and `plugins` events refresh it (its key is under the egress key); it is also read every 15 seconds, since the plugin's state can
 * change without an event of the stream's.
 */
export function useCerts(env: () => string) {
  return useQuery(() => ({
    queryKey: keys.certs(env()),
    queryFn: ({ signal }) => api<CertsOverview>("GET", base(env()), { signal }),
    staleTime: Infinity,
    refetchInterval: 15_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/** The issuance log, newest first: what was issued, never a key. `kind` is `inspection`, `ca` or `trust`; empty is all of them. */
export function useCertsIssued(env: () => string, kind: () => string) {
  return useQuery(() => ({
    queryKey: keys.certsIssued(env(), kind()),
    queryFn: ({ signal }) =>
      api<CertIssuedList>("GET", `${base(env())}/issued`, {
        signal,
        query: { kind: kind() || undefined, limit: 200 },
      }),
    staleTime: 5_000,
    refetchInterval: 15_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

export const addCertAnchor = (env: string, body: CertAnchorRequest) =>
  api<CertAnchor>("POST", `${base(env)}/trust/anchors`, { body });
export const addCertPin = (env: string, body: CertPinRequest) =>
  api<CertPin>("POST", `${base(env)}/trust/pins`, { body });
/** Removes an anchor or a pin (the answer is the same for one that is gone already). */
export const removeCertTrust = (env: string, id: string) => api<unknown>("DELETE", `${base(env)}/trust/${enc(id)}`);
export const listCertRequests = (env: string) => api<CertUpstreamRequest[]>("GET", `${base(env)}/requests`);
/** Trusts the authority a server showed, for the request's name (or `hosts`), or dismisses the request. Only a person may. */
export const decideCertRequest = (env: string, id: string, body: CertUpstreamDecision) =>
  api<unknown>("POST", `${base(env)}/requests/${enc(id)}`, { body });

/**
 * Imports a client certificate and its key. Plain `api()` calls, not a query: the key is in the body of this one request only, so it is never
 * in the query cache. The caller clears what it typed once this has been sent. The answer has no key.
 */
export const importClientCert = (env: string, body: ClientCertRequest) =>
  api<ClientCert>("POST", `${base(env)}/client`, { body });
/** One client certificate, with its chain (public) as PEM. */
export const getClientCert = (env: string, name: string) => api<ClientCert>("GET", `${base(env)}/client/${enc(name)}`);
/** Removes one; a certificate that rules name is refused (`409 client_cert_in_use`) unless `force`. */
export const removeClientCert = (env: string, name: string, force = false) =>
  api<unknown>("DELETE", `${base(env)}/client/${enc(name)}`, {
    query: force ? { force: "true" } : undefined,
  });
/** `409 client_cert_in_use`: rules name the certificate. */
export const isClientCertInUse = (e: unknown) => e instanceof ApiError && e.code === "client_cert_in_use";

/** The certificate manager is off in the environment (`409 plugin_off`). */
export const isPluginOff = (e: unknown) => e instanceof ApiError && e.code === "plugin_off";
/** The certificate manager is on but not running (`503 plugin_down`). */
export const isPluginDown = (e: unknown) => e instanceof ApiError && e.code === "plugin_down";

/**
 * The machines' own certificates that are live (no certificate, no key: the serial, the names, the dates, who asked), all of the environment's or
 * one machine's (`machine` empty: all). Read only while the plugin runs.
 */
export function useCertsInternal(env: () => string, machine: () => string, enabled: () => boolean = () => true) {
  return useQuery(() => ({
    queryKey: keys.certsInternal(env(), machine()),
    queryFn: ({ signal }) =>
      api<CertInternalList>("GET", `${base(env())}/internal`, {
        signal,
        query: { machine: machine() || undefined },
      }),
    staleTime: 5_000,
    refetchInterval: 15_000,
    retry: false,
    enabled: session.auth().signedIn && enabled(),
  }));
}

/** Lets a machine hold certificates for its own names and `names` besides; it replaces the machine's grant. Only a person may. */
export const setCertGrant = (env: string, machine: string, names: string[]) =>
  api<CertGrant>("PUT", `${base(env)}/grants/${enc(machine)}`, {
    body: { names },
  });
/** Takes the machine's grant away and revokes what it holds (also for a machine that has none). */
export const revokeCertGrant = (env: string, machine: string) =>
  api<unknown>("DELETE", `${base(env)}/grants/${enc(machine)}`);
/** Grants what the machine's Vagrantfile asks for. */
export const adoptCertGrant = (env: string, machine: string) =>
  api<CertGrant>("POST", `${base(env)}/grants/${enc(machine)}/adopt`);
/** Declines what the machine's Vagrantfile asks for; it stays declined until the Vagrantfile asks for something else. */
export const declineCertGrant = (env: string, machine: string) =>
  api<unknown>("POST", `${base(env)}/grants/${enc(machine)}/decline`);
/** Revokes a machine's certificate by its serial. */
export const revokeCertificate = (env: string, serial: string) =>
  api<unknown>("POST", `${base(env)}/internal/${enc(serial)}/revoke`);
/**
 * Has a certificate made for a machine. Not a query: when the plugin made the key (no `csr`) it is in this one answer, shown once, and so it
 * is never in the query cache. The caller drops it from the page when the person is done.
 */
export const issueCertificate = (env: string, body: CertIssueRequest) =>
  api<CertIssueResult>("POST", `${base(env)}/issue`, { body });
/** How many days a certificate lasts when it is issued. */
export const setCertPolicy = (env: string, days: number) =>
  api<CertPolicy>("PUT", `${base(env)}/policy`, {
    body: { lifetime_days: days },
  });
/** `409 cert_name_taken`: another machine's grant holds the name. */
export const isCertNameTaken = (e: unknown) => e instanceof ApiError && e.code === "cert_name_taken";

/** The environments where the certificate manager is turned on (the plugins overview lists the enabled ones). */
export function useCertsEnvironments(): () => string[] {
  const overview = usePluginsOverview();
  return () =>
    (overview.data?.environments ?? [])
      .filter((e) => e.plugins.some((x) => x.name === "certs" && x.enabled))
      .map((e) => e.environment);
}

/**
 * What Vagrantfiles ask for in `certificates` and nobody has answered, over the environments where the certificate manager is on (the cards
 * of the tray of requests from machines). Asked every 30 seconds; an answer given in this window asks again. An environment whose plugin is
 * not running shows nothing, so that one that is down does not take the cards of the others away.
 */
export function useWaitingGrantProposals(): (() => { env: string; proposal: CertGrantProposal }[]) & {
  ready: () => boolean;
} {
  const envs = useCertsEnvironments();
  const q = useQuery(() => ({
    queryKey: keys.certsWaiting(envs()),
    queryFn: async ({ signal }) => {
      const lists = await Promise.all(
        envs().map(async (env) => {
          try {
            const r = await api<CertsOverview>("GET", base(env), { signal });
            return waitingGrantProposals(r.proposals).map((proposal) => ({ env, proposal }));
          } catch {
            return [];
          }
        }),
      );
      return lists.flat();
    },
    staleTime: 10_000,
    refetchInterval: 30_000,
    retry: false,
    placeholderData: (prev) => prev,
    enabled: session.auth().signedIn && envs().length > 0,
  }));
  const list = () => (envs().length > 0 ? (q.data ?? []) : []);
  /** True once the list is the daemon's answer: nothing is "new" in what was there before the window looked. */
  const ready = () => envs().length === 0 || (q.isSuccess && !q.isPlaceholderData);
  return Object.assign(list, { ready });
}

/** Makes one of the two authorities (`environment` or `inspection`) and its issuer again. Only a person does this. */
export const rotateCertCA = (env: string, kind: "environment" | "inspection") =>
  api<CertRoot>("POST", `${base(env)}/ca/${kind}/rotate`);

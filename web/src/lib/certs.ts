import type {
  BadgeTone,
  CertGrant,
  CertGrantProposal,
  CertInternal,
  CertIssued,
  CertUpstreamRequest,
  EgressAuthority,
  EgressCoverage,
} from "../api/types";
import { count } from "./words";
import { plain, splitList } from "./egress";

// The certificate manager (the `certs` plugin) as the page says it. What a server showed, and what a machine's agent reports, are text
// from outside: every piece of it goes through `plain` before it is drawn, and none of it is a link, a command or an address to use.

/** The plugin's state, in words, with the tone of its badge. */
export function managerWords(state: string | undefined): {
  text: string;
  tone: BadgeTone;
} {
  switch (state) {
    case "running":
      return { text: "Running", tone: "ok" };
    case "starting":
      return { text: "Starting", tone: "info" };
    case "stopped":
      return { text: "Waiting for a running machine", tone: "warn" };
    case "error":
      return { text: "Failed", tone: "bad" };
    default:
      return { text: "Off", tone: "" };
  }
}

const STATE_PHRASE: Record<string, string> = {
  off: "off",
  starting: "starting",
  stopped: "waiting for a running machine",
  error: "failed",
};

/** The line of the banner when a rule inspects HTTPS and the manager does not run: what happens, and in which environment. */
export function authorityBanner(a: Pick<EgressAuthority, "environment" | "state" | "serving_cached">): string {
  const why = `the certificate manager is ${STATE_PHRASE[a.state] ?? a.state}`;
  // With the cache serving, names visited before keep working; the others are refused (and with the environment's opt-out, all are).
  if (a.serving_cached)
    return `HTTPS inspection in ${plain(a.environment)} goes on only for names the host already has a certificate for: ${why}, and the other names are refused.`;
  return `HTTPS inspection is refused in ${plain(a.environment)}: ${why}.`;
}

/** The environments where inspection is refused, for the banner: the ones whose manager is not ready, in name order. */
export function authoritiesDown(list: readonly EgressAuthority[] | undefined): EgressAuthority[] {
  return (list ?? []).filter((a) => !a.ready).sort((a, b) => a.environment.localeCompare(b.environment));
}

/** The requests to trust a server's authority that wait, the oldest first. */
export function waitingUpstream(list: readonly CertUpstreamRequest[] | undefined): CertUpstreamRequest[] {
  return [...(list ?? [])].sort((a, b) => Date.parse(a.first_at) - Date.parse(b.first_at));
}

/** `host:port` of a request; an IPv6 address would need brackets, but a request is for a name. */
export const upstreamTarget = (r: Pick<CertUpstreamRequest, "host" | "port">) => `${plain(r.host)}:${r.port}`;

/** "web", "web and db", "web, db and 2 more": the machines whose connections failed. */
export function upstreamMachines(r: Pick<CertUpstreamRequest, "machines">): string {
  const m = r.machines.map(plain);
  if (m.length === 0) return "A machine";
  if (m.length === 1) return m[0]!;
  if (m.length === 2) return `${m[0]} and ${m[1]}`;
  if (m.length === 3) return `${m[0]}, ${m[1]} and ${m[2]}`;
  return `${m[0]}, ${m[1]} and ${m.length - 2} more`;
}

/** What the server showed, in one phrase: a self-signed certificate, or one issued by someone. */
export function upstreamShown(r: Pick<CertUpstreamRequest, "self_signed" | "issuer" | "is_ca">): string {
  if (r.self_signed) return r.is_ca ? "a self-signed authority" : "a self-signed certificate";
  return `a certificate issued by ${plain(r.issuer) || "an authority the host does not know"}`;
}

/** The label of the button that trusts: it names the one name that the trust would be for. */
export const trustLabel = (r: Pick<CertUpstreamRequest, "host">) => `Trust for ${plain(r.host)}`;

/** What trusting means, for the card: one name, never the world. */
export function trustExplanation(r: Pick<CertUpstreamRequest, "host" | "is_ca" | "self_signed">): string {
  const what = r.is_ca ? "this authority" : "this certificate";
  return `Trusting means the host accepts ${what} for ${plain(r.host)} only. It does not trust it for any other name, and a machine never sees the choice.`;
}

/** The announcement for a screen reader when a request arrives. */
export function upstreamAnnouncement(r: CertUpstreamRequest, total: number): string {
  return `Certificate request: ${upstreamMachines(r)} reached ${upstreamTarget(r)}, which showed ${upstreamShown(r)}. ${total} waiting.`;
}

/** Hosts typed in a field: separated by spaces or commas, 1 to 16, never `*` alone, an address or a range. */
export function parseHosts(text: string): { ok: true; hosts: string[] } | { ok: false; error: string } {
  const hosts = splitList(text).map((h) => h.toLowerCase());
  if (hosts.length === 0) return { ok: false, error: "Give at least one name." };
  if (hosts.length > 16) return { ok: false, error: "At most 16 names." };
  for (const h of hosts) {
    if (h === "*" || h.startsWith("**"))
      return {
        ok: false,
        error: `${h} is not one name: use a name, or *.name for one label.`,
      };
    if (/^[\d.]+(\/\d+)?$/.test(h) || h.includes(":") || h.includes("/"))
      return {
        ok: false,
        error: `${h} is an address or a range: give a name.`,
      };
    if (!/^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/.test(h))
      return {
        ok: false,
        error: `${h} is not a name: use letters, digits, dots and hyphens.`,
      };
  }
  return { ok: true, hosts };
}

/** 64 hex digits, as a pin's key hash is written (colons and spaces are allowed on input, and dropped). */
export function parseSpki(text: string): { ok: true; hex: string } | { ok: false; error: string } {
  const hex = text.replace(/[\s:]/g, "").toLowerCase();
  if (!/^[0-9a-f]{64}$/.test(hex))
    return {
      ok: false,
      error: "A key hash is 64 hexadecimal digits (SHA-256).",
    };
  return { ok: true, hex };
}

/** One certificate in PEM: what is plainly wrong before the request (the daemon says the rest). */
export function checkPem(text: string): string | undefined {
  const t = text.trim();
  if (!t) return "Paste a certificate in PEM form.";
  if (/PRIVATE KEY/.test(t))
    return "That is a private key. Never paste a key: paste the certificate (BEGIN CERTIFICATE).";
  if (!/^-----BEGIN CERTIFICATE-----[\s\S]+-----END CERTIFICATE-----$/.test(t))
    return "That is not a certificate in PEM form (BEGIN CERTIFICATE).";
  if ((t.match(/-----BEGIN CERTIFICATE-----/g) ?? []).length !== 1) return "Paste one certificate.";
  if (t.length > 8192) return "A certificate is at most 8192 characters.";
  return undefined;
}

/** Names a client certificate may have (the daemon's name pattern). */
export const CLIENT_CERT_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/;

/** What is plainly wrong with the client certificate that was pasted (a chain, leaf first: at most 8, 24 KiB), before it is sent. */
export function checkClientCertPem(text: string): string | undefined {
  const t = text.trim();
  if (!t) return "Choose or paste the certificate in PEM form.";
  if (/PRIVATE KEY/.test(t))
    return "That is a private key. The certificate goes here (BEGIN CERTIFICATE); the key has its own box.";
  if (!/^-----BEGIN CERTIFICATE-----[\s\S]+-----END CERTIFICATE-----$/.test(t))
    return "That is not a certificate in PEM form (BEGIN CERTIFICATE). For a PKCS#12 file, convert it first (see the hint).";
  if ((t.match(/-----BEGIN CERTIFICATE-----/g) ?? []).length > 8)
    return "At most 8 certificates: the certificate, then its intermediates.";
  if (t.length > 24576) return "The certificate chain is at most 24576 characters.";
  return undefined;
}

/** The same for the key: unencrypted PEM, one key. The daemon decides the rest (the type, the size, whether it matches). */
export function checkClientKeyPem(text: string): string | undefined {
  const t = text.trim();
  if (!t) return "Choose or paste the private key in PEM form.";
  if (/ENCRYPTED|Proc-Type/.test(t))
    return "That key is encrypted with a passphrase. Remove it first (see the hint): the host can't ask for one.";
  if (/BEGIN CERTIFICATE/.test(t)) return "That is a certificate. The key goes here (BEGIN PRIVATE KEY).";
  if (!/^-----BEGIN (RSA |EC )?PRIVATE KEY-----[\s\S]+-----END (RSA |EC )?PRIVATE KEY-----$/.test(t))
    return "That is not a private key in PEM form (BEGIN PRIVATE KEY, BEGIN RSA PRIVATE KEY or BEGIN EC PRIVATE KEY).";
  if (t.length > 8192) return "A key is at most 8192 characters.";
  return undefined;
}

/** The certificates that end within 14 days (or have ended), for the warning above the list. */
export const endingSoon = <T extends { expires_soon: boolean }>(list: readonly T[] | undefined): T[] =>
  (list ?? []).filter((c) => c.expires_soon);

/** "api.example.com (web), registry.corp": the rules that name a certificate, in words. */
export const clientCertRulesWords = (rules: readonly { host: string; machine?: string }[]): string =>
  rules.map((r) => (r.machine ? `${plain(r.host)} (${plain(r.machine)})` : plain(r.host))).join(", ");

export const ISSUED_FILTERS = [
  { id: "", label: "All" },
  { id: "inspection", label: "Leaves" },
  { id: "ca", label: "Authority" },
  { id: "trust", label: "Trust" },
  { id: "internal", label: "Machines' certificates" },
  { id: "grant", label: "Grants" },
] as const;
export type IssuedFilter = (typeof ISSUED_FILTERS)[number]["id"];

export function issuedKindWords(k: CertIssued["kind"]): {
  text: string;
  tone: BadgeTone;
} {
  switch (k) {
    case "inspection":
      return { text: "Leaf", tone: "info" };
    case "ca":
      return { text: "Authority", tone: "warn" };
    case "internal":
      return { text: "Machine", tone: "info" };
    case "grant":
      return { text: "Grant", tone: "" };
    default:
      return { text: "Trust", tone: "" };
  }
}

/** Where a line of the log came from, in words: `by` as the daemon wrote it. */
export const issuedBy = (e: Pick<CertIssued, "by">) => plain(e.by) || "the daemon";

/** The words for one line of an agent's account of which programs trust the CA. */
export function coverageWords(s: EgressCoverage["state"]): {
  text: string;
  tone: BadgeTone;
} {
  switch (s) {
    case "covered":
      return { text: "Trusts it", tone: "ok" };
    case "not_covered":
      return { text: "Does not trust it", tone: "warn" };
    default:
      return { text: "Not known", tone: "" };
  }
}

/** How many of the lines say the CA is not trusted by a program: the one number worth a glance. */
export const uncovered = (list: readonly EgressCoverage[] | undefined) =>
  (list ?? []).filter((c) => c.state === "not_covered").length;

export const uncoveredWords = (n: number) =>
  n === 0
    ? ""
    : `${count(n, "kind of program", "kinds of program")} the machine's agent says ${n === 1 ? "does" : "do"} not trust it.`;

// ---- the machines' own certificates ----

/**
 * Names typed in the grant form: separated by spaces or commas, at most 16. A label (`api`) is a name under the environment's zone; the
 * daemon checks the rest (inside the zone or the peers range, no wildcard, none held by another machine) and says which one is wrong.
 */
export function parseGrantNames(text: string): { ok: true; names: string[] } | { ok: false; error: string } {
  const names = splitList(text).map((n) => n.toLowerCase());
  if (names.length > 16) return { ok: false, error: "At most 16 names." };
  for (const n of names) {
    if (n.includes("*"))
      return {
        ok: false,
        error: `${n} has a wildcard: a certificate is for named hosts only.`,
      };
    if (!/^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$/.test(n))
      return {
        ok: false,
        error: `${n} is not a name: use letters, digits, dots and hyphens.`,
      };
  }
  return { ok: true, names: [...new Set(names)] };
}

/** Whether a name is a label (no dot): the daemon makes it `<label>.<zone>`. */
export const isLabel = (n: string) => !n.includes(".");

/** "web.shop.wei.internal and api.shop.wei.internal": what a grant lets the machine hold a certificate for. */
export function grantWords(g: Pick<CertGrant, "own" | "names">): string {
  const all = [...(g.own ? [g.own] : []), ...g.names].map(plain);
  if (all.length === 0) return "no name (the machine's name is not a plain DNS label: give it names)";
  return all.join(", ");
}

/** Where a grant came from, in words. */
export const grantSourceWords = (s: CertGrant["source"]) =>
  s === "vagrantfile" ? "adopted from the Vagrantfile" : "a person";

/** What a proposal asks for, in words ("its own names" when it adds none). */
export function proposalWords(p: Pick<CertGrantProposal, "names">): string {
  return p.names.length === 0
    ? "certificates for its own names"
    : `certificates for its own names and ${p.names.map(plain).join(", ")}`;
}

/** The key of a proposal's card in the tray of requests (a machine has one at a time). */
export const grantProposalKey = (env: string, machine: string) => `cert-grant:${env}/${machine}`;

/** The proposals that wait for an answer: not declined (a declined one stays in the section until the Vagrantfile asks for something else). */
export const waitingGrantProposals = (l: readonly CertGrantProposal[] | undefined) =>
  (l ?? []).filter((x) => x.state === "pending");

/** What the screen reader hears when a Vagrantfile asks for certificates for a machine. */
export function grantProposalAnnouncement(env: string, p: CertGrantProposal, waitingNow: number): string {
  const n = waitingNow > 1 ? ` ${waitingNow} requests are waiting.` : "";
  return `The Vagrantfile of ${plain(p.machine)} in ${plain(env)} asks for ${proposalWords(p)}, and waits for you.${n}`;
}

/** The state of one of the machines' certificates, with a tone that is not colour alone. */
export function internalState(
  c: Pick<CertInternal, "revoked" | "not_after">,
  now: number,
): { text: string; tone: BadgeTone } {
  if (c.revoked) return { text: "Revoked", tone: "bad" };
  const left = Date.parse(c.not_after) - now;
  if (left <= 0) return { text: "Ended", tone: "" };
  return left < 2 * 86400_000 ? { text: "Ends soon", tone: "warn" } : { text: "Live", tone: "ok" };
}

/** The lifetime typed in the policy form: a whole number of days, 1 to 90. */
export function parseDays(text: string): { ok: true; days: number } | { ok: false; error: string } {
  const t = text.trim();
  if (!/^\d+$/.test(t)) return { ok: false, error: "A whole number of days, 1 to 90." };
  const n = Number(t);
  if (n < 1 || n > 90) return { ok: false, error: "1 to 90 days." };
  return { ok: true, days: n };
}

/** What is plainly wrong with a certificate request that was pasted (the daemon checks the rest: its names, key and uses). */
export function checkCsrPem(text: string): string | undefined {
  const t = text.trim();
  if (!t) return undefined; // none: the plugin makes the key
  if (/PRIVATE KEY/.test(t))
    return "That is a private key. Never paste a key: paste the certificate request (BEGIN CERTIFICATE REQUEST).";
  if (!/^-----BEGIN CERTIFICATE REQUEST-----[\s\S]+-----END CERTIFICATE REQUEST-----$/.test(t))
    return "That is not a certificate request in PEM form (BEGIN CERTIFICATE REQUEST).";
  if (t.length > 8192) return "A request is at most 8192 characters.";
  return undefined;
}

/** The file names of what a person's issue gives: the certificate, the issuer, the root and (once) the key. */
export const issuedFileName = (machine: string, what: "cert" | "chain" | "root" | "key") => `${machine}-${what}.pem`;

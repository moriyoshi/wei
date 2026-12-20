import type {
  BadgeTone,
  SSHAgentAsked,
  SSHAgentDecision,
  SSHAgentLogEntry,
  SSHAgentMachine,
  SSHAgentPolicy,
  SSHAgentPurpose,
} from "../api/types";
import { middleTruncate, notificationsSupported, notifyOptIn, plain } from "./egress";
import { count } from "./words";

// What the ssh-agent pages show and send, as plain functions, so that each can be tested without a page. What a machine said (the user it
// logs in as, the program that asked) is untrusted text: it goes through `plain` and is shown as text, never as markup or a link. What
// the person's own agent said (a key's comment) is the person's, but it is shown the same way.

// ---- a signature that waits ---------------------------------------------------------------------------------------------------------

/** The requests that wait for a person, the oldest first. One that was answered or gave up is not asked about again. */
export function waitingSignatures(list: readonly SSHAgentAsked[] | undefined): SSHAgentAsked[] {
  return (list ?? [])
    .filter((p) => p.state === "waiting")
    .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));
}

/** `SHA256:` and the first characters, for a place that is small: the whole goes in a `title`. */
export function shortFingerprint(fp: string | undefined): string {
  const f = plain(fp);
  return f.length > 22 ? `${f.slice(0, 18)}…` : f;
}

/** The host a login is for, as the person's own `hosts` policy names it, else the host key's fingerprint. */
export function hostText(p: Pick<SSHAgentPurpose, "host_names" | "host_fingerprint">): string {
  const names = (p.host_names ?? []).map(plain).filter(Boolean);
  if (names.length)
    return names.length > 2 ? `${names[0]}, ${names[1]} and ${names.length - 2} more` : names.join(" or ");
  return p.host_fingerprint ? `a host with the key ${shortFingerprint(p.host_fingerprint)}` : "a host it does not name";
}

/** What the request is for, as a verb phrase: "log in to github.com as git". The user is the machine's word, so it is cut short. */
export function purposeText(p: SSHAgentPurpose): string {
  switch (p.kind) {
    case "userauth": {
      const user = plain(p.user);
      return `log in to ${hostText(p)}${user ? ` as ${middleTruncate(user, 32)}` : ""}`;
    }
    case "sshsig": {
      const ns = plain(p.namespace);
      return ns === "git"
        ? "sign a message for Git (a commit or a tag)"
        : `sign a message${ns ? ` in the namespace ${middleTruncate(ns, 32)}` : ""}`;
    }
    default:
      return `sign data that is not a login or a signed message${p.digest ? ` (SHA-256 ${plain(p.digest).slice(0, 12)}…)` : ""}`;
  }
}

/** A request whose answer can last for a while: a login (the same host) or a signed message (the same namespace). Other data is allowed once only. */
export const grantable = (p: Pick<SSHAgentAsked, "purpose">) =>
  p.purpose.kind === "userauth" || p.purpose.kind === "sshsig";

/** What "for a while" covers, in words: the same key, for the same host or namespace. */
export function grantCovers(p: Pick<SSHAgentAsked, "purpose">): string {
  const k = p.purpose;
  if (k.kind === "userauth") return `the same key, for logins to ${hostText(k)}`;
  if (k.kind === "sshsig") return `the same key, for messages in the namespace ${plain(k.namespace) || "(none)"}`;
  return "";
}

/** "5 minutes", "1 hour", "4 hours", "1 day". */
export function minutesWords(n: number): string {
  if (n % 1440 === 0) return count(n / 1440, "day");
  if (n % 60 === 0) return count(n / 60, "hour");
  return count(n, "minute");
}

const STEPS = [5, 15, 30, 60, 240, 1440];
/** The lengths that a menu offers: the usual ones up to the daemon's longest, and the longest itself. */
export function minuteChoices(max: number): number[] {
  const m = max > 0 ? max : 60;
  const out = STEPS.filter((s) => s < m);
  out.push(m);
  return out;
}
/** What the button says without opening the menu: 15 minutes, or the longest when that is less. */
export const defaultMinutes = (max: number) => Math.min(15, max > 0 ? max : 60);

export type Choice = { kind: "once" } | { kind: "minutes"; minutes: number } | { kind: "deny" };

export function decisionBody(c: Choice): SSHAgentDecision {
  switch (c.kind) {
    case "once":
      return { decision: "allow", scope: "once" };
    case "minutes":
      return { decision: "allow", scope: "minutes", minutes: c.minutes };
    default:
      return { decision: "deny", scope: "once" };
  }
}

/** The line a screen reader hears when a request arrives. */
export function announcement(p: SSHAgentAsked, waiting: number): string {
  return `SSH signature request: ${plain(p.machine)} wants to ${purposeText(p.purpose)}. ${waiting} waiting.`;
}

/** The words of an answer that was taken, for the live region. */
export function decidedText(p: SSHAgentAsked, c: Choice): string {
  const what = `${plain(p.machine)} ${purposeText(p.purpose)}`;
  switch (c.kind) {
    case "once":
      return `Allowed once: ${what}`;
    case "minutes":
      return `Allowed for ${minutesWords(c.minutes)}: ${what}`;
    default:
      return `Denied: ${what}`;
  }
}

/** What a person is told when the request was decided already, in the other window's way. */
export const DECIDED_ELSEWHERE = "Already decided in another window";

/**
 * The same, with the answer that stands when the stream has it (the `409` does not say what it is; the overview that follows does).
 * "Already allowed for 15 minutes in another window".
 */
export function standingNote(p: Pick<SSHAgentAsked, "state" | "scope"> | undefined): string {
  const verb = p?.state === "allowed" ? "allowed" : p?.state === "denied" ? "denied" : "";
  if (!verb) return DECIDED_ELSEWHERE;
  return `Already ${verb}${p?.scope === "once" ? " once" : p?.scope === "minutes" ? " for a while" : ""} in another window`;
}

/** What a notification says: the machine's name and what it wants, cut short, and nothing else of what the machine sent. */
export function notificationText(p: SSHAgentAsked): {
  title: string;
  body: string;
} {
  return {
    title: "wei: a machine asks to sign with your SSH key",
    body: `${middleTruncate(plain(p.machine), 40)} wants to ${middleTruncate(purposeText(p.purpose), 80)}`,
  };
}

// ---- the policy form ----------------------------------------------------------------------------------------------------------------

export type Confirm = "each" | "never";
export type Source = "any" | "cli" | "daemon";

/** The form of a machine's policy. Keys and hosts are one on each line. */
export interface PolicyForm {
  confirm: Confirm;
  /** `all`: every key the agent has; `some`: only those listed. */
  keysMode: "all" | "some";
  keys: string;
  hostsMode: "any" | "some";
  hosts: string;
  source: Source;
}

export const FINGERPRINT = /^SHA256:[A-Za-z0-9+/]{43}$/;

/** Lines as a person wrote them: trimmed, with the empty ones and the `#` comments dropped, and each once. */
export function lines(text: string): string[] {
  const out: string[] = [];
  for (const l of text.split(/\r?\n/)) {
    const t = l.trim();
    if (t && !t.startsWith("#") && !out.includes(t)) out.push(t);
  }
  return out;
}

export function formOf(p: Pick<SSHAgentPolicy, "keys" | "hosts" | "confirm" | "source"> | undefined): PolicyForm {
  return {
    confirm: p?.confirm === "never" ? "never" : "each",
    keysMode: p?.keys?.length ? "some" : "all",
    keys: (p?.keys ?? []).join("\n"),
    hostsMode: p?.hosts?.length ? "some" : "any",
    hosts: (p?.hosts ?? []).join("\n"),
    source: p?.source === "cli" || p?.source === "daemon" ? p.source : "any",
  };
}

/** The policy the form says. Nothing is sent for what is not restricted, so the daemon's defaults apply. */
export function policyOf(f: PolicyForm, enabled: boolean): SSHAgentPolicy {
  const keys = f.keysMode === "some" ? lines(f.keys) : [];
  const hosts = f.hostsMode === "some" ? lines(f.hosts) : [];
  return {
    enabled,
    ...(keys.length ? { keys } : {}),
    ...(hosts.length ? { hosts } : {}),
    confirm: f.confirm,
    source: f.source,
  };
}

/** The same policy, said the same way? (The form's whitespace and order of keys do not matter; the order of lines does not either.) */
export function sameForm(a: PolicyForm, b: PolicyForm): boolean {
  const norm = (f: PolicyForm) =>
    JSON.stringify([
      f.confirm,
      f.keysMode === "some" ? [...lines(f.keys)].sort() : [],
      f.hostsMode === "some" ? [...lines(f.hosts)].sort() : [],
      f.source,
    ]);
  return norm(a) === norm(b);
}

/** Every key, no questions: what only an explicit "never" with no restriction at all gives. */
export const wideOpen = (p: Pick<SSHAgentPolicy, "confirm" | "keys" | "hosts">) =>
  p.confirm === "never" && !(p.keys?.length ?? 0) && !(p.hosts?.length ?? 0);

export type FormErrors = Record<string, string>;

/** The daemon's rules, checked before asking. Keys are JSON pointers, like the daemon's field errors (`/keys/1`, `/hosts/0`). */
export function checkForm(f: PolicyForm): FormErrors {
  const e: FormErrors = {};
  if (f.keysMode === "some") {
    const keys = lines(f.keys);
    if (!keys.length) e["/keys"] = "List at least one key, or choose every key.";
    else if (keys.length > 256) e["/keys"] = "At most 256 keys.";
    else
      keys.forEach((k, i) => {
        if (!FINGERPRINT.test(k))
          e[`/keys/${i}`] =
            `${middleTruncate(plain(k), 40)} is not a SHA256 fingerprint: SHA256: and 43 characters, as ssh-keygen -l prints it.`;
      });
  }
  if (f.hostsMode === "some") {
    const hosts = lines(f.hosts);
    if (!hosts.length) e["/hosts"] = "List at least one host, or choose any host.";
    else if (hosts.length > 128) e["/hosts"] = "At most 128 hosts.";
    else
      hosts.forEach((h, i) => {
        if (h.length > 2048) e[`/hosts/${i}`] = "A line of at most 2048 characters.";
      });
  }
  return e;
}

/** The first text a person should read for a field: the form's own, or the daemon's (a name no known_hosts file resolves is the daemon's to say). */
export function fieldErrorsOf(fields: readonly { pointer: string; reason: string }[]): FormErrors {
  const e: FormErrors = {};
  for (const f of fields) if (!e[f.pointer]) e[f.pointer] = f.reason;
  return e;
}

/** The line numbers (of the non-empty lines) that the errors name for a list: `/keys/2` is the third entry. */
export function entryErrors(errors: FormErrors, list: "keys" | "hosts"): { entry: number; text: string }[] {
  const out: { entry: number; text: string }[] = [];
  for (const [ptr, text] of Object.entries(errors)) {
    const m = new RegExp(`^/${list}/(\\d+)$`).exec(ptr);
    if (m) out.push({ entry: Number(m[1]) + 1, text });
  }
  return out.sort((a, b) => a.entry - b.entry);
}

export const SOURCE_WORDS: Record<Source, { label: string; why: string }> = {
  any: {
    label: "The session's own agent, else the daemon's",
    why: "wei ssh offers your command line's agent for the session it opens; web terminals and provisioners use the daemon's agent.",
  },
  cli: {
    label: "Only an agent that a command line offers",
    why: "Web terminals and provisioners have no agent.",
  },
  daemon: {
    label: "Only the daemon's agent",
    why: "Your command line's agent is not used.",
  },
};

/** Whose policy it is, in words. */
export function originWords(m: Pick<SSHAgentMachine, "origin"> | undefined): string {
  switch (m?.origin) {
    case "person":
      return "Set by a person";
    case "vagrantfile":
      return "From the Vagrantfile";
    default:
      return "Not set by anyone";
  }
}

/**
 * What a session that has no command line behind it (a web terminal, a provisioner) gets of the person's agent, for a machine that
 * forwards: `ok`, `none` (no `SSH_AUTH_SOCK`: `why` is the daemon's reason), `down` (a socket whose agent does not answer) or `failed`
 * (the machine could not make the socket). What the daemon found at the last session wins; with none yet it is worked out from the policy
 * and the daemon's own agent, which is all that decides it for such a session (it never carries an agent of a command line).
 */
export type AgentReach =
  | { state: "ok" }
  | {
      state: "none";
      why: "no_agent" | "no_lease" | "no_daemon_agent";
      message?: string;
    }
  | { state: "down" | "failed"; message?: string };

export function agentReach(
  m: Pick<SSHAgentMachine, "enabled" | "policy" | "global" | "last_session"> | undefined,
  globalMessage?: string,
): AgentReach | undefined {
  if (!m?.enabled) return undefined;
  const l = m.last_session;
  if (l && !l.socket) {
    if (l.why === "machine_failed") return { state: "failed", message: l.message };
    if (l.why === "no_lease" || l.why === "no_daemon_agent" || l.why === "no_agent")
      return { state: "none", why: l.why, message: l.message };
  }
  if (l?.socket && l.why === "agent_down") return { state: "down", message: l.message };
  if (l?.socket) return { state: "ok" };
  const source = m.policy.source ?? "any";
  if (source === "cli") return { state: "none", why: "no_lease" };
  if (m.global === "absent")
    return {
      state: "none",
      why: source === "daemon" ? "no_daemon_agent" : "no_agent",
    };
  if (m.global === "down") return { state: "down", message: globalMessage };
  return { state: "ok" };
}

/** The sentence for a machine whose web terminals and provisioners get no working agent; empty when they do. Markup-free text. */
export function reachWords(r: AgentReach | undefined): string {
  if (!r || r.state === "ok") return "";
  const m = r.message ? plain(r.message) : "";
  switch (r.state) {
    case "none":
      if (r.why === "no_lease")
        return "Web terminals and provisioners get no agent: this machine takes only the agent of a command line. Use wei ssh from a shell that has an agent, or let it use any agent.";
      if (r.why === "no_daemon_agent")
        return "No session gets an agent: this machine takes only the daemon's agent, and the daemon has none. Set ssh_agent.socket or ssh_agent.command in its configuration (docs/ssh-agent.md), or let it use any agent.";
      return "Web terminals and provisioners get no agent: the daemon has none. Set ssh_agent.socket or ssh_agent.command in its configuration (docs/ssh-agent.md), or use wei ssh from a shell that has an agent.";
    case "down":
      return `The daemon's agent does not answer${m ? `: ${m}` : "."} A session gets a socket, and nothing signs through it.`;
    default:
      return `The last session could not get an agent socket${m ? `: ${m}` : "."}`;
  }
}

/** One line for a terminal of a machine that forwards: why this shell has no agent that works. Empty when it has one. */
export function terminalReachWords(r: AgentReach | undefined): string {
  if (!r || r.state === "ok") return "";
  const m = r.message ? plain(r.message) : "";
  switch (r.state) {
    case "none":
      return `SSH agent forwarding is on for this machine, but this terminal has no SSH_AUTH_SOCK: ${
        r.why === "no_lease"
          ? "the machine takes only the agent of a command line, and a web terminal has none."
          : r.why === "no_daemon_agent"
            ? "the machine takes only the daemon's agent, and the daemon has none."
            : "the daemon has no agent of its own to give a web terminal."
      }`;
    case "down":
      return `This terminal has an agent socket, but the daemon's agent behind it does not answer${m ? `: ${m}` : "."}`;
    default:
      return `SSH agent forwarding is on for this machine, but this terminal has no SSH_AUTH_SOCK${m ? `: ${m}` : "."}`;
  }
}

const dismissKey = (env: string, machine: string) => `wei.sshAgentReach.${env}/${machine}`;
/** Whether the person closed the note about the terminal's agent for this machine, in this tab. What it said last is kept, so that a different reason shows again. */
export function reachDismissed(env: string, machine: string, text: string): boolean {
  try {
    return sessionStorage.getItem(dismissKey(env, machine)) === text;
  } catch {
    return false;
  }
}
export function dismissReach(env: string, machine: string, text: string): void {
  try {
    sessionStorage.setItem(dismissKey(env, machine), text);
  } catch {
    // Storage is not available: the note comes back with the page.
  }
}

/** A short word for the Overview's row; empty when all is well. */
export function reachLabel(r: AgentReach | undefined): string {
  switch (r?.state) {
    case "none":
      return r.why === "no_lease" ? "Only for wei ssh" : "No agent for web terminals";
    case "down":
      return "Agent not answering";
    case "failed":
      return "No socket";
    default:
      return "";
  }
}

// ---- the log: what is in force, and what happened -------------------------------------------------------------------------------------

export interface ActiveGrant {
  /** The key (fingerprint) and what it was granted for: the same host for a login, the same namespace for a signed message. */
  key: string;
  purpose: SSHAgentPurpose;
  /** When it ends. */
  until: string;
  by?: string;
}

/**
 * The grants of one machine that are still running, from the log: an "allow for N minutes" writes a `grant` line whose reason is its end. The
 * API has no list of them (and no way to end one: a change of the policy, or the machine stopping, ends them all), so what the log
 * holds is what can be shown. A policy set after a grant ended it, so it is not listed.
 */
export function activeGrants(entries: readonly SSHAgentLogEntry[], machine: string, nowMs: number): ActiveGrant[] {
  const mine = entries.filter((e) => e.machine === machine);
  let lastPolicy = -Infinity;
  for (const e of mine) if (e.kind === "policy") lastPolicy = Math.max(lastPolicy, Date.parse(e.time));
  const byKey = new Map<string, ActiveGrant>();
  for (const e of mine) {
    if (e.kind !== "grant" || !e.key) continue;
    const until = Date.parse(e.reason ?? "");
    if (!Number.isFinite(until) || until <= nowMs || Date.parse(e.time) < lastPolicy) continue;
    const what =
      e.purpose?.kind === "sshsig" ? `sig:${e.purpose.namespace ?? ""}` : `ua:${e.purpose?.host_fingerprint ?? ""}`;
    byKey.set(`${e.key}|${what}`, {
      key: e.key,
      purpose: e.purpose ?? { kind: "other" },
      until: e.reason!,
      by: e.by,
    });
  }
  return [...byKey.values()].sort((a, b) => Date.parse(a.until) - Date.parse(b.until));
}

const KIND_WORDS: Record<string, string> = {
  sign: "Signed",
  refuse: "Refused",
  ask: "Asked you",
  decide: "You decided",
  grant: "Grant",
  list: "Listed keys",
  bind: "Host key bound",
  lease: "Agent offered",
  policy: "Policy set",
};
export const logKindWords = (kind: string) => KIND_WORDS[kind] ?? plain(kind);

/** The tone of a log line: refusals are bad, answers that allowed are ok. */
export function logTone(e: Pick<SSHAgentLogEntry, "kind" | "outcome">): BadgeTone {
  if (e.kind === "refuse" || e.outcome === "denied" || e.outcome === "refused") return "bad";
  if (e.outcome === "expired") return "warn";
  if (e.kind === "ask") return "info";
  if (e.outcome === "allowed" || e.outcome === "ok") return "ok";
  return "";
}

/** The newest first, at most `n`, of one machine. */
export function recentActivity(entries: readonly SSHAgentLogEntry[], machine: string, n = 20): SSHAgentLogEntry[] {
  return entries
    .filter((e) => e.machine === machine)
    .slice(-n)
    .reverse();
}

// ---- browser notifications (the same opt-in as for network requests) --------------------------------------------------------------

const notified = new Set<string>();
/** Shows a notification for a request this window has not told about, when the tab is hidden and the person said yes. */
export function notifyNewSignature(p: SSHAgentAsked, open: () => void): boolean {
  if (notified.has(p.id)) return false;
  notified.add(p.id);
  if (!notifyOptIn() || !notificationsSupported() || Notification.permission !== "granted" || !document.hidden)
    return false;
  const t = notificationText(p);
  const n = new Notification(t.title, {
    body: t.body,
    tag: `wei-ssh-agent-${p.id}`,
    requireInteraction: false,
  });
  n.onclick = () => {
    window.focus();
    open();
    n.close();
  };
  return true;
}

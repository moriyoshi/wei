import type { Box, BoxLaunch, EgressOverview, EgressSpec, Environment, Parameter, Server } from "../api/types";
import { parseAllowLines } from "./egress";
import { num as formatNum } from "./format";
import { NAME_PATTERN } from "./names";

const NAME = new RegExp(`^${NAME_PATTERN}$`);

/** A valid name nobody uses yet, taken from the box's name. Launching makes an environment of that name. */
export function suggestName(box: string, taken: Iterable<string>): string {
  const used = new Set(taken);
  let base = box
    .replace(/^[^:/]+:/, "") // the remote, as in images:
    .replace(/[^A-Za-z0-9_.-]+/g, "-")
    .replace(/^[^A-Za-z0-9]+/, "")
    .replace(/-+$/, "")
    .slice(0, 50);
  if (!base) base = "machine";
  if (!used.has(base)) return base;
  for (let n = 2; ; n++) if (!used.has(`${base}-${n}`)) return `${base}-${n}`;
}

export interface PortRow {
  guest: string;
  host: string;
  protocol: "tcp" | "udp";
}

export type Isolation = "none" | "peers" | "alone";
export type Via = "proxy" | "transparent" | "none";
/** How the machines of an environment stand toward each other (`egress.peer_network`). `routed` is opt-in; `filtered` is the default. */
export type PeerNetwork = "filtered" | "routed" | "open";

/** The "Network" part of the form. `via` is empty while the person has not chosen: it follows the isolation (`defaultVia`). */
export interface NetworkForm {
  isolation: Isolation;
  via: Via | "";
  /** Only with isolation `peers`; absent is `filtered`, the daemon's default. */
  peerNetwork?: PeerNetwork;
  /** One destination on each line, in the Vagrantfile's grammar. */
  allow: string;
  ask: boolean;
  /** The most the machine may carry through the host, in KiB a second each way; empty: no limit of its own. */
  rate: string;
}
export const NO_NETWORK: NetworkForm = {
  isolation: "none",
  via: "",
  allow: "",
  ask: true,
  rate: "",
};

/** The limits of `bytes_per_second` in the contract, in KiB (1024 B to 1 TiB). */
export const RATE_MIN_KIB = 1;
export const RATE_MAX_KIB = 1024 * 1024 * 1024;

/**
 * The parameters of a box that a person answers in the launch dialog: those it declares for each machine, less the secret ones. (Only the
 * service's own `password` is secret in this version, and the daemon makes it; a person gives a fixed one in the Vagrantfile.)
 */
export const askedParameters = (box: Pick<Box, "parameters"> | undefined): Parameter[] =>
  (box?.parameters ?? []).filter((x) => !x.secret);

const DEFAULT_MAX_LENGTH = 256;
// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/;

/**
 * What is wrong with one answer, in words that never repeat it (a value can be long, or a secret one day), or undefined. A blank optional
 * answer is fine: the daemon's default applies. The daemon checks again and says the same at `/parameters/NAME`.
 */
export function checkParameter(p: Parameter, value: string): string | undefined {
  if (value === "") return p.required ? "This needs an answer." : undefined;
  const max = p.max_length || DEFAULT_MAX_LENGTH;
  const n = [...value].length;
  if (n > max) return `At most ${max} characters; this has ${n}.`;
  if (p.multiline ? /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/.test(value) : CONTROL.test(value))
    return p.multiline
      ? "This has a control character. Lines and tabs are fine."
      : /[\n\r]/.test(value)
        ? "This is one line: it has a line break."
        : "This has a control character.";
  if (p.pattern) {
    let re: RegExp | undefined;
    try {
      re = new RegExp(p.pattern, "u");
    } catch {
      // A pattern that this browser can't read is the daemon's to apply.
    }
    if (re && !re.test(value)) return `This doesn't match ${p.pattern}.`;
  }
  return undefined;
}

export interface LaunchForm {
  name: string;
  cpus: string;
  memory: string;
  disk: string;
  ports: PortRow[];
  network?: NetworkForm;
  /** Forward my SSH agent (`forward_agent`): the daemon's defaults for the policy, which is to ask for each signature. */
  forwardAgent?: boolean;
  /** What the box declares, and the answers typed so far, by name (an answer that was left blank is empty or absent). */
  parameters?: Parameter[];
  answers?: Record<string, string>;
  /** The plugins to turn on, in the order sent: each with the manifest hash the person was shown when they chose it. */
  plugins?: { name: string; accept: string }[];
}

/** `peers` reaches the internet transparently, `alone` through the proxy (the daemon's defaults). */
export const defaultVia = (iso: Isolation): Via | undefined =>
  iso === "peers" ? "transparent" : iso === "alone" ? "proxy" : undefined;
/** The warning of the `open` level, in the words of the daemon's documentation: it names the redirection of traffic, not only of names. */
export const OPEN_PEERS_WARNING =
  "Open peers: a machine can pass for a peer or for the gateway, poison its neighbours' address tables, run its own DHCP server or send router advertisements, and so redirect the other machines' network traffic, not only their DNS, and read their broadcasts. Use it only for guests that need other MACs or addresses on the card (nested virtualization, VRRP, a router in the environment).";
/** What routed peers cost, said where they are chosen: the machines reach each other through the host, which filters pair by pair. */
export const ROUTED_PEERS_NOTE =
  "Routed peers: no machine sees another's frames at all, and the host routes between them with its firewall in the way. Broadcast and multicast discovery (mDNS, SSDP) and protocols below IP (ARP between machines, LLDP) do not cross between machines, traffic is a little slower, and the machine needs an agent that knows routed peers (it is told to update otherwise). Names still work. Windows machines: a firewall rule scoped to the local subnet no longer covers the peers.";
export const effectiveVia = (n: NetworkForm): Via | undefined =>
  n.isolation === "none" ? undefined : n.via || defaultVia(n.isolation);

const RANK: Record<Isolation, number> = { none: 0, peers: 1, alone: 2 };
const ISOLATION_WORDS: Record<Isolation, string> = {
  none: "not isolated",
  peers: "isolated with peers",
  alone: "isolated alone",
};

export interface NetworkChoices {
  /** Why each level can't be chosen, when it can't (the daemon's words). */
  isolation: Record<Isolation, string | undefined>;
  via: Record<Via, string | undefined>;
  /** The weakest isolation the daemon allows. */
  forced: Isolation;
  /** Why the peers' network can't be `open` (the daemon's `egress.allow_open_peers` is false), or undefined. */
  open: string | undefined;
}

/** What the daemon allows, from its overview and the isolation chosen: the choices that are off, each with its reason. */
export function networkChoices(ov: EgressOverview | undefined, iso: Isolation): NetworkChoices {
  const out: NetworkChoices = {
    isolation: { none: undefined, peers: undefined, alone: undefined },
    via: { proxy: undefined, transparent: undefined, none: undefined },
    forced: "none",
    open: undefined,
  };
  if (iso === "alone") out.via.transparent = "It needs a network card: choose Isolated, with peers.";
  if (!ov) return out;
  out.forced = ov.settings.force_isolation;
  if (ov.settings.allow_open_peers === false)
    out.open = "The daemon's configuration does not allow open peers (egress.allow_open_peers).";
  for (const level of ["none", "peers", "alone"] as const)
    if (RANK[level] < RANK[out.forced])
      out.isolation[level] =
        `The daemon isolates every machine at least as ${out.forced} (egress.force_isolation): ${ISOLATION_WORDS[level]} is weaker.`;
  for (const way of ["proxy", "transparent"] as const) {
    if (way === "transparent" && iso === "alone") continue;
    if (!ov.enabled) out.via[way] = "Egress is turned off in the daemon's configuration (egress.enabled).";
    else if (!ov.settings.allow_via.includes(way))
      out.via[way] = `The daemon's configuration does not allow this way out (egress.allow_via).`;
  }
  if (!out.via.transparent) {
    if (ov.helper.state !== "ok")
      out.via.transparent = `The host can't carry it (${ov.helper.state}${ov.helper.message ? `: ${ov.helper.message}` : ""}).`;
  }
  return out;
}

/**
 * The text of the daemon's field errors under /egress/allow, as one line each: `/egress/allow/2/host` is the third rule, which is
 * the text line `lines[2]`.
 */
export function allowProblems(
  fields: readonly { pointer: string; reason: string }[],
  lines: readonly number[],
): string[] {
  const out: string[] = [];
  for (const f of fields) {
    const m = /^\/egress\/allow(?:\/(\d+))?/.exec(f.pointer);
    if (!m) continue;
    const i = m[1] === undefined ? undefined : Number(m[1]);
    const line = i === undefined ? undefined : lines[i];
    out.push(line ? `Line ${line}: ${f.reason}` : f.reason);
  }
  return out;
}

/**
 * What the daemon said about the plugins of a launch, by plugin name: `/plugins/2/accept` is about the third plugin that was sent (`sent[2]`), whatever
 * field of it it names. A pointer that names no entry (`/plugins`: too many) is under the empty name.
 */
export function pluginProblems(
  fields: readonly { pointer: string; reason: string }[],
  sent: readonly string[],
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const f of fields) {
    const m = /^\/plugins(?:\/(\d+))?/.exec(f.pointer);
    if (!m) continue;
    const name = m[1] === undefined ? "" : (sent[Number(m[1])] ?? "");
    out[name] = out[name] ? `${out[name]} ${f.reason}` : f.reason;
  }
  return out;
}

export type LaunchErrors = Record<string, string>;

const whole = (s: string) => /^\d+$/.test(s.trim());

/** The contract's rules, checked before asking. Keys are JSON pointers, like the daemon's field errors. */
export function checkLaunch(f: LaunchForm, envs: readonly Pick<Environment, "name">[]): LaunchErrors {
  const e: LaunchErrors = {};
  const name = f.name.trim();
  if (!name) e["/name"] = "Give the machine a name.";
  else if (!NAME.test(name))
    e["/name"] =
      "Use letters, digits, dots, dashes and underscores. Start with a letter or digit. Up to 63 characters.";
  else if (envs.some((x) => x.name === name))
    e["/name"] = `An environment called ${name} already exists. Pick another name.`;
  const num = (key: string, value: string, min: number, what: string) => {
    if (value.trim() && (!whole(value) || Number(value) < min))
      e[key] = `${what} must be a whole number of at least ${min}.`;
  };
  num("/cpus", f.cpus, 1, "CPUs");
  num("/memory_mib", f.memory, 64, "Memory");
  num("/disk_gib", f.disk, 1, "Disk");
  const seen = new Set<string>();
  f.ports.forEach((p, i) => {
    for (const k of ["guest", "host"] as const) {
      const v = p[k].trim();
      if (!whole(v) || Number(v) < 1 || Number(v) > 65535)
        e[`/forwarded_ports/${i}/${k}`] = "A port is a number from 1 to 65535.";
    }
    const key = `${p.protocol}:${p.host.trim()}`;
    if (!e[`/forwarded_ports/${i}/host`] && seen.has(key))
      e[`/forwarded_ports/${i}/host`] = "Another port already uses this host port.";
    seen.add(key);
  });
  for (const x of f.parameters ?? []) {
    const m = checkParameter(x, f.answers?.[x.name] ?? "");
    if (m) e[`/parameters/${x.name}`] = m;
  }
  const n = f.network;
  if (n && n.isolation !== "none") {
    if (n.via === "transparent" && n.isolation === "alone")
      e["/egress/via"] = "Transparent needs a network card: choose Isolated, with peers, or another way out.";
    const parsed = parseAllowLines(n.allow);
    if (parsed.errors.length)
      e["/egress/allow"] = parsed.errors
        .slice(0, 3)
        .map((x) => `Line ${x.line}: ${x.reason}`)
        .join(" ");
    if (n.rate.trim()) {
      if (n.via === "none")
        e["/egress/bytes_per_second"] =
          "The machine has no way out, so there is nothing to limit. Choose a way out, or empty this.";
      else if (!whole(n.rate) || Number(n.rate) < RATE_MIN_KIB || Number(n.rate) > RATE_MAX_KIB)
        e["/egress/bytes_per_second"] =
          `A speed limit is a whole number of KiB a second, from ${RATE_MIN_KIB} to ${formatNum(RATE_MAX_KIB)}.`;
    }
    if (n.via === "none" && parsed.rules.length)
      e["/egress/allow"] =
        "Destinations are listed, and the machine has no way out. Choose a way out, or empty the list.";
  }
  return e;
}

/** The request body. Empty options are left out, so the daemon's defaults apply. */
export function launchBody(f: LaunchForm, vm: boolean): BoxLaunch {
  const body: BoxLaunch = { name: f.name.trim() };
  if (f.cpus.trim()) body.cpus = Number(f.cpus);
  if (f.memory.trim()) body.memory_mib = Number(f.memory);
  if (f.disk.trim()) body.disk_gib = Number(f.disk);
  if (f.ports.length) {
    body.forwarded_ports = f.ports.map((p) => ({
      type: "forwarded_port" as const,
      guest: Number(p.guest),
      host: Number(p.host),
      // VMs only forward tcp.
      ...(!vm && p.protocol === "udp" ? { protocol: "udp" as const } : {}),
    }));
  }
  const n = f.network;
  if (n && n.isolation !== "none") {
    const egress: EgressSpec = { isolation: n.isolation };
    // The default of the isolation is left to the daemon.
    if (n.via && n.via !== defaultVia(n.isolation)) egress.via = n.via;
    // The default of peers (filtered) is left to the daemon too; alone has no network of peers.
    if (n.isolation === "peers" && (n.peerNetwork === "open" || n.peerNetwork === "routed"))
      egress.peer_network = n.peerNetwork;
    const rules = parseAllowLines(n.allow).rules;
    if (rules.length) egress.allow = rules;
    if (!n.ask) egress.ask = false;
    if (n.rate.trim()) egress.bytes_per_second = Number(n.rate) * 1024;
    body.egress = egress;
  }
  if (f.forwardAgent) body.forward_agent = true;
  // Only what was answered: a parameter left blank takes its default in the daemon.
  const given: Record<string, string> = {};
  for (const x of f.parameters ?? []) {
    const v = f.answers?.[x.name];
    if (v) given[x.name] = v;
  }
  if (Object.keys(given).length) body.parameters = given;
  if (f.plugins?.length) body.plugins = f.plugins.map((x) => ({ name: x.name, accept: x.accept }));
  return body;
}

/** Why this box can't be launched here, if so. */
export function launchBlocker(
  box: Pick<Box, "type"> & { catalog?: { entry: string } },
  server: Pick<Server, "features" | "host"> | undefined,
  pluginImages?: Map<string, string>,
): string | undefined {
  const plugin = box.catalog ? pluginImages?.get(box.catalog.entry) : undefined;
  if (plugin) return `it is the image of the plugin ${plugin}, not a box for machines.`;
  if (box.type === "vm" && server && !server.features.vm) return "this host can't run virtual machines.";
  if (server && !server.host.incus_ready) return "Incus isn't ready yet.";
  return undefined;
}

/** The box that an add made: the one of the name (and type, and version) that was asked for, the newest if several; else the newest box. */
export function addedBox(list: Box[], asked?: { name: string; type?: string; version?: string }): Box | undefined {
  const newest = (xs: Box[]) => [...xs].sort((a, b) => b.added_at.localeCompare(a.added_at))[0];
  if (asked) {
    const same = list.filter(
      (b) =>
        b.name === asked.name &&
        b.type === (asked.type ?? "container") &&
        (!asked.version || b.version === asked.version),
    );
    if (same.length) return newest(same);
  }
  return newest(list);
}

/** What the toast after an add says and links to: the box's page, with a way to launch from it unless the box can't be launched from. */
export function addedToast(box: Box | undefined, blocker: string | undefined, plugin?: string) {
  const href = box ? `/boxes/${box.id}` : "/boxes";
  if (plugin)
    return {
      text: `The box was added. It is the image of the plugin ${plugin}.`,
      href,
      linkLabel: "View the box",
    };
  const text = "The box was added. Nothing is running yet.";
  // A box that can't be launched from here still has its page, which says why.
  if (blocker) return { text, href, linkLabel: "View the box" };
  return { text, href, linkLabel: "Launch a machine" };
}

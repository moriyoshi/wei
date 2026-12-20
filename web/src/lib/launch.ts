import type { Box, BoxLaunch, Environment, Server } from "../api/types";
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

export interface LaunchForm {
  name: string;
  cpus: string;
  memory: string;
  disk: string;
  ports: PortRow[];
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
  return body;
}

/** Why this box can't be launched here, if so. */
export function launchBlocker(
  box: Pick<Box, "type">,
  server: Pick<Server, "features" | "host"> | undefined,
): string | undefined {
  if (box.type === "vm" && server && !server.features.vm) return "this host can't run virtual machines.";
  if (server && !server.host.incus_ready) return "Incus isn't ready yet.";
  return undefined;
}

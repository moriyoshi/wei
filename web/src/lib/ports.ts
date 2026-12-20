import type { MachinePort } from "../api/types";

const HOSTNAME = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/;

function isIPv4(s: string): boolean {
  const p = s.split(".");
  return p.length === 4 && p.every((x) => /^\d{1,3}$/.test(x) && Number(x) <= 255);
}

/** Services that don't speak HTTP, so a browser link would only show an error. */
const NOT_HTTP = new Set([
  21, 22, 23, 25, 53, 110, 143, 389, 445, 465, 587, 636, 993, 995, 1433, 1521, 1883, 2181, 3306, 3389, 4222, 5432, 5671,
  5672, 5900, 6379, 8883, 9042, 9092, 11211, 27017,
]);

export function isNonHTTP(p: MachinePort): boolean {
  return NOT_HTTP.has(p.guest) || NOT_HTTP.has(p.host);
}

/**
 * The link for a forwarded port, or undefined. Only TCP ports become links,
 * only with http(s), and only to the host the daemon reported.
 */
export function portLink(p: MachinePort, pageHost: string = location.hostname): string | undefined {
  if (p.protocol !== "tcp" || isNonHTTP(p)) return undefined;
  let host = p.host_ip.trim();
  if (host === "" || host === "0.0.0.0" || host === "::") host = pageHost;
  let formatted: string;
  if (host.includes(":")) {
    if (!/^[0-9A-Fa-f:.]+$/.test(host)) return undefined;
    formatted = `[${host}]`;
  } else if (isIPv4(host) || HOSTNAME.test(host)) {
    formatted = host;
  } else {
    return undefined;
  }
  const scheme = p.guest === 443 || p.host === 443 || p.host === 8443 ? "https" : "http";
  try {
    const u = new URL(`${scheme}://${formatted}:${p.host}/`);
    if (u.protocol !== "http:" && u.protocol !== "https:") return undefined;
    return u.href;
  } catch {
    return undefined;
  }
}

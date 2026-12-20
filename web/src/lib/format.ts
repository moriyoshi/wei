/** A whole count with thousands separators: "1,204". Fixed to one locale so a figure reads the same in every window, in the tests and in the docs. */
export function num(n: number): string {
  return n.toLocaleString("en-US");
}

/** `1.5 MiB`: binary units, one decimal under 100, none for bytes. */
export function bytes(n: number | undefined): string {
  if (n === undefined || !Number.isFinite(n)) return "unknown";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

const rtf = new Intl.RelativeTimeFormat("en", { numeric: "auto" });

export function relativeTime(iso: string, now = Date.now()): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "unknown";
  const s = Math.round((t - now) / 1000);
  const abs = Math.abs(s);
  if (abs < 45) return "just now";
  if (abs < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (abs < 86400) return rtf.format(Math.round(s / 3600), "hour");
  if (abs < 86400 * 30) return rtf.format(Math.round(s / 86400), "day");
  return new Date(t).toLocaleDateString("en", {
    year: "numeric",
    month: "short",
    day: "numeric",
  });
}

export function absoluteTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString("en", { dateStyle: "medium", timeStyle: "medium" });
}

export function duration(startISO: string, endISO?: string, now = Date.now()): string {
  const s = Math.max(0, Math.round(((endISO ? Date.parse(endISO) : now) - Date.parse(startISO)) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  return `${Math.floor(m / 60)}h ${m % 60}m`;
}

/** The hour and minute of a moment, in the browser's locale: "14:05" or "2:05 PM". */
export function clock(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

/** Whether `s` is a moment `Date.parse` understands (an empty field is not). */
export const isTime = (s: string): boolean => s !== "" && !Number.isNaN(Date.parse(s));

export function shortID(id: string): string {
  return id.slice(0, 8);
}

/** Route params may arrive percent-encoded. Names never contain "%", so decoding once is safe. */
export function decodeParam(s: string): string {
  if (!s.includes("%")) return s;
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

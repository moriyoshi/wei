import type { McpScreen, McpToken, TerminalSession } from "../api/types";
import { cleanText, KIND_LABEL, sentence } from "./screen";

// What an AI client calls itself, and what it names a token, is its own word: it is shown as short plain text.

export const clientName = (s: Pick<TerminalSession | McpScreen, "client" | "owner">) =>
  cleanText(s.client, 60) || cleanText(s.owner, 40) || "An AI client";

export const tokenName = (t: Pick<McpToken, "name" | "id">) => cleanText(t.name, 60) || "Unnamed";

/** The sessions of a machine that still run: those are the ones an AI client is working in. */
export const runningIn = (list: readonly TerminalSession[] | undefined, env: string, machine: string) =>
  (list ?? []).filter((s) => s.state === "running" && s.environment === env && s.machine === machine);

/** The screens of a machine that an AI client has open. */
export const screensOpenIn = (list: readonly McpScreen[] | undefined, env: string, machine: string) =>
  (list ?? []).filter((s) => s.state === "open" && s.environment === env && s.machine === machine);

export const screenKindText = (s: Pick<McpScreen, "kind">) => KIND_LABEL[s.kind] ?? cleanText(s.kind, 20);

/** The size in pixels, which the daemon only knows once the screen has been looked at. */
export const screenSizeText = (s: Pick<McpScreen, "width" | "height">) =>
  s.width && s.height ? `${s.width} by ${s.height}` : "";

/** Open, or why it ended, as a sentence. */
export function screenStateText(s: Pick<McpScreen, "state" | "reason">): string {
  if (s.state === "open") return "Open";
  return sentence(s.reason, 160) || "Ended";
}

export function stateText(s: Pick<TerminalSession, "state" | "exit_code" | "reason">): string {
  if (s.state === "running") return "Running";
  if (s.state === "exited")
    return s.exit_code === undefined ? "The shell exited." : `The shell exited with status ${s.exit_code}.`;
  return sentence(s.reason, 160) || "Ended";
}

export const controllerText = (s: Pick<TerminalSession, "controller" | "state">) =>
  s.state !== "running" ? "" : s.controller === "person" ? "A person" : "The AI client";

export function reachText(t: Pick<McpToken, "environments">): string {
  const envs = t.environments.map((e) => cleanText(e, 63)).filter(Boolean);
  if (envs.includes("*")) return "Every environment, including ones made later";
  return envs.join(", ") || "None";
}

export const LIST_TOKENS_COMMAND = "wei mcp token list";
export const revokeCommand = (id: string) => `wei mcp token revoke ${id}`;

/** What the daemon says about when an AI client last read the screen's clipboard (never what it read): an RFC 3339 time, absent until it did. */
export const clipboardReadAt = (s: Pick<McpScreen, "id"> | undefined): string | undefined => {
  const v = (s as { clipboard_read_at?: unknown } | undefined)?.clipboard_read_at;
  return typeof v === "string" && Number.isFinite(Date.parse(v)) ? v : undefined;
};

/** "read the clipboard 2 minutes ago", for a time that came from the daemon; "just now" for less than a few seconds. */
export function clipboardReadText(at: string | undefined, now = Date.now()): string {
  if (!at) return "";
  const s = Math.max(0, Math.round((now - Date.parse(at)) / 1000));
  const unit = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"} ago`;
  if (s < 10) return "read the clipboard just now";
  if (s < 60) return `read the clipboard ${unit(s, "second")}`;
  if (s < 3600) return `read the clipboard ${unit(Math.round(s / 60), "minute")}`;
  if (s < 86400) return `read the clipboard ${unit(Math.round(s / 3600), "hour")}`;
  return `read the clipboard ${unit(Math.round(s / 86400), "day")}`;
}

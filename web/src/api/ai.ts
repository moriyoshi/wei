import { api } from "./client";
import type { McpScreen, McpToken, TerminalSession } from "./types";

const enc = encodeURIComponent;

export const listTerminalSessions = (signal?: AbortSignal) =>
  api<{ sessions: TerminalSession[] }>("GET", "/terminal-sessions", {
    signal,
  }).then((r) => r.sessions);

export const closeTerminalSession = (id: string) => api<null>("DELETE", `/terminal-sessions/${enc(id)}`);

export const watchTicket = (id: string) =>
  api<{ token: string; expires_at: string }>("POST", `/terminal-sessions/${enc(id)}/:watch-ticket`, { body: {} });

export function watchURL(id: string, ticket: string): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${location.host}/wei/1.0/terminal-sessions/${enc(id)}/watch?${new URLSearchParams({ ticket })}`;
}

export const listMcpTokens = (signal?: AbortSignal) =>
  api<{ tokens: McpToken[] }>("GET", "/mcp/tokens", { signal }).then((r) => r.tokens);

export const listMcpScreens = (signal?: AbortSignal) =>
  api<{ screens: McpScreen[] }>("GET", "/mcp/screens", { signal }).then((r) => r.screens);

export const closeMcpScreen = (id: string) => api<null>("DELETE", `/mcp/screens/${enc(id)}`);

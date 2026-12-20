import { request } from "node:http";
import { SOCKET } from "./daemon";

// A small MCP client for the tests, as an AI client on the same machine is one: JSON-RPC over HTTP to
// /mcp on the daemon's Unix socket, where the file permissions are the only credential.

interface Reply {
  status: number;
  headers: Record<string, string | string[] | undefined>;
  body: string;
}

function post(body: unknown, headers: Record<string, string>): Promise<Reply> {
  return new Promise((resolve, reject) => {
    const data = JSON.stringify(body);
    const req = request(
      {
        socketPath: SOCKET,
        path: "/mcp",
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json, text/event-stream",
          "Content-Length": Buffer.byteLength(data),
          ...headers,
        },
      },
      (res) => {
        let text = "";
        res.on("data", (c) => (text += c));
        res.on("end", () => resolve({ status: res.statusCode ?? 0, headers: res.headers, body: text }));
      },
    );
    req.on("error", reject);
    req.end(data);
  });
}

/** The JSON-RPC message in a reply, which is plain JSON or a stream of events. */
function message(r: Reply): any {
  const t = r.body.trim();
  if (t.startsWith("{")) return JSON.parse(t);
  const data = t
    .split("\n")
    .filter((l) => l.startsWith("data:"))
    .map((l) => l.slice(5).trim());
  return data.length ? JSON.parse(data[data.length - 1]!) : undefined;
}

export interface ToolResult {
  isError: boolean;
  text: string;
}

export interface McpClient {
  call(tool: string, args?: Record<string, unknown>): Promise<ToolResult>;
  close(): Promise<void>;
}

/**
 * The daemon serves /mcp without sessions (every call stands alone), so it knows a client by its
 * `User-Agent`: the name shows in the web UI as the client's own word, next to the caller's uid.
 */
export async function mcpConnect(name: string): Promise<McpClient> {
  const protocolVersion = "2025-06-18";
  const agent = { "User-Agent": name };
  const first = await post(
    {
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: { protocolVersion, capabilities: {}, clientInfo: { name, version: "1" } },
    },
    agent,
  );
  const init = message(first);
  if (first.status !== 200 || !init?.result) throw new Error(`MCP initialize: ${first.status} ${first.body}`);
  const sid = String(first.headers["mcp-session-id"] ?? "");
  const headers: Record<string, string> = {
    ...agent,
    "Mcp-Protocol-Version": init.result.protocolVersion ?? protocolVersion,
    ...(sid ? { "Mcp-Session-Id": sid } : {}),
  };
  await post({ jsonrpc: "2.0", method: "notifications/initialized" }, headers);
  let id = 1;
  return {
    async call(tool, args = {}) {
      const r = await post(
        { jsonrpc: "2.0", id: ++id, method: "tools/call", params: { name: tool, arguments: args } },
        headers,
      );
      const m = message(r);
      if (!m) throw new Error(`MCP ${tool}: ${r.status} ${r.body}`);
      if (m.error) return { isError: true, text: String(m.error.message ?? JSON.stringify(m.error)) };
      const content: { type: string; text?: string }[] = m.result?.content ?? [];
      return {
        isError: !!m.result?.isError,
        text: content
          .filter((c) => c.type === "text")
          .map((c) => c.text)
          .join("\n"),
      };
    },
    async close() {
      await new Promise<void>((resolve) => {
        const req = request({ socketPath: SOCKET, path: "/mcp", method: "DELETE", headers }, (res) => {
          res.resume();
          res.on("end", () => resolve());
        });
        req.on("error", () => resolve());
        req.end();
      });
    },
  };
}

// The commands this product's page gives for Claude Code, run by the real `claude` program against fakes: a stdio
// server (the fake `wei mcp`), a fake `wsl.exe` that checks what it is given, and an HTTP endpoint that wants a
// bearer token. Nothing here logs in or calls a model, and nothing touches the person's own Claude configuration:
// HOME and CLAUDE_CONFIG_DIR are empty temporary folders. Without a `claude` program the tests are skipped, saying so.
import { spawn } from "node:child_process";
import { createServer, type Server } from "node:http";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { claudeCodeHttp, claudeCodeStdio, localArgv, TOKEN_PLACEHOLDER, wslArgv } from "../src/lib/connect";

const which = (name: string) =>
  (process.env.PATH ?? "")
    .split(delimiter)
    .map((d) => join(d, name))
    .find((p) => existsSync(p));
const claude = which("claude");
if (!claude) console.warn("tests/claude.integration.test.ts: skipped, there is no `claude` program on PATH");

const FAKE_SERVER = `#!/usr/bin/env node
// a fake \`wei mcp\`: MCP on standard input and output
if (process.argv[2] !== "mcp" || process.argv.length !== 3) { console.error("unexpected arguments: " + process.argv.slice(2).join(" ")); process.exit(2); }
let buf = "";
process.stdin.on("data", (d) => {
  buf += d;
  let i;
  while ((i = buf.indexOf("\\n")) >= 0) {
    const l = buf.slice(0, i); buf = buf.slice(i + 1);
    if (!l.trim()) continue;
    const m = JSON.parse(l);
    if (m.id === undefined) continue;
    let result = {};
    if (m.method === "initialize") result = { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "fake", version: "0" } };
    else if (m.method === "tools/list") result = { tools: [] };
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: m.id, result }) + "\\n");
  }
});
`;
// Only what the page's command is meant to give: -d NAME -- program args.
const FAKE_WSL = `#!/bin/sh
echo "$#:$*" >> "$FAKE_LOG"
if [ "$1" = "-d" ] && [ "$3" = "--" ]; then shift 3; elif [ "$1" = "--" ]; then shift 1; else echo "unexpected wsl.exe arguments: $*" >&2; exit 64; fi
exec "$@"
`;

const SECRET = "ipm_0123456789abcdef";

function run(cmd: string, env: NodeJS.ProcessEnv, cwd: string): Promise<{ code: number; out: string }> {
  return new Promise((resolve) => {
    const p = spawn("sh", ["-c", cmd], { env, cwd, stdio: ["ignore", "pipe", "pipe"] });
    let out = "";
    p.stdout.on("data", (d) => (out += d));
    p.stderr.on("data", (d) => (out += d));
    const timer = setTimeout(() => p.kill("SIGKILL"), 100_000);
    p.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code: code ?? -1, out });
    });
  });
}

describe.skipIf(!claude)("the commands of the page, run by the real Claude Code", { retry: 3 }, () => {
  let dir: string, cfg: string, proj: string, env: NodeJS.ProcessEnv, server: Server, url: string;
  const seen: string[] = [];
  const realConfig = join(homedir(), ".claude.json");

  const servers = (): Record<
    string,
    { type: string; command?: string; args?: string[]; url?: string; headers?: Record<string, string> }
  > => {
    const j = JSON.parse(readFileSync(join(cfg, ".claude.json"), "utf8"));
    return j.projects[proj]?.mcpServers ?? {};
  };
  const claudeRun = (args: string) => run(`${claude} ${args}`, env, proj);
  const list = async () => (await claudeRun("mcp list")).out;
  // Each step, and each retry, starts with an empty configuration of its own. Why retries: with Claude Code 2.1.351 an
  // entry that `mcp add` reported as added is now and then not there for the next command (cause not found; the same
  // commands by hand: 12 of 12). A wrong command line of ours fails every time.
  let n = 0;
  const fresh = () => {
    cfg = join(dir, `cfg${n++}`);
    mkdirSync(cfg);
    env.CLAUDE_CONFIG_DIR = cfg;
  };

  beforeAll(async () => {
    dir = mkdtempSync(join(tmpdir(), "wei-claude-"));
    proj = join(dir, "proj");
    const bin = join(dir, "bin");
    for (const d of [proj, bin, join(dir, "home")]) mkdirSync(d, { recursive: true });
    writeFileSync(join(bin, "wei"), FAKE_SERVER);
    writeFileSync(join(bin, "wsl.exe"), FAKE_WSL);
    chmodSync(join(bin, "wei"), 0o755);
    chmodSync(join(bin, "wsl.exe"), 0o755);
    env = {
      PATH: [bin, process.env.PATH].join(delimiter),
      HOME: join(dir, "home"),
      FAKE_LOG: join(dir, "wsl.log"),
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
    };
    fresh();
    server = createServer((req, res) => {
      let body = "";
      req.on("data", (d) => (body += d));
      req.on("end", () => {
        seen.push(`${req.method} ${req.url}`);
        if (req.url !== "/mcp") return void res.writeHead(404).end();
        if (req.headers.authorization !== `Bearer ${SECRET}`)
          return void res
            .writeHead(401, { "content-type": "application/json" })
            .end('{"error":"the token is not valid"}');
        if (req.method !== "POST") return void res.writeHead(405).end();
        const m = JSON.parse(body || "{}");
        if (m.id === undefined) return void res.writeHead(202).end();
        const result =
          m.method === "initialize"
            ? {
                protocolVersion: m.params.protocolVersion,
                capabilities: { tools: {} },
                serverInfo: { name: "fake", version: "0" },
              }
            : m.method === "tools/list"
              ? { tools: [] }
              : {};
        res
          .writeHead(200, { "content-type": "application/json" })
          .end(JSON.stringify({ jsonrpc: "2.0", id: m.id, result }));
      });
    });
    await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
    url = `http://127.0.0.1:${(server.address() as { port: number }).port}/mcp`;
  });
  beforeEach(() => fresh());
  afterAll(() => {
    server?.close();
    if (dir) rmSync(dir, { recursive: true, force: true });
  });

  it("starts the program on this computer: `claude mcp add wei -- wei mcp`", async () => {
    const r = await run(claudeCodeStdio(localArgv(), "sh"), env, proj);
    expect(r.code, r.out).toBe(0);
    expect(servers()["wei"]).toMatchObject({ type: "stdio", command: "wei", args: ["mcp"] });
    expect(await list()).toMatch(/wei: wei mcp - \S+ Connected/);
    fresh();
  }, 120_000);

  it("keeps the second `--` of the wsl.exe line, so that wsl.exe ends its options and starts the program", async () => {
    for (const name of ["Ubuntu", "My Distro", "Debian-12.1"]) {
      const cmd = claudeCodeStdio(wslArgv(name), "powershell"); // the quoting of PowerShell, which sh reads the same for these names
      const r = await run(cmd, env, proj);
      expect(r.code, `${cmd}\n${r.out}`).toBe(0);
      expect(servers()["wei"]?.args, cmd).toEqual(["-d", name, "--", "wei", "mcp"]);
      expect(servers()["wei"]?.command).toBe("wsl.exe");
      writeFileSync(env.FAKE_LOG!, "");
      expect(await list(), cmd).toMatch(/wei: .* - \S+ Connected/);
      expect(readFileSync(env.FAKE_LOG!, "utf8")).toContain(`5:-d ${name} -- wei mcp`);
      fresh();
    }
    // Without a name: the default distribution
    const r = await run(claudeCodeStdio(wslArgv(""), "powershell"), env, proj);
    expect(r.code, r.out).toBe(0);
    expect(servers()["wei"]?.args).toEqual(["--", "wei", "mcp"]);
    expect(await list()).toMatch(/Connected/);
    fresh();
  }, 240_000);

  it("keeps a hostile distribution name as one argument, and runs nothing of it", async () => {
    const evil = `a'b"c; touch ${join(dir, "pwned")} #$(touch ${join(dir, "pwned2")})\`id\``;
    const r = await run(claudeCodeStdio(wslArgv(evil), "sh"), env, proj);
    expect(r.code, r.out).toBe(0);
    expect(servers()["wei"]?.args).toEqual(["-d", evil, "--", "wei", "mcp"]);
    expect(existsSync(join(dir, "pwned"))).toBe(false);
    expect(existsSync(join(dir, "pwned2"))).toBe(false);
    fresh();
  }, 120_000);

  it("connects over HTTP with the token in the header, and the placeholder is refused with a 401", async () => {
    const withToken = claudeCodeHttp(url, "sh").replace(TOKEN_PLACEHOLDER, SECRET);
    let r = await run(withToken, env, proj);
    expect(r.code, r.out).toBe(0);
    expect(servers()["wei"]).toMatchObject({ type: "http", url, headers: { Authorization: `Bearer ${SECRET}` } });
    expect(await list()).toMatch(/wei: .* - \S+ Connected/);
    fresh();

    r = await run(claudeCodeHttp(url, "sh"), env, proj);
    expect(r.code, r.out).toBe(0);
    const out = await list();
    expect(out).toMatch(/Failed to connect/);
    expect(out).toContain("401");
  }, 240_000);

  it("never touches the person's own configuration", async () => {
    await run(claudeCodeStdio(localArgv(), "sh"), env, proj);
    // Not its time of change: a Claude Code the person has open writes to it all the while. Every entry of these tests
    // would carry the temporary folder's path. Only a yes or no is reported, never what the file holds.
    expect(
      readFileSync(join(cfg, ".claude.json"), "utf8").includes(dir),
      "the tests' own configuration names the folder",
    ).toBe(true);
    expect(
      existsSync(realConfig) && readFileSync(realConfig, "utf8").includes(dir),
      "the person's configuration names the tests' folder",
    ).toBe(false);
  });
});

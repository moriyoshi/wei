import { CLI } from "./cli";

// How an AI client is connected to the daemon, as text to copy. Everything here is a pure function: the page
// (components/ai/Connect.tsx) gives it what the person chose, and it gives back commands and files.
//
// Nothing here makes, receives or keeps a token. Tokens are made on the machine that runs the daemon, through
// its socket, and never through the web page (a stolen web login must not be able to make one): the page only
// builds the command to run there, and a placeholder where the token goes.
//
// The formats of the clients' own configuration come from their documentation, read on 2026-12-17:
//   Claude Code    https://code.claude.com/docs/en/mcp
//                  `claude mcp add [options] <name> -- <command> [args...]` (everything after `--` goes to the server as it is),
//                  `claude mcp add --transport http <name> <url> --header "Authorization: Bearer ..."`, `/mcp` shows the status
//                  of a server, `claude mcp list`, `--scope local|project|user` (local, the default, is kept in ~/.claude.json).
//   Claude Desktop https://modelcontextprotocol.io/docs/develop/connect-local-servers
//                  claude_desktop_config.json (macOS ~/Library/Application Support/Claude, Windows %APPDATA%\Claude, Linux
//                  ~/.config/Claude), `{"mcpServers": {NAME: {"command": ..., "args": [...]}}}`, restart the application. The page
//                  shows programs only; it does not show the file taking a URL, so none is claimed.
//   Cursor         https://cursor.com/docs/mcp (it now answers with a redirect to docs.grok.com/build/agents-window/mcp, a page
//                  that still names `.cursor/mcp.json`): ~/.cursor/mcp.json (every project) or .cursor/mcp.json (one project),
//                  `{"mcpServers": {NAME: {"command", "args", "env"}}}` and `{"url", "headers"}` for a remote server.
//   VS Code        https://code.visualstudio.com/docs/agents/reference/mcp-configuration
//                  .vscode/mcp.json or the command "MCP: Open User Configuration"; `{"servers": {NAME: {"type": "stdio", ...}}}`
//                  and `{"type": "http", "url", "headers"}`; `"inputs"` with `promptString` and `"password": true` for a secret,
//                  used as `${input:ID}`. Its newer pages say a new Copilot setup should use the guided "MCP: Add Server" flow.
//   Codex          https://learn.chatgpt.com/docs/extend/mcp.md (OpenAI):
//                  `codex mcp add <name> -- <stdio server command>`; ~/.codex/config.toml (also .codex/config.toml in a trusted
//                  project); `[mcp_servers.NAME]` with `command` and `args`, or `url` with `bearer_token_env_var` (the NAME of an
//                  environment variable that holds the token); `codex mcp list`; `/mcp` in a session. The page shows no token option
//                  for `codex mcp add`, so the URL way is the file, and it does not mention Windows.
//   Muse Code      https://dev.meta.ai/docs/muse-code/extending and /configuration (Meta): ~/.config/muse/settings.json (or
//                  $XDG_CONFIG_HOME/muse/settings.json), which must say `"schema_version": 1`; `{"mcp_servers": {NAME: {"transport":
//                  "stdio", "command", "args"}}}` or `"transport": "streamable_http"` with `url` and `headers` (the pages name those
//                  fields and show no example of `headers`); `/mcp` in a session; a server is `required` unless `mode` is `optional`.
//                  The pages give no path for Windows. `muse mcp add NAME --user -- COMMAND ARGS` (since 1.4.15) is from other
//                  people's pages (https://www.vibecoding.cz/cheat-sheet/muse-code/, https://github.com/oracle/mcp/pull/566), not Meta's.
// What those pages do not say is not claimed here. docs/mcp.md carries the same note. Codex and Muse Code were not run.

export const SERVER_NAME = "wei";
/** What the program is called: it is `wei mcp` on the machine that runs the daemon. */
export const PROGRAM = CLI;
export const TOKEN_PLACEHOLDER = "ipm_PASTE_THE_TOKEN_HERE";
export const DEFAULT_PORT = "8460";

export type Way = "local" | "wsl" | "http";
export type ClientId = "claude-code" | "codex" | "muse" | "claude-desktop" | "cursor" | "vscode" | "other";
export type ShellKind = "sh" | "powershell";

export const WAYS: { id: Way; label: string; hint: string }[] = [
  {
    id: "local",
    label: "On this computer",
    hint: "The one that runs the daemon (Linux). No token.",
  },
  {
    id: "wsl",
    label: "On Windows, product in WSL",
    hint: "Windows starts the program inside the WSL distribution. No token.",
  },
  {
    id: "http",
    label: "Somewhere else, or wants a URL",
    hint: "Over HTTP, with a token.",
  },
];

export const CLIENTS: { id: ClientId; label: string }[] = [
  { id: "claude-code", label: "Claude Code" },
  { id: "codex", label: "Codex" },
  { id: "muse", label: "Muse Code" },
  { id: "claude-desktop", label: "Claude Desktop" },
  { id: "cursor", label: "Cursor" },
  { id: "vscode", label: "VS Code" },
  { id: "other", label: "Another client" },
];

// --- Quoting ---------------------------------------------------------------------------------------------------------
// A distribution's name, an environment's name and a token's label are text somebody typed or the daemon sent: each
// goes into a command line or a file only through one of these.

const cp = (...n: number[]) => String.fromCharCode(...n);
// C0 and C1 controls, line and paragraph separators, direction marks and overrides, zero-width and other invisible
// characters: written as numbers so that no invisible character sits in this file.
const HIDDEN = new RegExp(
  `[${cp(0)}-${cp(0x1f)}${cp(0x7f)}-${cp(0x9f)}${cp(0xad)}${cp(0x61c)}${cp(0x180e)}${cp(0x200b)}-${cp(0x200f)}${cp(0x2028)}-${cp(0x202e)}${cp(0x2060)}-${cp(0x206f)}${cp(0xfeff)}${cp(0xfff9)}-${cp(0xfffb)}]`,
);
export const hasHidden = (s: string) => HIDDEN.test(s);

/** For sh (and bash, zsh): a word as it is when it is plain, else in single quotes, with each `'` as `'\''`. */
export function quoteSh(s: string): string {
  if (s === "") return "''";
  // `=` is plain except at the start (zsh reads `=name` as a path), and `~` and `%` are always quoted.
  if (/^[A-Za-z0-9_@+:,./-][A-Za-z0-9_@+=:,./-]*$/.test(s)) return s;
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

// PowerShell reads the curly single quotes as quotes too, so they are doubled like the straight one.
const PS_QUOTES = /['‘’‚‛]/g;

/** For PowerShell: a plain word as it is, else in single quotes (nothing is expanded in them), a quote character doubled. */
export function quotePs(s: string): string {
  if (s === "") return "''";
  if (/^[A-Za-z0-9_./:-]+$/.test(s)) return s;
  return `'${s.replace(PS_QUOTES, (m) => m + m)}'`;
}

export const quote = (s: string, shell: ShellKind) => (shell === "sh" ? quoteSh(s) : quotePs(s));
/** One command line from its words. */
export const line = (words: readonly string[], shell: ShellKind) => words.map((w) => quote(w, shell)).join(" ");

// --- What a person types ---------------------------------------------------------------------------------------------

/** Why a name can't go into a command, or undefined when it can. `max` is in characters. */
export function nameProblem(s: string, what: string, max: number): string | undefined {
  if (hasHidden(s)) return `${what} can't have line breaks or hidden characters in it.`;
  if (Array.from(s).length > max) return `${what} is at most ${max} characters.`;
  if (s.trim() !== s) return `${what} has a blank at its start or end.`;
  return undefined;
}

/** A WSL distribution's name. Empty is allowed: then the default distribution is used. */
export function distributionProblem(s: string): string | undefined {
  const p = nameProblem(s, "A distribution name", 128);
  if (p) return p;
  if (s.startsWith("-")) return "A name that starts with - would be read as an option.";
  return undefined;
}

export const TOKEN_NAME_MAX = 64;
export function tokenNameProblem(s: string): string | undefined {
  const p = nameProblem(s, "The name", TOKEN_NAME_MAX);
  if (p) return p;
  return undefined;
}

// --- The program, started by the client ------------------------------------------------------------------------------

/** What a client on the same computer runs. */
export const localArgv = (): string[] => [PROGRAM, "mcp"];

/** What Windows runs to reach the program inside a distribution. `wsl.exe` passes standard input and output through; the second `--` ends wsl.exe's own options. */
export const wslArgv = (distribution: string): string[] => [
  "wsl.exe",
  ...(distribution ? ["-d", distribution] : []),
  "--",
  PROGRAM,
  "mcp",
];

/** TOML basic string (the TOML 1.0 rules): `"` and `\\` escaped, control and invisible characters as \\uXXXX, a lone surrogate (not Unicode text) as U+FFFD. */
export function tomlString(s: string): string {
  let out = '"';
  for (const ch of s) {
    const c = ch.codePointAt(0)!;
    if (ch === '"') out += '\\"';
    else if (ch === "\\") out += "\\\\";
    else if (ch === "\n") out += "\\n";
    else if (ch === "\t") out += "\\t";
    else if (ch === "\r") out += "\\r";
    else if (c >= 0xd800 && c <= 0xdfff) out += "\\uFFFD";
    else if (
      c < 0x20 ||
      (c >= 0x7f && c <= 0x9f) ||
      c === 0xad ||
      c === 0x61c ||
      c === 0x180e ||
      (c >= 0x200b && c <= 0x200f) ||
      (c >= 0x2028 && c <= 0x202e) ||
      (c >= 0x2060 && c <= 0x206f) ||
      c === 0xfeff ||
      (c >= 0xfff9 && c <= 0xfffb)
    )
      out += `\\u${c.toString(16).toUpperCase().padStart(4, "0")}`;
    else out += ch;
  }
  return out + '"';
}
export const tomlArray = (a: readonly string[]) => `[${a.map(tomlString).join(", ")}]`;

/** Claude Code: everything after the first `--` is the program, untouched. */
export const claudeCodeStdio = (argv: readonly string[], shell: ShellKind) =>
  `claude mcp add ${SERVER_NAME} -- ${line(argv, shell)}`;

/** Codex: `codex mcp add NAME -- COMMAND ARGS`. */
export const codexStdio = (argv: readonly string[], shell: ShellKind) =>
  `codex mcp add ${SERVER_NAME} -- ${line(argv, shell)}`;

/** Muse Code: `muse mcp add NAME --user -- COMMAND ARGS`, a form that Meta's own pages do not show (see the note at the top). */
export const museStdio = (argv: readonly string[], shell: ShellKind) =>
  `muse mcp add ${SERVER_NAME} --user -- ${line(argv, shell)}`;

// --- HTTP ------------------------------------------------------------------------------------------------------------

export const TOKEN_LIFETIMES: { value: string; label: string }[] = [
  { value: "1h", label: "1 hour" },
  { value: "1d", label: "1 day" },
  { value: "7d", label: "7 days" },
  { value: "30d", label: "30 days" },
  { value: "90d", label: "90 days" },
  { value: "365d", label: "365 days" },
];

export interface TokenChoice {
  /** Environment names, or `*` for every environment. */
  environments: readonly string[];
  allow: readonly ("terminal" | "screen" | "observe")[];
  expires: string;
  name: string;
}

/** Why the choices can't be a command yet. */
export function tokenProblem(t: TokenChoice): string | undefined {
  if (t.environments.length === 0) return "Choose at least one environment.";
  if (t.environments.length > 64) return "A token names at most 64 environments.";
  if (t.allow.length === 0) return "Choose terminals, screens, observation, or any of them.";
  if (!TOKEN_LIFETIMES.some((l) => l.value === t.expires)) return "Choose how long the token lasts.";
  return tokenNameProblem(t.name);
}

/** The command to run on the machine that runs the daemon. It prints the token once. Needs `tokenProblem` to be undefined. */
export function tokenCreateCommand(t: TokenChoice): string {
  const envs = t.environments.includes("*") ? ["*"] : t.environments;
  const words = [PROGRAM, "mcp", "token", "create"];
  for (const e of envs) words.push("--environment", e);
  words.push(
    "--allow",
    (["terminal", "screen", "observe"] as const).filter((a) => t.allow.includes(a)).join(","),
    "--expires",
    t.expires,
  );
  // A name that starts with - would be read as the next option: the form with = keeps it a value.
  if (t.name) {
    if (t.name.startsWith("-")) words.push(`--name=${t.name}`);
    else words.push("--name", t.name);
  }
  return line(words, "sh");
}

/** The address of the MCP endpoint, from the address this page was opened at: the web UI's own listener serves `/mcp`. */
export const mcpUrl = (loc: Pick<Location, "protocol" | "host">) => `${loc.protocol}//${loc.host}/mcp`;

export function isLoopbackHost(hostname: string): boolean {
  const h = hostname.toLowerCase().replace(/^\[|\]$/g, "");
  return h === "localhost" || h === "::1" || /^127(\.\d{1,3}){3}$/.test(h);
}

/** The port of the address this page was opened at; the daemon accepts a `Host` with this port only. */
export const portOf = (loc: Pick<Location, "port" | "protocol">) =>
  loc.port || (loc.protocol === "https:" ? "443" : "80");

/** A tunnel from the computer the client is on to the daemon's own address. The same port at both ends works as it is; another local port needs the address in `ui.public_urls`. */
export const tunnelCommand = (port: string) => `ssh -N -L ${port}:127.0.0.1:${port} USER@HOST`;

/** Claude Code with a URL and a token: the token is a placeholder for the person to replace. */
export const claudeCodeHttp = (url: string, shell: ShellKind) =>
  line(
    [
      "claude",
      "mcp",
      "add",
      "--transport",
      "http",
      SERVER_NAME,
      url,
      "--header",
      `Authorization: Bearer ${TOKEN_PLACEHOLDER}`,
    ],
    shell,
  );

// --- Files -----------------------------------------------------------------------------------------------------------

const json = (v: unknown) => JSON.stringify(v, null, 2);

const split = (argv: readonly string[]) => ({
  command: argv[0]!,
  args: argv.slice(1),
});

export const desktopJson = (argv: readonly string[]) => json({ mcpServers: { [SERVER_NAME]: split(argv) } });
export const cursorJson = (argv: readonly string[]) => json({ mcpServers: { [SERVER_NAME]: split(argv) } });
export const cursorHttpJson = (url: string) =>
  json({
    mcpServers: {
      [SERVER_NAME]: {
        url,
        headers: { Authorization: `Bearer ${TOKEN_PLACEHOLDER}` },
      },
    },
  });
export const vscodeJson = (argv: readonly string[]) =>
  json({ servers: { [SERVER_NAME]: { type: "stdio", ...split(argv) } } });

/** Codex's file: a table for the server. The name is a bare TOML key (letters, digits, `-`). */
export const codexToml = (argv: readonly string[]) =>
  `[mcp_servers.${SERVER_NAME}]\ncommand = ${tomlString(argv[0]!)}\nargs = ${tomlArray(argv.slice(1))}`;
export const TOKEN_ENV_VAR = "WEI_TOKEN";
/** With a URL, Codex reads the token from the environment variable that `bearer_token_env_var` names: the file never has it. */
export const codexHttpToml = (url: string) =>
  `[mcp_servers.${SERVER_NAME}]\nurl = ${tomlString(url)}\nbearer_token_env_var = ${tomlString(TOKEN_ENV_VAR)}`;
/** Sets that variable in the shell that starts Codex. */
export const tokenEnvCommand = (shell: ShellKind) =>
  shell === "sh"
    ? `export ${TOKEN_ENV_VAR}=${quoteSh(TOKEN_PLACEHOLDER)}`
    : `$env:${TOKEN_ENV_VAR} = '${TOKEN_PLACEHOLDER}'`;

/** Muse Code's file. It must say `schema_version` 1 or every command fails. */
export const museJson = (argv: readonly string[]) =>
  json({
    schema_version: 1,
    mcp_servers: { [SERVER_NAME]: { transport: "stdio", ...split(argv) } },
  });
export const museHttpJson = (url: string) =>
  json({
    schema_version: 1,
    mcp_servers: {
      [SERVER_NAME]: {
        transport: "streamable_http",
        url,
        headers: { Authorization: `Bearer ${TOKEN_PLACEHOLDER}` },
      },
    },
  });

export const VSCODE_INPUT_ID = "wei-token";
/** The token is asked for when the server starts, so it is never in the file. */
export const vscodeHttpJson = (url: string) =>
  json({
    inputs: [
      {
        type: "promptString",
        id: VSCODE_INPUT_ID,
        description: "Token made with: wei mcp token create",
        password: true,
      },
    ],
    servers: {
      [SERVER_NAME]: {
        type: "http",
        url,
        headers: { Authorization: `Bearer \${input:${VSCODE_INPUT_ID}}` },
      },
    },
  });

// Where each client keeps its file, as its documentation says.
export const DESKTOP_FILE = {
  linux: "~/.config/Claude/claude_desktop_config.json",
  windows: "%APPDATA%\\Claude\\claude_desktop_config.json",
  macos: "~/Library/Application Support/Claude/claude_desktop_config.json",
};
export const CODEX_FILES = {
  user: "~/.codex/config.toml",
  project: ".codex/config.toml",
};
export const MUSE_FILE = "~/.config/muse/settings.json";
export const CURSOR_FILES = {
  user: "~/.cursor/mcp.json",
  project: ".cursor/mcp.json",
};
export const VSCODE_FILES = {
  workspace: ".vscode/mcp.json",
  user: 'the command "MCP: Open User Configuration"',
};

/** Whether the browser runs on Windows, from what it says about itself: only used to preselect a choice. */
export const onWindows = (ua: string) => /\bWindows\b/.test(ua);

/**
 * The one-line commands that docs/mcp.md shows, built the way the page builds them. A test reads the documentation and
 * looks for each, so that the page and the guide cannot say different things.
 */
export function canonicalLines(): { what: string; text: string }[] {
  const url = `http://127.0.0.1:${DEFAULT_PORT}/mcp`;
  return [
    {
      what: "Claude Code, same computer",
      text: claudeCodeStdio(localArgv(), "sh"),
    },
    {
      what: "Claude Code, Windows with WSL",
      text: claudeCodeStdio(wslArgv("Ubuntu"), "powershell"),
    },
    {
      what: "Claude Code, Windows with WSL, default distribution",
      text: claudeCodeStdio(wslArgv(""), "powershell"),
    },
    {
      what: "make a token",
      text: tokenCreateCommand({
        environments: ["shop", "api"],
        allow: ["terminal", "screen"],
        expires: "30d",
        name: "laptop",
      }),
    },
    { what: "Claude Code, HTTP", text: claudeCodeHttp(url, "sh") },
    { what: "Codex, same computer", text: codexStdio(localArgv(), "sh") },
    {
      what: "Codex, Windows with WSL",
      text: codexStdio(wslArgv("Ubuntu"), "powershell"),
    },
    {
      what: "Codex, token in the environment, sh",
      text: tokenEnvCommand("sh"),
    },
    {
      what: "Codex, token in the environment, PowerShell",
      text: tokenEnvCommand("powershell"),
    },
    { what: "Muse Code, same computer", text: museStdio(localArgv(), "sh") },
    {
      what: "Muse Code, Windows with WSL",
      text: museStdio(wslArgv("Ubuntu"), "powershell"),
    },
    { what: "tunnel", text: tunnelCommand(DEFAULT_PORT) },
  ];
}

/** The files that docs/mcp.md shows. */
export function canonicalFiles(): { what: string; text: string }[] {
  const url = `http://127.0.0.1:${DEFAULT_PORT}/mcp`;
  return [
    { what: "Claude Desktop, same computer", text: desktopJson(localArgv()) },
    { what: "Cursor, same computer", text: cursorJson(localArgv()) },
    { what: "VS Code, same computer", text: vscodeJson(localArgv()) },
    { what: "Claude Desktop, WSL", text: desktopJson(wslArgv("Ubuntu")) },
    { what: "Codex, same computer", text: codexToml(localArgv()) },
    { what: "Codex, WSL", text: codexToml(wslArgv("Ubuntu")) },
    { what: "Codex, HTTP", text: codexHttpToml(url) },
    { what: "Muse Code, same computer", text: museJson(localArgv()) },
    { what: "Muse Code, WSL", text: museJson(wslArgv("Ubuntu")) },
    { what: "Muse Code, HTTP", text: museHttpJson(url) },
    { what: "Cursor, HTTP", text: cursorHttpJson(url) },
    { what: "VS Code, HTTP", text: vscodeHttpJson(url) },
  ];
}

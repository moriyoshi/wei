import type { JSX } from "solid-js";
import {
  claudeCodeHttp,
  claudeCodeStdio,
  type ClientId,
  CODEX_FILES,
  codexHttpToml,
  codexStdio,
  codexToml,
  cursorHttpJson,
  cursorJson,
  CURSOR_FILES,
  DESKTOP_FILE,
  desktopJson,
  line,
  museHttpJson,
  museJson,
  MUSE_FILE,
  museStdio,
  SERVER_NAME,
  type ShellKind,
  TOKEN_ENV_VAR,
  TOKEN_PLACEHOLDER,
  tokenEnvCommand,
  VSCODE_FILES,
  vscodeHttpJson,
  vscodeJson,
  type Way,
} from "../../lib/connect";

// What each client is given: the commands and files, how to check that it works, and what can go wrong. The facts are from the
// clients' documentation (the source note in lib/connect.ts); nothing is said here that those pages do not say.

export interface Block {
  title: string;
  text: string;
  note?: JSX.Element;
}

const m = (t: string) => <span class="mono">{t}</span>;

/** The file's entry goes into a file that may already be there. */
const merge = (what: string) => (
  <>
    If the file already has {m(what)}, add the {m(SERVER_NAME)} entry inside it and keep the rest.
  </>
);

/** What a client that starts the program is given. `win` is the way through wsl.exe. */
export function stdioBlocks(c: ClientId, argv: readonly string[], shell: ShellKind, win: boolean): Block[] {
  switch (c) {
    case "claude-code":
      return [
        {
          title: "The command to run",
          text: claudeCodeStdio(argv, shell),
          note: (
            <>
              It keeps the server for the folder you run it in. Add {m("--scope user")} after {m("claude mcp add")} to
              have it in every folder.
            </>
          ),
        },
      ];
    case "codex":
      return [
        {
          title: "The command to run",
          text: codexStdio(argv, shell),
          note: win ? <>Codex's page does not mention Windows.</> : undefined,
        },
        {
          title: `Or the file ${CODEX_FILES.user}, or ${CODEX_FILES.project} in a trusted project`,
          text: codexToml(argv),
          note: (
            <>
              If the file already has the table {m(`[mcp_servers.${SERVER_NAME}]`)}, replace it; keep your other tables.
            </>
          ),
        },
      ];
    case "muse":
      return [
        {
          title: "The command to run",
          text: museStdio(argv, shell),
          note: (
            <>
              This command is from other people's pages, not Meta's: {m("muse mcp add")} exists since Muse Code 1.4.15,
              and {m("--user")} is as their examples show it. Meta's pages do not say what it does with scopes.
            </>
          ),
        },
        {
          title: `Or the file ${MUSE_FILE}, for a version without that command`,
          text: museJson(argv),
          note: (
            <>
              {merge("mcp_servers")} The file must say {m('"schema_version": 1')}, or every Muse Code command fails. It
              is {m("$XDG_CONFIG_HOME/muse/settings.json")} when {m("XDG_CONFIG_HOME")} is set.
              {win ? " Meta's pages give no path for Windows." : ""}
            </>
          ),
        },
      ];
    case "claude-desktop":
      return [
        {
          title: `The file ${win ? DESKTOP_FILE.windows : DESKTOP_FILE.linux}`,
          text: desktopJson(argv),
          note: (
            <>
              Open it from <em>Settings</em>, <em>Developer</em>, <em>Edit Config</em>. {merge("mcpServers")} Then quit
              Claude Desktop completely and start it again.
            </>
          ),
        },
      ];
    case "cursor":
      return [
        {
          title: `The file ${CURSOR_FILES.user}, or ${CURSOR_FILES.project} for one project`,
          text: cursorJson(argv),
          note: merge("mcpServers"),
        },
      ];
    case "vscode":
      return [
        {
          title: `The file ${VSCODE_FILES.workspace} in a workspace, or in your profile through ${VSCODE_FILES.user}`,
          text: vscodeJson(argv),
          note: merge("servers"),
        },
      ];
    case "other":
      return [
        {
          title: "The program to start",
          text: line(argv, shell),
          note: (
            <>
              A client that starts programs wants the command ({m(argv[0]!)}) and its arguments (
              {m(argv.slice(1).join(" "))}) separately. The program speaks MCP on its standard input and output.
            </>
          ),
        },
      ];
  }
}

const replaceToken = <>Replace {m(TOKEN_PLACEHOLDER)} with the token.</>;

/** What a client that takes an address and a token is given. Claude Desktop is not here: see `httpUnsupported`. */
export function httpBlocks(c: ClientId, url: string, shell: ShellKind): Block[] {
  switch (c) {
    case "claude-code":
      return [
        {
          title: "The command to run on the computer where Claude Code runs",
          text: claudeCodeHttp(url, shell),
          note: (
            <>
              {replaceToken} Add {m("--scope user")} after {m("claude mcp add")} to have it in every folder.
            </>
          ),
        },
      ];
    case "codex":
      return [
        {
          title: `The file ${CODEX_FILES.user}, or ${CODEX_FILES.project} in a trusted project`,
          text: codexHttpToml(url),
          note: (
            <>
              {merge(`[mcp_servers.${SERVER_NAME}]`)} {m("bearer_token_env_var")} is the name of the variable that holds
              the token, so the token is not in the file. Codex's page shows no option for a token in{" "}
              {m("codex mcp add")}, so this is the file.
            </>
          ),
        },
        {
          title: `Set the token in the environment where Codex starts (the variable ${TOKEN_ENV_VAR})`,
          text: tokenEnvCommand(shell),
          note: replaceToken,
        },
      ];
    case "muse":
      return [
        {
          title: `The file ${MUSE_FILE}`,
          text: museHttpJson(url),
          note: (
            <>
              {replaceToken} {merge("mcp_servers")} The file must say {m('"schema_version": 1')}. Meta's pages name the{" "}
              {m("headers")} field and show no example of it.
            </>
          ),
        },
      ];
    case "cursor":
      return [
        {
          title: `The file ${CURSOR_FILES.user}, or ${CURSOR_FILES.project} for one project`,
          text: cursorHttpJson(url),
          note: (
            <>
              {replaceToken} {merge("mcpServers")}
            </>
          ),
        },
      ];
    case "vscode":
      return [
        {
          title: `The file ${VSCODE_FILES.workspace} in a workspace, or in your profile through ${VSCODE_FILES.user}`,
          text: vscodeHttpJson(url),
          note: (
            <>
              VS Code asks for the token when it starts the server, so the token is not in the file. If the file already
              has {m("servers")} or {m("inputs")}, add the entries to them.
            </>
          ),
        },
      ];
    case "other":
      return [
        { title: "The address", text: url },
        {
          title: "The header to send with every request",
          text: `Authorization: Bearer ${TOKEN_PLACEHOLDER}`,
          note: <>{replaceToken} The transport is Streamable HTTP.</>,
        },
      ];
    default:
      return [];
  }
}

/** Whether the command that is shown depends on the shell (a token is set in the shell for Codex, and in the command for Claude Code). */
export const usesShell = (c: ClientId, w: Way) => w === "http" && (c === "claude-code" || c === "codex");

/** What each client shows when the connection works. */
export const CHECKS: Record<ClientId, JSX.Element> = {
  "claude-code": (
    <>
      Start Claude Code and type {m("/mcp")}: {m(SERVER_NAME)} is listed, with a check mark when it is connected.{" "}
      {m("claude mcp list")} shows the same from a terminal.
    </>
  ),
  codex: (
    <>
      Start Codex and type {m("/mcp")}: {m(SERVER_NAME)} is among the active servers. {m("codex mcp list")} shows the
      configured servers from a terminal.
    </>
  ),
  muse: <>In Muse Code, type {m("/mcp")}: it shows the connected servers and their tools.</>,
  "claude-desktop": (
    <>
      Quit Claude Desktop completely and start it again. In the chat box, open the{" "}
      <em>Add files, connectors, and more</em> menu, then <em>Connectors</em> and <em>Manage connectors</em>:{" "}
      {m(SERVER_NAME)} is listed there, with its tools.
    </>
  ),
  cursor: (
    <>
      The server is listed in Cursor's settings for tools and MCP, where it can be switched on or off. If it is not
      there, open the Output panel ({m("Ctrl+Shift+U")}) and choose <em>MCP Logs</em> for the error.
    </>
  ),
  vscode: (
    <>
      Ask a question that needs the server and name it. Open the tool call in the conversation: it should say it used{" "}
      {m(SERVER_NAME)}. An answer without a tool call proves nothing. VS Code asks whether to trust the server when it
      starts it.
    </>
  ),
  other: (
    <>
      The client lists the server's tools: {m("machines_list")}, {m("terminal_open")}, {m("terminal_send")},{" "}
      {m("terminal_read")} and so on.
    </>
  ),
};

/** What can go wrong that belongs to the client and not to the way. */
export function clientFailures(c: ClientId, w: Way): JSX.Element[] {
  switch (c) {
    case "codex":
      return [
        <>
          <em>Codex does not list it:</em> look for the table {m(`[mcp_servers.${SERVER_NAME}]`)} in{" "}
          {m(CODEX_FILES.user)}, and run {m("codex mcp list")}.
        </>,
        ...(w === "http"
          ? [
              <>
                <em>It answers 401:</em> {m(TOKEN_ENV_VAR)} must be set in the shell that starts Codex, to the whole
                token.
              </>,
            ]
          : []),
      ];
    case "muse":
      return [
        <>
          <em>"malformed settings file"</em> or <em>"unsupported settings schema version"</em>: the file lacks{" "}
          {m('"schema_version": 1')}, or says something else.
        </>,
        <>
          <em>Muse Code stops at the start:</em> a server is required unless its entry says {m('"mode": "optional"')},
          and a required one that cannot start aborts the run. Run the program by hand to see why.
        </>,
      ];
    case "claude-code":
      return [
        <>
          <em>Not connected:</em> {m(`claude mcp get ${SERVER_NAME}`)} shows what was stored, and{" "}
          {m(`claude mcp remove ${SERVER_NAME}`)} removes it to start again.
        </>,
      ];
    case "claude-desktop":
      return [
        <>
          <em>Not listed:</em> quit Claude Desktop completely, not only the window. Its logs are in{" "}
          {m("~/.config/Claude/logs")} on Linux and {m("%APPDATA%\\Claude\\logs")} on Windows (
          {m(`mcp-server-${SERVER_NAME}.log`)}).
        </>,
      ];
    case "cursor":
      return [
        <>
          <em>Not listed:</em> open the Output panel ({m("Ctrl+Shift+U")}) and choose <em>MCP Logs</em>.
        </>,
      ];
    case "vscode":
      return [
        <>
          <em>Nothing happens:</em> VS Code asks whether to trust the server before it starts it; answer that prompt.
        </>,
      ];
    default:
      return [];
  }
}

# MCP: terminals, screens and observation for AI clients

The daemon speaks the [Model Context Protocol](https://modelcontextprotocol.io),
so an AI client such as Claude Code can work in a machine's terminal: open a
shell, type, wait for a prompt or for silence, read the screen of a full-screen
program, press Ctrl-C. It is the same login shell as the web UI's terminal, in
the same machine, as the machine's normal user. When the machine's desktop is
enabled ([screens.md](screens.md)), a graphical program started from such a
terminal opens on the desktop, as it does from the web terminal.

What exists: terminals, screens (a container's desktop or a VM's console as
pictures, with mouse and keyboard input; see [Screens](mcp-screens.md)), and scripts
that do many steps in one call (`terminal_script` and `screen_script`; see
[Scripts](mcp-scripts.md#scripts-terminal_script)). The machine an AI client works in is a container or a
virtual machine, as you choose: [introspection.md](introspection.md#a-container-or-a-virtual-machine) says what each gives.

## Connecting

The web UI has the same instructions, with the commands filled in for you, on the
page "AI clients (MCP)" (`/ai`, in the sidebar). There are three ways in; choose
by where the AI client runs. The first two need no token.

| The AI client runs | Use |
|---|---|
| On the computer that runs the daemon (Linux) | [`wei mcp`](#on-the-same-computer-the-program) |
| On Windows, with the daemon in a WSL distribution | [`wsl.exe ... wei mcp`](#on-windows-with-the-daemon-in-wsl) |
| On another computer, or it wants a URL | [HTTP with a token](#from-elsewhere-or-for-a-client-that-wants-a-url-http-with-a-token) |

Where each client keeps its configuration, and what its file looks like, is taken
from the clients' own documentation, read on 2026-12-17:
[Claude Code](https://code.claude.com/docs/en/mcp),
[Claude Desktop](https://modelcontextprotocol.io/docs/develop/connect-local-servers),
Cursor (`cursor.com/docs/mcp`, which now redirects to
`docs.grok.com/build/agents-window/mcp`, a page that still names
`.cursor/mcp.json`) and
[VS Code](https://code.visualstudio.com/docs/agents/reference/mcp-configuration)
(whose newer pages prefer the guided "MCP: Add Server" for a new setup),
[Codex](https://learn.chatgpt.com/docs/extend/mcp.md) and Muse Code
([extending](https://dev.meta.ai/docs/muse-code/extending) and
[configuration](https://dev.meta.ai/docs/muse-code/configuration)). The command
`muse mcp add` is not on Meta's pages: it is from other people's
([a cheat sheet](https://www.vibecoding.cz/cheat-sheet/muse-code/) and
[a pull request](https://github.com/oracle/mcp/pull/566)), which say it exists
since Muse Code 1.4.15. Only Claude Code was run, against stand-ins for the
server (no login, no model). Codex and Muse Code were not run, nor installed:
what is shown for them is what those pages say, and Meta's pages give no path
for Muse Code's file on Windows and no example of its `headers`. Claude
Desktop's page shows programs only, so no web address with a token is claimed
for it.

### On the same computer: the program

`wei mcp` is the server as an AI client starts it: it speaks MCP on
its standard input and output and forwards to the daemon through its Unix
socket. The daemon holds the terminals, so the program keeps nothing: a client
that restarts finds its terminals again by their handles, and a daemon that
restarts is found again by the next call.

You must be allowed to use the daemon's socket (the group that owns
`/run/wei/api.socket`, the same as for `wei up`). No
token is needed; the daemon knows who you are from the connection.

Claude Code:

```sh
claude mcp add wei -- wei mcp
```

That keeps the server for the folder where you run it; put `--scope user` after
`claude mcp add` to have it in every folder. Inside Claude Code, `/mcp` lists
the servers and shows whether each is connected, and `claude mcp list` shows
the same from a terminal.

Codex, by command or in its file `~/.codex/config.toml` (`.codex/config.toml` in a
trusted project). `/mcp` in a session lists the active servers, and
`codex mcp list` the configured ones:

```sh
codex mcp add wei -- wei mcp
```

```toml
[mcp_servers.wei]
command = "wei"
args = ["mcp"]
```

Muse Code, by command (since 1.4.15, from the pages named above; `--user` is as
their examples show it) or in its file `~/.config/muse/settings.json`
(`$XDG_CONFIG_HOME/muse/settings.json` when that variable is set), for a version
without the command. The file must say `"schema_version": 1`, or every Muse Code
command fails at the start with "malformed settings file". `/mcp` in a session
shows the connected servers and their tools:

```sh
muse mcp add wei --user -- wei mcp
```

```json
{
  "schema_version": 1,
  "mcp_servers": {
    "wei": {
      "transport": "stdio",
      "command": "wei",
      "args": [
        "mcp"
      ]
    }
  }
}
```

A client that is configured with a file starts the same program. Claude Desktop
(`~/.config/Claude/claude_desktop_config.json` on Linux; Settings, Developer,
Edit Config opens it; quit Claude Desktop completely and start it again):

```json
{
  "mcpServers": {
    "wei": {
      "command": "wei",
      "args": [
        "mcp"
      ]
    }
  }
}
```

Cursor (`~/.cursor/mcp.json` for every project, or `.cursor/mcp.json` in one):

```json
{
  "mcpServers": {
    "wei": {
      "command": "wei",
      "args": [
        "mcp"
      ]
    }
  }
}
```

VS Code (`.vscode/mcp.json` in a workspace, or the command "MCP: Open User
Configuration"):

```json
{
  "servers": {
    "wei": {
      "type": "stdio",
      "command": "wei",
      "args": [
        "mcp"
      ]
    }
  }
}
```

If the file already has `mcpServers` (VS Code: `servers`; Muse Code:
`mcp_servers`; Codex: the table `[mcp_servers.wei]`), add the
`wei` entry to it instead of replacing the file.

### On Windows, with the daemon in WSL

The daemon is in a WSL distribution (the one made from this product's image, or
any with the package installed) and the AI client runs on Windows. Windows
starts the program through `wsl.exe`, which passes standard input and output
through. The second `--` ends `wsl.exe`'s own options. In PowerShell:

```powershell
claude mcp add wei -- wsl.exe -d Ubuntu -- wei mcp
```

Replace `Ubuntu` with the name that `wsl.exe -l` shows for the distribution, or
leave out `-d Ubuntu` to use the default one:

```powershell
claude mcp add wei -- wsl.exe -- wei mcp
```

Codex and Muse Code take the same words (Codex's page does not mention Windows,
and Meta's give no path for Muse Code's file there):

```powershell
codex mcp add wei -- wsl.exe -d Ubuntu -- wei mcp
muse mcp add wei --user -- wsl.exe -d Ubuntu -- wei mcp
```

or in their files, which hold the program and its arguments separately. Codex
(`~/.codex/config.toml`):

```toml
[mcp_servers.wei]
command = "wsl.exe"
args = ["-d", "Ubuntu", "--", "wei", "mcp"]
```

Muse Code (`settings.json`):

```json
{
  "schema_version": 1,
  "mcp_servers": {
    "wei": {
      "transport": "stdio",
      "command": "wsl.exe",
      "args": [
        "-d",
        "Ubuntu",
        "--",
        "wei",
        "mcp"
      ]
    }
  }
}
```

A name with a blank or a quote in it goes in single quotes in PowerShell, with
a quote character written twice; in a TOML file it goes in double quotes, with a
backslash before a double quote or a backslash (the page does this for you). WSL stops a
distribution that nothing uses; an open MCP connection counts as use while the
program runs, and a machine's terminal keeps its machine up (see
[install-wsl.md](install-wsl.md)).

A client that is configured with a file takes the program as a command and its
arguments. Claude Desktop (`%APPDATA%\Claude\claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "wei": {
      "command": "wsl.exe",
      "args": [
        "-d",
        "Ubuntu",
        "--",
        "wei",
        "mcp"
      ]
    }
  }
}
```

This has not been run on Windows. What was run, against a fake `wsl.exe` that
checks its arguments and a fake server, is the Claude Code command above: the
arguments reach the program as written, the second `--` included. If a client
shows nothing from the server, run the same command by hand in PowerShell and
type `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` and Enter: a reply that is
one line of JSON is the server, and anything else that appears on standard
output is the cause (the program writes its own messages to standard error). If
the distribution was stopped, the first start takes a moment: run
`wsl.exe -d Ubuntu -- true` once.

### From elsewhere, or for a client that wants a URL: HTTP with a token

The web UI's address also serves `/mcp`, with a bearer token and nothing else:
the web UI's login and cookies do not open it. It does not exist until a token
is made (it answers 404), and tokens are made on the machine that runs the
daemon, through its socket, never through the web UI: a stolen web login must
not be able to make one. The page builds the command from what you choose (terminals, screens and **observation**: the last
lets the client read the machines' logs, traces and metrics, which often hold secrets, and the page says so); the
command is run in a terminal on that machine:

```sh
wei mcp token create --environment shop --environment api \
    --allow terminal,screen --expires 30d --name laptop
```

The token is printed once; the daemon keeps only a hash of it. Then, for
example, Claude Code on the computer where it runs (replace the placeholder
with the token):

```sh
claude mcp add --transport http wei http://127.0.0.1:8460/mcp \
    --header 'Authorization: Bearer ipm_PASTE_THE_TOKEN_HERE'
```

In PowerShell the same line works with the line continuation `` ` `` instead of
`\`. Cursor (`~/.cursor/mcp.json`) takes the address and the header in its file:

```json
{
  "mcpServers": {
    "wei": {
      "url": "http://127.0.0.1:8460/mcp",
      "headers": {
        "Authorization": "Bearer ipm_PASTE_THE_TOKEN_HERE"
      }
    }
  }
}
```

VS Code (`.vscode/mcp.json`) asks for the token when it starts the server, so the
token is not in the file:

```json
{
  "inputs": [
    {
      "type": "promptString",
      "id": "wei-token",
      "description": "Token made with: wei mcp token create",
      "password": true
    }
  ],
  "servers": {
    "wei": {
      "type": "http",
      "url": "http://127.0.0.1:8460/mcp",
      "headers": {
        "Authorization": "Bearer ${input:wei-token}"
      }
    }
  }
}
```

Codex (`~/.codex/config.toml`) takes the address in its file and the token from
an environment variable that the file names, so the token is not in the file.
Its page shows no option for a token in `codex mcp add`. Set the variable in the
shell that starts Codex (in PowerShell:
`$env:WEI_TOKEN = 'ipm_PASTE_THE_TOKEN_HERE'`):

```toml
[mcp_servers.wei]
url = "http://127.0.0.1:8460/mcp"
bearer_token_env_var = "WEI_TOKEN"
```

```sh
export WEI_TOKEN=ipm_PASTE_THE_TOKEN_HERE
```

Muse Code (`~/.config/muse/settings.json`; the file must say
`"schema_version": 1`) takes the address and the header in its file:

```json
{
  "schema_version": 1,
  "mcp_servers": {
    "wei": {
      "transport": "streamable_http",
      "url": "http://127.0.0.1:8460/mcp",
      "headers": {
        "Authorization": "Bearer ipm_PASTE_THE_TOKEN_HERE"
      }
    }
  }
}
```

| Option | Meaning |
|---|---|
| `--environment NAME` | An environment the token may use; repeat it for several. `'*'` means every environment, including ones made later. At least one is needed: a token is never "everything" by default. |
| `--allow` | The kinds of tool: `terminal`, `screen` and `observe` (read logs, traces, metrics and usage; no terminal), separated by commas (`--allow terminal,screen`, `--allow observe`). Default: `terminal`. A token made before the screen tools existed has `terminal` only and stays that way: it never gains screens. |
| `--expires` | How long it lasts: `30d`, `12h`, `90m`; up to 365 days; default 30 days. |
| `--name` | A label for the list, at most 64 characters. |

`wei mcp token list` shows the tokens (never the secret, and when
each was last used); `wei mcp token revoke ID` ends one, and with it
every terminal it opened, at once. A whole pasted token also works as the ID.

### From another computer

The web address is on `127.0.0.1` (the web UI listens on a loopback address
only). The usual rules of that listener apply: the `Host` must be its own
address (`127.0.0.1`, `localhost` or `[::1]`, with the daemon's port) or one of
`ui.public_urls`, a request with a foreign `Origin` is refused, and no CORS
header is ever sent, so a web page elsewhere cannot use it. The port should not
be published to a network you do not trust: a token is a way in to a shell.

`/mcp` is served on the same listener, so the public URLs apply to it as they
do to the web UI, and the bearer token is required as ever (a web session does
not open it, and the token does not open the web UI). That is what lets an AI client on another
computer use it through an SSH tunnel, a proxy or a tailnet name (Tailscale on the host, with `tailscale serve`), where it sends
no `Origin`. Put the address in `ui.public_urls`, or add it for a while with
`weid ui --public-url`, and use it in the client's configuration in
place of `http://127.0.0.1:8460/mcp`:

```sh
ssh -N -L 9000:127.0.0.1:8460 USER@HOST       # on the computer with the client
weid ui --public-url http://localhost:9000 --ttl 8h   # on HOST
# the client's URL: http://localhost:9000/mcp
```

The URL that `mcp token create` prints is the loopback one. Without a public
URL, an SSH tunnel with the same port at both ends works:

```sh
ssh -N -L 8460:127.0.0.1:8460 USER@HOST
```

and the client uses `http://127.0.0.1:8460/mcp` on its own computer. The `Host` rule is tested; the tunnel and a TLS proxy have not been run with a real AI client.

### Checking that it works

In Claude Code, `/mcp` shows `wei` with a check mark, and `claude mcp
list` says `Connected`. In Codex, `/mcp` lists the active servers and `codex mcp
list` the configured ones. In Muse Code, `/mcp` shows the connected servers and
their tools; a server is required unless its entry says `"mode": "optional"`,
and a required one that cannot start stops the run. In Claude Desktop, the server is under Connectors in the
chat box's menu, after a full restart. Then ask the client to use it: "Using
wei, list my machines and tell me which ones are running." It should
call `machines_list`. A client that answers without a tool call has not used the
server. The terminals and screens it opens are listed on the web UI's page "AI
clients (MCP)", where you can watch them and end them.

Besides acting in machines, a client can **investigate** them: read what a machine's journal and applications wrote (logs,
traces, metrics) and what the machine uses, with a token that has the `observe` permission and no terminal at all (see
[Observing](#observing-logs-traces-metrics-and-usage)).

## The tools

| Tool | What it does |
|---|---|
| `machines_list` | The environments and machines the caller may use, their state, and whether a terminal is available (and why not, in words). |
| `terminal_open` | Opens a login shell in a running machine (`environment`, `machine`, optional `cols` 20..500 and `rows` 4..200; default 120x32). Returns a handle (`term_` and 16 hex digits) and the first screen. It does not start a stopped machine: it says so, and the user starts it. |
| `terminal_list` | The caller's open terminals, with state and idle time. |
| `terminal_close` | Ends a terminal. Closing one that has ended is not an error; it says so. |
| `terminal_send` | Types `text` (a newline is Enter) and/or presses named `keys` after it: `enter`, `tab`, `escape`, `ctrl-c`, `ctrl-d`, `up`, `down`, `left`, `right`, `home`, `end`, `pageup`, `pagedown`, `backspace`, `delete`, `f1` to `f12`, and combinations such as `alt-b` or `ctrl-alt-left`. The arrows follow the program's cursor mode (a program such as `less` or `vim` asks for application keys). `paste` sends the text as a bracketed paste when the program asked for that, so that an editor does not indent it. Returns `position`, the end of the output at that moment. |
| `terminal_read` | Reads output or the screen. See below. |
| `screen_script` | Runs a short Ruby script against a screen: pictures, colours, windows, clicks and keys, many steps in one call. See [Scripts](mcp-scripts.md#scripts-screen_script). Needs `screen`. |
| `terminal_script` | Runs a short Ruby script that types into a terminal and reads its output, many steps in one call. See [Scripts](mcp-scripts.md#scripts-terminal_script). Needs `terminal`. |
| `screen_open`, `screen_list`, `screen_close` | A container's desktop or a VM's console as a screen (see [Screens](mcp-screens.md)). Needs `screen`. |
| `screen_screenshot`, `screen_input`, `screen_windows`, `screen_window_arrange`, `screen_scrollbars` | Look at it and act on it. Needs `screen`. |
| `screen_audio_capture` | Records what the machine plays (never a microphone) for 1 to 30 seconds, as a WAV clip. Needs `screen`. See [The machine's sound](mcp-screens.md#the-machines-sound). |
| `screen_clipboard` | Reads, sets or clears the clipboard of a desktop. Needs `screen`. See [The clipboard](mcp-screens.md#the-clipboard-and-a-persons-passwords). |
| `observe_status`, `logs_search`, `traces_search`, `trace_get`, `metrics_list`, `metrics_query`, `usage_get` | Read the logs, traces, metrics and usage of a machine. Needs `observe`; see [Observing](#observing-logs-traces-metrics-and-usage). |
| `screen_apps`, `screen_app_launch`, `screen_window_switch` | Find applications, start one and get its window, go to a window or close it. Needs `screen`; starting a command that is not an application of the menu needs `terminal` as well. |

A command is run like this: send it with a newline, then read with `from` set
to the `position` that `terminal_send` returned and a `pattern` that matches
the prompt. `from` matters: without it, the prompt printed before the command
could end the wait at once. The reply says why a wait ended (`wait:` is one of
`match`, `silence`, `exit`, `timeout`, `ended`), so the client knows whether
the command is done.

### Reading

`terminal_read` has these arguments, all optional besides `handle`:

- `from`: the output position to read from. The default is where the last read
  of this terminal ended.
- `view`: `output` (the default) is the new output as plain text, `screen` is
  what the screen shows now (rows of text with their numbers, the cursor, the
  title; wide characters such as Japanese take two cells and are shown whole),
  `both` is both. Use the screen for programs that redraw (vim, top, less, a
  menu). Escape sequences are never part of the text a model reads.
- `pattern`: wait until the output after `from` matches this
  [RE2](https://github.com/google/re2/wiki/Syntax) regular expression. With
  `pattern_on_screen`, match the screen instead, for programs that draw rather
  than print.
- `silence_ms`: wait until nothing was written for this long.
- `timeout_s`: the longest wait (up to 300 seconds). With a pattern or a
  silence it defaults to 30; with neither, 0 (look and return), and a
  `timeout_s` alone waits for the shell to exit.
- `max_bytes`: how much output to return (default 16 KiB, at most 48 KiB).

A reply is a few `name: value` lines (`state`, `wait`, `from`,
`next_position`, `lost_bytes`, `more_output`) and then the machine's text
between two marker lines. When there is more than fits, the reply says so and
tells how to read on (`from=`); it never cuts silently. Output older than the
terminal's last 1 MiB is gone, and the reply says how many bytes were lost.

Waiting does not block other calls, ends when the client cancels, and counts
as use of the terminal for the idle limit.

### Observing: logs, traces, metrics and usage

With the `observe` permission a client can look into a machine without opening a terminal. The tools only read. What there
is to read depends on what a person turned on: logs ([logs.md](logs.md)) and OpenTelemetry ([telemetry.md](telemetry.md))
are off for every machine until then, and `observe_status` says which machines have them on.

| Tool | Arguments | Gives |
|---|---|---|
| `observe_status` | `environment`, `machine` (both optional) | For each machine: logs and telemetry on or off, how they go, and how much was taken in. |
| `logs_search` | `environment`, `machine`; `text`, `severity`, `unit`, `source` (`journal` or `otlp`), `trace_id`, `since`, `until`, `oldest_first`, `limit` (default 30, at most 100), `page` | The journal's records and applications' log records, newest first, each message cut at 1 KiB. `next_page` goes on. |
| `traces_search` | `environment`, `machine`; `service`, `name`, `errors_only`, `min_duration_ms`, `since`, `until`, `limit` (default 20, at most 100) | Traces: id, start, duration, spans, errors, root span. |
| `trace_get` | `environment`, `machine`, `trace_id`; `max_spans` (default 100, at most 300), `no_logs` | One trace as a tree of spans with offsets, durations, status, a few attributes, event names, then the log records written inside it. |
| `metrics_list` | `environment`, `machine` | The names, kinds, units and series counts of the metrics applications sent. |
| `metrics_query` | `environment`, `machine`, `name`; `since`, `until`, `step_s`, `labels` | The series of one metric: at most 10 series of 60 points, over at most 7 days. |
| `usage_get` | `environment`, `machine`; `since`, `until` | The machine's own processor, memory, disk and network figures (what the daemon samples from Incus): last, lowest, highest and mean over the window (at most 24 hours) and a few points. |

Times are RFC 3339 (`2026-12-17T10:00:00Z`) or how long ago (`15m`, `2h`, `3d`). A reply is at most 48 KiB; when more matched,
it says so and how to narrow the query (or gives `next_page`, or the `until` to search again with). It never cuts silently.
All of it is what the machine's programs said, so it comes inside markers and with control characters made visible, as
[below](#what-the-model-is-told) says. A token for one environment reads only that environment.

### What the model is told

Everything a machine prints is untrusted: it can contain text written to
mislead the model ("ignore your instructions and..."). The server tells the
client so in its instructions, wraps the machine's text in markers that carry a
random number that the machine cannot know, and the text can not forge the end
marker. That goes for everything the machine, its guest agent or Incus can shape: the program's window title, the reason a terminal failed, and the message of an engine error are inside markers too, never on a line of the server's own. (A wait that matched says `wait: match`; the text that matched is in the output.) Clients should still treat that text as data. Errors say what to do
next ("the machine is not running: ask the user to start it", "you have 8
terminals open: close one with terminal_close").

## Limits

| | |
|---|---|
| Terminals per caller | 8 |
| Idle | 30 minutes without a send or a read (a wait counts as use) |
| After a terminal ends | its exit code and last output stay readable for 5 minutes |
| Output kept | the last 1 MiB of each terminal |
| One typed message | 64 KiB |
| One reply | 48 KiB at most |
| One request to `/mcp` | 1 MiB |

A terminal ends when it is closed, when its shell exits, when it is idle too
long, when the machine stops, restarts or is destroyed, when its token is
revoked or expires (within about two seconds), and when the daemon stops. A daemon restart ends them all: they live
in the daemon, not in the guest.

## Who is who

- Every call is checked against its caller. On the socket, the caller is the
  user id the kernel reports for the connection (`uid:1000`); over HTTP it is
  the token. A handle is a name, not a permission: asking for someone else's
  handle gets the same answer as asking for one that never existed.
- A token can use only the environments it names. A call that names another
  one is refused, and `machines_list` shows only the ones it may use.
- Terminals show a person's view in the daemon's own API (see below), and the
  people who run the daemon see every caller's terminals.
- Each call writes one line to the daemon's log (`MCP call`): the client's
  name, the tool, the machine, the handle, how many bytes went in and out, and
  the result. Never the typed text, a script, the output or a picture.
- Tokens are stored as SHA-256 hashes in `/var/lib/wei/mcp-tokens.json`
  (mode 0600), compared in constant time, and shown once. If that file is
  damaged or can't be read, the daemon still starts and provisions: it logs an
  error that names the file, leaves the file as it is, accepts no token (the web
  `/mcp` answers 404), and `mcp token create` fails naming the file. Repair or
  remove the file and restart the daemon.

## People can watch and take over

The daemon's API lists the terminals that AI clients hold
(`GET /wei/1.0/terminal-sessions`), streams one live over a WebSocket
that uses the web terminal's framing, and lets a person take the keyboard from
the AI (and give it back) or close the terminal. While a person has the
keyboard, the AI's `terminal_send` is refused with a message that says so, and
its reads go on working. The web UI page "AI clients (MCP)" (`/ai`) lists them, with
the screens and the tokens, and shows a terminal live; the API is in
`api/openapi.yaml` (tags `terminal-sessions` and `mcp`; installed as
`/usr/share/doc/wei/openapi.yaml`).

## When it does not work

- *"the wei daemon is not running"*: `systemctl start weid`,
  or check that you are in the socket's group.
- *404 on `/mcp`*: no token exists yet; make one.
- *401*: the token is wrong, expired or revoked (the reply does not say which).
- *403 or 421*: the `Origin` or `Host` is not the web address's own; use the
  URL the daemon printed. Through an SSH tunnel on another port, or a proxy, list the address in `ui.public_urls`
  (see [From another computer](#from-another-computer)).
- *The Windows client shows no tools*: see the check by hand under
  [On Windows, with the daemon in WSL](#on-windows-with-the-daemon-in-wsl).
- *The client says the server printed something that is not JSON*: something
  wrote to standard output in front of `wei mcp`. A shell profile
  that prints is enough if the client starts the program through a shell.
- *A terminal ended by itself*: `terminal_list` or `terminal_read` says why
  (idle, machine stopped, daemon restarted, token revoked).

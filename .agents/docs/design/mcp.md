# Plan: an MCP endpoint for terminals and screens

Status: approved on 2026-12-16, to be built in the order below. Nothing is built yet.

An AI client such as Claude Code can work in a machine's terminal and on its screen,
step by step or with an mruby script.

## Sessions belong to the daemon

MCP 2026-07-28 removed protocol sessions: servers that keep state hand out explicit
handles, passed as tool arguments. So the daemon owns every terminal and screen session.

- `terminal_open` and `screen_open` return a handle such as `term_…`. It works across
  requests, reconnects and client restarts.
- A handle is a name, not a permission: each call checks that the caller owns it.
- Limits: 8 sessions per client, closed after 30 idle minutes, or when the machine stops.
- A daemon restart ends sessions at first. Keeping them means moving the terminal into
  the guest agent, which can come later.
- The web UI lists these sessions. A person can watch a terminal, take over, or stop it.

## Tools

| Tool | What it does |
|---|---|
| `machines_list` | Machines that the caller may use, and which screens they have |
| `terminal_open`, `_list`, `_close` | A login shell on a PTY, as the machine's normal user |
| `terminal_send` | Text, or named keys (`enter`, `ctrl-c`, `up`) |
| `terminal_read` | New output since a position, or the screen as a person sees it. Can wait for a pattern, for silence, or for a time limit |
| `terminal_script` | Runs an mruby script against a terminal |
| `screen_open`, `_list`, `_close` | The VM console or the guest desktop |
| `screen_input` | A list of actions: move, click, drag, wheel, type, keys |
| `screen_windows` | Window IDs, titles and positions (desktop only) |
| `screen_apps` | Finds applications: which are installed, and which are running with their windows (desktop only) |
| `screen_app_launch` | Starts an application and returns its window (desktop only) |
| `screen_window_switch` | Brings a window to the front and gives it the keyboard, or closes it (desktop only) |
| `screen_window_arrange` | Moves or resizes any window, or maximizes or restores it (desktop only; a Windows machine needs `window-arrange/1`) |
| `screen_clipboard` | Reads, sets or clears the clipboard or the primary selection of a desktop (needs `clipboard/1`; a Windows machine `clipboard-windows/1`) |
| `screen_screenshot` | Whole screen, a region, or one window, as PNG; can be scaled down |
| `screen_audio_capture` | A bounded clip (1 to 30 s, WAV, mono/stereo, 16/48 kHz) of the machine's playback output, as MCP audio content; see [screen-audio.md](screen-audio.md) |
| `screen_scrollbars` | Finds the scrollbars of a window (see below) |
| `screen_script` | Runs an mruby script against a screen |
| `script_result`, `script_cancel` | For scripts that outlast one call |

A VM console shows only pixels, so windows are refused there by name. Screenshots say how
they were scaled, and `screen_input` accepts coordinates of that screenshot.

## Moving and resizing windows

`screen_window_arrange` takes a window ID and a width and height in pixels (either may be
left out), optionally a new position, or `maximize` or `restore`. The size is that of the
window as `screen_windows` shows it, title bar included.

An application may refuse or adjust a size: terminals snap to whole characters, and many
programs have a minimum size. So the tool waits until the application has drawn at its
new size, and returns the size and position that it really has, and says if they differ
from what was asked. Dialogs with a fixed size are refused by name.

In scripts: `win.resize(1280, 720)`, `win.move(0, 0)`, `win.maximize`, `win.restore`.

## Finding applications and switching between them

Requested on 2026-12-16. Works on the guest desktop, and on the console of a Windows VM through our agent
([windows-guests.md](windows-guests.md)). The console of a Linux VM has no windows to ask for.

`screen_apps` lists the applications of the machine's menu (ID, name, description, categories)
and takes a `query`, matched against names, descriptions and keywords in every language that the
application has, so "browser" and "ブラウザ" both find Firefox. Each says whether it runs, with
its windows. Programs that aren't in the menu but have windows are listed too, by their process
name. `running: true` leaves out the rest.

`screen_app_launch` starts an application by its ID, waits for its window and returns the window's
ID, or says that none appeared in time. An application that is already running may open a second
window, show the first one, or do nothing: the answer says which. Starting any other command needs
a token that allows `terminal` as well.

`screen_window_switch` takes a window ID, or an application that has one window. It raises the
window with its dialogs and gives it the keyboard, and returns what has the keyboard then: an open
dialog gets it instead of its parent. With `close: true` it asks the application to close the
window, as the close button does. The application may ask "Save changes?" instead, and then the
answer shows that dialog. Nothing is killed.

`screen_windows` adds the application and the order of last use, so that "the previous window" has
a meaning. Titles, names and descriptions are guest text.

In scripts: `screen.apps("editor")`, `screen.launch("org.gnome.TextEditor")`, `win.switch`,
`win.close`, `screen.previous_window.switch`.

Minimizing stays unsupported while people have no way to get a window back.

### How the guest answers

The contract is `internal/agent/api` (`DesktopApp`, `DesktopWindow`, `DesktopOpen`/`DesktopOpened`,
`WindowSwitch`/`DesktopSwitched`, `WindowClose`/`DesktopClosed`, `WindowsWatch`); the host side is
`host.Client` (`FindApps`, `WatchWindows`, `OpenDesktopApp`, `SwitchWindow`, `CloseWindow`). Nothing in
those types names a compositor, a `.desktop` file or an X/Wayland id, so a Windows agent fills them from
its own handles and application ids.

- **Search runs in the guest.** An entry carries its name, description and keywords in dozens of
  languages; a reply with all of them for hundreds of applications would be megabytes. The guest folds
  case, accents, full-width forms and kana, and ranks running applications first, then by where the words
  matched (name, then keywords, then the rest).
- **Windows and applications.** A window is linked to an application in this order, and `AppMatch` says
  which one decided: `id` (its app id equals the desktop file's ID, ignoring case and reverse-DNS
  differences, or its `StartupWMClass`), `launch` (we started the process, or the window used the
  activation token we gave it), `near` (a process started by us whose tree contains the window's process),
  `exe` (the window's process runs the entry's executable). A window that no entry claims keeps the
  process name and no application. Never a guess: when two applications fit, `App` is empty and the
  candidates are in `AppAlso`.
- **Launch.** The process gets `XDG_ACTIVATION_TOKEN` and `DESKTOP_STARTUP_ID`. The compositor records
  which windows a token activated or was given to, so a window is tied to a launch even when the program
  hands the work to an already running process (Firefox and Chromium do: the second start exits with 0
  and the first process opens the window; the token follows). Outcomes: `window`, `existing` (an old
  window was shown), `nothing` and `exited` (with the exit status and the last of its output).
- **Switch.** The window is raised with its open dialogs, in order. The keyboard goes to the topmost
  modal dialog (`xdg_dialog_v1`) and otherwise to the window itself; the answer lists the open children.
  Open popup menus are closed first. Refused with `user_busy` while a person drags or resizes. A window
  above a fullscreen one stays above it and the fullscreen window stays fullscreen. Text that was
  committed before the switch is delivered to the old window (the switch takes its turn in the input queue);
  composition in progress is dropped.
- **Close.** `xdg_toplevel.close`, then wait. Outcomes: `closed`, `dialog` (new windows of the same
  program that belong to it appear; they are returned) and `nothing`. A dialog drawn inside the window
  (libadwaita, for one) is not a window and the answer is `nothing`; a picture of the window shows it.
- **Order of last use** counts every focus change, including people's clicks.
- **Watching.** `DesktopWindows.Revision` changes with any change of the list; `WindowsWatch` waits (up
  to 15 s) for a revision after the one given. An older agent answers at once with revision 0.
- **Distrust.** The host cleans and limits every name, title and process name, checks that ids, parents,
  links and outcomes agree with each other, and refuses what doesn't (`ErrInvalidReply`). A reply without
  the search marker, or a 404, is `ErrAgentTooOld`.

## The clipboard

`screen_clipboard` (and `screen.clipboard`, `screen.clipboard = `, `screen.clear_clipboard` in scripts) goes through
the agent's `POST /v1/desktop/clipboard` (`api.ClipboardRequest`, actions read, set, clear and guard) to the
compositor, which owns the seat's two selections. Text only, UTF-8, at most 1 MiB; the tool reads 16 KiB by default,
at most 64 KiB, a script up to 1 MiB.

- **A read never trusts the owner.** The compositor asks the owner for `text/plain;charset=utf-8` (or the plain
  types) through a pipe whose read end is non-blocking: Go's deadline on a blocking pipe does nothing, and the first
  version of `ClipboardGet` hung for good on an owner that never answers. It reads at most 1 MiB + 1 byte (the extra
  byte says "more than 1 MiB" for an endless owner), checks UTF-8, and stops after 3 s. Pictures, file lists and
  other types are told apart by the offered mime types and never read. A source that offers
  `x-kde-passwordManagerHint` is private and not read. The reply says which of these happened (`Outcome`).
- **The host validates the reply** (`validClipboard`): outcome per action, sizes, UTF-8, consistency.
- **The audit line** has the action, the selection and the length, never the text; no error text has it either
  (`TestTheClipboardIsReadSetAndClearedThroughTheTool` looks for it in the log).
- **A person's text must not reach a client.** The viewer's clipboard sharing offers text to the compositor
  (`ClipboardOffer`, marked `person`). When a client opens a screen the daemon calls `GuardDesktopClipboard(bar=true)`
  before the screen is handed out: the agent drops every person-marked source in both selections, and bars new
  offers for a lease (3 minutes; the daemon renews every third of it, a daemon that goes away leaves the bar on for
  the lease at most). The bar is lifted when the last guarded screen of the machine ends. A failed guard fails the
  open. An agent without `clipboard/1` can't be guarded: the open works, the tool is refused, the log says so.
  Nothing is done when a person leaves, and a program's own copy is never guessed at by comparing text.
- **A Windows machine's agent can't tell where a text came from**, so its guard clears whatever text is there.
  The daemon asks for that only when a person's viewer may have offered text on that machine since the last
  clearing: `screensession` follows the framing of each viewer's main channel and notes an agent message of the type
  clipboard grab or clipboard (the kind of message only, never its content), and an unknown state (a restart of the
  daemon) counts as offered. This is `mcpscreen.ClipboardWitness`; without one the answer is always yes. The
  Windows clipboard is reachable only in fakes today, since the real engine's console screens have no windows yet.
- **Visibility.** `MCPScreenInfo.clipboard_read_at` is the time of the client's last read; a set or a clear does not
  change it; all three count as use for the idle timer.

## Finding scrollbars

`screen_scrollbars` takes a window, or a region on a VM console. For each scrollbar it
returns the direction, the rectangles of the track and the thumb, the position (0 to 1),
the visible share of the content, how it was found, and how certain that is.

1. **Accessibility data** (AT-SPI), where the application offers it: exact values.
   Desktop only. Positions under Wayland can be missing or wrong, so they are checked
   against the picture.
2. **The picture**: a long, narrow track with a thumb, near an edge of the window or of
   a pane inside it. This works for any application, but it can be wrong.

Many applications hide their scrollbars until they are used. `reveal: true` moves the
pointer and turns the wheel one step there and back, then looks again. It is off by default
because the application notices it. An empty result says that hidden scrollbars are possible.

In scripts: `win.scrollbars`, `bar.position`, and `bar.scroll_to(0.5)`, which drags the thumb
and checks where it ended.

Tests use GTK 3, GTK 4, Qt, Firefox and Chromium, in light and dark themes, with panes
inside a window, and with pictures that only look like scrollbars.

## Scripts

    term.send "sudo apt-get update\n"
    term.wait(/\$ \z/, timeout: 120)
    raise "failed" if term.screen =~ /^E: /

    win = screen.window(title: /Firefox/)
    win.click 120, 40
    screen.type "example.com\n"
    screen.wait_still(0.5)
    shot win

- Scripts call the same functions as the tools, with the same checks.
- They get no files, network, environment or commands of the host.
- They run in a separate process without privileges, limited in steps, memory, time and
  output. The daemon is root, so the sandbox isn't the only barrier.
- The answer holds the return value, the printed text, screenshots, and on an error the
  line and the last screen.

## Connecting

- **stdio**: `wei mcp` connects to the daemon's socket. No port or token.
  From Windows: `wsl.exe -d <distribution> -- wei mcp`.
- **HTTP**: `/mcp` on the web UI's address, loopback only, off until a token exists.
  `wei mcp token create` makes one, limited to chosen environments, to
  terminals or screens, and in time. `Host` and `Origin` are checked.

Built with the official Go SDK, which also serves older clients.

## Security

- The tools act inside guests only. They can't create or destroy machines, or run
  commands on the host. But a shell can change the synced project folder, and the
  machine's user usually has `sudo` in the guest.
- Everything a guest shows is untrusted, and could contain text meant to mislead the AI.
  Results are marked as guest output. This lowers the risk but doesn't remove it.
- Every call is logged with its client, machine and size. Typed text isn't, because it
  can contain passwords.

## Order of work

1. Daemon-owned terminal sessions, the terminal tools, stdio, HTTP with tokens. Needs a
   terminal emulator in Go to know what the screen shows.
2. `terminal_script`. Needs the embedded mruby.
3. Screen tools. Need the graphical screens; the daemon connects with the same Go SPICE
   client as the browser. Window lists and captures come from the compositor.
   Includes `screen_scrollbars`; its script methods come with step 4.
   `screen_apps`, `screen_app_launch` and `screen_window_switch` come before step 4.
4. `screen_script`, and a person watching a screen while the AI uses it. Incus allows
   one VM console session, so the daemon has to share its own.

Until step 4, opening a VM console for the AI disconnects a person's view, and the other
way round, only after an explicit take-over.

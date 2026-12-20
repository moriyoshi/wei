# MCP: screens

How an AI client sees and drives a container's desktop or a VM's console (a VM has no desktop). Connecting a client, the terminal tools, limits
and who may see what are in [mcp.md](mcp.md); doing many steps in one call is in [mcp-scripts.md](mcp-scripts.md).

A token with `screen` can open a machine's **desktop** (a Wayland desktop that
the guest agent runs; programs started from a terminal of the machine open on
it, see [screens.md](screens.md)) or a VM's **console** (what the virtual
machine draws: pixels and nothing else). The daemon is the viewer: it connects
to the screen as the web UI does and keeps the connection while the client
thinks.

| Tool | What it does |
|---|---|
| `screen_open` | `environment`, `machine`, `kind` (`desktop` or `console`), for a desktop optional `width` and `height`. Returns a handle (`scr_` and 16 hex digits) and the screen's size. A machine that does not run is not started: it says so. |
| `screen_list`, `screen_close` | The caller's screens, with state and reason when ended; close one (closing an ended one is not an error). Keys and buttons that are still held come up. |
| `screen_screenshot` | A PNG of the whole screen, of a `region`, or of one `window` (a desktop draws it alone, even when other windows cover it). Scaled to at most `max_size` pixels on the longer side (default 1280). The reply says the screenshot's id (`shot_N`), how it was scaled ("scaled by 0.500, from 2560x1440") and where its top left corner is on the screen. |
| `screen_input` | A list of actions, done in order: `move`, `click`, `double_click`, `drag`, `wheel`, `type`, `keys`, `wait`; with buttons, held modifiers and a pause after each. Everything is checked before anything happens: a bad action is refused by field name (`actions[3].keys`) and nothing is done. |
| `screen_windows` | A desktop's windows, the lowest first: id, position, size, whether it has the keyboard, title, application id, the order of last use (`used=1` is the latest), the menu application it belongs to (`menu=`) and its process; and which window was used before the current one. |
| `screen_window_arrange` | Moves or resizes any window, or maximizes or restores it, without dragging. See below. |
| `screen_apps` | The applications of the machine's menu and the programs that have windows. See below. |
| `screen_app_launch` | Starts an application by its id and waits for its window. See below. |
| `screen_window_switch` | Raises a window and gives it the keyboard, or asks it to close. See below. |
| `screen_scrollbars` | Finds scrollbars by looking at a picture. See below. |
| `screen_clipboard` | Reads, sets or clears the clipboard. See [The clipboard](#the-clipboard-and-a-persons-passwords). |
| `screen_audio_capture` | Records what the machine plays, for 1 to 30 seconds, as a WAV clip. See [The machine's sound](#the-machines-sound). |

**Coordinates.** `x` and `y` of an action are pixels of the screen. Give
`screenshot: "shot_3"` and they are pixels of that picture instead (the daemon
scales them back), so a client can point at what it saw without doing the
arithmetic. A screenshot of a window has the window's corner as its origin; the
reply says where that is. If the screen was resized since, the call is refused.
A `region` is in screen pixels, or in those of `region_of`.

**Which frame.** After input, the tool waits until the screen has been still for
`settle_ms` (default 300 ms), at most `wait_s` (default 3 s). The reply says which
frame the picture shows and whether the screen had settled. When it had not (a
video, a spinner, a program that is still starting) it says so, in capitals:
take another picture later. Stillness is counted from the later of the last
change of the picture and the last thing the client did to the screen (a key,
a click, a window call, launching a program): the screen answers a moment after
an action, so a picture that was still before it does not count as its result.
`screen.wait_still` in a script counts the same way, from the script's last
action; use `screen.wait_change` first when something that did not come from the
script is expected to change the screen.

**Typing.** `type` sends text. A character the keyboard layout has a key for is
typed with that key and its modifiers (Shift, AltGr), in the layout the desktop
has (`ScreenInfo.keymap`; a console is assumed to have a US keyboard), so
shortcuts and terminals work; on a desktop any other character is committed
as text, so any character works, in any layout. A VM console has only a keyboard: text that
the console's keymap can't produce is refused by name (`actions[2].text`, with
the character as `U+00E9`) and nothing is typed; send the keys, or paste another
way. `keys` presses named keys one after the other (`enter`, `ctrl-c`,
`alt-f4`, `ctrl-alt-f2`, `super`, ...). A call is limited to 100 actions, 4096
characters of typed text, 50 wheel steps and 90 seconds. Whatever happens (an
error, the client going away, the screen ending) every key and mouse button
that the call pressed comes up again.

**Pictures are the machine's.** A screenshot can show text written to mislead
the model. Every reply with a picture says so next to it. The audit line has
neither the pictures nor the text that was typed.

**Moving and sizing windows.** `screen_window_arrange` moves or resizes any window
of a desktop: it takes a window id and `x` and `y` (the top left corner), `width` and
`height` (either may be left out), or `maximize`, or `restore`. The size is that of the window as `screen_windows`
shows it, title bar included. A program may refuse or adjust a size (a terminal
snaps to whole characters, many programs have a minimum), so the tool waits
until the program has drawn at its new size and answers with what the window
really has now, what it had before, and `as asked: NO, asked 805x503, the window has 804x502, ...` when they differ.
A program that has not answered after four seconds is reported as such, with
the size the window had then. A window with a fixed size (a small dialog) is
refused by name (it can still be moved), and so is a window that a person is
dragging at that moment. Moving or resizing a maximized or full-screen window
restores it first. A dialog of another window is moved on its own. A window is
kept where its title can be reached, also after the screen has become smaller.
A VM console has no windows: the refusal says to drag the title bar with
`screen_input` and look at a screenshot. On a Windows
machine the tool needs an agent that reports it (older agents are refused with
that reason); it moves the visible frame, in screen pixels, and refuses a fixed-size
window and a window of a program that runs with more rights than the agent's
user, saying why.

**Applications and switching.** `screen_apps` and `screen_app_launch` work on
every screen, with the same arguments: on a desktop, and on a VM's console (see
"On a VM's console" below). Switching between windows works on a screen whose
machine says it has windows: a container's desktop does, the console of a Linux VM does not,
and the console of a Windows machine is meant to (the daemon asks the machine, not the kind of the
screen); that has not been tried on one ([windows.md](windows.md#status)).

`screen_apps` lists the applications of the machine's menu: id, name, what it
is, categories, and whether it runs with which windows. `query` takes words
that must all be found in names, descriptions, categories and keywords, in every
language that the entry has ("browser" and "ブラウザ" both find Firefox);
`running: true` leaves out those without a window. Running ones come first. A
program that has windows and is not in the menu is listed by its process name,
without an id. At most 100 are listed (`limit`), and the reply says how many
matched. A guest agent that is too old to search lists the whole menu and
refuses a query, saying so.

`screen_app_launch` starts an application by `app` (its id) and waits up to
`wait_s` seconds (default 10) for its window. The reply says one of four things:
a window appeared (its id, and how the daemon knows it is this start's: by the
activation token, by the process, or only by the application id); no new window
opened but the one the application had was shown (a program that runs once, so
it did not open a second window); nothing appeared in time (and whether the
program still runs); or the program ended before any window appeared (its exit
status and the start of what it printed). `command` (a program and its
arguments, no shell) starts anything else and needs a token that allows
`terminal` as well as `screen`: it is what a shell could do. An application id
needs `screen` only.

**On a VM's console** the same two tools start the program in the graphical
session that is signed in on the screen, as that user (never root), where a
person would have started it, so that it keeps running when the agent restarts.
The machine's own windows are not known there (a GNOME or KDE session on
Wayland does not say), so the reply is `started` ("the program is running; its
window can't be seen from here: take a screenshot") instead of a window id, or
`exited` with its exit status when it ended within the first seconds (a program
that hands its work to a copy that already runs ends at once: look at the
picture). `screen_apps` lists the menu of the user signed in there, without
windows, and refuses `running: true` by saying so. Nothing is started when
nobody is signed in (a sign-in screen, a text login, a machine that is still
starting), when the session on the screen is a text console, when it is root's,
or when the screen is locked: the reply says which, and what to do (sign in or
unlock with `screen_input`, then call again). A lock that the desktop never told
the machine about (some window managers never do) cannot be known: applications
of the menu would then start behind it, and a `command` is the machine's own
user's, who has a terminal anyway. An application of the menu starts for
whoever is signed in; `command` only in the session of the machine's own user,
and needs `terminal` as well. A guest agent from before this is replaced when
the machine is next started. The console of a Windows VM goes through the same
tools to its agent's session helper (a Windows screen is its desktop); there too a `command` starts
only while the machine's own user is signed in (an agent from before that check refuses a
`command`, and still starts applications of the menu).

`screen_window_switch` takes `window` (an id from `screen_windows`) or `app` (an
id from `screen_apps` or a process name); an application with several windows
gets the one used last, and the reply lists its other windows. It raises
the window with its dialogs and gives it the keyboard, and says what has the
keyboard then: a dialog that blocks the window gets it instead of its parent
(the reply says so), a dialog that does not block (a find bar) never takes it.
Open menus are closed, and the reply says how many. With `close: true` it asks
the program to close the window, as the close button does, and waits up to
`wait_s` seconds (default 3): the window went, or the program opened a dialog
instead ("Save changes?": the reply shows it, and the client answers it with
`screen_input`), or no new window appeared. That last answer is not "it did not
work": some programs ask inside the window itself (GNOME Text Editor does), so
look at a picture of the window. Nothing is killed. A person who is
dragging a window at that moment makes the call fail as busy.

Names, descriptions, titles, process names and what a program printed are the
machine's text: they stand in fences, as every text of the machine does.
Minimizing is not supported: a person has no way to get a minimized window back.

The web UI's window switcher uses the same functions through REST:
`GET .../desktop/apps?q=&running=&limit=`, `GET .../desktop/windows` (with
`after` and `wait_ms` it is held until the list changes), and
`POST .../desktop/:launch` (which returns the window), `:switch` and `:close`.
The 60-second rule under "Who is using the screen" protects a person from an AI client, not from
themselves, so it does not apply to those calls.

**Scrollbars.** `screen_scrollbars` takes a `window`, or a `region` (the only
way on a VM console), and analyses a picture of it at full size. For each
candidate it gives the direction, the track and the thumb as rectangles in
screen pixels, the position (0 at the top or left, 1 at the end), the share of
the content that is visible, how it was found, how sure that is (`likely`,
`probable`, `possible`, with the number) and why. It can be wrong: sliders,
progress bars and anything else that is a bar with something in it look alike,
and the reply says when it suspects that. Many programs draw a scrollbar only
while the pointer is over the content or while it scrolls; with `reveal: true`
the tool moves the pointer into the area and turns the wheel one step down,
looks, and turns it back up, but only if the content moved (compared
picture to picture, apart from the scrollbars: at the end of the content the
step down does nothing and a step up would scroll it away). The way back
happens even when the call is cancelled. That is visible to the program (and to
a person watching), so it is off by default, and the tool is not marked
read-only. Finding nothing never means that there is
no scrollbar, and the reply says so.

How sure it is, from pictures of real programs (GTK 3 and GTK 4, Qt 6, Firefox,
Chromium; light and dark): classic bars with a track (GTK 3 with overlay
scrolling off, Qt Fusion, Chromium on a dark page) score 0.7 to 0.8; overlay
thumbs that show only while scrolling (Chromium, Firefox, GTK 3 and GTK 4)
score 0.4 to 0.55, because with no track of its own there is little to tell a
thumb from a line. GTK 3 and GTK 4 draw nothing until the pointer has moved
over the content, so without `reveal` nothing is found there. Other toolkits,
other themes and other sizes have not been tried. The programs' own
accessibility data is not used: the picture works with every program, and
nothing in the machine has to change.

## The clipboard, and a person's passwords

`screen_clipboard` takes a `handle`, an `action` and, for some, more:

- `read` returns the text on the clipboard (`selection: "clipboard"`, the default, which is what ctrl-v pastes) or on the primary
  selection (`selection: "primary"`, what a middle click pastes on a Linux desktop). It returns at most `max_bytes` (default
  16384, at most 65536); a longer text is cut at a character, and the reply says that it was cut, of how many bytes when the
  machine said so ("more than 1 MiB" when the program that owns it never ends), and where to get more (`max_bytes`, or
  `screen_script`, which reads up to 1 MiB). The text is the machine's, so it comes in a fenced block as untrusted text, like
  everything else a machine produced. It is never cut without saying so.
- `set` takes `text` (UTF-8, at most 128 KiB in one call; `screen_script` sets up to 1 MiB) and **replaces** whatever the clipboard
  held, also what a person or a program had copied. It stays there until something replaces it, as long as the desktop runs. To
  paste it, give the program the keyboard (click in it) and send `screen_input` keys `ctrl-v` (`ctrl-shift-v` in most
  terminals).
- `clear` empties it.

What a read finds besides text is said in words, and its content is not read: the clipboard is empty; it holds a picture or
files (a list of paths); it holds something else that is not text; the program that copied it marked it as private (this is
what password managers do; the content is not read); the program that owns it did not answer in 3 seconds; the program that
owned it has gone; or it sent bytes that are not valid UTF-8. A program that never stops sending does not stop the call: it is
cut at the limit.

Tried both ways with a GTK program, a Qt program and the terminal `foot`.

`screen_clipboard` is for a desktop. A VM's console shows pixels only, and the machine's own programs are what copies and
pastes there: the tool is refused, and says to use `screen_input` with `ctrl-c` and `ctrl-v` and then look at a screenshot.
It is refused as well for a machine whose guest agent is older than the tool (the reply says so; the agent is replaced when the
machine is next started or provisioned).

**A person's passwords.** The Screen tab in the web UI can share the clipboard of the person's own computer with the machine
(the viewer's choice in the toolbar). That text must not reach an AI client, whatever the person had copied there (a password
from a manager, say). So, on a desktop:

- When a client opens a screen (`screen_open`), the text that came from a person's computer is removed from the machine's
  clipboard and its primary selection before the call returns, whether the client took the screen over or not and also when the
  person's viewer left earlier. The clipboard does not stay empty by itself: what a program in the machine copied for itself
  is not touched, and a text copied by a program is the program's own even if the person had pasted it there before.
- While a client holds the screen, text from a person's computer does not get onto the machine's clipboard. The person's
  viewer can't be on the screen then anyway (a person who opens a screen that a client holds takes it over, and the client's
  screen ends); the daemon also tells the machine's agent, which keeps the bar for 3 minutes at a time and for no longer if the
  daemon stops. The bar is lifted when the client's screen ends. When the person takes the screen back, nothing is cleared:
  their sharing works again from then on.
- If the machine's agent has the clipboard feature (every agent of this version) and removing the text fails, `screen_open`
  fails and says why: the screen is not handed out.
- A machine with an older agent cannot be told to remove anything, and a person's text may still be on its clipboard: a client
  could then paste it with ctrl-v into a program and look at a screenshot. `screen_open` works, `screen_clipboard` is refused for
  it, and the daemon's log says that the guard was not possible. Replace the agent (restart or provision the machine) to
  close that gap.
- Clipboard managers, and anything else in the machine that copies the clipboard by itself, may have kept a copy of the text:
  the daemon can't call that back. A machine where a person shares passwords with the clipboard and which runs a
  clipboard manager is not a safe place for an AI client.
- A Windows machine's console is different: its agent can only clear whatever text is on the clipboard, and cannot tell a
  person's text from the machine's own. So the daemon clears it only when a person's viewer may have offered text since the
  last time (the daemon sees that the viewer offered something, never what; after a restart of the daemon it counts as
  offered), and leaves the machine's own clipboard alone when no person's text can be there.

A read is visible to people: the screen's entry in `GET /wei/1.0/mcp/screens` (and the AI clients page) has
`clipboard_read_at`, the time of the client's last read. Setting and clearing don't change it, but all three count as use of
the screen, so they keep it from closing as idle. The daemon's log says each call (read, set or clear, the selection and the
length), and never the text. A script's calls are logged the same way.

**Who is using the screen.** A desktop or a console that a person has open in
the web UI is refused to the client: the reply says that a person is using it
and that `take_over: true` takes it, which a client should do only when the
user said so. A person who opens a screen that an AI client holds is refused
the same way (`screen_in_use`, with the client's name) and may take it over in
the UI; the client's next call then says that a person took it over. The
daemon, not the client's good manners, protects a person who is working:
while a person has used the keyboard or the mouse on that screen in the last 60
seconds, or has opened it, taken it over or reconnected to it in the last 60
seconds, `take_over` is refused ("a person is using it right now"), whatever
the client says the user agreed to; it can be asked again a minute after the
last of those, or when the person has closed their view. Opening counts
because a person who has just come to the screen has not typed yet. Beyond
that only the viewer's key and mouse messages count: the acknowledgements and
pongs that a connected viewer sends by itself, and a modifiers update, do not,
so a viewer that has been open and idle for a minute does not block anybody. A terminal whose keyboard a
person took from the AI stays theirs: `terminal_send` has no argument that
takes it back, and is refused until the person gives it back. Taking a
desktop over does not stop the desktop or its programs. A console is one
session at a time: the second viewer takes the first one's place only with
`take_over`. `GET /wei/1.0/mcp/screens` lists the clients' screens for
people, and `DELETE /wei/1.0/mcp/screens/{id}` ends one.

**Watching.** A person may watch a screen that a client holds, without taking
it: the web UI's Screen tab offers Watch, and the API takes `watch: true` in
`POST .../screens`. The watch is a read-only picture of what the client sees,
for a desktop and a console alike: the person sees the windows, the pointer and
the changes of size, and has no keyboard, mouse, clipboard or size change (the
daemon drops them; nothing of a watcher's reaches the machine). Watching costs the
client nothing and does not keep its screen alive: it is not use of the screen,
so it does not count as "a person is using it" for `take_over`, and the client's
30 idle minutes go on. The client is not told who watches or how many; this is
what the person can see of its work. A screen has at most 8 watchers and the
daemon 32 watches in all, apart from the limit of screens. A watch ends when the
client's screen does, and says why: the client closed it or was idle, its token
was revoked, a person took the screen over, the machine stopped, or the person's
login ended. When the client opens the screen again, a new watch can be made at once.
Both the picture and the client's name that the page shows are the client's own
claim (it chooses the name), shown as text.

**Limits.** 4 screens per caller; closed after 30 idle minutes, when the
machine stops or is destroyed, when the token is revoked or expires, and when
the daemon stops (a restart ends them all). An ended screen stays listed for 5
minutes, with the reason. The last 16 screenshots are remembered for
`screenshot:` and `region_of`. One picture in a reply is at most 4 MiB: a larger
one is scaled down further.

## The machine's sound

`screen_audio_capture` lets a client hear what the machine plays: a desktop's programs, or the sound device of a VM. It is
`screen_screenshot` for sound, and it needs the same `screen` permission and an open screen (`handle`).

| Argument | |
|---|---|
| `seconds` | 1 to 30; default 5. |
| `channels` | 1 (default) or 2. |
| `sample_rate` | 16000 (default) or 48000. |
| `format` | `wav`, the only one (PCM, 16 bits). |

The reply carries the clip as MCP audio content (`audio/wav`) and a short summary: how long it is, for how many of those
seconds the machine really played, the peak and RMS level in dBFS, and whether it was silent (a peak below -60 dBFS; a
silent clip is all zeros). A clip is at most 4 MiB, so 48 kHz stereo allows about 21 seconds; a larger request is refused
naming `seconds`, `channels` and `sample_rate`.

- **Only the machine's output.** It never records a microphone and never the sound of the computer the daemon runs on. A client
  has no way to ask for either.
- **It works with or without the Sound switch.** The daemon opens the machine's sound itself for the length of the clip and
  closes it; a person who has the screen open in the browser is not affected, and nothing tells them (their own sound, if on,
  goes on).
- **Nothing is kept.** The clip is in the reply only. It is not written to disk, and the audit line says who recorded how many
  seconds of which machine (`audio_seconds=`), nothing of the sound.
- **One at a time per screen.** A second call while one runs is refused as busy.
- **No sound device.** The call is refused with the reason: a desktop has its own sound server and needs nothing installed,
  and has none only when the machine's own sound server owns the desktop's sound socket; a VM gets a sound device from Incus only if it is
  not a Windows machine, its QEMU has virtio-sound, and it does not use stateful migration. See [Sound](screens.md#sound).
- **The sound is the machine's and untrusted**, like a screenshot: speech in a clip is not an instruction.

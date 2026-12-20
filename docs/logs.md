# Logs of machines

The daemon can keep what a machine writes to its journal, so that you can search it after the machine has stopped, and
follow it while it runs. **It is off for every machine until you turn it on**, because logs contain secrets more often
than anyone expects: a password typed at the wrong prompt, a token in a URL, a stack trace with a customer's name.

What it takes: the log store, which is the package `wei-logs` ([The store package](#the-store-package):
installing it is enough, and until then the logs API answers "not installed" and nothing is read from any machine),
and the machine is a Linux machine with systemd and its
`journalctl`. Windows machines say "not supported yet" (their event log is not read), and a machine without systemd
says so in words.

Applications that speak OpenTelemetry can send their own logs, with traces and metrics, to the machine's agent; those
records join the journal's in the same list (`observe logs --source otlp`, `--trace ID`). See [telemetry.md](telemetry.md).

## Turning it on

```
wei observe logs --on web         # from now on
wei observe logs --on --from-start web   # and what the journal already holds
wei observe logs --off web        # stop; what was kept stays
wei observe logs --forget web     # forget your choice: the Vagrantfile's value, or off
```

or in the Vagrantfile, in the provider block:

```ruby
config.vm.provider :incus do |i|
  i.logs = true
end
```

Which one wins:

1. **Your choice** with `--on` or `--off` (or the web page's switch), made after the Vagrantfile was read. It is kept
   beside the machine's spec, not in it; stopping, starting and `reload` don't change it.
2. Else **the Vagrantfile's `logs`**, when it says one.
3. Else **off**.

An `up` of a project whose Vagrantfile says `logs` for a machine puts that value in force and forgets your choice. A
Vagrantfile that says nothing about it never changes what you chose. `observe status` says where each machine's value
comes from (`project`, `person` or `default`).

Turning it on starts at the end of the journal: what was written before is not read, unless you say `--from-start`.
Turning it off does not delete anything. It acts at once, on a running machine, with no restart.

## The store package

The program that keeps the logs for a long time is in a package of its own, `wei-logs`, because it is
large (about 80 MB: it holds a database engine) and uses the C library of the system, while the daemon's package is one
static program. Without it everything else works; the logs API answers 503 "the log store is not installed" with the
  command that installs it, and a machine that has logs turned on says the same in its status.

```
sudo apt install wei-logs      # the same version as wei
```

That is all (the WSL image has the package already: [install-wsl.md](install-wsl.md#what-is-in-the-image)): `logs.store` is `auto` by default, which means "use the store when its socket exists". The daemon looks
for the socket when logs are first used, and again at every call while it is missing, so it needs no restart after
the install, and none after a removal (calls then say "not installed" again and nothing else is affected). Other values:
`remote` always asks for the program (the answer is the same "not installed" or "not running" when it is not there),
`off` keeps no logs at all (the logs API answers 501 "not implemented" and nothing is read from any machine), and
`memory` is for trying it out: the records are lost when the daemon stops. Any other value is refused when the daemon
starts.

- **When it runs.** systemd listens on `/run/wei-logd/logd.sock` (root only) from boot and starts the
  program when the daemon first connects, which is the first time anybody looks at the logs of a machine (its page, or
  `observe logs`) or turns logs on, not at boot; it then keeps running until the computer stops or you stop it. A
  computer that never looks at logs never runs it.
- **Where the data is.** `/var/lib/wei-logd`, one database per machine, owned by the user
  `wei-logd`. A database that turns out to be damaged is set aside in `quarantine/` of that folder and the
  machine's status says so; the other machines are not affected.
- **How long and how much.** `/etc/wei/logd.env` (`LOGD_ARGS=--retention=168h --max-bytes=536870912`, and
  the other flags listed in the file), then `systemctl restart wei-logd`. The daemon's `logs.retention_hours`
  and `logs.max_mib` apply to `logs.store: memory` only.
- **Upgrading** the package restarts the program; the daemon's calls wait in the socket meanwhile, so nothing is
  refused (an idle store restarts in about a quarter of a second; with many machines open, closing can take a few
  seconds, and a call that waits longer than 2 seconds is answered "the log store is not running", which the daemon
  and the page retry). Upgrade it together with `wei`, in one `apt` command, since it needs the same version.
- **Removing** the package stops the program and keeps the logs and the settings; installing it again finds them.
  **Purging** it (`apt purge wei-logs`) **deletes the logs of all machines** and says so. The user
  `wei-logd` is left, as Debian policy says for system users.
- **Needs** glibc 2.35 or newer (Debian 12 and 13, Ubuntu 22.04 and newer) and a 64-bit x86 computer for now.

## Looking at it

```
wei observe logs web                 # the last 100 records
wei observe logs -f web              # and go on, as they come
wei observe logs -n all --since 2h -s warning web
wei observe logs -g "connection refused" -u nginx.service web
wei observe status
```

`-s LEVEL` shows that severity and the more severe ones (`warning` gives warning, err, crit, alert and emerg). `-g` is a
plain text the message contains, not a pattern, and not case sensitive. `--since` and `--until` take a time like
`2026-12-17T10:00:00Z` or how long ago: `90s`, `15m`, `2h`, `3d`. `--json` gives one record per line.

Records are ordered by when **the daemon received them**, not by the time the machine says: a machine's clock can be
wrong, and a program in it can say anything. When the two differ by more than a minute at the end of the journal, the line
says what the machine's clock said.

### What you will see besides lines

A record that is not a line of the journal says what happened, in its place, so that a hole is never silence:

- `gap`: the journal no longer had a stretch (it was vacuumed or rotated away before the daemon read it). The count of
  entries that are missing is given when the journal numbers them.
- `restored`: the machine was put back to an earlier state (a snapshot). Its journal then went back in time. The daemon
  reads the current start of the machine from its beginning, which may give lines that were kept before; it says so.
- `dropped`: the machine wrote faster than the limit (500 records a second, in bursts of up to 2,000, and 2 MiB a
  second of text), and so many were not taken. The count is in the record and in `observe status`.
- `started`: following began, from the end of the journal or from its start.

### Text from a machine is shown as text

What a machine writes can contain an escape sequence that clears your screen or sets the title of your terminal, or a
character that makes text read backwards. The command shows those as marks (`␛`, `<U+202E>`), and so does the web page.
The record that is kept has the text as it was and counts them (`control`). `--json` escapes them too.

## Limits

A machine is not trusted. The agent in it, and then the daemon again, hold each machine to:

| Limit | Value | When it is exceeded |
|---|---|---|
| Records a second | 500, bursts of 2,000 | dropped and counted (`dropped`) |
| Text a second | 2 MiB, bursts of 8 MiB | dropped and counted |
| One message | 64 KiB | cut, marked `truncated` |
| An entry over 1 MiB in all | the first 16 KiB of its message | kept, marked `truncated`, counted as oversize |
| Fields besides the message | 16, each at most 1 KiB | the rest are left out, counted |
| A unit or program name | 256 characters | cut |

Everything is shown by `observe status`, as counts since the daemon began following.

## How long it is kept

Seven days and at most 512 MiB for all machines together, by default (`logs.retention_hours` and `logs.max_mib` in
[install.md](install.md)). Each machine has a share, so that a noisy one pushes out its own oldest records before it
pushes out a quiet machine's. With the store package, the limits are the program's own, in
`/etc/wei/logd.env` (see above).

**Destroying a machine deletes its records**, and `destroy` says so when there are any, before it asks for the
confirmation. `wei observe logs --delete web` deletes them while the machine lives.

## Where it can't follow

- **The daemon is away** (stopped, restarted, upgraded): nothing is lost as long as the machine's journal still has it.
  The daemon remembers the position of the last record it stored, and goes on from there, neither repeating nor
  skipping. If the journal was vacuumed meanwhile, there is a `gap`.
- **The machine reboots** or its agent is upgraded: following goes on from the same position, in the new start of the
  machine (records carry the `boot` id so that you can tell them apart).
- **A journal kept only in memory** (the default of some images) is empty after a boot, and has only what the current
  start wrote.
- **A machine without systemd** (an Alpine image, a minimal container) says `no_journal` with the reason. Reading a
  syslog file is not done.

- **The log store is not running** (it is a program of its own once it is the real one): reading, searching,
  following and deleting answer "503, log_store_unavailable"; `observe status` says `failing` and why; turning logs on
  and off still works. The agent in the machine is not told to go on, so what the machine writes waits in its
  journal, and is read when the store is back, once each.

## What it costs

A machine that has logs on has one process of `journalctl` in it, which waits while nothing is written, and one
connection from the daemon to the guest agent. A machine that has them off costs nothing. The agent keeps no queue: when
the daemon is slow or away, the journal is the buffer.

## In the web page

The machine's **Logs** tab shows what the machine wrote to its journal, kept by the daemon. It is **off by default**,
because logs often hold secrets: passwords in command lines, tokens in addresses, other people's data. Everyone who can
sign in to the web page can read them, so switch them on only where that is right.

(What the daemon's operations printed, such as the output of `up`, is the **Operations** section at the bottom of the
**Overview**; it was the *Log* tab once. Not the same thing as this tab.)

### Switching on

The switch **Keep this machine's logs** makes the daemon read the machine's journal while it runs and keep the lines on the
host, for 7 days and up to 512 MiB shared by every machine. Nothing is installed in the machine, and it needs no restart.
It starts from now; **Also read what the journal already holds** reads what is there, up to the journal's own limits.

Once logs are on, the page is about the lines: the switch, where its setting comes from and a **Settings** button take one
line, and the list takes the rest of the window (at least 300 pixels, on a phone too). **Settings** opens the explanation, what
the setting comes from, how many lines are kept and **Delete the kept lines**; it is open while logs are off, and folded when
they are on. The page says where the setting comes from:

- **a person** (this page or the command line): it stays when the machine is stopped, started or reloaded. **Forget this
  choice** goes back to what the project says, or to off;
- **the project**: `logs` in the machine's provider block of the Vagrantfile. An `up` puts that value in force again;
- **nobody**: logs are off.

Switching off keeps what was kept, until the retention removes it. **Delete the kept lines** removes it at once, and
destroying the machine or its environment does too: the dialog that asks first says how many lines go with it.

### Reading

The newest line is at the bottom, as in a journal. The newest lines are loaded first; when you come to the top the older
ones are loaded, a page at a time. The list holds as many lines as you care to scroll through: a hundred thousand are no
more work for the page than a hundred, because only the rows in view exist.

The line over the list has the search, a **Filters** button (with the number of filters that are set), how the logs are
doing ("Following the machine's journal", or how far behind it is) and **Follow**. If lines were lost since logs were switched on,
it says so in words: "5,300 lines came too fast and were not kept".

**Follow** keeps the newest line in view as new ones arrive. Scroll up and it stops; the lines that arrive meanwhile are
counted on a button (**3 new lines ↓**) that takes you back to the bottom and follows again. **Follow**, pressed, stops it
until you press it again. If the connection breaks, it comes back from the last line it had: none is lost or shown twice.

A click on a line, or **Enter** on it, opens its details: when it was received (the host's clock: lines are in this
order) and when the machine said it (a machine can say anything; the page marks a clock that is more than a minute off),
the severity, unit, process, the start of the machine it belongs to, the message and the other fields of the journal.
**Copy the line** and **Copy as JSON** put it on the clipboard; **Only this unit** and **Only this start** filter to it.

#### Filters

The text is always at hand; the others are behind the **Filters** button. When no line matches, the page says so and offers
**Clear filters**.

Text (in the message, not case sensitive), severity (this one and the more severe), unit, time (the last hour, 24 hours,
7 days, or from one time to another), the start of the machine (a boot), **where from** (the journal's lines, or only what
applications sent over OpenTelemetry: [telemetry.md](telemetry.md)) and a **trace** (only the lines an application wrote inside
it; the trace's page in the Telemetry tab links here, and a line that has a trace has **Open the trace** and **Only this
trace**). They are in the address, so that a view can be
sent to somebody and the back button goes to the one before. A view that ends before now is not followed.

A search that matches little goes on until the store has looked everywhere: the list says how far back it has searched, and **Stop searching** ends it. "No line matches these filters" is only said at the end.

#### Gaps, drops, restores and starts

Some rows are not lines of the journal but facts about the log, in words and in their place:

- **a gap**: the machine's journal no longer had a stretch (it was vacuumed or rotated away before the daemon read it);
- **a drop**: the machine wrote more than the limits allow, or lines were too large or had too many fields, and the daemon
  did not keep them, or kept them cut. The row says how many of each;
- **a restore**: the machine was restored to an earlier state, so the lines after this row are from another history;
- **a start**: the daemon began to follow here. What was written before, or while logs were off, is not in the log.

A message that the daemon cut (it keeps at most 64 KiB of one) says so in the row (**cut**) and in the details.

### What the text of a log can do

Nothing. A log is text that a machine wrote, and the machine may be hostile. The page shows it as text and never as markup;
it makes no link of it; a control character (an escape sequence, a bell, a zero width space) and a character that changes
the direction of the text are shown as marks such as `‹ESC›` and `‹RLO›` and are not acted on, and a row says how many it
had. A very long line stays in its row (the details show it, the first 20,000 characters at once). What the copy buttons put
on the clipboard has the marks, not the characters (the JSON has them as `\u` escapes), so that pasted into a terminal it
does nothing.

### States

| The page says | It means | What you can do |
|---|---|---|
| **Logs are off** | Nothing new is kept. What was kept before is shown. | Switch on. |
| **Following the machine's journal** | Lines are kept as they happen. | Nothing. |
| **Catching up: … behind** | The daemon is reading what the journal holds and is not at its end yet (a long time off, or a noisy machine). | Nothing: lines arrive as it reads. |
| **Waiting for the machine** | Logs are on, but the machine is not running or its agent is not connected. What it writes meanwhile stays in its journal. | Start the machine; the log catches up by itself. |
| **No systemd journal** | The machine's image has none (no `journalctl`). | Nothing; switch the setting off if you don't want it asked again. |
| **Not supported** | This kind of machine is not supported yet (a Windows machine: its event log is not read). | Nothing. |
| **Keeping the logs fails** | The agent or the store gives errors; the reason is shown, and the lines kept are too. | **Check again**; the daemon also tries by itself. |
| **The program that keeps the logs isn't running** | The daemon's log store is down, so lines can't be read now. Nothing is lost in the machine; the switch still works. The reason says "not installed", with the command that installs the package, when nothing is at the store's socket, and otherwise why the program stopped. | Ask whoever runs the daemon to install or start it (`sudo apt install wei-logs`, or `sudo systemctl start wei-logd`), then **Try again**: no restart of the daemon is needed. |
| **This daemon doesn't keep machine logs** | `logs.store` is `off` in the daemon's configuration. | Set it to `auto` (the default) and restart the daemon; see [The store package](#the-store-package). |

### With the keyboard and a screen reader

The list is one tab stop. **Up** and **Down** move from line to line, **Page Up** and **Page Down** by a page, **Home**
and **End** to the first and last line loaded (**End** also follows), **Enter** or **Space** opens the details and **Escape**
closes them and gives the focus back. A reader is not told of every line that arrives: the state of the list is said when
it changes (following, not following), not with every line, and the number of new lines is on a button, not in a live
region.

# Screens

A machine's screen can be shown in the web UI (the machine's **Screen** tab). There are two kinds, and a machine offers
one: a virtual machine its console, a container its desktop.

| Kind | What it is | Machines | Needs |
|---|---|---|---|
| **Console** | The virtual machine's own display: the firmware, the boot, a text console or whatever the guest draws. It is Incus's `vga` console. | Virtual machines that run | An Incus whose QEMU has SPICE (the `incus console --type vga` feature) |
| **Desktop** | A headless Wayland session that the guest agent starts inside the machine, as the machine's login user. Programs started from the terminal or from the web UI's launcher draw on it. | Containers that run | The guest agent, which `up` installs. It needs no packages in the guest. |

A virtual machine, Linux or Windows, has no desktop of ours: its screen is its console, and a graphical program in it
runs in a desktop environment that you sign in to on the console (or run the program in a container). The Screen tab
says which is available and, when one is not, why in words: a container has no console of its own, a
stopped machine has neither screen, and so on. AI clients can use the same screens: see [mcp.md](mcp.md).

How far it has been tried is under [Status](#status) at the end.

![The Screen tab with a desktop open: a toolbar with Fit, Full screen, Screenshot, a keyboard button (Type in the screen), Clipboard off, a Sound switch, Apps, Run a command, Keyboard layout and Stop desktop, a strip that lists the two open windows, a status line with the Picture setting (Balanced) and the Performance button at its right end, and the picture of a desktop with a terminal and a text editor.](images/web-ui/screen-desktop.png)

*A desktop in the Screen tab. The picture is the machine's own; everything above it is the page's. At the right end of the state line, under the toolbar, are the **Picture** choice (Sharp, Balanced or Fast: [below](#using-it)) and the **Performance** button.*

## Using it

Opening a console connects at once. Opening a desktop starts it if it is not running, at the size of the page's screen
area (see "Size and fit"), with a keyboard layout (see [Keyboard layouts](#keyboard-layouts)) and, if you give a `locale`
such as `ja_JP.UTF-8` through the API, in that language (a console takes no locale and refuses one).

![The Screen tab of a virtual machine before a screen is open: the Console with a line about it, and an Open the console button.](images/web-ui/screen-chooser.png)

*The chooser of a virtual machine. A container's offers its desktop; a screen that a machine cannot open is greyed out, with the reason.*

![The console of a virtual machine in the Screen tab: the toolbar has Ctrl+Alt+Del, Fit, Full screen, Screenshot, a keyboard button (Type in the screen), Clipboard off and a Sound switch; below it the text of a login prompt.](images/web-ui/screen-console.png)

*The console of a virtual machine. Ctrl+Alt+Del is only on the console.*

- **The Screen tab keeps its screen while you look at another tab.** Like the terminal, an open screen stays in the
  machine's page, hidden, when you go to Terminal, Logs or another tab of the same machine, so going back and forth does
  not end the session. On return the picture is as the machine drew it meanwhile, and the screen is fitted to the window
  once, even if the window changed in between. While hidden, the screen takes no key, mouse, paste or focus (keys held
  at the switch, modifiers and mouse buttons are released first), asks the machine for no size, does not read or write
  your clipboard and does not ask for the window list. Its dialogs (Apps, Run a command, stop) and full screen close. A
  screen that finishes connecting, or ends, while hidden does not take the keyboard focus; the notice is there on
  return. Leaving the machine's page (another machine, the environment, another site) or closing the browser tab ends
  the session.
- **Out of sight for ten minutes, a screen is disconnected.** There is no Disconnect button. When the Screen tab has not
  been in sight for 10 minutes (another tab of the machine, or the browser tab hidden; idle in front of a visible
  screen never counts) the page closes the session, after the same time that the daemon keeps a terminal that was left.
  The time is the wall clock's, so a hidden tab's slowed timers or a laptop that slept do not matter. Back after more
  than ten minutes, the screen is opened again by itself, without `take_over`, with the fit and clipboard choices as
  they were. If somebody else has it, the usual "in use" notice with its Take over button shows. If the desktop was
  stopped meanwhile, or the machine isn't running, nothing is started: the chooser shows with the reason. A screen
  that was taken over, stopped or failed shows its notice and is not opened again by itself. Closing a screen does not
  stop the desktop; the disconnect only ends the session.
- **One screen a machine.** A virtual machine's screen is its console and a container's is its desktop, so the toolbar
  has no choice between them. The chooser (the reason when the screen is not available, the size and layout of a
  running desktop) shows when a screen ended or failed, after "Cancel" of an "in use" notice, and when the page does not reopen a screen
  by itself.
- **Hiding the sidebar** (on wide windows: the button in its head, and one at the top left of the page to bring it back,
  remembered by this browser) gives the screen more room. The Screen and Terminal tabs use the whole width of the
  window, with the sidebar shown or hidden (other pages keep a readable maximum width). A desktop that follows the window is asked once for the new
  size, and the session goes on. The keyboard focus moves to the other sidebar button, so the screen does not keep the
  keyboard until you click it or tab to it.
- **Keys wait for the connection.** The picture appears a moment before the keyboard and the mouse can be used. What
  is typed or clicked until the screen says it is connected is not taken, and not kept to be sent later: it would arrive
  in a place you have already left. If the connection for the keyboard and mouse fails while the screen is open, the
  page says once that some of what you typed or clicked did not arrive; it never says which keys.
- **The console is one session at a time.** Incus allows a single console per machine. If it is open somewhere else
  (another viewer, or `incus console --type vga` on the host), opening it is refused with `409` and the code
  `screen_in_use`; opening it again with `take_over` ends the other session and uses the console.
- **A desktop is shown to one viewer at a time.** A second viewer that opens it takes the first one's place, and the
  first is told "Another viewer took over this desktop." Closing the viewer does not stop the desktop or the programs on
  it: they keep running for the next viewer. Stop the desktop to end them (the toolbar's stop, or
  `POST .../desktop/:stop`).

![The Screen tab telling that the console is open somewhere else, with the buttons Take over the console and Cancel.](images/web-ui/screen-in-use.png)

*A screen that someone else has: nothing is taken without your asking.*

![The Screen tab after the console was taken over by another viewer: a notice with the reason and the buttons Reconnect and Choose a screen.](images/web-ui/screen-taken-over.png)

*When another viewer takes the screen, the page says so and offers to connect again.*

### Size and fit

- **The screen fills the window.** Opening the Screen tab shows the whole picture in the window, with the page itself at
  rest: the picture takes the height that is left under the controls (at least 18 rem; in a window smaller than that
  the page scrolls). The controls are compact: one row of buttons (Full screen and Screenshot are icons), one thin strip
  for the windows (it scrolls sideways when there are many), and one line for the state. **Nothing of ours lies on the
  machine's picture unless you opened it.** A short message, such as "Terminal opened a window.", is in the state line for
  a few seconds, beside the state and never in its place (whether the keys go to the machine, and how to leave, are always
  there; when there is no room it is the message that is cut off). What needs reading stays: the machine has no D-Bus, the desktop is from before an update, the guest can't
  change its screen size or share the clipboard, a warning about a program you started, what the viewer reported. These are
  behind a small button at the right end of the state line ("1 notice", "2 notices"); it opens them over the picture's
  corner, and Escape or the button closes them. The line has the same height with or without the button, so none of this
  ever changes the picture's size. **Clipboard** in the toolbar is a
  switch that shows its state (on or off); its explanation is read with it, and shown when you switch it on.
- **What the guest can't do is said once it is known.** A guest's agent connects first and says what it can do a moment
  later (it can change the screen size, it can share the clipboard). The page says "can't" only when the agent has said
  so, or has said nothing for a few seconds, and takes the notice back if the agent announces it later. For a desktop,
  whose display server is ours, the words are the desktop's: "The desktop can't change its screen size here: the screen
  is scaled instead."
- **A console that no agent answers on says so.** A virtual machine's console has an agent channel, and a program in the
  machine has to answer on it for the screen to change its size or share the clipboard (see
  [what answers on a console](#what-answers-on-a-consoles-agent-channel)). When none has by the time the screen has been
  up for a few seconds, and "Resize the machine's screen" or the Clipboard switch is on, the notices say "This machine
  can't change its screen size: no guest agent answers on its console (the machine's own agent is not running or is too
  old), so the screen is scaled instead." and the same of the clipboard. When an agent does answer and the machine then
  keeps its size for a few seconds after being asked, they say "This machine can't change its screen size: it did not
  take 1280x720 (it is still 1024x768), so the screen is scaled instead." Either is taken back as soon as it stops being true.
- **A desktop that is started is asked for the size of the screen's area**: the area is measured where the picture will
  be, from the moment you press Open, so that it does not start at its default and then change. When the area is under
  320x200 in a dimension (a very small window), that dimension is asked for at 320 or 200 and the picture is scaled. A
  desktop that already runs keeps the size it has.
- **Fit.** The toolbar's Fit choice has "Scale to fit", "Resize the machine's screen" and "Actual size". A desktop
  starts with "Resize the machine's screen", a console with "Scale to fit" (a console's guest may have no agent that can
  change its size). In every fit but "Actual size" the picture is scaled to the viewer's area, so a guest that can't or
  won't change its size shows a scaled picture, never a cut-off one.
- **"Resize" asks the machine for the size of the area**: once the screen is connected and the window has settled, once
  more for each size the window settles on, never while the screen is hidden, once on return and once after the page
  reopened the screen by itself. The size is the area in CSS pixels, made even; a dimension under 320 or 200 is asked for at that minimum, and the picture is scaled into the area. A laptop's window, a phone and a wrapped toolbar are therefore all followed: the machine's screen has the size of the area.
  A guest that keeps its own size is not asked again for the same area. Opening a desktop that runs shows its own size,
  but "Resize" then fits it to your area, for everyone looking at it. Any other choice you make holds while the screen
  lives, across tab switches and the automatic reconnect.

### What answers on a console's agent channel

A virtual machine's console has an agent channel (SPICE's), and the machine has to have a program that answers on it
for "Resize the machine's screen" and the Clipboard switch to do anything. QEMU gives every machine the channel; the
images do not all come with the program.

| Machine | What answers | Screen size | Clipboard (text) |
|---|---|---|---|
| Windows | Our guest agent, as a service (nothing to install) | Yes, in the signed-in session | Yes, while the switch is on |
| Linux with a graphical session | `spice-vdagent`, if you install it in the machine (our agent does not open the channel on Linux, so it never takes it from `spice-vdagent`) | What `spice-vdagent` does for the session | What `spice-vdagent` does |
| Anything else (a text console, a Linux without the agent) | Nothing | No: the notice above | No: the notice above |

On a Windows machine the agent also moves the pointer: while an agent has the channel open the console server sends the pointer to it and not to the virtual tablet. The pointer is moved by a small program of the agent that runs as the system in the console's session and follows the screen that has the input, so it moves over elevated windows (Server Manager, an administrator's command prompt), on a consent prompt (UAC) and on the lock and sign-in screens as well, and the keyboard and Type password work there too.

On Windows the agent answers when someone is signed in and no secure screen (the lock screen, a consent prompt) is up.
Without a session the request is answered "not now" and the screen stays as it is; the notice above follows. The clipboard
carries UTF-8 text only (up to 1 MiB); pictures and files are not shared, and a text that a program marks as private
(a password manager does) is not offered. Windows takes the text when you turn the switch on or focus the screen, not
when you paste, so what you copied last is on the machine's clipboard while the switch is on. Nothing you copy in the machine goes to your browser
until you turn the switch on. File transfer is refused (the agent says it is disabled), and so are shared selections:
Windows has one clipboard.

Windows machines that QEMU gives a virtio GPU (the default here, with the "Red Hat VirtIO GPU DOD" driver) do not get the
console's standard resize message: QEMU hands it to the virtual GPU itself and never to a program in the machine, and the
driver accepts the new size but Windows does not switch to it. Our agent therefore also gets the size in a message of its
own (the viewer sends both) and applies it. The driver takes the sizes on its list (1024x768, 1280x720, 1280x800, 1920x1080
and so on) and, for a moment after the console asked, the size that was asked for, whatever it is. The agent waits up to
a second and a half for that, then falls back to the closest listed size that fits (the smallest one when none does); the
picture has that size and is scaled into the area. Whatever size the machine ends up with is the one you see: the
notice above only appears when it kept the size it had. To switch our agent's use of the channel off (for instance to run
another agent of your own), create a file named `no-spice-agent` in the agent's state folder
(`C:\ProgramData\wei-agent`) and restart the agent; the agent also stands aside, and says so once in its log,
when another program already has the channel open.

### Sound

The toolbar has a **Sound** switch. It is off in every new session, because a browser lets a page play sound only after you press
something, and because a machine's sound should not come out of your speakers by surprise. While it is off the machine is not asked for
sound at all (nothing is captured and nothing is sent). When you turn it on, the page plays what the machine plays, and a
volume slider and a mute box appear under the switch; the volume and the mute are kept in your browser, the switch is not. While muted, the
switch shows the crossed-out speaker (*Sound on, muted*), and turning sound on lifts a mute kept from before. Nothing
is recorded or stored, and the sound is not written to any log.

The machine has to have something that plays sound:

- **A desktop** (a container). The desktop has a sound server of its own, so **nothing has to be installed** in the machine and it
  needs no sound card (a container has none). It speaks PulseAudio's protocol on `pulse/native` in the desktop's runtime directory, and
  the programs the desktop starts, and the machine's terminals while the desktop runs, find it through `PULSE_SERVER`. What works
  without more: anything that plays through libpulse (Firefox, Chromium, mpv, VLC, GStreamer's `pulsesink`, SDL, `paplay`, `pactl`);
  programs that use PipeWire's or PulseAudio's own libraries get the same. A program that only speaks ALSA needs ALSA's PulseAudio
  plugin in the machine (Debian: `libasound2-plugins`, then `aplay -D pulse`, or `pcm.!default pulse` in `~/.asoundrc`). The sound is
  mixed at 48 kHz stereo, 16 bits, and sent uncompressed (about 190 KB a second while a program plays; nothing while it does not).
  Programs can play several sounds at once, at any rate and with up to eight channels. Recording (a microphone) is not offered: a
  program that asks to record is told that it is not supported.

  If the machine runs a sound server of its own on the desktop's socket (a PulseAudio or PipeWire that started in the same
  runtime directory), the desktop leaves it alone and its sound is not captured; the switch says "none", and pressing it says that
  the machine's own sound server is in use.
- **A virtual machine's console.** Incus gives a VM a sound device (QEMU's virtio-sound, played over SPICE) only when the VM is not a
  Windows machine, its QEMU has virtio-sound, and it does not use stateful migration (`migration.stateful`). Linux guests with a
  recent kernel (the `virtio_snd` driver) and a sound server (PipeWire, PulseAudio) play into it. A Windows machine has no sound device
  from Incus, and Windows has no driver for it: the virtio-win drivers (0.1.285) have none for virtio-sound.
  The console's sound comes as 16-bit PCM, or Opus where your browser can decode it.

If the sound stops by itself (the browser could not start it, the machine's channel failed), the switch goes off and the page
says why. The rest of the screen is not affected.

### How the picture is drawn

- **WebGL2 where the browser has a GPU for it, the 2D canvas otherwise.** The viewer decodes the machine's picture in the
  browser (a worker thread, so the page never waits for it) and draws it with WebGL2 when the browser offers it on real
  graphics hardware: the changed part of the picture goes to the GPU, which also scales it to the viewer's area. The 2D canvas
  is used when there is no WebGL2, when it runs on the CPU (a browser without a GPU is faster with the 2D canvas), or when
  the graphics driver fails to start it. You see no difference in what is shown: the pointer, the keys, "Actual size" and
  screenshots work the same. A screenshot is always the machine's own picture at its own size.
- **Sharp where it can be.** A picture shown at its own size ("Actual size", or "Resize the machine's screen" once the
  machine has the size of the area) or enlarged by a whole number is shown pixel for pixel; any other size is smoothed.
- **If the graphics driver is reset**, the picture is drawn again as soon as the driver is back; nothing is lost, because
  the picture is kept in the viewer.
- **Picture: Sharp, Balanced or Fast** (a desktop only; the choice is in the state line, left of Performance, and your browser remembers it).
  A desktop that plays a video or a game changes a large part of the picture thirty times a second, which costs 25 MB a
  second or more when every pixel is sent exactly. With **Balanced**, the default, the desktop notices an area that changes like
  a photograph (a surface that repaints most of itself at 10 times a second or more, with many colours, at least 96 by 96
  pixels, for about half a second) and sends that area as JPEG, about 25 times fewer bytes. Text and the rest of the
  screen are never sent that way: an area with few colours (text, a window frame, a flat page) stays exact, and so does
  anything small or that changes rarely. When the area has been still for a quarter of a second it is sent again exactly, so
  a paused video, a picture you stop at, or text that was caught on the way is sharp within about 0.3 seconds. **Fast** does the same sooner (after
  about a quarter of a second) and at a lower quality, and sharpens after half a second: for a slow connection. **Sharp** sends
  every pixel exactly, always, as before. The setting belongs to your viewer: another person's viewer, and what an AI client sees
  of the screen (its screenshots and the watch of its screen), are always exact. A browser that cannot decode JPEG, or an older
  viewer, is sent exact pictures only. Consoles of virtual machines have no such setting. The Performance panel shows how
  many bytes a second come as LZ4, as JPEG and as the exact pictures that follow a JPEG.
- **Performance.** A small "Performance" button at the right end of the state line opens a panel over the picture's corner with
  the painter in use and the graphics renderer the browser names, the frames a second, how long a frame takes to upload and
  draw, the time between frames, how big the changed parts are, how long the viewer takes to decode what the machine sends, and
  how busy the viewer's worker is. The two numbers are the median and the 95th percentile of the latest frames. "Copy the numbers"
  puts them on the clipboard, and "Start over" begins a new measurement. Nothing is measured for the panel while it is shut
  beyond a few counters.
- **Where the picture is held up.** Under those numbers the panel times the picture's way to you, link by link, and says
  where pauses in it first show. The browser notes when each message of the display channel arrived: the time between two,
  how many pauses were longer than 33, 50 and 100 ms, how many draw messages come together, and how long from arrival to
  painting. The daemon notes the same for what it gets from the machine (how long it waited for the next piece, its pauses),
  and how long it took to pass each piece on to your browser (the relay delay, and the writes that took 20 ms or more).
  The line "Gaps first appear" then says one of: *from the machine* (the daemon already waits for it as often as you see the
  pauses: the virtual machine or its guest is slow to draw), *in the daemon* (it was slow to pass the data on, which is mostly
  your connection not taking it as fast as it comes), *after the daemon* (the network or the WebSocket: only your browser sees
  the pauses), or that there are no pauses longer than 50 ms, in which case the cause of a slow picture is not delivery. It
  needs about 50 messages and three pauses before it says anything, so use the screen as you usually do while you look. The
  timing runs only while the panel is open (the daemon stops about 10 seconds after the last request) and is lost when the
  panel is shut; a pause of 2 seconds or more is a still picture, not a gap.

### Watching an AI client's screen

An AI client that works in a screen (see [mcp.md](mcp.md)) has it to itself: you can't type in it without taking it over.
You can watch, though, and the Screen tab does it by itself.

- **The tab opens with the watch.** When an AI client holds the desktop or the console of the machine, the Screen tab
  shows it as soon as it is opened, with no press. While the view connects the status line says "Connecting to watch the
  desktop..."; once it has, it says "Claude is using this desktop. You're watching." (the name is the client's own, shown as
  short plain text), and a screen reader is told that sentence once. A watch changes nothing: it is not the keyboard or the
  mouse, the machine's screen is not resized for it, and the client is not told, by name or by number, that somebody
  watches. A dashed frame in another colour than the one for "keys go to the machine", and a small "Watching" tag in the state
  line (not on the picture), say that the picture is not yours. Why you are watching ("Claude Code took the desktop over")
  is a notice behind the button of that line.
- **What is there, and what isn't.** Take over is the main button. Full screen, Screenshot and the fit (scale to fit or
  actual size; a watch never resizes the machine) stay, and so does the strip of windows, which lists them and has
  nothing to press. Typing, Ctrl+Alt+Del, the clipboard, Apps, Run a command, the keyboard layout, Stop desktop and the
  buttons that close windows are gone. The pointer over the picture is the browser's own, the keys stay with the page
  (Tab goes on to the next control), and nothing you type or click reaches the machine; the daemon would drop it
  too.
- **Taking over** is the same as taking over a screen that is in use. What it does is said next to the button: it ends
  the client's use of the screen, nothing in the machine is stopped, and the client is told that you did. The normal
  screen then opens without another click.
- **When the client has read the clipboard**, the status line says "It read the clipboard 2 minutes ago", when the
  daemon knows. It never says what was read.
- **If the client finishes** (it closes the screen, it idles, its token ends, or another client takes the screen), the
  page says "Claude has finished with the desktop", with an Open button, and adds the daemon's reason only where it says
  more (idle for a time, its access was withdrawn, another client took the screen). It does not open anything by itself.
  If a person takes the screen over, the page says that somebody else did.
- **If a client takes the screen you had open**, and you weren't typing in it, you go on watching it: the page says
  that the client took the desktop over, and that you are watching now, and there is no "Screen closed" notice on the
  way. Take over gets it back.
- **If there is nothing to watch** (the client closed it a moment ago), the chooser shows, with a line that says so. If
  the screen already has the 8 watchers the daemon allows (32 per daemon), the page says that and offers to take over.
- **The usual rules hold.** A watch that loses its connection is offered a Reconnect, which watches again. A watch out of
  sight for ten minutes is closed and watched again on return, as for a screen of your own. The AI clients page
  (`/ai`) lists the screens that clients hold, with a Watch link that leads to the tab.

![The Screen tab while an AI client uses the desktop: a Take over button, a Watching tag, the line Claude Code is using this desktop, You're watching, and a dashed frame around the picture.](images/web-ui/screen-watching.png)

*Watching a desktop that an AI client uses. The dashed frame and the Watching tag say that the picture is not yours.*

Screen readers are told once, in the status line, that you are watching; it is not an alert, and the clipboard line,
which changes with time, is outside what is read out again.

## Applications and windows

On a desktop, the web UI lists the open windows in a strip above the screen, and has an **Apps** dialog to start programs.

- **The window switcher.** Each window is listed with its application, its title and a mark on the one that has the
  keyboard. A dialog is listed under its window. Pressing a window raises it and gives the keyboard back to the screen;
  the button beside it asks the program to close it, as its own close button does. If the program answers with a
  question ("Save changes?"), the page says that it may be asking something and lists the dialog; nothing is ever
  killed from here. Titles and names are the guest's text: they are shown as plain text, with control and direction
  characters taken out, and cut to a line.
- **Apps.** The machine does the search (words in names, descriptions and keywords, in any language of the program's
  entry). Running applications come first and are marked, and choosing one that is running shows its window instead of
  starting it again. Enter starts the first match. If the list is not here yet, the page says "Starting the first match
  as soon as the list is here" and starts it when the answer for exactly that text arrives (once, however often Enter
  is pressed); typing on, closing the dialog, picking an app, or a list that fails or finds nothing ends the wait.
- **After a start**, the page says what happened: a new window, an existing window shown, nothing appeared in the time
  given (the program may still be starting, or be asking something), or the program ended, with its status and the
  start of what it printed.
- **The list stays up to date** by a request that the daemon holds until something changes, one at a time. It stops
  while the browser tab is hidden and when the screen is closed. An older guest agent that cannot hold a request is asked
  every few seconds.

![The Start an app dialog over the desktop: a search box with the letters te typed, and a list of apps, the running ones first and marked Running.](images/web-ui/screen-apps.png)

*Apps: the machine's search, running programs first.*

![The Run a command dialog: a text box with the command foot -T "my terminal", and the buttons Cancel and Run.](images/web-ui/screen-run.png)

*Run a command: a program and its arguments, not a shell line.*

An AI client has the same through [MCP](mcp.md), and the API has `GET .../desktop/apps` (`?q=` finds by words;
`?running=true` keeps programs that have a window), `GET .../desktop/windows`, and `POST .../desktop/:launch` (an
application, or a command as an argument list, not a shell line), `:switch` and `:close`.

### A desktop from before an update

The daemon upgrades a machine's guest agent by itself when it is older than the daemon's, once the jobs that run in
the machine have ended. An upgrade never ends a desktop, so a desktop that was started before keeps the program it
started with, and newer features (app search, opening, switching and closing windows) can fail on it. The Screen tab
then shows a notice, on the chooser and above a live desktop: "This desktop still runs the version from before the
update. Restart it to get the new one; programs open in it will close."

![The Screen tab's chooser with a notice that the desktop still runs the version from before the update, and a Restart desktop button.](images/web-ui/screen-outdated.png)

*The notice for a desktop from before an update.*

**Restart desktop** asks first, naming what ends (every app on the desktop and what it had not saved, and every screen
showing it), then stops the desktop and opens it again at the size and layout it had. If the stop fails, the page says
that it was not restarted and the desktop still runs as before. If the new one does not start, it says that the old
one is gone, and **Try again** starts a new, empty one. (The API says `"outdated": true` in the desktop's entry of the
screen list.)

## Programs from a shell

Once the desktop has been started, it is *enabled*: a state of the machine, kept in the guest, that the first start
turns on and "stop desktop" turns off. While it is on, the guest agent starts the desktop again when the machine boots
(with its last size, keyboard layout and locale), and every login shell of the machine's user has what a program needs
to draw on it: the web terminal, `wei ssh`, plain `ssh`, and the terminals of AI clients. Type `foot` or
`firefox` in any of them and it opens on the desktop.

- `WAYLAND_DISPLAY` is the full path of the socket, so that `XDG_RUNTIME_DIR` can stay what the system made
  (`/run/user/UID`, which `systemctl --user` and PipeWire need).
- `DBUS_SESSION_BUS_ADDRESS` is the desktop's bus, the same one the launcher uses, so that single-instance programs,
  notifications and portals work across them. A crash of one program does not end it. Programs that need the *system*
  bus use the machine's own.
- For ssh and other login shells, `/etc/profile.d/wei-desktop.sh` gives them the same, while the desktop is
  enabled. It does nothing for another user, when the display's socket is gone, or when `WAYLAND_DISPLAY` or `DISPLAY`
  is already set (`ssh -X`, a real desktop). It is removed when the desktop is stopped. fish reads its own file in
  `/etc/fish/conf.d`. zsh does not read `/etc/profile.d` on Debian, and your files are not edited: put
  `. /etc/profile.d/wei-desktop.sh` in your `~/.zprofile` if you want it in ssh sessions, or use the web
  terminal, which does not need it.
- A shell that was open before the desktop was enabled does not have them: run
  `. /etc/profile.d/wei-desktop.sh` in it.
- **D-Bus.** A bare Debian image has no `dbus-daemon`. The Screen tab says so and offers to install it (the API's
  `POST .../desktop/:install-deps` runs the guest's package manager as root, with a time limit, and shows its output if
  it fails). Nothing is installed unless you ask. Without it most graphical programs start slowly or not at all. The bus
  starts without restarting the desktop.
- **`sudo firefox` does not work**: the display belongs to the machine's user. Run it as that user. Programs that only
  speak X11 are not supported: the desktop is Wayland alone.

A session ends, and its viewers are told why, when you close it, when the machine stops, restarts or is destroyed, when
the daemon stops, when you log out of the web UI (or the login expires), when no viewer has connected within 30
seconds, and when the last viewer has been gone for 10 seconds. A virtual machine's first start usually includes a
reboot of its own (cloud images do that); a console opened before it ends with it, and you open another.

## Keyboard layouts

A desktop takes every layout and variant of xkeyboard-config (737 of them), by xkb's own name: `us`, `jp`, `de`,
`de(nodeadkeys)`, `us(intl)`, `fr(bepo)`, `ch(fr)`, `ru`, `kr`. `GET /keyboard-layouts` lists them with a description
and the languages and countries they are for; the web UI's layout picker is made from it. A name that is not in the
list is refused, with `/keymap` as the field. The layout can be changed while the desktop runs (the toolbar's picker,
or `POST .../desktop/:keymap`) and the screens that are open stay open; a key held at the change stays held and no
modifier is left stuck.

![The Keyboard layout dialog: a search box with the word german typed, and a list of matching layouts with their ids.](images/web-ui/screen-layout.png)

*The layout picker: search by name, language or id.*

**Which layout a desktop gets, in order:**

1. The layout the request names. The web UI sends the one the person picked last in that browser, if there is one.
2. If the desktop already runs, it keeps its layout: a request that names none changes nothing.
3. A machine that had a desktop before starts it again with the layout it had last, even if the locale says another
   one. A stopped desktop's entry in the API has `last_keymap` for this.
4. A machine that never had one gets the layout of the request's `locale` (the web UI sends the browser's languages; the
   command line and MCP send none), or else of the machine's own: `de_CH.UTF-8` gives `ch`, `ja_JP` gives `jp`,
   `pt_BR` gives `br`, and `C` and unknown languages give `us`.

The layout survives restarts of the machine, of the agent and of the desktop itself.

**In the web UI** there is no layout choice when a desktop is opened. For a desktop that starts, the page sends a layout
only when this person picked one in this browser before, or when there is neither that nor a `last_keymap`; then it
guesses from the browser's languages, so that `ja` gives `jp`, `de-CH` gives `ch`, `fr-CA` gives `ca`, `pt-BR` gives
`br`, `en-GB` gives `gb`, and a language it doesn't know gives `us`. While a desktop runs, the toolbar's **Keyboard
layout** button names its layout and opens a dialog with a search (by name, language, country or id; every word has to
fit). It shows the current layout first, then those of the browser's languages, then the rest by name with the variants
under their layout; the non-standard layouts show only when searched. Enter picks the first row and the arrow keys
walk the list. After a pick the keyboard goes back to the screen. A refusal is shown under the search field and
nothing is remembered.

- **AltGr.** Windows browsers report AltGr as Ctrl followed at once by Alt-right. The viewer holds a Ctrl back for a
  moment and drops it when Alt-right follows straight away, so `AltGr+Q` types `@` on a German layout instead of
  firing Ctrl+Alt+Q. A Ctrl that is meant (Ctrl+C, Ctrl+click) still arrives, a lone Ctrl up to 40 ms late. Linux and
  macOS browsers need no such filter. This was written from the browsers' event rules and tested with recorded event
  sequences, not in a Windows browser.
- **Modifiers come from the layout.** AltGr is the third level on most layouts and plain Alt on `us`-like ones; caps
  lock, num lock and the latching keys of a few layouts act as the layout says. The guest needs no keyboard data of its
  own (`xkb-data`).
- **Non-Latin layouts** (Russian, Greek, Arabic, Hebrew, Thai and the rest, 268 of them) have US as a second group, as
  a desktop's usual `ru,us`, so that programs find the Latin letters of shortcuts such as Ctrl+C.
- **Dead keys and compose.** The layout says which keys are dead (`´`, `^`, `¨`); the program composes (`´` then `e` is
  `é`) from its own tables: GTK has its own, Qt and foot use the locale's Compose file from the `libx11-data` package,
  which every desktop image with a toolkit has. Without that file a program types the dead key's own character.
- **Typing from a client.** The MCP `type` action and the scripts' `screen_type` press the keys of the layout the
  desktop has (Shift, AltGr). A character the layout cannot make with keys of its first group (a dead key's composition,
  a Latin letter on a Russian layout, a character of another script) goes as committed text on a desktop, and is
  refused by name on a VM console.
- **An older agent** in the machine knows `us` and `jp` only. A request for another layout is refused with a message
  that says so (field `/keymap`) rather than giving a US keyboard; the daemon replaces the agent by itself (see above).

## What does not work

- No microphone (sound goes from the machine to you, never back), no USB or smart-card redirection, no file transfer. A desktop of ours sends the picture as images, which is plenty for
  a terminal or a desktop on a local machine and heavy for full-screen video (about 25 MB a second for a video player). If a
  machine's own SPICE server sends video streams, the viewer shows them (MJPEG, and VP8, H.264 and VP9 where the browser can
  decode them); QEMU does not send them for a console by default.
- The console's resolution is the guest's to decide; the size in the request is only a hint.
- A machine whose project or instance settings forbid the console (a restricted Incus project, a `security.*` setting)
  is refused with Incus's own message, which names the setting. Change it in Incus; wei does not touch
  settings it did not make.
- The console needs QEMU with SPICE. A host whose Incus was built without it answers "SPICE is not supported by the
  host", and the screen says so.
- Sessions are held in the daemon's memory, so they end when it restarts. The desktop itself survives a daemon restart
  (it lives in the guest).
- A virtual machine has no desktop of ours (decided, not for lack of trying: its screen is its console, which every
  guest already has). A request for one is refused with `screen_unavailable`.
- A Windows machine's console is its desktop; its applications and windows work differently: see
  [windows.md](windows.md).

## Security

The screen is a way into the machine, so it is treated like the terminal.

- **Who may open one.** The same people who may use the API: the Unix socket's group, `incusd`'s proxy with a client
  certificate, and a web UI login. A screen opened by a web UI login ends with that login, and only that login (or the
  socket) can close it.
- **The ticket.** Opening a screen returns a ticket. A browser cannot set headers on a WebSocket, so the ticket, in the
  address of each channel, is the credential there; the request must also carry the web UI's own `Origin`. One ticket
  opens all the channels of its session and stops working when the session ends. It is 256 random bits; the daemon
  keeps only its hash and never writes it, or the address it travels in, to a log. A login session's token is not
  valid as a ticket.
- **What the daemon lets through.** The daemon reads each channel's first message before anything reaches the machine.
  It must be well formed, at most 4 KiB, and arrive within 10 seconds. Only the channels of the screen itself are
  passed: main, display, inputs and cursor, and playback (the machine's sound, towards you only). Anything else (recording,
  which would be a microphone, USB, smart cards, file transfer) is closed with `channel type not allowed`, whatever the viewer asks.
  A session has one sound channel, a screen you watch for an AI client has none, and a sound channel that carries more than
  1 MiB in a second is closed with `sound over its rate limit`. After that the stream is copied both ways with
  bounded buffers: a slow viewer slows the machine's display rather than filling memory.
- **Limits.** At most 8 channels per session and 32 sessions per daemon.
- **No network port is opened.** A console goes through Incus's own API; a desktop goes through `incus exec` of the
  guest agent. Neither listens on the host or in the guest, so there is nothing to reach from the network.
- **The desktop is not root.** It runs as the machine's login user (the user `up` made for SSH and the terminal) in a
  private runtime directory. What the agent reports is validated before the host uses it.
- **The clipboard.** Whether the clipboard is shared with the guest is the viewer's setting in the toolbar, and the text goes
  from your computer to the machine only when you copy. While an AI client holds the screen (see
  [MCP](mcp-screens.md#the-clipboard-and-a-persons-passwords)) the client can read the machine's clipboard, so the machine keeps
  text from your computer out of it: when a client opens the screen, whatever came from your computer is removed from the
  machine's clipboard first, and nothing you copy on your computer gets there while the client has the screen. When you take
  the screen back, sharing works as before; copy again what you need. Programs in the machine that copied something
  themselves keep it. A clipboard manager in the machine may have kept a copy of what you shared earlier, and the daemon
  cannot take that back: do not share passwords with a machine that runs one if an AI client uses it. A machine whose
  guest agent is older than this version cannot remove your text, so there it may still be there when the client opens the
  screen.

## For scripts

The contract is in `api/openapi.yaml` (tag `screens`), which the package installs as
`/usr/share/doc/wei/openapi.yaml`:

```
GET    /environments/{env}/machines/{machine}/screens
POST   /environments/{env}/machines/{machine}/screens          {"kind": "console"|"desktop", ...}
DELETE /environments/{env}/machines/{machine}/screens/{id}
GET    /environments/{env}/machines/{machine}/screens/{id}/channel?ticket=...   (WebSocket)
GET    /environments/{env}/machines/{machine}/desktop/apps
GET    /environments/{env}/machines/{machine}/desktop/windows
POST   /environments/{env}/machines/{machine}/desktop/:launch
POST   /environments/{env}/machines/{machine}/desktop/:switch
POST   /environments/{env}/machines/{machine}/desktop/:close
POST   /environments/{env}/machines/{machine}/desktop/:keymap
POST   /environments/{env}/machines/{machine}/desktop/:install-deps
POST   /environments/{env}/machines/{machine}/desktop/:stop
GET    /keyboard-layouts
```

`POST .../screens` returns `201` with `{id, kind, ticket, password, expires_at}`. With `watch: true` it opens a read-only
view of the screen that an AI client holds instead (see [mcp.md](mcp.md), "Watching"); the reply has `read_only: true` and
the client's own name in `client`, and the errors are `screen_not_held` (no client has it: open it yourself) and
`screen_watchers_full`. A channel that ends carries a close code and the words: 4001 an AI client took your screen over
(a person's own session, not a failure), 4010 the client has finished with the screen (a watch), 4011 a person took the
screen over (a watch); a viewer that doesn't know them shows the words. Errors a program can act on carry
`metadata.code`: `screen_in_use` (the console is open elsewhere; retry with `take_over: true`) and
`screen_unavailable` (the machine's state or settings do not allow it; the message says which).

## Status

- **A desktop in a container**, with real programs (the foot terminal, GTK 3, GTK 4 and Qt 6 programs), through the
  daemon's WebSocket channels and the web UI's viewer in a real browser (Chromium): picture, keyboard and mouse,
  clipboard, resizing, the window switcher and Apps, "Restart desktop", the kept screen, the ten-minute disconnect and the
  layout picker. Typing was tested for a set of layouts in real programs (`us`, `de`, `fr`, `us(intl)`, `jp`, `ch`, `cz`,
  `ru`, `br`, `gr`, `kr`), including dead keys and AltGr; the other layouts are checked against the keyboard library's
  own tables, not in programs.
- **The console of a real virtual machine** (a cloud image on QEMU): a first picture that is not blank, typing that the
  guest reacts to, and the one-session rule with `take_over`, through the daemon's channels with a scripted viewer. It was
  not driven from the web UI's viewer in a browser.
- **Not tested:** any non-Chromium browser; a
  Windows browser (AltGr); sound, video and large screens; more than one person using one desktop at a time.
- A Windows machine's screen: see [windows.md](windows.md#status).

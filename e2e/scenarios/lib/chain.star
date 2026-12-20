# Helpers for the whole-chain scenarios (chain_*): a machine with a desktop's programs, and the steps a person takes in
# the web UI to open its screen. A scenario that loads this file says requires("browser", "incus", "internet").

load("lib/spec.star", "DEBIAN", "machine", "shell")

USER = "vagrant"

# What a desktop needs to show something: a terminal emulator (foot), a GTK 4 text field (zenity), a Japanese font and
# D-Bus. The images the machines are made from have none of it, and installing it takes minutes, so it is done once
# into a prepared box (see prepared_box) that the harness keeps with its other cached images.
TOOLS_SCRIPT = """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot zenity procps fonts-dejavu-core fonts-ipafont-gothic dbus-daemon dbus-bin adwaita-icon-theme openssh-server
"""

# The same without D-Bus: a bare image has no bus daemon, and installing it is the person's choice (the page offers it).
NODBUS_SCRIPT = """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot zenity procps fonts-dejavu-core adwaita-icon-theme openssh-server
# what the others pulled in; the page offers to put it back
apt-get remove -y -qq dbus-daemon dbus dbus-user-session >/dev/null 2>&1 || true
test ! -e /usr/bin/dbus-daemon
"""

def prepared_box(key, script, base = DEBIAN):
    """The name of a box made from `base` with `script` run in it, made now if it does not exist. The box is named
    after the script (e2e/prepared-<key>-<hash>), so a changed script makes a new one, and the harness does not remove
    it when the scenario ends: it is kept like the image server caches (and saved with them on the podman target)."""
    name = "e2e/prepared-%s-%s" % (key, sha256(base + "\n" + script)[:10])
    for b in boxes():
        if b["name"] == name:
            return name
    log("preparing the box %s (installs packages; once)" % name)
    prep = env_put([machine("prep", box = base, provisioners = [shell("prepare", script)])])
    up(prep["name"])
    halt(prep["name"])
    package(prep["name"], "prep", name)
    destroy(prep["name"])
    env_delete(prep["name"])
    return name

def desk(name = "m", **fields):
    """A machine made from the box with the programs the chain scenarios start on its desktop."""
    return machine(name, box = prepared_box("chain-desktop", TOOLS_SCRIPT), **fields)

def desk_without_dbus(name = "m", **fields):
    """The same without a D-Bus daemon."""
    return machine(name, box = prepared_box("chain-nodbus", NODBUS_SCRIPT), **fields)

def screen_path(env, m):
    return "/environments/%s/machines/%s/screen" % (env, m)

def guest_user(e, m, script, **kw):
    """A command in the machine as its normal user (what the desktop runs as)."""
    return guest_exec(e, m, "su - %s -c %s" % (USER, _q(script)), **kw)

def _q(s):
    return "'" + s.replace("'", "'\\''") + "'"

def open_desktop(p, timeout = 180):
    """The Screen tab's Open the desktop, and the wait until the viewer is connected. Returns the screen."""
    page_click(p, role = "button", name = "Open the desktop")
    scr = page_screen(p, timeout = timeout)
    def connected():
        t = page_text(p, role = "status", name = "Screen state")
        assert_true("Connected." in t or "Keys go to the machine now" in t, "the screen state says: %r" % t)
    retry(connected, timeout = timeout, every = 0.5)
    seen = page_screen_info(scr)
    if seen["replaced"] or seen["reattached"]:
        log("the page took the screen's canvas out %d time(s) after it showed a picture; the driver looked it up again %d time(s)" % (seen["replaced"], seen["reattached"]))
        for ev in page_canvas_events(p):
            log("  canvas %s at %d ms, picture=%s, node %s under %s" % (ev["op"], ev["t"], ev["picture"], ev["node"], ev["parent"]))
    # The viewer keeps its canvas: taking it out is a flash, and loses the keyboard focus and the clicks in between.
    assert_eq(seen["replaced"], 0, "the page took the screen's canvas out of the page after it showed a picture (see the canvas events above)")
    return scr

def keys_go_to_machine(p, timeout = 60):
    """Gives the screen the keyboard, as a person does with the Type in the screen button, and waits for the status line to say so."""
    page_click(p, role = "button", name = "Type in the screen")
    page_expect(p, role = "status", name = "Screen state", text = "Keys go to the machine now", timeout = timeout)

def start_app(p, e, m, search, process = ""):
    """Starts an application from the Apps dialog, as a person does: the first match of the search."""
    page_click(p, role = "button", name = "Apps")
    page_fill(p, role = "searchbox", name = "Search apps", text = search)
    page_press(p, "Enter", role = "searchbox", name = "Search apps")
    want = process or search
    retry(lambda: assert_true(guest_exec(e, m, "pgrep -u %s -x %s | head -1" % (USER, want))["output"].strip() != "", "%s has not started" % want), timeout = 60, every = 0.5)

def run_command(p, line):
    """Run a command: the dialog that starts a program (split like a shell would, no shell) on the desktop."""
    page_click(p, role = "button", name = "Run a command")
    page_fill(p, role = "textbox", name = "Command", text = line, within = {"role": "dialog", "name": "Run a command"})
    page_click(p, role = "button", name = "Run", within = {"role": "dialog", "name": "Run a command"})
    page_expect(p, role = "dialog", name = "Run a command", state = "gone", timeout = 60)

# A program with known colours at known places: three blocks of 20 by 4 cells, red, green and blue, side by side, and
# it writes where the mouse is clicked (the cell, as foot reports it) to /tmp/clicks. The colours are drawn with
# 24-bit background colours, so they are exact.
BLOCKS = r"""#!/bin/bash
band() { for r in 0 1 2 3; do printf '\e[%d;%dH\e[48;2;%sm%20s\e[0m' $((3+r)) "$1" "$2" ''; done; }
printf '\e[2J\e[H\e[?25l'
band 3 '255;0;0'; band 26 '0;255;0'; band 49 '0;0;255'
printf '\e[8;1Hclick the blocks'
stty raw -echo
printf '\e[?1000h\e[?1006h'
: > /tmp/clicks
while IFS= read -rsd M seq; do echo "${seq##*<}" >> /tmp/clicks; done
"""
BLOCK_COLUMNS = {"red": (3, 22), "green": (26, 45), "blue": (49, 68)}   # columns, 1-based, as foot reports them
BLOCK_ROWS = (3, 6)

def blocks_program(e, m):
    guest_exec(e, m, "cat > /tmp/blocks.sh <<'EOF_BLOCKS'\n%sEOF_BLOCKS\nchmod 755 /tmp/blocks.sh" % BLOCKS)

def clicks(e, m):
    """The mouse reports the blocks program has written: a list of [button, column, row]."""
    out = guest_exec(e, m, "cat /tmp/clicks 2>/dev/null; true")["output"]
    rows = []
    for line in out.split("\n"):
        f = line.strip().split(";")
        if len(f) == 3:
            rows.append([int(f[0]), int(f[1]), int(f[2])])
    return rows

def guest_file(e, m, path):
    """What a file in the machine holds ("" when there is none), without the final newline."""
    return guest_exec(e, m, "cat %s 2>/dev/null; true" % path)["output"].rstrip("\n")

def entry(p, scr, e, m, file, title = "entry", keep = False):
    """A GTK text field (zenity --entry) on the desktop that writes what is typed in it to `file` when it is accepted,
    and the wait until the page has given it the keyboard: the viewer's input method is at the guest's text cursor
    (page_screen_info(...)["cursor"], which it has only while the guest's window has the keyboard). Returns the cursor. keep=True leaves the windows of
    earlier steps open (a copied text lives only as long as the program that has it)."""
    guest_exec(e, m, "rm -f %s; %s true" % (file, "" if keep else "pkill -x zenity;"))   # the windows of earlier steps go, unless asked to stay
    run_command(p, 'sh -c "zenity --entry --title=%s > %s"' % (title, file))
    got = []
    def ready():
        c = page_screen_info(scr)["cursor"]
        assert_true(c != None, "the viewer's input method has no text cursor yet")
        got.append(c)
    retry(ready, timeout = 60, every = 0.5)
    return got[-1]

def calm_cursor(e, m):
    """Stops the blinking of GTK's text cursor for the machine's user: a picture that blinks never holds still, and a
    wait for the picture to change returns at once. (GTK stops it by itself after ten seconds.)"""
    guest_exec(e, m, """set -e
d=/home/%s/.config/gtk-4.0
mkdir -p $d
printf '[Settings]\\ngtk-cursor-blink=false\\n' > $d/settings.ini
chown -R %s: /home/%s/.config""" % (USER, USER, USER))

def up_ready(e, m = "m"):
    """Up, and the wait until the machine's agent is the daemon's own. A box that was made by an older build has an older
    agent, which the daemon replaces once the machine is up and no job is running; until then the desktop says "the
    guest agent is too old" (409), and a person has to wait for it too."""
    up(e)
    retry(lambda: assert_true(status(e, m)["agent"]["current"], "the agent is replaced by the daemon's own"), timeout = 180, every = 1)

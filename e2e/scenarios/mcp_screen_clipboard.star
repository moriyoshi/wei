describe("An AI client reads, sets and clears the clipboard of a real desktop with real programs, both ways: it sets text and pastes it with ctrl-v into a GTK program (zenity), a Qt program (PyQt6) and a terminal (foot, with ctrl-shift-v), and it reads what a GTK program, a Qt program and wl-copy copied, on the clipboard and on the primary selection. It sees a picture and a list of files as what they are without their content, a long text cut at 16 KiB with the full length said, and set replaces what a program had copied.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")
load("lib/mcp.star", "field", "guest_text", "tool")
load("lib/screen.star", "ids", "new_window", "open_desktop", "windows")

QT = """import sys
from PyQt6.QtWidgets import QApplication, QLineEdit
app = QApplication(sys.argv)
e = QLineEdit()
e.setWindowTitle("qtentry")
e.resize(420, 40)
def done():
    open(sys.argv[1], "w").write(e.text())
    app.quit()
e.returnPressed.connect(done)
e.show()
app.exec()
"""

env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot zenity wl-clipboard python3-pyqt6 qt6-wayland procps fonts-dejavu-core dbus-daemon dbus-bin adwaita-icon-theme
cat > /usr/local/bin/qtentry <<'PY'
%s
PY
""" % QT)])])
e = env["name"]
up(e)
# GTK stops the blinking of its text cursor after ten seconds; a picture that blinks never holds still.
guest_exec(e, "m", """set -e
d=/home/vagrant/.config/gtk-4.0
mkdir -p $d
printf '[Settings]\\ngtk-cursor-blink=false\\n' > $d/settings.ini
chown -R vagrant: /home/vagrant/.config""")

m = mcp_connect()
h = open_desktop(m, e, "m", width = 1280, height = 800)

def clip(**args):
    a = {"handle": h, "action": "read"}
    a.update(args)
    return tool(m, "screen_clipboard", a)

def put(text, **args):
    a = {"handle": h, "action": "set", "text": text}
    a.update(args)
    return tool(m, "screen_clipboard", a)

def start(command, title):
    """Starts a program and gives its window the keyboard."""
    before = ids(windows(m, h))
    out = tool(m, "screen_app_launch", {"handle": h, "command": command})
    assert_eq(field(out, "outcome"), "window", out)
    w = new_window(m, h, before)
    tool(m, "screen_window_switch", {"handle": h, "window": w["id"]})
    return w

def act(source):
    r = mcp_call(m, "screen_script", {"handle": h, "script": source, "timeout_s": 60})
    assert_true(not r["is_error"], r["text"])
    assert_contains(r["text"], "script: finished")
    return r["text"]

def quick(script):
    """A program with no window, started like the others (it has the desktop's environment): it runs and ends."""
    out = tool(m, "screen_app_launch", {"handle": h, "command": ["sh", "-c", script], "wait_s": 2})
    assert_true(field(out, "outcome") in ["exited", "nothing"], out)

def guest_file(path):
    return guest_exec(e, "m", "cat %s 2>/dev/null; true" % path)["output"].rstrip("\n")

# A new desktop has nothing on its clipboard.
assert_contains(clip(), "is empty")
assert_contains(clip(selection = "primary"), "is empty")

# --- The tool sets, and a program pastes. The text has a non-ASCII character and a space.
TEXT = "set by the client, café 1"
out = put(TEXT)
assert_contains(out, "in place of what was there")
assert_eq(guest_text(clip()), TEXT)

# GTK: zenity's entry.
start(["sh", "-c", "zenity --entry --title gtkentry > /tmp/clip-gtk"], "gtkentry")
act('screen.keys("ctrl-v"); screen.wait_still(0.4, timeout: 3); sleep 1; screen.keys("enter")')
retry(lambda: assert_eq(guest_file("/tmp/clip-gtk"), TEXT, "GTK pasted what the client set"), timeout = 30, every = 1)

# Qt: a QLineEdit.
start(["env", "QT_QPA_PLATFORM=wayland", "python3", "/usr/local/bin/qtentry", "/tmp/clip-qt"], "qtentry")
act('screen.keys("ctrl-v"); screen.wait_still(0.4, timeout: 3); sleep 1; screen.keys("enter")')
retry(lambda: assert_eq(guest_file("/tmp/clip-qt"), TEXT, "Qt pasted what the client set"), timeout = 60, every = 1)

# A terminal: foot pastes with ctrl-shift-v.
start(["foot", "sh", "-c", "cat > /tmp/clip-foot"], "foot")
act('screen.keys("ctrl-shift-v"); screen.wait_still(0.4, timeout: 3); sleep 1; screen.keys("enter", "ctrl-d")')
retry(lambda: assert_eq(guest_file("/tmp/clip-foot"), TEXT, "foot pasted what the client set"), timeout = 30, every = 1)

# The primary selection is its own, and a program that asks for it gets what was set there.
put("only on the primary selection", selection = "primary")
assert_eq(guest_text(clip()), TEXT)
assert_eq(guest_text(clip(selection = "primary")), "only on the primary selection")
quick("wl-paste -n --primary > /tmp/clip-primary; wl-paste -n > /tmp/clip-clipboard")
assert_eq(guest_file("/tmp/clip-primary"), "only on the primary selection")
assert_eq(guest_file("/tmp/clip-clipboard"), TEXT)

# --- The client reads what programs copied.
# GTK: type into the entry, select all, copy.
gtk = start(["sh", "-c", "zenity --entry --title gtkcopy"], "gtkcopy")
act('screen.type("typed in gtk, \u00fcber"); screen.keys("ctrl-a", "ctrl-c"); screen.wait_still(0.4, timeout: 3); sleep 1')
out = clip()
assert_contains(out, "The text is")
assert_eq(guest_text(out), "typed in gtk, \u00fcber")
tool(m, "screen_window_switch", {"handle": h, "window": gtk["id"], "close": True})

# Qt.
qt = start(["env", "QT_QPA_PLATFORM=wayland", "python3", "/usr/local/bin/qtentry", "/tmp/clip-qt2"], "qtentry")
act('screen.type("typed in qt"); screen.keys("ctrl-a", "ctrl-c"); screen.wait_still(0.4, timeout: 3); sleep 1')
assert_eq(guest_text(clip()), "typed in qt")
tool(m, "screen_window_switch", {"handle": h, "window": qt["id"], "close": True})

# wl-copy, on the clipboard and on the primary selection; a program's copy replaces the client's.
put("the client's text")
quick("printf 'copied by wl-copy' | wl-copy; printf 'primary by wl-copy' | wl-copy --primary")
retry(lambda: assert_eq(guest_text(clip()), "copied by wl-copy"), timeout = 20, every = 1)
assert_eq(guest_text(clip(selection = "primary")), "primary by wl-copy")

# What is not plain text is said, and its content is not read.
quick("printf 'FAKEPNG' | wl-copy --type image/png")
retry(lambda: assert_contains(clip(), "holds a picture"), timeout = 20, every = 1)
assert_true("FAKEPNG" not in clip(), "a picture's bytes are not shown")
# (wl-copy offers plain text as well for a type that starts with text/, so a file manager's list is used:
# GTK and Qt file managers offer x-special/gnome-copied-files and no text.)
quick("printf 'copy\\nfile:///etc/passwd' | wl-copy --type x-special/gnome-copied-files")
retry(lambda: assert_contains(clip(), "holds files"), timeout = 20, every = 1)
assert_true("passwd" not in clip(), "the paths of files are not shown")

# A long text is cut, and the reply says of how many bytes, and how to get more.
quick("head -c 300000 /dev/zero | tr '\\0' 'a' | wl-copy")
def long_text():
    out = clip()
    assert_contains(out, "The text is 300000 bytes. Showing the first 16384 (cut)")
    assert_eq(len(guest_text(out)), 16384)
retry(long_text, timeout = 20, every = 1)
more = clip(max_bytes = 65536)
assert_eq(len(guest_text(more)), 65536)
# A script reads it all (up to 1 MiB), and does not need a fence for its size.
assert_contains(act('puts screen.clipboard.size'), "300000")

# Set replaces what the program had copied (also a long text), and clear empties it.
put("short")
assert_eq(guest_text(clip()), "short")
tool(m, "screen_clipboard", {"handle": h, "action": "clear"})
assert_contains(clip(), "is empty")
assert_contains(clip(selection = "primary"), "primary by wl-copy")
tool(m, "screen_clipboard", {"handle": h, "action": "clear", "selection": "primary"})
assert_contains(clip(selection = "primary"), "is empty")

# What the tool refuses names the field and says that nothing was done.
bad = mcp_call(m, "screen_clipboard", {"handle": h, "action": "set"})
assert_true(bad["is_error"], bad["text"])
assert_contains(bad["text"], "Nothing was done")

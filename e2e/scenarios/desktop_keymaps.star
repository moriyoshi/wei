describe("A desktop takes every keyboard layout of xkeyboard-config by its xkb name (\"de\", \"de(nodeadkeys)\", \"us(intl)\"): GET /keyboard-layouts lists them with their languages and countries, a layout can be changed while the desktop runs and the screens stay open, what a viewer types with a layout's keys (AltGr included) reaches a real program as the characters of that layout, a name that is not a layout is refused naming /keymap, and the layout survives a restart of the machine.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")

env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot procps fonts-dejavu-core
""")])])
e = env["name"]
up(e)

# --- The list --------------------------------------------------------------------
layouts = keyboard_layouts()
ids = {l["id"]: l for l in layouts}
assert_true(len(layouts) > 700, "every layout and variant: %d" % len(layouts))
for want in ["us", "jp", "de", "de(nodeadkeys)", "us(intl)", "fr(bepo)", "ru", "ch(fr)", "cz", "kr", "br"]:
    assert_true(want in ids, "%s is a layout" % want)
assert_eq(ids["de"]["description"], "German")
assert_true("deu" in ids["de"]["languages"] and "de" in ids["de"]["languages"], "languages carry both codes: %s" % ids["de"]["languages"])
assert_true("DE" in ids["de"]["countries"], "countries: %s" % ids["de"]["countries"])

# --- A name that is no layout is refused, naming the field ---------------------------------
def pointers(r):
    return [f["pointer"] for f in r["fields"]]

assert_contains(pointers(screen_open(e, "m", "desktop", keymap = "de(nodeadkey)", expect_fail = 400)), "/keymap")
assert_contains(pointers(screen_open(e, "m", "desktop", keymap = "../../etc/passwd", expect_fail = 400)), "/keymap")

# --- Typing with a layout -----------------------------------------------------------------
def typed(view, layout, text, name):
    """Starts a terminal that keeps the line it is given, types text, and returns the line."""
    guest_exec(e, "m", "rm -f /tmp/typed-%s" % name)
    desktop_launch(e, "m", command = ["foot", "sh", "-c", "IFS= read -r l; printf %s \"$l\" > /tmp/typed-" + name])
    retry(lambda: assert_true(len(desktop_windows(e, "m")["windows"]) > 0, "the terminal has a window"), timeout = 60)
    screen_wait_picture(view, timeout = 60, nonblank = False)
    sleep(1.5)
    screen_type(view, text, layout = layout)
    screen_type(view, "\n", layout = "us")
    retry(lambda: assert_true(guest_exec(e, "m", "test -e /tmp/typed-%s && echo yes || echo no" % name)["output"].strip() == "yes", "the terminal got the line"), timeout = 30, every = 0.5)
    return guest_exec(e, "m", "cat /tmp/typed-%s" % name)["output"]

s = screen_open(e, "m", "desktop", width = 1024, height = 768, keymap = "de")
v = screen_view(s)
screen_wait_picture(v, timeout = 60, nonblank = False)
assert_eq(screens(e, "m")[1]["keymap"], "de")
assert_eq(typed(v, "de", "Größe @€ {z}y~|", "de"), "Größe @€ {z}y~|")

# The layout changes while the desktop runs; the screen stays open.
info = desktop_keymap(e, "m", "fr")
assert_eq(info["keymap"], "fr")
assert_eq(screens(e, "m")[1]["keymap"], "fr")
assert_eq(typed(v, "fr", "Ete é à ç ù # @ ~ €", "fr"), "Ete é à ç ù # @ ~ €")

desktop_keymap(e, "m", "ru")
assert_eq(typed(v, "ru", "Привет, мир!", "ru"), "Привет, мир!")

desktop_keymap(e, "m", "de(nodeadkeys)")
assert_eq(screens(e, "m")[1]["keymap"], "de(nodeadkeys)")
assert_eq(typed(v, "de(nodeadkeys)", "´^`e", "nodead"), "´^`e")

# A bad name for a running desktop is refused too, and nothing changes.
assert_contains(pointers(screen_open(e, "m", "desktop", keymap = "nonesuch", expect_fail = 400)), "/keymap")
assert_eq(screens(e, "m")[1]["keymap"], "de(nodeadkeys)")

# --- The layout stays through a restart of the machine --------------------------------------
screen_view_close(v)
screen_close(s)
halt(e)
up(e)
retry(lambda: assert_eq(screens(e, "m")[1]["running"], True), timeout = 90)
assert_eq(screens(e, "m")[1]["keymap"], "de(nodeadkeys)", "the layout of the desktop that came back")

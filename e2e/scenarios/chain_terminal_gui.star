describe("The whole chain, graphical programs from a terminal: a GTK program typed in the web terminal of the machine's page opens on its desktop, and so does one started from a real ssh login shell; what the desktop shows is asked the way an AI client asks (its windows by title), and the page shows the desktop with both windows.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "desk", "open_desktop", "screen_path")
load("lib/desktop.star", "ssh_run", "ssh_setup")
load("lib/mcp.star", "tool")
load("lib/screen.star", mcp_open_desktop = "open_desktop", windows = "windows")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
ssh_setup(e)

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)   # starts the desktop, so that new shells know about it
page_reload(p)   # the page goes and closes its session; a kept screen would hold the desktop against the AI client below
guest_exec(e, "m", "pkill -x zenity; true")

# The web terminal.
page_click(p, role = "tab", name = "Terminal")
page_expect(p, text = "vagrant@", timeout = 60)
page_type(p, "zenity --info --title=web-terminal-window --text=hello > /dev/null 2>&1 &\n")
retry(lambda: assert_true(guest_exec(e, "m", "pgrep -u vagrant -x zenity | head -1")["output"].strip() != "", "the program from the web terminal is not running"), timeout = 30, every = 0.5)
page_picture(p, "1-web-terminal")

# A real login shell over ssh.
ssh_run(e, "nohup setsid zenity --info --title=ssh-window --text=hello > /dev/null 2>&1 &")

# What the desktop shows, as an AI client asks it (the person is not holding the screen now).
m = mcp_connect()
h = ""
def open_it():
    h2 = mcp_open_desktop(m, e, "m")
    assert_true(h2 != "", "no handle")
    got.append(h2)
got = []
retry(open_it, timeout = 30, every = 1)
h = got[0]
def both():
    titles = [w["title"] for w in windows(m, h)]
    assert_true("web-terminal-window" in titles and "ssh-window" in titles, "the windows are %s" % titles)
retry(both, timeout = 60, every = 1)
tool(m, "screen_close", {"handle": h})

# The page opens the desktop again and shows them.
page_goto(p, screen_path(e, "m"))
scr = open_desktop(p)
colors = page_screen_colors(scr, top = 4)
assert_true(len(colors) > 2, "the desktop with two windows is not one colour: %s" % colors)
page_picture(p, "2-both-windows")
page_close(p)

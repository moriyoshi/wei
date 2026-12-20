describe("The whole chain from a person's side: a real browser, signed in by a real login link, launches a machine from a box page, types in its terminal, stops and starts it, and terminates it; the daemon and the engine agree with what the page shows.")
targets("fake", "podman", "host")
requires("browser")

load("lib/spec.star", "a_box")

box = a_box()
name = "chain-box-" + RUN_ID
before = sorted([x["name"] for x in envs()])

p = browser_open(path = "/boxes/" + box["id"])
page_expect(p, role = "heading", name = box["name"], text = "")
assert_eq(page_url(p), "/boxes/" + box["id"])

# Launch from the box's page.
# (The page has two buttons of that name: the one in its head and the one in the empty list; the list's is used.)
page_click(p, role = "button", name = "Launch a machine", within = {"role": "region", "name": "Machines from this box"})
dlg = {"role": "dialog", "name": "Launch a machine from " + box["name"]}
page_fill(p, role = "textbox", name = "Name", text = name, within = dlg)
page_click(p, role = "button", name = "Launch", within = dlg)
page_expect(p, role = "link", name = "View log", within = dlg)
page_expect(p, text = name + " is ready", timeout = 120)

# The daemon says the same.
env = env_get(name)
assert_eq(env["launched_from"], box["name"])
assert_eq(env["machines"][0]["state"], "running")
page_click(p, role = "button", name = "Close", within = dlg)

# The terminal, from the box page (its header offers it when the box has one machine): connected, and what is typed runs
# in the machine.
tbl = {"role": "table", "name": "Machines from this box"}
page_click(p, role = "link", name = "Open terminal in " + name)
assert_eq(page_url(p), "/environments/%s/machines/%s/terminal" % (name, name))
page_expect(p, text = "Connected", timeout = 60)
page_type(p, "echo chain-$((6*7))\n")
page_expect(p, text = "echo chain-$((6*7))", timeout = 30)   # the keys, with Shift, as typed
if CAPS["incus"]:
    # A real shell has run it. (The fake engine's terminal only echoes.)
    page_expect(p, text = "chain-42", timeout = 30)

# Stop and start from the box page.
page_goto(p, "/boxes/" + box["id"])
page_click(p, role = "button", name = "Stop " + name, within = tbl)
page_expect(p, role = "row", name = name, exact = False, text = "Stopped", timeout = 60)
assert_eq(status(name, name)["state"], "poweroff")
page_click(p, role = "button", name = "Start " + name, within = tbl)
page_expect(p, role = "row", name = name, exact = False, text = "Running", timeout = 120)
assert_eq(status(name, name)["state"], "running")

# Terminate: the environment goes with the machine.
page_click(p, role = "button", name = "Terminate " + name, within = tbl)
confirm = {"role": "dialog", "name": "Terminate %s?" % name}
page_click(p, role = "button", name = "Terminate", within = confirm)
page_expect(p, role = "row", name = name, exact = False, state = "gone", timeout = 120)
retry(lambda: assert_eq(sorted([x["name"] for x in envs()]), before), timeout = 60, every = 1)
page_close(p)

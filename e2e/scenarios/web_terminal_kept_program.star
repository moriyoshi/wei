describe("A program that runs in the web UI's terminal goes on while the page is away, and the page that comes back sees its output, and the program's window (top) repainted as it is; the terminal's size follows the viewer that attached.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)

t = web_terminal(e, "m", [
    ("expect", "$"),
    ("send", "(sleep 3; echo DONE-$((40+2))) &\n"),
    ("send", "stty size\n"),
    ("expect", "30 100"),
], cols = 100, rows = 30)
id = t["id"]

# Nobody looks while the background job finishes.
sleep(5)
back = web_terminal(e, "m", [("expect", "DONE-42"), ("send", "stty size\n"), ("expect", "20 90")], id = id, cols = 90, rows = 20)
assert_true("stty size" in back["output"], "the earlier screen is repainted: " + back["output"])
web_terminal_end(e, "m", id)

describe("The terminal is a login shell in the machine: it runs commands, follows resizes and reports the shell's exit status.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
up(env["name"])
t = terminal(env["name"], "m", [
    ("send", "echo READY-$((20+22))\n"),
    ("expect", "READY-42"),
    ("send", "stty size\n"),
    ("expect", "24 80"),
    ("resize", 132, 43),
    ("send", "stty size\n"),
    ("expect", "43 132"),
    ("send", "exit 7\n"),
    ("eof",),
], cols = 80, rows = 24)
assert_eq(t["exit_code"], 7)

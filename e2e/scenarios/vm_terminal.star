describe("The terminal of a VM is a login shell: it runs commands, follows resizes and reports the shell's exit status.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm")

env = env_put([vm("vm")])
up(env["name"])
t = terminal(env["name"], "vm", [
    ("send", "echo READY-$((20+22))\n"),
    ("expect", "READY-42"),
    ("send", "stty size\n"),
    ("expect", "24 80"),
    ("resize", 132, 43),
    # The size travels on the control channel, the keys on the data channel, and in a VM the first has one more
    # hop (incusd to the agent over vsock): without a moment a command typed right after can still see the old size.
    ("send", "sleep 1; echo SETTLED-$((1+1))\n"),
    ("expect", "SETTLED-2"),
    ("send", "stty size\n"),
    ("expect", "43 132"),
    ("send", "exit 7\n"),
    ("eof",),
], cols = 80, rows = 24)
assert_eq(t["exit_code"], 7)

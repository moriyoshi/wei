describe("A machine whose agent is older than the daemon's (what a box made by an earlier build has) gets the daemon's agent, running: within a minute after up, after a provisioner that was running when the daemon came, after a restart of the daemon and when a desktop is asked for right after up; and, by the daemon's slow check of the agents it has recorded as current (every two minutes, and after a pass over Incus every 30 s), while a terminal that an AI client opened is open and goes on working: opening a terminal neither upgrades nor waits for it. The old agent is the daemon's own program with a byte added (another hash), restarted so that it is the one that runs.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/mcp.star", "open_terminal", "ready", "run")
load("lib/spec.star", "machine", "shell")

AGENT = "/usr/local/lib/wei/wei-agent"
WITHIN = 60   # seconds the daemon has to make the agent current again, counted from what asked for it
SLOW = 240    # the slow check: it asks the agents every 2 minutes, a pass over Incus comes every 30 s, and a look waits 10 s first

env = env_put([machine("m", provisioners = [shell("slow", "#!/bin/sh\nsleep 25\n", run = "never")])])
e = env["name"]
up(e)
assert_true(status(e, "m")["agent"]["current"])
GOOD = guest_exec(e, "m", "sha256sum " + AGENT)["output"].split(" ")[0]
assert_eq(len(GOOD), 64)

def running_hash():
    """The hash of the program that the agent service runs now (not of the file)."""
    return guest_exec(e, "m", "pid=$(systemctl show -p MainPID --value wei-agent); test \"$pid\" -gt 0 && sha256sum /proc/$pid/exe")["output"].split(" ")[0]

def old_agent_runs():
    """Another program as the installed agent, restarted: the state of a machine made from a box that an earlier build
    packaged, before the daemon has looked at it."""
    guest_exec(e, "m", "set -e; cp %s %s.old; printf x >> %s.old; chmod 755 %s.old; mv %s.old %s; systemctl restart wei-agent" % ((AGENT,) * 6))
    retry(lambda: assert_eq(guest_exec(e, "m", "systemctl is-active wei-agent")["output"].strip(), "active"), timeout = 30)
    assert_ne(running_hash(), GOOD, "the old agent is the one that runs")

def current_within(seconds, what):
    def is_current():
        assert_eq(running_hash(), GOOD, "the agent that runs is the daemon's own")
        assert_true(status(e, "m")["agent"]["current"], "the daemon says the agent is current")
        assert_eq(status(e, "m")["agent"]["update"]["state"], "current", "the update state says current")
    retry(is_current, timeout = seconds, every = 1)
    log("the agent was current after " + what)

# 1. The next up.
old_agent_runs()
up(e)
current_within(WITHIN, "up")
# The swap keeps the previous program, to put back if the new one does not answer.
assert_true("yes" in guest_exec(e, "m", "test -s %s.previous && echo yes" % AGENT)["output"], "the previous agent is kept")

# 2. A provisioner is running when the daemon comes to the machine: the upgrade waits for the job, and happens after it.
old_agent_runs()
op = provision(e, machines = ["m"], only = ["slow"], wait = False)
op_wait(op)
current_within(WITHIN, "the provisioner that was running finished")

# 3. An AI client opens a terminal on a machine with an old agent. Nothing about opening it asks for an upgrade, and the
# upgrade doesn't wait for the terminal or end it: the slow check finds the old agent while the terminal is open, and the
# terminal works before and after.
old_agent_runs()
m = mcp_connect()
t = open_terminal(m, e, "m")
ready(m, t)
assert_true("one" in run(m, t, "echo o''ne"), "the terminal works with the old agent")
current_within(SLOW, "the slow check, with a terminal open")
out = run(m, t, "echo tw''o; echo $$")
assert_true("two" in out, "the same terminal still works after the upgrade: " + out)
mcp_call(m, "terminal_close", {"handle": t})

# 4. The desktop is asked for right after up: no "the guest agent is too old" (409) and no waiting for a minute.
old_agent_runs()
up(e)
s = screen_open(e, "m", "desktop", width = 1024, height = 768)
screen_close(s)
current_within(WITHIN, "up and a desktop")

# 5. A restart of the daemon (an update of it) while the machine runs with an old agent, which the record on the machine
# still says is current: the daemon looks at the agents of the machines that run, a few at a time, without delaying its start.
old_agent_runs()
daemon_restart()
current_within(WITHIN, "a restart of the daemon")

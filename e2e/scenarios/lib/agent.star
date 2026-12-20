# What every distribution's machine must satisfy about the guest agent.

load("lib/spec.star", "machine")

def pick_image(candidates):
    """The first image alias that exists on its server, so that the scenario
    survives a distribution dropping an old release. Skips the scenario, with the
    list it tried, when none exists any more."""
    tried = []
    for c in candidates:
        if incus("image", "info", c, check = False, timeout = 120)["code"] == 0:
            return c
        tried.append(c)
    skip("none of these images exists any more: " + ", ".join(tried))

# Finds the agent's processes from /proc (busybox has no pgrep everywhere) and prints any network socket
# one of them holds, from the inode tables.
SOCKETS = """
pids=$(for p in /proc/[0-9]*; do if tr '\\0' ' ' < $p/cmdline 2>/dev/null | grep -q wei-agent; then echo ${p#/proc/}; fi; done)
[ -n "$pids" ] || { echo NO-AGENT-PROCESS; exit 0; }
echo AGENT-PIDS:$pids
for pid in $pids; do
  for ino in $(ls -l /proc/$pid/fd 2>/dev/null | sed -n 's/.*socket:\\[\\([0-9]*\\)\\].*/\\1/p'); do
    for f in tcp tcp6 udp udp6 raw raw6; do
      awk -v i=$ino -v f=$f 'NR>1 && $10==i {print "NETSOCKET " f " " $2 " state " $4}' /proc/net/$f
    done
  done
done
"""

def check_agent(candidates):
    image = pick_image(candidates)
    log("using image " + image)
    env = env_put([machine("m", box = image)])
    e = env["name"]
    up(e)
    m = status(e, "m")
    assert_eq(m["state"], "running")
    assert_true(m["agent"]["current"], "the agent in " + image + " is the daemon's own")

    out = guest_exec(e, "m", SOCKETS)["output"]
    assert_not_contains(out, "NO-AGENT-PROCESS", "an agent process runs in the guest")
    # The one socket the agent may hold is the resolver's, on the machine's own loopback address 127.0.0.57, port 53 (UDP and TCP): the design
    # ".agents/docs/design/agent-resolver.md" runs it for every machine of an environment that has a zone. /proc/net shows the address as
    # 3900007F:0035. Anything else (another address, another port, a raw socket, a connection) is still a failure.
    others = [l for l in out.splitlines() if l.startswith("NETSOCKET") and "3900007F:0035" not in l]
    assert_eq(others, [], "the agent holds no network socket but the resolver's on 127.0.0.57:53:\n" + out)

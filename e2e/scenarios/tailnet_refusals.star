describe("A machine that can't take part is refused with a reason that names what is in the way, and nothing of the machine is changed: it runs Tailscale itself or has a route into the network's range.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_link_present", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()

def refused(why, setup, undo):
    guest_exec(e, "web", setup)
    tailnet_enable(e, "web", wait = False)
    def said():
        log_text = tailnet_logs()
        assert_true(why in log_text, "the program's log says %r:\n%s" % (why, log_text))
    retry(said, timeout = 40, every = 1)
    assert_true(not guest_link_present(e, "web"), "no interface was made while %s" % why)
    tailnet_disable(e, "web", wait = False)
    guest_exec(e, "web", undo)

# 1. The machine runs Tailscale itself (its socket is there).
refused("already runs Tailscale", "mkdir -p /run/tailscale && touch /run/tailscale/tailscaled.sock", "rm -f /run/tailscale/tailscaled.sock")

# 2. A route into the network's range that is not ours.
refused("overlaps the network's range", "ip link add dummy7 type dummy && ip link set dummy7 up && ip route add 100.64.5.0/24 dev dummy7", "ip link del dummy7")

# (A machine without /dev/net/tun is refused with "this machine has no /dev/net/tun ...": the lab test in the trial covers it; a
# container's device node is a mount that can't be taken away from inside, and this scenario changes nothing in Incus.)

# After all that the machine is as it was: and once nothing is in the way, it can join.
laptop = tn_peer("laptop")
tailnet_enable(e, "web")
assert_true(guest_link_present(e, "web"))
tn_no_leaks()

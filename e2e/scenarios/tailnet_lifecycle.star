describe("A member machine's link survives what happens to its parts: the daemon, the host program and the agent restarted, the machine halted, started and reloaded, a snapshot restored, the control server away and back; and destroying the machine removes its device. The control server learns one device for the machine all along.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web")
node = m["node"]

def reaches():
    """The machine reaches the peer and the peer reaches the machine."""
    guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20)
    tn_ping(laptop, m["ip4"])

def back_within(what, seconds):
    t0 = now()
    retry(reaches, timeout = seconds, every = 1)
    log("%s: traffic is back after %d ms" % (what, int((now() - t0) * 1000)))

def one_device():
    names = [n for n in tailnet_call("nodes")["names"] if n == node]
    assert_eq(len(names), 1, "the control server knows exactly one device named %s: %s" % (node, names))
    assert_eq(tailnet_call("node_addrs", target = node)["ip4"], m["ip4"], "the device keeps its address")

reaches()

# 1. The daemon is restarted (and killed): the machine keeps its interface; the program attaches again.
daemon_restart()
back_within("daemon restarted", 60)
daemon_kill()
back_within("daemon killed", 90)
one_device()

# 2. The host program is restarted (SIGTERM) and killed (SIGKILL): same device, same address.
tailnet_call("program", target = "stop")
tailnet_call("program", target = "start")
back_within("program restarted", 60)
tailnet_call("program", target = "kill")
assert_true(guest_exec(e, "web", "ip link show wei0", check = False)["code"] == 0, "the machine keeps its interface while the program is away")
refused = guest_exec(e, "web", "ping -c 1 -W 5 %s 2>&1; true" % laptop["ip4"], check = False)["output"]
log("while the program is away: " + refused.strip().split("\n")[-1])
tailnet_call("program", target = "start")
back_within("program killed and started", 60)
one_device()

# 3. The agent is replaced (an upgrade restarts it): the interface is made again from what the agent kept.
guest_exec(e, "web", "systemctl restart wei-agent")
back_within("agent restarted", 60)
guest_exec(e, "web", "kill -9 $(pidof wei-agent | cut -d' ' -f1); sleep 1; true", check = False)
back_within("agent killed", 60)

# 4. Halt and start; reload.
halt(e)
assert_eq(tailnet_call("node_online", target = node)["text"] == "online", True)
up(e)
back_within("machine halted and started", 120)
reload(e)
back_within("machine reloaded", 120)
one_device()

# 5. A snapshot, a change, a restore: the link is the one the snapshot had, there is still one device.
snapshot_save(e, "web", "s1")
guest_exec(e, "web", "echo changed > /root/marker")
snapshot_restore(e, "web", "s1")
back_within("snapshot restored", 120)
assert_true(guest_exec(e, "web", "test -e /root/marker", check = False)["code"] != 0, "the snapshot was restored")
one_device()

# 6. The control server is away and back: what is open goes on, nothing is lost.
tailnet_call("control", down = True)
reaches()
guest_exec(e, "web", "ping -c 5 -W 2 %s" % laptop["ip4"], timeout = 30)
tailnet_call("control", down = False)
sleep = guest_exec(e, "web", "sleep 5")
reaches()
one_device()

# 7. Destroyed: the device is gone from the tailnet.
destroy(e)
retry(lambda: assert_true(tailnet_call("node_online", target = node)["text"] != "online", "the device %s is still online after destroy" % node), timeout = 60, every = 2)
tn_no_leaks()

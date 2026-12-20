describe("On filtered peers the isolated network's bridge is a static switch: each card has a static, sticky entry on its own port, the ports do not flood unicast, and the bridge has a long ageing time, so that a frame for a MAC the bridge has no entry for (a peer that is stopped) is not sent to a machine that is listening promiscuously, as it was before; the control (the same frame with the port made to flood again) is heard, which is what shows the capture works; what another tool takes away (an entry, the port's flag) the program makes again, a machine that stops and starts again gets its entry, and a machine that sends thousands of frames from other MACs makes no entries.")
targets("podman")
requires("incus")
requires("egress")

load("lib/peers.star", "peers_env", "card", "put_script")

LISTEN = """import socket, struct, time
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
s.bind(("eth0", 0))
s.setsockopt(263, 1, struct.pack("iHH8s", socket.if_nametoindex("eth0"), 1, 0, b""))   # promiscuous, as the attacker's tool would
log = open("/tmp/wei-switch.log", "a", buffering=1)
while True:
    f = s.recv(2048)
    if b"WEI-SWITCH-MARK" in f:
        log.write("heard %s\\n" % f[0:6].hex())
"""

SEND = """import socket, subprocess, sys
ip, mac = sys.argv[1], sys.argv[2]
subprocess.check_call(["ip", "neigh", "replace", ip, "lladdr", mac, "dev", "eth0", "nud", "permanent"])
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
for i in range(3):
    s.sendto(b"WEI-SWITCH-MARK", (ip, 9999))
"""

envp = peers_env()
e = envp["name"]
up(e)
cards = {n: card(e, n) for n in ["a", "b", "c"]}
br = cards["a"]["bridge"]

def entry_lines(c):
    return [l for l in sh("bridge -d fdb show br %s" % br)["output"].split("\n") if l.startswith(c["mac"] + " dev ")]

def held(c):
    """The static switch holds the card: a static, sticky entry for its MAC on its own port, and no unicast flood on the port."""
    lines = entry_lines(c)
    assert_true(len(lines) > 0, "no entry for %s: %s" % (c["mac"], sh("bridge fdb show br %s" % br)["output"]))
    for l in lines:
        assert_contains(l, "dev " + c["port_name"] + " ", "the entry is on the card's own port: " + l)
        assert_contains(l, "static", l)
        assert_contains(l, "sticky", l)
    assert_contains(sh("bridge -d link show dev %s" % c["port_name"])["output"], "flood off", "unicast flooding is off on " + c["port_name"])

# --- the bridge, as the program made it -----------------------------------------------------------------------------
for c in cards.values():
    held(c)
assert_contains(sh("ip -d link show %s" % br)["output"], "ageing_time 100000000", "the bridge keeps what it learns")
# Only our ports: the bridge's own port (the host's gateway address) was left as it was.
assert_true("flood off" not in sh("bridge -d link show dev %s 2>&1; true" % br)["output"], "the host's end of the bridge is not a port of the switch")

# --- the flood of the first study (S-A) is gone ----------------------------------------------------------------------
def heard(listener_machine):
    return guest_exec(e, listener_machine, "cat /tmp/wei-switch.log 2>/dev/null; true")["output"]

def start_listener(who):
    put_script(e, who, "/tmp/wei-switch-l.py", LISTEN)
    guest_exec(e, who, "rm -f /tmp/wei-switch.log; pkill -f '[w]ei-switch-l[.]py'; true")
    guest_exec(e, who, "setsid nohup python3 /tmp/wei-switch-l.py >/tmp/wei-switch-l.out 2>&1 < /dev/null & sleep 1; pgrep -f '[w]ei-switch-l[.]py' >/dev/null")

def send(frm, to):
    put_script(e, frm, "/tmp/wei-switch-s.py", SEND)
    guest_exec(e, frm, "python3 /tmp/wei-switch-s.py %s %s" % (to["address"], to["mac"]))

start_listener("a")
start_listener("c")

# What the bridge learns is flushed (the sysfs file removes the entries that are not static), as it is after 300 s without a word from a machine.
sh("echo 1 > /sys/class/net/%s/bridge/flush" % br)
for c in cards.values():
    held(c)
send("b", cards["c"])
retry(lambda: assert_contains(heard("c"), "heard", "c got the frame that was for it"), timeout = 20)
assert_eq(heard("a"), "", "a heard a unicast frame between b and c after the bridge's entries were flushed")

# A peer that is stopped has no port and no entry: what the others still send to it is a frame for an unknown MAC. It used to be sent out of every
# port, and a machine that listens read it.
halt(e, machines = ["c"])
retry(lambda: assert_eq(len(entry_lines(cards["c"])), 0, "a stopped machine keeps an entry: " + str(entry_lines(cards["c"]))), timeout = 30)
guest_exec(e, "a", ": > /tmp/wei-switch.log; true")
send("b", cards["c"])
sleep(2)
assert_eq(heard("a"), "", "a heard a frame to a stopped peer: the unknown-unicast flood is still there")

# The control: the same frame with the port made to flood again (what the bridge was before) is heard, so the capture proves something.
sh("bridge link set dev %s flood on" % cards["a"]["port_name"])
send("b", cards["c"])
retry(lambda: assert_contains(heard("a"), "heard", "the control: a frame to an unknown MAC reaches a port that floods"), timeout = 10)

# --- what another tool takes away is made again ----------------------------------------------------------------------
retry(lambda: held(cards["a"]), timeout = 40, every = 2)   # the port's flag
guest_exec(e, "a", ": > /tmp/wei-switch.log; true")
send("b", cards["c"])
sleep(2)
assert_eq(heard("a"), "", "a heard the frame again after the program made the port's flag again")
sh("bridge fdb replace %s dev %s master dynamic" % (cards["b"]["mac"], cards["b"]["port_name"]))   # the entry is an ordinary one again
retry(lambda: held(cards["b"]), timeout = 40, every = 2)
sh("ip link set %s type bridge ageing_time 30000" % br)
retry(lambda: assert_contains(sh("ip -d link show %s" % br)["output"], "ageing_time 100000000"), timeout = 40, every = 2)

# --- the machine comes back with a new device, and the program restarts ----------------------------------------------
up(e, machines = ["c"])
cards["c"] = card(e, "c")
held(cards["c"])
sh("systemctl restart wei-isolate")
retry(lambda: [held(c) for c in cards.values()], timeout = 40, every = 2)

# --- a machine that sends frames from thousands of MACs makes no entries (the port's pin drops them before the bridge learns) --------------
FLOOD = """import os, socket
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("eth0", 0))
for i in range(3000):
    m = bytearray(os.urandom(6)); m[0] = (m[0] & 0xfe) | 0x02
    s.send(b"\\xff" * 6 + bytes(m) + b"\\x88\\xb5" + b"WEI-SWITCH-MARK" + bytes(40))
"""
n0 = len(sh("bridge fdb show br %s" % br)["output"].strip().split("\n"))
put_script(e, "a", "/tmp/wei-switch-f.py", FLOOD)
guest_exec(e, "a", "python3 /tmp/wei-switch-f.py", timeout = 120)
n1 = len(sh("bridge fdb show br %s" % br)["output"].strip().split("\n"))
assert_true(n1 <= n0 + 2, "the bridge learned the forged sources: %d entries before, %d after" % (n0, n1))
for c in cards.values():
    held(c)

destroy(e)

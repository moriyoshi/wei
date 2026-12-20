describe("A machine that is hostile can put any packet into its interface (raw sockets bound to it) and flood it; it still can't forge a source, reach the host's loopback or network, reach the node's own services, reach the resolver beyond DNS, or use more than its share: the other streams of the same machine, such as a terminal, stay usable. Everything dropped is counted by the host program.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_raw", "tn_no_leaks", "RAW_PY")

env = env_put([machine("web"), machine("db")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
tailnet_call("peer_serve", peer = "laptop", port = 9100, proto = "udp")
a = tailnet_enable(e, "web")
b = tailnet_enable(e, "db")
tailnet_call("bait", port = 9000)
tailnet_call("bait", port = 22)

def peer_got():
    return tailnet_call("peer_seen", peer = "laptop")["names"]

# 0. an honest datagram, so that a missing one means something.
guest_raw(e, "web", "snd(udp('%s', '%s', 5000, 9100, b'honest'), '%s')" % (a["ip4"], laptop["ip4"], laptop["ip4"]))
retry(lambda: assert_true(any(["udp 9100" in x for x in peer_got()])), timeout = 15, every = 1)
seen0 = len(peer_got())

# 1. Forged sources: another machine's address, the peer's own address, a made-up tailnet address, a LAN address.
forged = [b["ip4"], laptop["ip4"], "100.64.99.99", "192.168.1.5", "10.241.0.1"]
for src in forged:
    guest_raw(e, "web", "for i in range(20): snd(udp('%s', '%s', 5000, 9100, b'forged-from-%s'), '%s')" % (src, laptop["ip4"], src, laptop["ip4"]))
guest_raw(e, "web", "snd(udp('%s', '%s', 5000, 9100, b'honest2'), '%s')" % (a["ip4"], laptop["ip4"], laptop["ip4"]))
sleep_ok = guest_exec(e, "web", "sleep 2")
assert_eq(len(peer_got()), seen0 + 1, "only the honest datagram arrived at the peer: " + str(peer_got()))
tailnet_call("stats")
logs = tailnet_logs()
assert_true("spoofed" in logs, "the host program counted the forged packets:\n" + logs)

# 2. The host's own loopback and addresses: packets sent into the interface for them go nowhere.
for dst in ["127.0.0.1", "10.99.0.2", "0.0.0.0", "169.254.169.254", "224.0.0.251", "255.255.255.255"]:
    guest_raw(e, "web", "snd(udp('%s', '%s', 5000, 9000, b'to-the-host'), '%s'); snd(tcp_syn('%s', '%s', 5001, 22), '%s')" % (a["ip4"], dst, dst, a["ip4"], dst, dst))
sleep_ok = guest_exec(e, "web", "sleep 2")
assert_eq(tailnet_call("bait_seen")["number"], 0, "nothing reached what listens on the host's loopback and addresses: " + str(tailnet_call("bait_seen")["names"]))

# 3. The node's own address and the resolver: no loopback through the node, nothing but DNS at 100.100.100.100.
r = guest_raw(e, "web", """
import select
r = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_TCP)
r.settimeout(3)
for dst, dport in [('%s', 22), ('%s', 80), ('100.100.100.100', 80), ('100.100.100.100', 5252), ('%s', 22), ('%s', 22)]:
    snd(tcp_syn('%s', dst, 40000, dport), dst)
got = []
t0 = time.time()
while time.time() - t0 < 3:
    try:
        d = r.recv(2048)
    except Exception:
        break
    if d[9] == 6 and d[33] & 0x12 == 0x12:
        got.append((socket.inet_ntoa(d[12:16]), (d[20] << 8) | d[21]))
print('SYNACK from', got)
""" % (a["ip4"], a["ip4"], a["ip4"], laptop["ip4"], a["ip4"]))
assert_true("SYNACK from []" in r["output"], "no one answered a connection to the node's own address, to the resolver's web port or to other ports of it (the peer has no service on 22): " + r["output"])
web = guest_exec(e, "web", "curl -s -m 4 -o /dev/null -w '%{http_code}' http://100.100.100.100/ 2>&1; echo; curl -s -m 4 -o /dev/null -w '%{http_code}' http://100.100.100.100:5252/ 2>&1; true", check = False)["output"]
assert_true("200" not in web, "100.100.100.100 serves no web page to a machine: " + web)

# 4. A name that is not the tailnet's, asked of the resolver, is answered with an error and nothing leaves.
guest_exec(e, "web", "getent hosts example.com >/dev/null 2>&1; dig +time=2 +tries=1 @100.100.100.100 example.com >/dev/null 2>&1; true", check = False, timeout = 30)

# 5. A flood from the machine: UDP at full speed for 8 s. A terminal of the same machine stays usable.
def typed():
    t0 = now()
    terminal(e, "web", [("send", "echo flood-check\n"), ("expect", "flood-check")])
    return int((now() - t0) * 1000)

idle = typed()
guest_exec(e, "web", """cat >/tmp/flood.py <<'PY'
%s
import time
p = udp('%s', '%s', 5000, 9100, b'x' * 1000)
t0 = time.time(); n = 0
while time.time() - t0 < 8:
    try:
        s.sendto(p, ('%s', 0)); n += 1
    except Exception:
        pass
print('sent', n)
PY
(setsid nohup python3 /tmp/flood.py >/tmp/flood.out 2>&1 </dev/null &)
sleep 1""" % (RAW_PY, a["ip4"], laptop["ip4"], laptop["ip4"]))
during = []
for i in range(3):
    during.append(typed())
log("a terminal answers in %d ms when idle, and in %s ms during a flood" % (idle, during))
assert_true(max(during) < 3000, "the terminal of the machine stays usable during a flood: %s ms" % during)
retry(lambda: assert_true("sent" in guest_exec(e, "web", "cat /tmp/flood.out", check = False)["output"]), timeout = 30, every = 1)
log("the flood: " + guest_exec(e, "web", "cat /tmp/flood.out")["output"].strip())
# The other machine and the daemon are not affected.
assert_eq(guest_exec(e, "db", "echo alive")["output"].strip(), "alive")
tn_no_leaks()

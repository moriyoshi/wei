describe("On routed peers (peer_network routed, opt-in) the cards are isolated ports (security.port_isolation, the kernel's isolated flag) and each machine has a /32 address, an on-link route to the host and the way to its peers' network through it: no frame of one machine reaches another (broadcast and multicast are heard by none, an ARP request for a peer is not answered, where on filtered peers all of them are: the control), the machines still reach each other by address and by name through the host, and the packets that cross are counted in the host's forward chain; the host's forwarding is on for the bridge only (the global switch and the defaults are as they were), is put back when something turns it off, and a list that names pairs (the helper's own data model, spoken to directly) lets through those pairs and no others.")
targets("podman")
requires("incus")
requires("egress")

load("lib/peers.star", "peers_env", "card", "put_script", "check_services")
load("lib/egress.star", "zone_of")
load("lib/guest.star", "guest_http_get")

MARK = "WEI-ROUTED-MARK"

# What a machine does that a segment would carry to everybody: broadcasts and multicasts of ordinary IPv4 (what filtered peers let through),
# from its own address, out of its own card.
SEND = """import socket, sys, time
n = int(sys.argv[1])
b = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
b.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
b.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b"eth0")
m = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
m.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b"eth0")
m.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_TTL, 1)
for i in range(n):
    b.sendto(b"@@MARK@@", ("255.255.255.255", 7777))
    m.sendto(b"@@MARK@@", ("224.0.0.251", 5353))
    time.sleep(0.02)
"""

# An ARP request of a for b's address, from a's own MAC and address (a frame that filtered peers let through): does b answer?
ARP = """import socket, struct, sys, time
a_mac, a_ip, b_ip, b_mac = sys.argv[1:5]
def mac(s): return bytes.fromhex(s.replace(":", ""))
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
s.bind(("eth0", 0))
s.settimeout(0.5)
req = mac("ff:ff:ff:ff:ff:ff") + mac(a_mac) + b"\\x08\\x06" + struct.pack("!HHBBH", 1, 0x0800, 6, 4, 1) + mac(a_mac) + socket.inet_aton(a_ip) + bytes(6) + socket.inet_aton(b_ip)
end = time.time() + 4
last = 0
got = False
while time.time() < end and not got:
    if time.time() - last > 1:
        s.send(req)
        last = time.time()
    try:
        f = s.recv(2048)
    except socket.timeout:
        continue
    if f[12:14] == b"\\x08\\x06" and f[20:22] == b"\\x00\\x02" and f[22:28] == mac(b_mac):
        got = True
print("reply" if got else "none")
"""

SINK = """import socket
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 5201))
s.listen(1)
c, _ = s.accept()
n = 0
while True:
    d = c.recv(1 << 20)
    if not d:
        break
    n += len(d)
c.sendall(str(n).encode())
"""

PUSH = """import socket, sys, time
host, mib = sys.argv[1], int(sys.argv[2])
s = socket.create_connection((host, 5201))
chunk = bytes(1 << 20)
t = time.time()
for i in range(mib):
    s.sendall(chunk)
s.shutdown(socket.SHUT_WR)
got = int(s.recv(64).decode())
dt = time.time() - t
print("%d MiB in %.2f s: %.0f MiB/s" % (got >> 20, dt, got / dt / (1 << 20)))
"""

HELPER = """import json, socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect("/run/wei-isolate/isolate.sock")
s.sendall((sys.argv[1] + "\\n").encode())
print(s.makefile().readline().strip())
"""

def sysctl(name):
    return sh("cat /proc/sys/net/ipv4/" + name)["output"].strip()

def stat(port, which):
    return int(sh("cat /sys/class/net/%s/statistics/%s" % (port, which))["output"].strip())

def helper(req):
    """Speaks to the host's firewall program as the daemon does, and returns what it says."""
    r = json.decode(sh("python3 /tmp/wei-helper.py '%s'" % json.encode(req))["output"].strip())
    return r

def forwarded(br):
    """How many packets the rule of the peers (every peer to every port) in the forward chain has counted."""
    out = sh("""nft list chain inet wei_isolate forward | awk '/@peers_/ {for (i = 1; i <= NF; i++) if ($i == "packets") {print $(i + 1); exit}}'""")["output"].strip()
    return int(out) if out != "" else -1

def blocked(e, who, host, port):
    """One try to connect from a machine (no retry): 'open' or 'blocked'."""
    r = guest_exec(e, who, "timeout 4 bash -c 'exec 3<>/dev/tcp/%s/%d' 2>/dev/null && echo open || echo blocked" % (host, port))["output"].strip()
    return r

def measure(e, cards):
    """What a segment would carry and routed peers do not: the broadcasts and multicasts of a at the port of c, and an ARP request of a for b.
    Returns {'sent': frames a sent, 'heard_by_c': frames c's port was given, 'arp': 'reply' or 'none'}."""
    put_script(e, "a", "/tmp/wei-routed-send.py", SEND.replace("@@MARK@@", MARK))
    put_script(e, "a", "/tmp/wei-routed-arp.py", ARP)
    sleep(2)
    a_rx0, c_tx0 = stat(cards["a"]["port_name"], "rx_packets"), stat(cards["c"]["port_name"], "tx_packets")
    guest_exec(e, "a", "python3 /tmp/wei-routed-send.py 200", timeout = 120)
    sleep(1)
    a_rx1, c_tx1 = stat(cards["a"]["port_name"], "rx_packets"), stat(cards["c"]["port_name"], "tx_packets")
    arp = guest_exec(e, "a", "python3 /tmp/wei-routed-arp.py %s %s %s %s" % (cards["a"]["mac"], cards["a"]["address"], cards["b"]["address"], cards["b"]["mac"]), timeout = 60)["output"].strip()
    return {"sent": a_rx1 - a_rx0, "heard_by_c": c_tx1 - c_tx0, "arp": arp}

def throughput(e, cards, label):
    put_script(e, "b", "/tmp/wei-routed-sink.py", SINK)
    put_script(e, "a", "/tmp/wei-routed-push.py", PUSH)
    guest_exec(e, "b", "pkill -f '[w]ei-routed-sink[.]py'; true")
    guest_exec(e, "b", "setsid nohup python3 /tmp/wei-routed-sink.py >/tmp/wei-routed-sink.out 2>&1 < /dev/null & sleep 1; pgrep -f '[w]ei-routed-sink[.]py' >/dev/null")
    out = guest_exec(e, "a", "python3 /tmp/wei-routed-push.py %s 512" % cards["b"]["address"], timeout = 300)["output"].strip()
    log("throughput, a to b, %s: %s" % (label, out))

# --- before: what the host's forwarding is -----------------------------------------------------------------------
sh("cat > /tmp/wei-helper.py <<'WEI_EOF'\n%s\nWEI_EOF" % HELPER)
before = {n: sysctl(n) for n in ["ip_forward", "conf/all/forwarding", "conf/default/forwarding"]}

envp = peers_env("routed")
e = envp["name"]
up(e)
cards = {n: card(e, n) for n in ["a", "b", "c"]}
br = cards["a"]["bridge"]

# --- the cards: isolated ports, held as filtered ones are -----------------------------------------------------------
for n, c in cards.items():
    assert_eq(c["level"], "routed", n)
    assert_matches(c["port"], "^wp[0-9a-f]{10}$", n + ": the card has a name of its own for the host's end")
    inst = incus_query("/1.0/instances/" + instance(e, n))
    assert_eq(inst["devices"]["provision-iso0"].get("security.port_isolation"), "true", n + ": the card asks Incus for an isolated port")
    link = sh("bridge -d link show dev %s" % c["port_name"])["output"]
    assert_contains(link, "isolated on", n + ": the kernel's flag is on the port: " + link)
    assert_contains(link, "flood off", n + ": the port is held as filtered ports are")
ports = sh("nft list table netdev wei_ports")["output"]
for c in cards.values():
    assert_contains(ports, "chain " + c["port"], "a chain for the port, as for filtered peers")
# The bridge's own port (the host) is not isolated: it is what the machines reach, and the host routes from it.
assert_true("isolated on" not in sh("bridge -d link show dev %s 2>&1; true" % br)["output"], "the host's end of the bridge is not isolated")

# --- the host: forwarding on for this bridge, and for nothing else ----------------------------------------------------
assert_eq(sysctl("conf/%s/forwarding" % br), "1", "the bridge forwards")
for n in before:
    assert_eq(sysctl(n), before[n], "the host's %s was not touched" % n)
table = sh("nft list table inet wei_isolate")["output"]
assert_contains(table, "set peers_" + br, "the set of the machines' addresses")
for c in cards.values():
    assert_contains(table, c["address"], "the address of a machine is in the set")

# --- the guests: a /32, a route to the host, the way to the peers through it ------------------------------------------------
for n, c in cards.items():
    gw = c["address"].rsplit(".", 1)[0] + ".1"
    net = c["address"].rsplit(".", 1)[0] + ".0/24"
    addr = guest_exec(e, n, "ip -4 -o addr show dev eth0")["output"]
    assert_contains(addr, c["address"] + "/32", n + ": the address is a /32: " + addr)
    routes = guest_exec(e, n, "ip -4 route show dev eth0")["output"]
    assert_contains(routes, gw + " proto static scope link", n + ": the host is on-link: " + routes)
    assert_contains(routes, net + " via " + gw + " proto static", n + ": the peers' network is through the host: " + routes)
    assert_true("default" not in routes, n + ": no way out was asked for: " + routes)

# --- the machines still reach each other, through the host ------------------------------------------------------------------------
n0 = forwarded(br)
assert_true(n0 >= 0, "the forward chain has the rule of the peers: " + sh("nft list chain inet wei_isolate forward")["output"])
check_services(e)
zone = zone_of(e)
for who, target in [("a", "b"), ("a", "c"), ("c", "b")]:
    r = resolver_dns(e, who, target + "." + zone)
    assert_eq((r["rcode"], r["answers"]), ("NOERROR", [cards[target]["address"]]), "%s resolves %s through the agent: %s" % (who, target, str(r)))
n1 = forwarded(br)
assert_true(n1 > n0, "the packets between the machines were routed by the host, and counted: %d -> %d" % (n0, n1))
# The route of a to b is through the host: its neighbour is the host's, not b's.
guest_exec(e, "a", "ping -c1 -W2 %s >/dev/null; true" % cards["b"]["address"])
neigh = guest_exec(e, "a", "ip neigh show dev eth0")["output"]
assert_true(cards["b"]["mac"] not in neigh, "a never learned b's MAC: " + neigh)

# --- no frame goes from one machine to another -------------------------------------------------------------------------------
got = measure(e, cards)
log("routed peers:", got)
assert_true(got["sent"] >= 380, "a sent its frames (the host's port saw them): %s" % str(got))
assert_true(got["heard_by_c"] < 10, "no broadcast or multicast of a reached c: %s" % str(got))
assert_eq(got["arp"], "none", "b does not answer a's ARP request: %s" % str(got))
throughput(e, cards, "routed")

# --- the host's forwarding comes back when something turns it off ------------------------------------------------------------------
sh("sysctl -w net.ipv4.conf.%s.forwarding=0" % br)
retry(lambda: assert_eq(sysctl("conf/%s/forwarding" % br), "1"), timeout = 90, every = 2)
check_services(e)
# A restart of the program turns it on again from what it kept, with no machine asking.
sh("sysctl -w net.ipv4.conf.%s.forwarding=0; systemctl restart wei-isolate" % br)
retry(lambda: assert_eq(sysctl("conf/%s/forwarding" % br), "1"), timeout = 60, every = 2)
retry(lambda: assert_contains(sh("nft list table inet wei_isolate")["output"], "set peers_" + br), timeout = 30)
for n in before:
    assert_eq(sysctl(n), before[n], "the host's %s was not touched by any of it" % n)
check_services(e)

# --- the table that was taken away is made again, with the rules of the peers ----------------------------------------------------------
sh("nft delete table inet wei_isolate")
retry(lambda: assert_contains(sh("nft list table inet wei_isolate")["output"], "set peers_" + br), timeout = 40, every = 2)
check_services(e)

# --- the data model of the rules between peers: names of ports and their ports, spoken to the program directly (the daemon's rules are in isolate_peers_rules) ---------------
a, b, c = cards["a"], cards["b"], cards["c"]
r = helper({"op": "routed", "bridge": br, "routed": {"only": True, "rules": [{"id": "pr_0000a001", "action": "allow", "from": a["port_name"], "to": b["port_name"], "proto": "tcp", "ports": [{"from": 8080}]}]}})
assert_true(r["ok"], str(r))
assert_contains(guest_http_get(e, "a", b["address"], 8080), "hello-from-b", "the pair that is let through works")
assert_eq(blocked(e, "a", c["address"], 8081), "blocked", "a pair that is not in the list is not let through (a to c)")
assert_eq(blocked(e, "b", c["address"], 8081), "blocked", "nor b to c")
assert_eq(blocked(e, "c", b["address"], 8080), "blocked", "nor the other way round, c to b")
r = helper({"op": "routed", "bridge": br, "routed": {"only": True}})
assert_true(r["ok"], str(r))
assert_eq(blocked(e, "a", b["address"], 8080), "blocked", "an empty list lets nothing through")
r = helper({"op": "routed", "bridge": br, "routed": {}})
assert_true(r["ok"], str(r))
check_services(e)
r = helper({"op": "routed", "bridge": br, "routed": {"only": True, "rules": [{"id": "pr_0000a002", "action": "allow", "from": "10.99.99.2", "to": "x"}]}})
assert_true(not r["ok"], "a rule that names no port of the network (an address, a name that is not a port's) is refused: " + str(r))

# --- a machine that stops and starts again is held again ------------------------------------------------------------------------------------------
# (the daemon lists the ports of the machines it has, running or not: the address of a stopped machine stays in the set, so that it is let through when it is back)
halt(e, machines = ["b"])
assert_contains(sh("nft list set inet wei_isolate peers_%s" % br)["output"], cards["b"]["address"], "the stopped machine's address is still listed")
up(e, machines = ["b"])
cards["b"] = card(e, "b")
assert_contains(sh("bridge -d link show dev %s" % cards["b"]["port_name"])["output"], "isolated on", "the port of a started machine is isolated")
check_services(e)

# --- destroy takes it all away -----------------------------------------------------------------------------------------------------------------
destroy(e)
retry(lambda: assert_true("peers_" not in sh("nft list ruleset")["output"], "nothing of the environment is left in the host's tables"), timeout = 30)
for n in before:
    assert_eq(sysctl(n), before[n], "after the environment the host's %s is what it was" % n)

# --- the control: the same frames on filtered peers are heard, and the ARP request is answered ----------------------------------------------------
envf = peers_env("filtered")
f = envf["name"]
up(f)
fcards = {n: card(f, n) for n in ["a", "b", "c"]}
assert_eq(fcards["a"]["level"], "filtered")
assert_true("isolated on" not in sh("bridge -d link show dev %s" % fcards["a"]["port_name"])["output"], "filtered ports are not isolated")
assert_true("peers_" not in sh("nft list ruleset")["output"], "filtered peers have no routing rules")
got = measure(f, fcards)
log("filtered peers (the control):", got)
assert_true(got["sent"] >= 380, "the control sent its frames: %s" % str(got))
assert_true(got["heard_by_c"] > 100, "on a segment c hears a's broadcasts and multicasts, which is what shows the measure sees them: %s" % str(got))
assert_eq(got["arp"], "reply", "on a segment b answers: %s" % str(got))
throughput(f, fcards, "filtered")
destroy(f)

describe("What a hostile machine on a restricted routed network can do to the rules between its peers (it is a person's rule, not the guest's word, that decides): a packet with another machine's source address does not use that machine's allow rule (the rule follows the port the packet came in by), a TCP packet that belongs to no connection (a bare ACK, the first fragment's missing rest) to a port that no rule allows is not delivered, a scan of thousands of ports reaches no port but the allowed one and the allowed port still serves, and the drops are counted. The control: the same raw packets with the machine's own address to the allowed port are delivered, so that the sniffer is known to see.")
targets("podman")
requires("incus")
requires("egress")
requires("daemon-control")

load("lib/peers.star", "peers_env", "card", "put_script")
load("lib/guest.star", "guest_http_get")
load("lib/egress.star", "egress_log")

# The sniffer on b: every IPv4 TCP packet that arrives, as "src dst dport flags" lines (the packets that are delivered to b's port, seen at the guest's own interface).
SNIFF = """import socket, struct, time
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 64 * 1024 * 1024)
s.bind(("eth0", 0))
log = open("/tmp/wei-hostile-sniff.log", "a", buffering=1)
while True:
    f = s.recv(4096)
    if len(f) < 54 or f[12:14] != b"\\x08\\x00" or f[23] != 6:
        continue
    ihl = (f[14] & 15) * 4
    frag = struct.unpack("!H", f[20:22])[0] & 0x1fff
    src, dst = socket.inet_ntoa(f[26:30]), socket.inet_ntoa(f[30:34])
    if frag:
        log.write("frag %s %s %d\\n" % (src, dst, frag))
        continue
    dport, flags = struct.unpack("!H", f[14 + ihl + 2:14 + ihl + 4])[0], f[14 + ihl + 13]
    log.write("tcp %s %s %d %02x\\n" % (src, dst, dport, flags))
"""

# What the hostile machines send: raw TCP packets with the source address they are given.
SEND = """import socket, struct, sys, time
def cs(b):
    if len(b) % 2: b += b"\\0"
    t = sum(struct.unpack("!%dH" % (len(b) // 2), b))
    while t >> 16: t = (t & 0xffff) + (t >> 16)
    return (~t) & 0xffff
def pkt(src, dst, sport, dport, flags, frag = 0):
    tcp = struct.pack("!HHIIBBHHH", sport, dport, 1000, 1000, 5 << 4, flags, 1024, 0, 0)
    ph = socket.inet_aton(src) + socket.inet_aton(dst) + struct.pack("!BBH", 0, 6, len(tcp))
    tcp = tcp[:16] + struct.pack("!H", cs(ph + tcp)) + tcp[18:]
    if frag:
        tcp = bytes(range(32))
    h = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 20 + len(tcp), 4242, frag, 64, 6, 0, socket.inet_aton(src), socket.inet_aton(dst))
    h = h[:10] + struct.pack("!H", cs(h)) + h[12:]
    return h + tcp
src, dst, what = sys.argv[1], sys.argv[2], sys.argv[3]
s = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_RAW)
s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
if what == "syn8080":
    for i in range(5): s.sendto(pkt(src, dst, 40000 + i, 8080, 0x02), (dst, 0))
elif what == "ack5433":
    for i in range(5): s.sendto(pkt(src, dst, 41000 + i, 5433, 0x10), (dst, 0))
elif what == "fragment":
    for i in range(5): s.sendto(pkt(src, dst, 0, 0, 0, frag = 64 + i), (dst, 0))
elif what == "scan":
    for p in range(1, 4001):
        if p != 8080: s.sendto(pkt(src, dst, 42000, p, 0x02), (dst, 0))
time.sleep(0.5)
"""

def peers(e):
    return api_request("GET", "/environments/%s/peers" % e)["json"]["metadata"]

def seen(e, pattern):
    out = guest_exec(e, "b", "grep -c -E '%s' /tmp/wei-hostile-sniff.log; true" % pattern)["output"].strip()
    return int(out or "0")

envp = peers_env("routed")
e = envp["name"]
up(e)
a, b, c = card(e, "a"), card(e, "b"), card(e, "c")
put_script(e, "b", "/tmp/wei-hostile-sniff.py", SNIFF)
for who in ["a", "c"]:
    put_script(e, who, "/tmp/wei-hostile-send.py", SEND)
guest_exec(e, "b", "rm -f /tmp/wei-hostile-sniff.log; (setsid nohup python3 /tmp/wei-hostile-sniff.py >/dev/null 2>&1 < /dev/null &); sleep 1")

# restricted, one rule: a to b:8080
assert_eq(api_request("POST", "/environments/%s/peers/rules" % e, body = {"from": "a", "to": "b", "ports": [{"from": 8080}]})["status"], 200)
assert_eq(api_request("PUT", "/environments/%s/peers/mode" % e, body = {"mode": "restricted"})["status"], 200)
assert_contains(guest_http_get(e, "a", b["address"], 8080), "hello-from-b", "the allowed pair works")

def send(who, src, what):
    guest_exec(e, who, "python3 /tmp/wei-hostile-send.py %s %s %s" % (src, b["address"], what), timeout = 120)
    sleep(1)

# The control: a's own packets to the allowed port are delivered (the sniffer sees raw packets that carry no connection).
before = seen(e, "^tcp %s %s 8080 02" % (a["address"], b["address"]))
send("a", a["address"], "syn8080")
assert_true(seen(e, "^tcp %s %s 8080 02" % (a["address"], b["address"])) >= before + 5, "the control: a's raw SYNs to b:8080 arrive")

# c has no rule: its packet with a's source address does not borrow a's rule (the rule is for the port the packet comes in by).
send("c", a["address"], "syn8080")
assert_eq(seen(e, "^tcp %s %s 8080 02" % (a["address"], b["address"])), before + 5, "c's SYNs with a's address were not delivered (only the control's 5)")
send("c", c["address"], "syn8080")
assert_eq(seen(e, "^tcp %s %s 8080" % (c["address"], b["address"])), 0, "c's own SYNs to b:8080 are not delivered either")

# A packet that belongs to no connection, to a port that no rule allows: conntrack's loose pick-up makes an entry of it, and it is `new`, not `established`.
send("a", a["address"], "ack5433")
assert_eq(seen(e, "^tcp .* 5433 "), 0, "a bare ACK to b:5433 (no rule) is not delivered")
send("a", a["address"], "fragment")
assert_eq(seen(e, "^frag "), 0, "non-first fragments with no first fragment are not delivered")

# A scan of 4000 ports from a, and from c (which has no rule at all): nothing but the allowed port is reached, the allowed port still serves, the drops are counted.
d0 = peers(e)["drops"]["packets"]
send("a", a["address"], "scan")
send("c", c["address"], "scan")
other = guest_exec(e, "b", "grep -E '^tcp %s %s ' /tmp/wei-hostile-sniff.log | grep -v -E ' 8080 ' | wc -l; true" % (a["address"], b["address"]))["output"].strip()
assert_eq(other, "0", "the scan of a reached no port but 8080")
assert_eq(seen(e, "^tcp %s " % c["address"]), 0, "nothing of c reached b")
d1 = peers(e)["drops"]["packets"]
assert_true(d1 - d0 >= 7000, "the drops of 8000 scan packets are counted: %d -> %d" % (d0, d1))
assert_contains(guest_http_get(e, "a", b["address"], 8080), "hello-from-b", "the allowed port serves after the scan")
# What was denied is a list that is bounded: a scan of 4000 ports from two machines is listed at the rate the host allows (a limit per second) and no more than the
# list holds, whatever the counter says; the guest's packets are never read, only the host's own list.
dl = api_request("GET", "/environments/%s/peers/denied" % e)["json"]["metadata"]
n = len(dl["entries"])
assert_true(n > 0 and n <= 1280, "the denied list is bounded: %d entries" % n)
assert_true(dl["dropped"] >= 7000, "and the exact count is the bridge's: %d" % dl["dropped"])
assert_true(len([x for x in dl["entries"] if x["from"] not in ("a", "c") or x["to"] != "b"]) == 0, "every entry names two machines of the environment: " + str(dl["entries"][:3]))
assert_true(len(egress_log(e, "peer_deny")) <= 1280 * 2, "and so is what is written to the audit")
count = sh("cat /proc/sys/net/netfilter/nf_conntrack_count 2>/dev/null || echo unknown")["output"].strip()
log("conntrack entries on the host after the scan (an observation, not asserted):", count)
destroy(e)

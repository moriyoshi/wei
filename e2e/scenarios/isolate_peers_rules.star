describe("Rules between the machines of an environment on routed peers (wei peers, /environments/{env}/peers): open by default (the control: every pair connects, and ping), restricted lets nothing through (ping included; names still resolve), an allow rule lets one machine reach one port of one other and nothing else, a deny rule beats an allow rule, udp (a large datagram too) and icmp are rules of their own, removing a rule cuts a connection that was running (the control: the bytes were arriving), the counters move on the rule that matched and on the drop at the end, a machine made again under its name is in the same rules, the rules survive a restart of the host's firewall program, a deleted table (the rules come back) and a restart of the daemon, the restricted mark on the environment's network keeps a lost store restricted, and opening it again lets everything through and takes the mark away.")
targets("podman")
requires("incus")
requires("egress")
requires("daemon-control")

load("lib/peers.star", "peers_env", "card", "put_script", "check_services")
load("lib/egress.star", "zone_of", "egress_log")
load("lib/guest.star", "guest_http_get")

# A UDP echo on b, and a client on a that sends one datagram of the size it is given and says whether the echo came back.
UDP_ECHO = """import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 9000))
while True:
    d, a = s.recvfrom(65535)
    s.sendto(d, a)
"""

UDP_CLIENT = """import socket, sys
host, size = sys.argv[1], int(sys.argv[2])
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(3)
data = bytes(range(256)) * (size // 256 + 1)
data = data[:size]
s.sendto(data, (host, 9000))
try:
    d, _ = s.recvfrom(65535)
    print("echo" if d == data else "wrong")
except socket.timeout:
    print("none")
"""

# A stream from a to b that goes on until it is stopped: b counts what arrives in a file, which is what is looked at (a sender whose packets are
# dropped is not told: it waits).
SINK = """import socket, time, threading
n = [0]
def writer():
    while True:
        open("/tmp/wei-rules-rx", "w").write(str(n[0]))
        time.sleep(0.2)
threading.Thread(target=writer, daemon=True).start()
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 5201))
s.listen(1)
c, _ = s.accept()
while True:
    d = c.recv(1 << 16)
    if not d:
        break
    n[0] += len(d)
"""

PUSH = """import socket, sys, time
s = socket.create_connection((sys.argv[1], 5201))
chunk = bytes(1 << 12)
while True:
    s.sendall(chunk)
    time.sleep(0.01)
"""

def peers(e):
    r = api_request("GET", "/environments/%s/peers" % e)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def add_rule(e, body, status = 200):
    r = api_request("POST", "/environments/%s/peers/rules" % e, body = body)
    assert_eq(r["status"], status, str(body) + ": " + str(r["json"]))
    return r["json"]["metadata"]

def del_rule(e, rid):
    r = api_request("DELETE", "/environments/%s/peers/rules/%s" % (e, rid))
    assert_eq(r["status"], 200, str(r["json"]))

def set_mode(e, mode):
    r = api_request("PUT", "/environments/%s/peers/mode" % e, body = {"mode": mode})
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def tcp(e, who, host, port):
    """One try to connect from a machine (no retry): 'open' or 'blocked'."""
    return guest_exec(e, who, "timeout 4 bash -c 'exec 3<>/dev/tcp/%s/%d' 2>/dev/null && echo open || echo blocked" % (host, port))["output"].strip()

def tcp_try(e, who, host, port):
    """One try to connect, with what the client says and how long it took in milliseconds: a denied port that answers with a reset is 'Connection refused' at once,
    where a dropped packet is a wait for the timeout."""
    out = guest_exec(e, who, "s=$(date +%%s%%N); timeout 6 bash -c 'exec 3<>/dev/tcp/%s/%d' 2>&1; echo rc=$? ms=$(( ($(date +%%s%%N)-s)/1000000 ))" % (host, port))["output"]
    rc = int(out.split("rc=")[1].split()[0])
    ms = int(out.split("ms=")[1].split()[0])
    return {"rc": rc, "ms": ms, "text": out}

def denied(e):
    r = api_request("GET", "/environments/%s/peers/denied" % e)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def denied_tuple(d, src, dst, proto, port):
    for x in d["entries"]:
        if (x["from"], x["to"], x["proto"], x.get("port", 0)) == (src, dst, proto, port):
            return x
    return None

def ping(e, who, host):
    return guest_exec(e, who, "ping -c2 -W1 %s >/dev/null 2>&1 && echo up || echo down" % host)["output"].strip()

def udp(e, who, host, size):
    return guest_exec(e, who, "python3 /tmp/wei-rules-udp.py %s %d" % (host, size), timeout = 30)["output"].strip()

def serve(e, who, port, text):
    guest_exec(e, who, "mkdir -p /tmp/srv%d && echo %s > /tmp/srv%d/index.html && (setsid nohup python3 -m http.server %d --bind 0.0.0.0 --directory /tmp/srv%d >/dev/null 2>&1 < /dev/null &) ; sleep 1" % (port, text, port, port, port))

def rx(e):
    return int(guest_exec(e, "b", "cat /tmp/wei-rules-rx")["output"].strip() or "0")

def hits(e, rid):
    for r in peers(e)["rules"]:
        if r["id"] == rid:
            return r["hits"]
    fail("no rule " + rid)

envp = peers_env("routed")
e = envp["name"]
up(e)
cards = {n: card(e, n) for n in ["a", "b", "c"]}
br = cards["a"]["bridge"]
a, b, c = cards["a"], cards["b"], cards["c"]
zone = zone_of(e)

# More to connect to than peers_env serves: every machine has 8080 (a and c are added here; b has it), and b has 5433 too.
serve(e, "a", 8080, "hello-from-a")
serve(e, "c", 8080, "hello-from-c8080")
serve(e, "b", 5433, "hello-from-b5433")
put_script(e, "b", "/tmp/wei-rules-echo.py", UDP_ECHO)
put_script(e, "a", "/tmp/wei-rules-udp.py", UDP_CLIENT)
put_script(e, "b", "/tmp/wei-rules-sink.py", SINK)
put_script(e, "a", "/tmp/wei-rules-push.py", PUSH)
guest_exec(e, "b", "(setsid nohup python3 /tmp/wei-rules-echo.py >/dev/null 2>&1 < /dev/null &); sleep 1")

# --- the control: open, which is what routed peers were before there were rules -----------------------------------------------------------
pol = peers(e)
assert_eq((pol["mode"], pol["mode_source"], pol["state"]), ("open", "default", "enforced"), str(pol))
assert_eq(pol["rules"], [])
check_services(e)
assert_eq(tcp(e, "a", b["address"], 5433), "open", "open: a reaches b on any port")
assert_eq(tcp(e, "c", a["address"], 8080), "open", "open: c reaches a")
assert_eq(ping(e, "a", b["address"]), "up", "open: ping works")
assert_eq(udp(e, "a", b["address"], 100), "echo", "open: udp works")
assert_eq(sh("cat /sys/class/net/%s/statistics/rx_packets >/dev/null; nft list chain inet wei_isolate forward | grep -c 'comment' || true" % a["port_name"])["output"].strip(), "0", "no rule yet, no comment in the table")

# --- an allow rule does nothing while the mode is open (the list says so), and restricting is a step of its own -------------------------
allow = add_rule(e, {"from": "a", "to": "b", "ports": [{"from": 8080}]})
assert_eq((allow["action"], allow["proto"], allow["inert"], allow["source"]), ("allow", "tcp", True, "person"), str(allow))
assert_matches(allow["id"], "^pr_[0-9a-f]{8}$")
assert_eq(peers(e)["mode"], "open", "writing a rule did not restrict the environment")
assert_eq(tcp(e, "a", b["address"], 5433), "open", "an allow rule in an open environment changes nothing")

# --- restricted: nothing connects except what an allow rule says ---------------------------------------------------------------------------------------
pol = set_mode(e, "restricted")
assert_eq((pol["mode"], pol["mode_source"], pol["state"]), ("restricted", "person", "enforced"), str(pol))
net = incus_query("/1.0/networks/" + br)
assert_eq(net["config"].get("user.wei.peer_mode"), "restricted", "the network is marked: " + str(net["config"]))
assert_eq(tcp(e, "a", b["address"], 8080), "open", "a -> b:8080 is what the rule allows")
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "a -> b:5433 is not")
assert_eq(tcp(e, "b", a["address"], 8080), "blocked", "b -> a:8080 is not (the other way round)")
assert_eq(tcp(e, "a", c["address"], 8080), "blocked", "a -> c:8080 is not (another machine)")
assert_eq(tcp(e, "c", b["address"], 8080), "blocked", "c -> b:8080 is not")
assert_eq(ping(e, "a", b["address"]), "down", "ping is not allowed")
assert_eq(udp(e, "a", b["address"], 100), "none", "udp is not allowed")
r = resolver_dns(e, "a", "b." + zone)
assert_eq((r["rcode"], r["answers"]), ("NOERROR", [b["address"]]), "a name still resolves in a restricted environment: " + str(r))
assert_contains(guest_http_get(e, "a", b["address"], 8080), "hello-from-b", "the allowed connection serves")

# --- the counters: the rule that matched, and the drop at the end -----------------------------------------------------------------------------------------
h = hits(e, allow["id"])
assert_true(h > 0, "the rule counted its packets: %d" % h)
pol = peers(e)
assert_true(pol["drops"]["packets"] > 0, "the end of the rules counted what it dropped: " + str(pol["drops"]))
table = sh("nft list chain inet wei_isolate forward")["output"]
assert_contains(table, 'comment "%s"' % allow["id"], "the rule is in the host's table by its id")

# --- what was denied: the list names the machines, the audit counts it, and a denied TCP connection is refused at once --------------------------------------------
# (a reset for tcp; every other protocol is dropped: an ICMP error is starved by the host's redirect to the sender, so it is not promised)
d = denied(e)
for src, dst, proto, port in [("a", "b", "tcp", 5433), ("b", "a", "tcp", 8080), ("a", "c", "tcp", 8080), ("a", "b", "udp", 9000), ("a", "b", "icmp", 0)]:
    t = denied_tuple(d, src, dst, proto, port)
    assert_true(t != None, "the list has %s -> %s %s %d: %s" % (src, dst, proto, port, str(d["entries"])))
    assert_true(t["count"] >= 1 and t["first"] != "" and t["last"] != "", str(t))
assert_true(denied_tuple(d, "a", "b", "tcp", 8080) == None, "what the rule allowed is not listed as denied: " + str(d["entries"]))
assert_true(d["dropped"] > 0 and not d.get("full", False), str(d))
cn = cli("peers", "denied", "--env", e)["output"]
assert_contains(cn, "5433")
assert_contains(cn, "FROM")
audit = egress_log(e, "peer_deny")
assert_true(len(audit) > 0, "the audit has lines for what was denied")
line = [x for x in audit if x["peer"]["from"] == "a" and x["peer"]["to"] == "b" and x.get("port", 0) == 5433][0]
assert_eq((line["proto"], line["peer"]), ("tcp", {"from": "a", "to": "b"}), str(line))
# the reset: the client is told at once. The control is the same connection to the allowed port, which connects, and a udp datagram to a denied port, which is dropped.
t1 = tcp_try(e, "a", b["address"], 5433)
assert_true(t1["rc"] != 0 and "refused" in t1["text"].lower() and t1["ms"] < 1500, "a denied tcp connection is refused at once: " + str(t1))
t2 = tcp_try(e, "a", b["address"], 8080)
assert_eq(t2["rc"], 0, "the control: the allowed port connects: " + str(t2))
assert_eq(udp(e, "a", b["address"], 100), "none", "a datagram to a denied port is dropped, not answered")
# a rule that names the pair: the same refusal (a deny rule jumps to the same chain)
dn = add_rule(e, {"from": "a", "to": "b", "action": "deny", "ports": [{"from": 8080}]})
t3 = tcp_try(e, "a", b["address"], 8080)
assert_true(t3["rc"] != 0 and "refused" in t3["text"].lower() and t3["ms"] < 1500, "a deny rule refuses at once as well: " + str(t3))
assert_true(denied_tuple(denied(e), "a", "b", "tcp", 8080) != None, "and is listed")
assert_true(hits(e, dn["id"]) > 0, "the deny rule's counter moved")
assert_true([r for r in peers(e)["rules"] if r["id"] == dn["id"]][0].get("last_hit", "") != "", "and its last use is told")
del_rule(e, dn["id"])
assert_eq(tcp(e, "a", b["address"], 8080), "open", "the deny rule is gone")

# --- udp and icmp are rules of their own; a large datagram crosses an allowed pair -------------------------------------------------------------------
u = add_rule(e, {"from": "a", "to": "b", "proto": "udp", "ports": [{"from": 9000}]})
assert_eq(udp(e, "a", b["address"], 100), "echo", "udp a -> b:9000 is allowed")
assert_eq(udp(e, "a", b["address"], 4000), "echo", "a datagram of 4000 bytes (fragmented on the wire) crosses an allowed pair")
assert_eq(udp(e, "a", c["address"], 100), "none", "udp to c is not")
ic = add_rule(e, {"from": "a", "to": "b", "proto": "icmp"})
assert_eq(ping(e, "a", b["address"]), "up", "icmp a -> b is allowed")
assert_eq(ping(e, "b", a["address"]), "down", "icmp b -> a is not")
assert_eq(ping(e, "a", c["address"]), "down", "icmp a -> c is not")

# --- a deny rule beats an allow rule -------------------------------------------------------------------------------------------------------------------------
wide = add_rule(e, {"from": "a", "to": "*"})
assert_eq(tcp(e, "a", c["address"], 8080), "open", "a -> * lets a reach c on every port")
assert_eq(tcp(e, "a", b["address"], 5433), "open", "and b")
deny = add_rule(e, {"from": "a", "to": "b", "action": "deny", "ports": [{"from": 5433}, {"from": 6000, "to": 6010}]})
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "a deny rule beats the wide allow")
assert_eq(tcp(e, "a", b["address"], 8080), "open", "what the deny rule does not name is still allowed")
assert_eq(tcp(e, "a", c["address"], 8080), "open", "and other machines")
del_rule(e, wide["id"])
assert_eq(tcp(e, "a", c["address"], 8080), "blocked", "the wide rule is gone")
del_rule(e, deny["id"])

# --- a change cuts a connection that was running -------------------------------------------------------------------------------------------------------------------------
stream = add_rule(e, {"from": "a", "to": "b", "ports": [{"from": 5201}]})
guest_exec(e, "b", "rm -f /tmp/wei-rules-rx; (setsid nohup python3 /tmp/wei-rules-sink.py >/dev/null 2>&1 < /dev/null &); sleep 1")
guest_exec(e, "a", "(setsid nohup python3 /tmp/wei-rules-push.py %s >/dev/null 2>&1 < /dev/null &); sleep 2" % b["address"])
r0 = rx(e)
sleep(2)
r1 = rx(e)
assert_true(r1 > r0 + 10000, "the control: bytes were arriving at b through the allowed rule (%d -> %d)" % (r0, r1))
del_rule(e, stream["id"])
sleep(3)
r2 = rx(e)
sleep(3)
r3 = rx(e)
assert_eq(r3, r2, "after the rule was deleted no more bytes arrive: the connection was cut, not left to the conntrack's 'established' (%d -> %d)" % (r2, r3))
guest_exec(e, "a", "pkill -f '[w]ei-rules-push[.]py'; true")
guest_exec(e, "b", "pkill -f '[w]ei-rules-sink[.]py'; true")
assert_true(not peers(e).get("cut_pending", False), "nothing is owed")

# --- what is refused names the field -------------------------------------------------------------------------------------------------------------------------------------
for body, ptr in [({"from": "nobody", "to": "b"}, "/from"), ({"from": "a", "to": "nobody"}, "/to"), ({"from": "a", "to": "a"}, "/to"),
                  ({"from": "a", "to": "b", "proto": "icmp", "ports": [{"from": 1}]}, "/ports"), ({"from": "a", "to": "b", "proto": "ftp"}, "/proto")]:
    r = api_request("POST", "/environments/%s/peers/rules" % e, body = body)
    assert_eq(r["status"], 400, str(body))
    assert_eq([f["pointer"] for f in r["json"]["metadata"]["fields"]], [ptr], str(body))
# a level other than routed is refused while there are rules or the mode is restricted
spec = api_request("GET", "/environments/%s/spec" % e)["json"]["metadata"]
for m in spec["machines"]:
    m["egress"]["peer_network"] = "filtered"
r = api_request("PUT", "/environments/" + e, body = spec)
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/egress/peer_network")
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "peer_network_not_routed")

# --- a machine made again under its name is in the same rules ------------------------------------------------------------------------------------------------------
destroy(e, machines = ["b"])
up(e, machines = ["b"])
b = card(e, "b")
serve(e, "b", 5433, "hello-from-b5433-again")  # 8080 is served by b's own provisioner, which ran again
assert_contains(guest_http_get(e, "a", b["address"], 8080), "hello-from-b", "a reaches the new b: the rule is for the name")
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "and nothing more")
assert_eq(tcp(e, "c", b["address"], 8080), "blocked", "c still does not")

# --- the host's firewall program restarts, and the table is deleted -----------------------------------------------------------------------------------------------
sh("systemctl restart wei-isolate")
retry(lambda: assert_eq(tcp(e, "a", b["address"], 8080), "open"), timeout = 60, every = 2)
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "after a restart of wei-isolate the rules are the same")
sh("nft delete table inet wei_isolate")
retry(lambda: assert_contains(sh("nft list table inet wei_isolate")["output"], 'comment "%s"' % allow["id"]), timeout = 40, every = 1)
assert_eq(sh("cat /proc/sys/net/ipv4/conf/%s/forwarding" % br)["output"].strip(), "1", "the forwarding is on again with the table")
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "the rules came back restricted")
assert_eq(tcp(e, "a", b["address"], 8080), "open")

# --- the daemon restarts; the store is lost ----------------------------------------------------------------------------------------------------------------------------------
daemon_restart()
pol = peers(e)
assert_eq((pol["mode"], len(pol["rules"])), ("restricted", 3), "the daemon kept them: " + str(pol))
store = sh("find / -name egress.json -not -path '/proc/*' 2>/dev/null | head -1")["output"].strip()
assert_true(store != "", "the daemon's store was found")
daemon_stop()
sh("rm -f %s" % store)
daemon_start()
wait_ready()
pol = peers(e)
assert_eq((pol["mode"], pol["mode_source"], pol["rules"]), ("restricted", "network_mark", []), "a lost store is restricted with nothing allowed, not open: " + str(pol))
# Until the daemon has sent that policy to the firewall program, the program holds what it kept (restricted, with the old rules): never open. Then nothing is allowed.
assert_eq(tcp(e, "a", b["address"], 5433), "blocked", "never open, not even before the daemon has sent the policy")
retry(lambda: assert_eq(tcp(e, "a", b["address"], 8080), "blocked"), timeout = 90, every = 3)

# --- open again: everything passes, the mark goes -----------------------------------------------------------------------------------------------------------------------------------
pol = set_mode(e, "open")
assert_eq(pol["mode"], "open")
assert_eq(incus_query("/1.0/networks/" + br)["config"].get("user.wei.peer_mode"), None, "the mark is gone")
check_services(e)
assert_eq(tcp(e, "a", b["address"], 5433), "open")
assert_eq(ping(e, "c", b["address"]), "up")

# --- the change log and the end ------------------------------------------------------------------------------------------------------------------------------------------------------
chg = api_request("GET", "/changes?environment=" + e + "&kind=peer-rule&limit=500")["json"]["metadata"]["entries"]
assert_true(("mode", "restricted") in [(x["action"], x["subject"]) for x in chg], str(chg))
assert_true(("add", "a -> b:8080") in [(x["action"], x["subject"]) for x in chg], str(chg))
destroy(e)

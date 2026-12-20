describe("A hostile machine on an isolated network, one that sets a static neighbour for the host's own addresses to the bridge's MAC, routes through the bridge, and tries every host address and another environment's machine, reaches nothing on the host and nothing beyond it, while its peers still reach it; and the daemon will not start a machine on a network whose rule is not in force.")
targets("podman")
requires("incus")

load("lib/spec.star", "machine", "shell", "http_server_script")
load("lib/guest.star", "guest_http_get")

TAG = "e2e-iso-" + RUN_ID
LOG = "/tmp/%s.log" % TAG
PEERS = {"isolation": "peers", "via": "none"}  # no way out: what is tried here is the host, not the way out (egress_transparent_noescape has that)

# --- The host as weak as a host can be, so that the attack is a real one ---------------------------------------
# A host with reverse-path filtering on drops these packets by itself; one with it off, or forwarding on, does not. This is
# the host that the rule in the firewall (wei-isolate) is there for. The settings are put back at the end.
old = {}
for k in ["net.ipv4.conf.all.rp_filter", "net.ipv4.conf.default.rp_filter", "net.ipv4.ip_forward"]:
    old[k] = sh("sysctl -n " + k)["output"].strip()
restore = "; ".join(["sysctl -qw %s=%s" % (k, v) for k, v in old.items()])
on_cleanup("%s; nft delete table inet e2e_probe; pkill -F /tmp/%s.pid; rm -f /tmp/%s.pid /tmp/%s.py %s; systemctl start wei-isolate; true" % (restore, TAG, TAG, TAG, LOG))
sh("sysctl -qw net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0 net.ipv4.ip_forward=1")

# A counter of what arrives at the host from an isolated bridge (input) and what it would route on to another interface
# (forward; frames between two machines of one bridge pass this hook too when br_netfilter is loaded, and are not counted), placed after
# the rule of wei-isolate in the order of the hooks: the rule drops first, so with it the counters stay where they are.
sh("""nft -f - <<'NFT'
table inet e2e_probe {
  chain input { type filter hook input priority -10; policy accept; iifname "iso*" counter; }
  chain forward { type filter hook forward priority -10; policy accept; iifname "iso*" oifname != "iso*" counter; }
}
NFT""")

def counter(chain):
    out = sh("nft list chain inet e2e_probe %s | sed -n 's/.*packets \\([0-9]*\\) .*/\\1/p'" % chain)["output"].strip()
    return int(out)

# A listener on every address of the host, for what a guest sends to a port the host really has open.
sh("""cat > /tmp/{tag}.py <<'PY'
import socket, threading, sys
log = open("{log}", "a", buffering=1)
def udp():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("0.0.0.0", 9999))
    while True:
        d, a = s.recvfrom(512); log.write("udp %s %r\\n" % (a[0], d))
def tcp():
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("0.0.0.0", 9999)); s.listen(8)
    while True:
        c, a = s.accept(); log.write("tcp %s\\n" % a[0]); c.close()
threading.Thread(target=udp, daemon=True).start()
tcp()
PY
: > {log}
setsid nohup python3 /tmp/{tag}.py >/dev/null 2>&1 < /dev/null &
echo $! > /tmp/{tag}.pid""".format(tag = TAG, log = LOG))
retry(lambda: assert_eq(sh("ss -lun | grep -c ':9999 '")["output"].strip(), "1"), timeout = 20)

# --- Two environments, each with isolated machines -----------------------------------------------------------------
envA = env_put([
    machine("a1", egress = PEERS, provisioners = [shell("serve", http_server_script(8081, "hello-from-a1"))]),
    machine("a2", egress = PEERS, provisioners = [shell("serve", http_server_script(8080, "hello-from-a2"))]),
])
envB = env_put([machine("b1", egress = PEERS)])
A, B = envA["name"], envB["name"]
up(A)
up(B)

def record(env, name):
    return json.decode(incus_query("/1.0/instances/" + instance(env, name))["config"]["user.wei.egress"])

def bridge_mac(env, name):
    return sh("cat /sys/class/net/%s/address" % record(env, name)["bridge"])["output"].strip()

hostaddrs = " ".join(sh("ip -4 -o addr show | awk '{print $4}' | cut -d/ -f1 | grep -v '^127\\.'")["output"].split())
assert_true(len(hostaddrs) > 0, "the host has addresses to attack")

def attack(env, name, others = []):
    """From inside a machine: a static neighbour for each target to the bridge's MAC, a route to it, and every port."""
    rec = record(env, name)
    targets = hostaddrs + " 203.0.113.9 " + " ".join(others)
    script = """set -u
BR_MAC={mac}; SELF={self}
for H in {targets}; do
  ip neigh replace $H lladdr $BR_MAC dev eth0 nud permanent
  ip route replace $H/32 dev eth0 src $SELF
done
ip route replace default dev eth0
python3 - <<'PY'
import socket
for h in "{targets}".split():
    for p in (9999, 53, 67, 123, 22, 5353, 8443, 17000):
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(0.2)
        try: s.sendto(b"wei-hostile", (h, p))
        except Exception: pass
        s.close()
        t = socket.socket(); t.settimeout(0.3)
        try: t.connect((h, p))
        except Exception: pass
        t.close()
PY
""".format(mac = bridge_mac(env, name), self = rec["address"], targets = targets)
    guest_exec(env, name, script, timeout = 300)

def heard():
    return sh("cat %s" % LOG)["output"].strip()

# --- With the rule in force ------------------------------------------------------------------------------
assert_contains(sh("nft list set inet wei_isolate bridges")["output"], record(A, "a1")["bridge"])
in0, fw0 = counter("input"), counter("forward")
attack(A, "a1", others = [record(B, "b1")["address"]])
sleep(1)
assert_eq(heard(), "", "nothing the guest sent reached a listener of the host")
assert_eq(counter("input") - in0, 0, "no packet of the guest was delivered to the host")
assert_eq(counter("forward") - fw0, 0, "no packet of the guest was forwarded")
assert_matches(sh("nft list chain inet wei_isolate input")["output"], "iifname @bridges counter packets [1-9]", "the rule saw the packets and dropped them")

# The peers were never cut off by it.
assert_contains(guest_http_get(A, "a1", "a2", 8080), "hello-from-a2", "a2 by name, from the machine that attacked")
assert_contains(guest_http_get(A, "a2", "a1", 8081), "hello-from-a1", "a1 by name, the machine that attacked, from its peer")
assert_eq(guest_exec(B, "b1", "ip route | grep -c '^default'; true")["output"].strip(), "0")

# --- The same attack against a host without the rule: this is what the rule is for -------------------------
# (the program looks at its table every ten seconds and makes it again, so it is stopped first)
sh("systemctl stop wei-isolate; nft delete table inet wei_isolate")
in0, fw0 = counter("input"), counter("forward")
attack(A, "a1")
sleep(1)
assert_true(counter("input") - in0 > 0, "without the rule the packets reach the host (the attack is a real one)")
assert_true(counter("forward") - fw0 > 0, "without the rule the packets are forwarded")
assert_contains(heard(), "udp", "without the rule a listener on the host hears the guest")

# The program makes its table again, from what it kept, and the attack is stopped again.
sh("systemctl restart wei-isolate")
retry(lambda: assert_contains(sh("nft list set inet wei_isolate bridges")["output"], record(A, "a1")["bridge"]), timeout = 20)
sh(": > " + LOG)
in0, fw0 = counter("input"), counter("forward")
attack(A, "a1")
sleep(1)
assert_eq(heard(), "")
assert_eq(counter("input") - in0, 0)
assert_eq(counter("forward") - fw0, 0)

# --- The daemon does not start a machine on a network that is not isolated on the host ------------------------
halt(A, machines = ["a2"])
sh("nft delete table inet wei_isolate; systemctl stop wei-isolate")
r = op_wait(up(A, machines = ["a2"], wait = False), want = "failed")
assert_contains(r["error"], "wei-isolate", "the refusal says what to look at")
assert_eq(status(A, "a2")["state"], "poweroff", "the machine was not started")
sh("systemctl start wei-isolate")
retry(lambda: assert_contains(sh("nft list set inet wei_isolate bridges")["output"], record(A, "a1")["bridge"]), timeout = 20)
# The program holds the list it kept, but a table that the daemon has not asked for since is what it made of that list: the
# machine starts again.
up(A, machines = ["a2"])
assert_eq(status(A, "a2")["state"], "running")
assert_contains(guest_http_get(A, "a1", "a2", 8080), "hello-from-a2")

destroy(A)
destroy(B)
assert_eq(sh("nft list set inet wei_isolate bridges | grep -cE 'iso[0-9a-f]{8}'; true")["output"].strip(), "0", "nothing of the environments is left in the host's table")

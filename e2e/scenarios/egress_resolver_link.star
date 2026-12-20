describe("A machine that is not isolated and runs systemd-resolved 255 to 257 (Debian 13, Ubuntu 24.04) gets the zone through a dummy interface of the agent's own, weidns0 (198.18.57.1/32, marked by its interface alias): resolved sends only ~wei.internal there, so the zone's names resolve (own name, a peer's, a subdomain) and every other name stays on the machine's own DNS and never reaches the agent (its outward counter stays 0). The agent makes the link again when somebody deletes it, tells resolved again when it restarts, takes the link away with the resolver, and never touches a weidns0 it did not make: the machine is on the hosts fallback with the reason until that interface is gone.")
targets("podman")
requires("egress", "incus")
load("lib/egress.star", "resolver_machine", "resolver_ready", "zone_of", "machine_egress")
load("lib/spec.star", "UBUNTU")

env = env_put([
    resolver_machine("plain", isolation = "none"),
    resolver_machine("plain2", isolation = "none"),
    resolver_machine("ubu", isolation = "none", box = UBUNTU),
])
e = env["name"]
zone = zone_of(e)
up(e)
plain = resolver_ready(e, "plain")
resolver_ready(e, "plain2")
ubu = resolver_ready(e, "ubu")
for r in [plain, ubu]:
    assert_eq((r["mode"], r["pointed"], r["verified"]), ("zone", "systemd-resolved", True), str(r))
    lines = [c for c in r["coverage"] if c["target"] == "systemd-resolved"]
    assert_true(len(lines) == 1 and lines[0]["state"] == "covered", str(r["coverage"]))
    assert_contains(lines[0]["detail"], "weidns0", "the coverage line names the interface: " + str(lines))
    assert_contains(lines[0]["detail"], "ip link", "and says that it shows: " + str(lines))

def address(name):
    # the card's address, as the machine has it (a machine that is not isolated is not in the environment's address view)
    def check():
        a = guest_exec(e, name, "ip -4 -o addr show dev eth0 | awk '{print $4}' | cut -d/ -f1", check = False)["output"].strip()
        assert_true(a != "" and "\n" not in a, name + " has no address yet: " + a)
        return a
    return retry(check, timeout = 60, every = 1)
addr_plain = address("plain")
addr_plain2 = address("plain2")
addr_ubu = address("ubu")

def link_has_alias(m):
    return guest_exec(e, m, "ip link show weidns0 2>&1", check = False)["output"]

# --- the link, and what resolved was told (Debian 13: systemd 257; Ubuntu 24.04: 255) ---
for m in ["plain", "ubu"]:
    link = link_has_alias(m)
    assert_contains(link, "wei-agent resolver link", m + ": the mark is the interface alias: " + link)
    assert_contains(link, "UP", m + ": " + link)
    assert_contains(guest_exec(e, m, "ip -d link show weidns0")["output"], "dummy", m)
    assert_contains(guest_exec(e, m, "ip -4 -o addr show dev weidns0")["output"], "198.18.57.1/32", m)
    st = guest_exec(e, m, "resolvectl status weidns0 2>&1")["output"]
    assert_contains(st, "127.0.0.57", m + ": " + st)
    assert_contains(st, "~wei.internal", m + ": " + st)
    assert_true("Default Route: no" in st or "-DefaultRoute" in st, m + ": the link is not a default route: " + st)
    # Nothing else of the machine's resolution was changed: no global server, no delegate file, no drop-in, the stub is the machine's own.
    files = guest_exec(e, m, "ls /etc/systemd/resolved.conf.d /etc/systemd/dns-delegate.d 2>&1; grep -c 127.0.0.57 /etc/resolv.conf; true")["output"]
    assert_true("wei" not in files.replace("wei.internal", ""), m + ": " + files)
    assert_contains(guest_exec(e, m, "cat /etc/resolv.conf")["output"], "nameserver 127.0.0.53", m)

# --- the zone resolves, through the link, as every program asks (getaddrinfo and resolved's own tool) ---
for m, names in [("plain", ["plain2." + zone, "x.y.plain2." + zone, "ubu." + zone, "plain." + zone]), ("ubu", ["plain." + zone, "plain2." + zone, "ubu." + zone])]:
    for name in names:
        out = guest_exec(e, m, "getent hosts " + name + "; echo rc=$?")["output"]
        assert_contains(out, "rc=0", m + " " + name + ": " + out)
want = {"plain2": addr_plain2, "ubu": addr_ubu, "plain": addr_plain}
for name, a in want.items():
    assert_contains(guest_exec(e, "plain", "getent hosts " + name + "." + zone)["output"], a, name)
assert_contains(guest_exec(e, "plain", "resolvectl query --legend=no plain2." + zone + " 2>&1")["output"], addr_plain2, "resolvectl")

# --- other names never come to the agent: the machine's own DNS answers (or fails) as it did, and the agent counts nothing ---
def counters(m):
    return machine_egress(e, m)["resolver"]["counters"]
for m in ["plain", "ubu"]:
    before = counters(m)["zone_answered"]
    for name in ["example.org", "example.org.", "www.example.net"]:
        guest_exec(e, m, "getent hosts %s; resolvectl query %s" % (name, name), check = False)
    for i in range(3):
        guest_exec(e, m, "getent hosts plain2.%s" % zone)
    def counted():
        c = counters(m)
        assert_true(c["zone_answered"] >= before + 3, "the agent has not reported the zone lookups yet: " + str(c))
        return c
    c = retry(counted, timeout = 90, every = 3)
    assert_eq((c["outward"], c["foreign_source"]), (0, 0), m + ": a name outside the zone reached the agent: " + str(c))

# --- a deleted link is made again by the agent's re-check, and resolved is told again ---
guest_exec(e, "plain", "ip link del weidns0")
def healed():
    out = guest_exec(e, "plain", "ip link show weidns0 2>&1; getent hosts plain2.%s; echo rc=$?" % zone)["output"]
    assert_contains(out, "wei-agent resolver link", out)
    assert_contains(out, addr_plain2, out)
retry(healed, timeout = 120, every = 3)
resolver_ready(e, "plain")

# --- resolved restarted: the zone still resolves (the settings survive, and the agent tells it again if they did not) ---
guest_exec(e, "ubu", "systemctl restart systemd-resolved")
def after_restart():
    out = guest_exec(e, "ubu", "getent hosts plain." + zone + "; echo rc=$?")["output"]
    assert_contains(out, addr_plain, out)
retry(after_restart, timeout = 90, every = 3)

# --- removing the resolver removes the link (and nothing else of the machine's) ---
out = guest_exec(e, "plain", "curl -s -o /dev/null -w 'http=%{http_code}' --unix-socket /run/wei-agent/agent.sock -X DELETE http://agent/v1/resolver; echo; ip link show weidns0 2>&1; echo rc=$?")["output"]
assert_contains(out, "http=200", out)
assert_contains(out, "does not exist", "the link goes with the resolver: " + out)
assert_contains(guest_exec(e, "plain", "ls /sys/class/net")["output"], "eth0", "the machine's own card stays")
# the daemon sets the resolver again (it asks the machine's status every 15 s), and the link with it
def link_back():
    assert_contains(link_has_alias("plain"), "wei-agent resolver link")
retry(link_back, timeout = 150, every = 3)
resolver_ready(e, "plain", timeout = 150)

# --- a weidns0 the agent did not make is never touched; the machine has the hosts fallback and the reason ---
guest_exec(e, "plain2", "systemctl stop wei-agent; ip link del weidns0; ip link add weidns0 type dummy; systemctl start wei-agent")
foreign = resolver_ready(e, "plain2", states = ["fallback"], timeout = 150)
assert_contains(foreign.get("reason", "") + str(foreign.get("coverage", "")), "weidns0", str(foreign))
m = machine_egress(e, "plain2")
assert_contains(m["resolver"]["reason"], "did not make", str(m["resolver"]))
link = guest_exec(e, "plain2", "ip link show weidns0; ip -4 addr show dev weidns0")["output"]
assert_true("alias" not in link and "198.18.57.1" not in link and "UP" not in link.split("\n")[0], "a link that is not the agent's is left as it was: " + link)
assert_eq(guest_exec(e, "plain2", "ip -o link show | grep -c weidns0")["output"].strip(), "1")
# the names of the machines are in /etc/hosts meanwhile
assert_contains(guest_exec(e, "plain2", "getent hosts plain." + zone)["output"], addr_plain)
# the person's interface goes: the agent makes its own at the next check, and the machine is covered again
guest_exec(e, "plain2", "ip link del weidns0")
resolver_ready(e, "plain2", timeout = 180)
assert_contains(link_has_alias("plain2"), "wei-agent resolver link")
destroy(e)

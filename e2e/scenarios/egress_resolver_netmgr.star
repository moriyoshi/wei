describe("An isolated machine whose resolv.conf is rewritten by NetworkManager (Rocky 9) or dhcpcd (Alpine) keeps the agent's file: the agent tells NetworkManager `dns=none` with a drop-in of its own (/etc/NetworkManager/conf.d/wei-resolver.conf), and dhcpcd `nohook resolv.conf` with a block at the start of /etc/dhcpcd.conf, only where the program is there and the machine's resolv.conf is not resolved's. The file survives a restart of NetworkManager and a connection that comes up again (and dhcpcd's restart), the names resolve, the coverage lines say so, and removing the resolver takes the NetworkManager drop-in and the kept copy away. Measured by hand as R20 in the design; this is the agent doing it.")
targets("podman")
requires("egress", "incus", "internet")
load("lib/egress.star", "resolver_machine", "resolver_ready", "zone_of", "machine_egress")
load("lib/spec.star", "DEBIAN")

ROCKY = "images:rockylinux/9/cloud"
ALPINE = "images:alpine/3.22/cloud"

env = env_put([
    resolver_machine("rocky", box = ROCKY),
    resolver_machine("alp", box = ALPINE),
    resolver_machine("db", box = DEBIAN),
])
e = env["name"]
zone = zone_of(e)
up(e)
rocky = resolver_ready(e, "rocky", timeout = 240)
alp = resolver_ready(e, "alp", timeout = 240)
resolver_ready(e, "db")

def address(name):
    def check():
        a = machine_egress(e, name).get("address", "")
        assert_true(a != "", name + " has no address yet")
        return a
    return retry(check, timeout = 60, every = 1)
addr_db = address("db")

def covered(r, target):
    return [c for c in r["coverage"] if c["target"] == target and c["state"] == "covered"]

# --- Rocky 9: NetworkManager ---
assert_eq(guest_exec(e, "rocky", "systemctl is-active NetworkManager", check = False)["output"].strip(), "active", "NetworkManager runs in the Rocky machine")
log("rocky: " + guest_exec(e, "rocky", "ls -l /etc/resolv.conf", check = False)["output"])
assert_eq(rocky["pointed"], "resolv.conf", str(rocky))
# NetworkManager may start after the agent: the agent looks again every 30 seconds
def nm_told():
    r = machine_egress(e, "rocky")["resolver"]
    assert_true(len(covered(r, "NetworkManager")) == 1, "the coverage says NetworkManager is told: " + str(r["coverage"]))
retry(nm_told, timeout = 90, every = 3)
nm = guest_exec(e, "rocky", "cat /etc/NetworkManager/conf.d/wei-resolver.conf 2>&1", check = False)["output"]
assert_contains(nm, "dns=none", nm)
assert_contains(nm, "Written by the wei agent", nm)
conf = guest_exec(e, "rocky", "cat /etc/resolv.conf")["output"]
assert_contains(conf, "nameserver 127.0.0.57", conf)
assert_contains(conf, "search " + zone, conf)

def rocky_resolves():
    out = guest_exec(e, "rocky", "getent hosts db." + zone + "; echo rc=$?")["output"]
    assert_contains(out, addr_db, out)
rocky_resolves()
assert_contains(guest_exec(e, "rocky", "getent hosts db; echo rc=$?")["output"], addr_db, "the short name")
displaced_before = machine_egress(e, "rocky")["resolver"]["counters"]["displaced"]

# NetworkManager restarted, and every connection brought up again: R20 saw it overwrite the file with no drop-in
guest_exec(e, "rocky", "systemctl restart NetworkManager; sleep 3; for c in $(nmcli -t -f NAME connection show --active); do nmcli connection up \"$c\" || true; done; sleep 2", check = False)
assert_eq(guest_exec(e, "rocky", "cat /etc/resolv.conf")["output"], conf, "NetworkManager left the agent's file alone")
rocky_resolves()
assert_eq(machine_egress(e, "rocky")["resolver"]["counters"]["displaced"], displaced_before, "nothing had to be written again")

# --- Alpine: dhcpcd, where it is ---
has_dhcpcd = guest_exec(e, "alp", "command -v dhcpcd >/dev/null 2>&1 || test -x /sbin/dhcpcd; echo $?", check = False)["output"].strip() == "0"
log("alpine has dhcpcd: %s" % has_dhcpcd)
aconf = guest_exec(e, "alp", "cat /etc/resolv.conf")["output"]
assert_contains(aconf, "nameserver 127.0.0.57", aconf)
if has_dhcpcd:
    def dhcpcd_told():
        assert_true(len(covered(machine_egress(e, "alp")["resolver"], "dhcpcd")) == 1, "the coverage says dhcpcd is told: " + str(machine_egress(e, "alp")["resolver"]["coverage"]))
    retry(dhcpcd_told, timeout = 90, every = 3)
    d = guest_exec(e, "alp", "cat /etc/dhcpcd.conf")["output"]
    assert_true(d.startswith("# wei-agent resolver: begin"), d)
    assert_contains(d.split("\n")[1], "nohook resolv.conf", d)
    # dhcpcd restarted (R20: it rewrote the file at a restart without the block)
    guest_exec(e, "alp", "if pidof dhcpcd >/dev/null 2>&1; then rc-service dhcpcd restart; sleep 4; fi", check = False)
    assert_eq(guest_exec(e, "alp", "cat /etc/resolv.conf")["output"], aconf, "dhcpcd left the agent's file alone")
else:
    assert_true(len(covered(machine_egress(e, "alp")["resolver"], "dhcpcd")) == 0, "no dhcpcd, no line")
assert_contains(guest_exec(e, "alp", "getent hosts db." + zone + "; echo rc=$?")["output"], addr_db)

# --- the resolver goes (Rocky: the agent's own API): the drop-in and the kept copy go, and the file is not the agent's ---
out = guest_exec(e, "rocky", "curl -s -o /dev/null -w 'http=%{http_code}' --unix-socket /run/wei-agent/agent.sock -X DELETE http://agent/v1/resolver")["output"]
assert_contains(out, "http=200", "rocky: " + out)
after = guest_exec(e, "rocky", "ls /etc/NetworkManager/conf.d/wei-resolver.conf 2>&1; ls /etc/resolv.conf.wei-orig 2>&1", check = False)["output"]
assert_eq(after.count("No such file"), 2, "the drop-in and the kept copy are gone: " + after)
assert_true("nameserver 127.0.0.57" not in guest_exec(e, "rocky", "cat /etc/resolv.conf")["output"], "the file is not the agent's any more")
destroy(e)

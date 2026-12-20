describe("What the machine's own programs see of the agent's resolver (real machines only): an isolated machine's /etc/resolv.conf names the agent's resolver and the environment's zone as the search domain, so a peer's short name and its full name resolve (getaddrinfo, as every program does), a name outside the zone fails at once instead of waiting for a timeout, and a machine that is not isolated keeps its own DNS and reaches its peers that are not isolated by their short names (the full name too where systemd-resolved is 258 or later).")
targets("podman", "host")
requires("egress", "incus")
load("lib/egress.star", "resolver_machine", "resolver_ready", "zone_of", "machine_egress")

env = env_put([
    resolver_machine("web"),
    resolver_machine("db"),
    resolver_machine("plain", isolation = "none"),
    resolver_machine("plain2", isolation = "none"),
])
e = env["name"]
zone = zone_of(e)
up(e)
resolver_ready(e, "web")
resolver_ready(e, "db")
plain = resolver_ready(e, "plain", states = ["ok", "fallback"])
resolver_ready(e, "plain2", states = ["ok", "fallback"])

def address(name):
    def check():
        a = machine_egress(e, name).get("address", "")
        assert_true(a != "", name + " has no address yet")
        return a
    return retry(check, timeout = 60, every = 1)
addr_db = address("db")

# The isolated machine's resolv.conf leads to the agent, with the zone as its search domain.
conf = guest_exec(e, "web", "cat /etc/resolv.conf")["output"]
# With systemd-resolved (the box's) the file is resolved's stub, 127.0.0.53, whose drop-in sends every name to the agent; with a plain file the
# agent's own address is the nameserver. In both the zone is the search domain and no other server is asked.
assert_true("nameserver 127.0.0.57" in conf or "nameserver 127.0.0.53" in conf, "the machine asks the agent, directly or through resolved: " + conf)
assert_contains(conf, "search " + zone)
assert_true("nameserver 10." not in conf, "no other nameserver: " + conf)

# Programs resolve by short name (the search domain) and by full name; both are the peer's address on the isolated network.
for name in ["db", "db." + zone, "x.db." + zone]:
    out = guest_exec(e, "web", "getent hosts " + name + "; echo rc=$?")["output"]
    assert_contains(out, addr_db, name + ": " + out)
    assert_contains(out, "rc=0")

# A name outside the zone is NXDOMAIN at once: no resolver timeout, and nothing reaches the network.
out = guest_exec(e, "web", "start=$(date +%s); getent hosts example.org; echo rc=$?; echo took=$(( $(date +%s) - start ))")["output"]
assert_contains(out, "rc=2", out)
took = int(out.split("took=")[1].strip())
assert_true(took <= 3, "the lookup of a name outside the zone took %d s" % took)

# A machine that is not isolated keeps its own DNS and its peers that are not isolated by short name; the isolated network is not its business.
assert_eq(guest_exec(e, "plain", "getent hosts plain2 >/dev/null; echo $?")["output"].strip(), "0", "plain reaches plain2 by name")
assert_eq(guest_exec(e, "plain", "getent hosts db >/dev/null 2>&1; echo $?")["output"].strip(), "2", "plain does not know the isolated machine")
if plain["state"] == "ok":
    out = guest_exec(e, "plain", "getent hosts plain2." + zone + "; echo rc=$?")["output"]
    assert_contains(out, "rc=0", out)
assert_true("127.0.0.57" not in guest_exec(e, "plain", "cat /etc/resolv.conf")["output"], "a machine that is not isolated keeps its resolv.conf")

destroy(e)

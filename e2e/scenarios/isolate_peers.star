describe("The machines of an environment with isolation peers (and no way out: via none) reach each other, by name too, over a network of their own on which the host has the gateway address and nothing else, answering nothing; they have no way out, and the network and its rule on the host go with the last machine.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "http_server_script", "http_get_script")
load("lib/guest.star", "guest_http_get")

PEERS = {"isolation": "peers", "via": "none"}
env = env_put([
    machine("web", egress = PEERS, provisioners = [
        shell("serve", http_server_script(8080, "hello-from-web")),
        shell("reach-db", http_get_script("db", 5432)),   # by name: the agent writes the hosts file
    ]),
    machine("db", egress = PEERS, provisioners = [
        shell("db-listen", http_server_script(5432, "hello-from-db")),
    ]),
])
e = env["name"]
t0 = now()
r = up(e)
took = now() - t0
assert_contains(op_output(r, machine = "web", provisioner = "reach-db"), "hello-from-db", "web reached db by its name")
assert_true(took < 200, "up took %d s: a boot waited for a network that never comes" % int(took))

# One network for the environment, made and marked by the daemon, with the gateway as its one address and nothing served on it.
nets = [n for n in incus_query("/1.0/networks?recursion=1") if n["name"].startswith("iso") and n["config"].get("user.wei.isolated") == e]
assert_eq(len(nets), 1, "one isolated network for the environment")
net = nets[0]
assert_true(net["managed"])
assert_eq(net["config"]["user.wei.managed"], "true")
gateway = net["config"]["ipv4.address"]
assert_matches(gateway, "^10\\.99\\.[0-9]+\\.1/24$", "the gateway is the host's address on the network")
assert_eq(net["config"]["ipv6.address"], "none")
for k in ["ipv4.dhcp", "ipv4.nat", "ipv4.firewall", "ipv4.routing"]:
    assert_eq(net["config"][k], "false", k)
assert_eq(net["config"]["dns.mode"], "none")
assert_eq(len(net["used_by"]), 2)

# The host's table holds it, and the host has the gateway on it and nothing else; nothing of Incus (dnsmasq, its own rules) listens there.
assert_contains(sh("nft list set inet wei_isolate bridges")["output"], net["name"], "the host's table drops what comes from the bridge")
assert_eq(sh("ip -4 -br addr show dev %s | awk '{print $3}'" % net["name"])["output"].strip(), gateway, "the gateway is the host's one address on the bridge")
assert_eq(sh("ss -lntup 2>/dev/null | grep -c '%s' ; true" % gateway.split("/")[0])["output"].strip(), "0", "nothing listens on the gateway (no DHCP, no DNS)")

# Each way, by address and by name.
web = status(e, "web")
db = status(e, "db")
assert_contains(guest_http_get(e, "db", "web", 8080), "hello-from-web")
assert_contains(guest_http_get(e, "web", "db", 5432), "hello-from-db")
cfg = incus_query("/1.0/instances/" + instance(e, "web"))["config"]
rec = json.decode(cfg["user.wei.egress"])
assert_eq(rec["isolation"], "peers")
assert_true(rec["address"].startswith("10.99."))
assert_contains(guest_http_get(e, "db", rec["address"], 8080), "hello-from-web", "by address")

# No way out: no default route, nothing beyond the peers answers, the name of the outside does not resolve.
assert_eq(guest_exec(e, "web", "ip route | grep -c '^default'; true")["output"].strip(), "0", "no default route")
assert_eq(guest_exec(e, "web", "ping -c1 -W2 1.1.1.1 >/dev/null 2>&1; echo $?")["output"].strip() != "0", True)
assert_eq(guest_exec(e, "web", "getent hosts example.com >/dev/null 2>&1; echo $?")["output"].strip() != "0", True, "no name service")
assert_eq(guest_exec(e, "web", "systemctl is-system-running")["output"].strip(), "running")

# The same after a restart, and the addresses are the same.
halt(e)
up(e)
rec2 = json.decode(incus_query("/1.0/instances/" + instance(e, "web"))["config"]["user.wei.egress"])
assert_eq(rec2["address"], rec["address"], "the address does not change by itself")
assert_contains(guest_http_get(e, "web", "db", 5432), "hello-from-db", "by name after a restart")

# Destroy one machine: the network stays for the other. Destroy the last: nothing is left, not the network, not the rule.
destroy(e, machines = ["web"])
assert_true(net["name"] in [n["name"] for n in incus_query("/1.0/networks?recursion=1")], "the network stays while db uses it")
destroy(e)
assert_true(net["name"] not in [n["name"] for n in incus_query("/1.0/networks?recursion=1")], "the network is gone with its last machine")
assert_true(net["name"] not in sh("nft list set inet wei_isolate bridges")["output"], "and so is its name in the host's table")

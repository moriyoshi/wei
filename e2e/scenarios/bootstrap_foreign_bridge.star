describe("WSL distributions share one network namespace: when another one's bridge is called incusbr0, bootstrap makes its network under the next free name, leaves the foreign bridge and its firewall rules alone, and reuses its own network at every start.")
targets("podman")
requires("incus", "reset", "daemon-config", "daemon-control")

load("lib/spec.star", "machine")
load("lib/bootstrap.star", "BOOTSTRAP", "INCUSOS_API_ONLY", "managed_networks")

env_reset(pool = "dir", network = False, profile = "empty", https = "none", privileged = "no", daemon_config = INCUSOS_API_ONLY)
assert_eq(managed_networks(), [], "the blank Incus has no networks")

# What a distribution that is gone (or running next to us) leaves in the shared
# namespace: a bridge that is down, with an address, a port, and its firewall chain.
LEFTOVER = "10.132.23.1/24"
sh("""set -e
ip link add incusbr0 type bridge
ip addr add 10.132.23.1/24 dev incusbr0
ip tuntap add dev tapaa8ff541 mode tap
ip link set tapaa8ff541 master incusbr0
nft add table inet incus
nft add chain inet incus fwd.incusbr0
nft add rule inet incus fwd.incusbr0 iifname incusbr0 accept
""")
on_cleanup("ip link delete tapaa8ff541; ip link delete incusbr0; nft delete table inet incus; true")

def foreign():
    return [
        sh("ip -o addr show dev incusbr0")["output"],
        sh("ip -o link show dev incusbr0")["output"],
        sh("ip -o link show dev tapaa8ff541")["output"],
        sh("nft list table inet incus")["output"],
    ]

before = foreign()
assert_contains(before[0], LEFTOVER)
assert_contains(before[1], "state DOWN")
assert_contains(before[3], "fwd.incusbr0")

daemon_config(BOOTSTRAP)
srv = wait_ready()

assert_eq(managed_networks(), ["incusbr1"])
net = incus_query("/1.0/networks/incusbr1")
assert_eq(net["config"]["ipv4.nat"], "true")
assert_true(not net["config"]["ipv4.address"].startswith("10.132.23."), "the new bridge sits on the leftover one's subnet")
devs = incus_query("/1.0/profiles/default")["devices"]
assert_eq([devs["eth0"]["type"], devs["eth0"]["network"]], ["nic", "incusbr1"])
assert_eq([devs["root"]["type"], devs["root"]["pool"]], ["disk", "local"])
assert_eq(incus_query("/1.0")["config"]["core.https_address"], "127.0.0.1:8443")

# The foreign bridge, its port and its rules are as they were. Incus's own rules
# are in the same table, under the name of its bridge.
after = foreign()
assert_eq(after[:3], before[:3], "the foreign bridge or its port changed")
assert_contains(after[3], "fwd.incusbr0")
assert_contains(after[3], "iifname \"incusbr0\" accept")

# A machine comes up on it.
env = env_put([machine("m")])
up(env["name"])
destroy(env["name"])

# Restarts reuse the network: no incusbr2, and nothing changes.
paths = ["/1.0/storage-pools/local", "/1.0/networks/incusbr1", "/1.0/profiles/default", "/1.0"]
snapshot = incus_objects(*paths)
for _ in range(2):
    daemon_restart()
    wait_ready()
    assert_eq(managed_networks(), ["incusbr1"])
    assert_eq(incus_objects(*paths), snapshot, "a later bootstrap pass changed something")

# A setup that failed on the taken name (a profile without a NIC, no network)
# mends itself at the next start.
incus("profile", "device", "remove", "default", "eth0")
incus("network", "delete", "incusbr1")
assert_eq(managed_networks(), [])
daemon_restart()
wait_ready()
retry(lambda: assert_eq(managed_networks(), ["incusbr1"]), timeout = 60)
retry(lambda: assert_eq(incus_query("/1.0/profiles/default")["devices"]["eth0"]["network"], "incusbr1"), timeout = 60)
assert_eq(foreign()[:3], before[:3], "the foreign bridge or its port changed")

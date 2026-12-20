describe("Bootstrap on a blank Incus that has only a storage pool makes the bridge, the profile's disk and NIC and the listen address, leaves the pool alone, and a second start changes nothing.")
targets("podman")
requires("incus", "reset", "daemon-config", "daemon-control")

load("lib/spec.star", "machine")
load("lib/bootstrap.star", "BOOTSTRAP", "INCUSOS_API_ONLY", "managed_networks")

# The marker of the IncusOS API must exist before incusd starts, so the daemon runs from the
# start, with bootstrap off until the pool exists.
env_reset(pool = "dir", network = False, profile = "empty", https = "none", privileged = "no", daemon_config = INCUSOS_API_ONLY)
pool = incus_objects("/1.0/storage-pools/local")
assert_eq(managed_networks(), [], "the blank Incus has no networks")

daemon_config(BOOTSTRAP)
srv = wait_ready()

assert_eq(managed_networks(), ["incusbr0"])
net = incus_query("/1.0/networks/incusbr0")
assert_eq(net["config"]["ipv4.nat"], "true")
assert_true(len(net["config"]["ipv4.address"]) > 0)
devs = incus_query("/1.0/profiles/default")["devices"]
assert_eq([devs["root"]["type"], devs["root"]["pool"], devs["root"]["path"]], ["disk", "local", "/"])
assert_eq([devs["eth0"]["type"], devs["eth0"]["network"]], ["nic", "incusbr0"])
assert_eq(incus_query("/1.0")["config"]["core.https_address"], "127.0.0.1:8443")
assert_eq(incus_objects("/1.0/storage-pools/local"), pool, "the pool that existed was not changed")
assert_eq([srv["host"]["storage"]["pool"], srv["host"]["storage"]["driver"]], ["local", "dir"])

# A machine comes up on what bootstrap made.
env = env_put([machine("m")])
up(env["name"])
destroy(env["name"])

# A restart with everything in place changes nothing.
paths = ["/1.0/storage-pools/local", "/1.0/networks/incusbr0", "/1.0/profiles/default", "/1.0"]
snapshot = incus_objects(*paths)
daemon_restart()
wait_ready()
assert_eq(incus_objects(*paths), snapshot, "a second bootstrap pass changed something")

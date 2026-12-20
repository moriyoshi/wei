describe("With bootstrap on, an Incus that already has its own pool, network and profile (different from what bootstrap makes) is not touched.")
targets("podman")
requires("incus", "reset", "daemon-config")

load("lib/bootstrap.star", "BOOTSTRAP", "INCUSOS_API_ONLY", "managed_networks")

env_reset(privileged = "no", daemon_config = INCUSOS_API_ONLY)
incus("network", "set", "incusbr0", "ipv4.nat=false", "user.mine=yes")
incus("storage", "set", "local", "user.mine=yes")
incus("profile", "set", "default", "user.mine=yes")
paths = ["/1.0/storage-pools/local", "/1.0/networks/incusbr0", "/1.0/profiles/default", "/1.0"]
before = incus_objects(*paths)

daemon_config(BOOTSTRAP)
wait_ready()
assert_eq(incus_objects(*paths), before, "bootstrap changed an Incus that was already set up")
assert_eq(len(managed_networks()), 1)

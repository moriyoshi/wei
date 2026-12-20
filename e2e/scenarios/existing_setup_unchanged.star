describe("A whole lifecycle with a private network leaves the pool, the bridge and the default profile that existed before exactly as they were.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "private_net", "forward")

existing = ["/1.0/storage-pools/local", "/1.0/networks/incusbr0", "/1.0/profiles/default"]
before = incus_objects(*existing)

env = env_put([machine("m", networks = [private_net("192.168.66.10"), forward(80, free_port(), auto_correct = True)])])
e = env["name"]
up(e)
snapshot_save(e, "m", "s")
halt(e)
up(e)
destroy(e)

assert_eq(incus_objects(*existing), before)

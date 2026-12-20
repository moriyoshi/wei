describe("The WSL way: bootstrap creates the pool itself, on a path of a btrfs filesystem, and a machine runs on it.")
targets("podman")
requires("incus", "reset", "daemon-config", "btrfs")

load("lib/spec.star", "machine")
load("lib/bootstrap.star", "BOOTSTRAP", "INCUSOS_API_ONLY")

env_reset(pool = "none", network = False, profile = "empty", https = "none", privileged = "no", daemon_config = INCUSOS_API_ONLY, btrfs_mount = True)
daemon_config(BOOTSTRAP)
wait_ready()
assert_eq(incus_query("/1.0/storage-pools/local")["driver"], "btrfs")
env = env_put([machine("m")])
up(env["name"])
destroy(env["name"])

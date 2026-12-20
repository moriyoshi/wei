describe("With no pool, bootstrap needs a path on btrfs; on a path that is not, the daemon says why, creates no pool, and does not loop.")
targets("podman")
requires("incus", "reset", "daemon-config")

load("lib/bootstrap.star", "BOOTSTRAP", "INCUSOS_API_ONLY")

env_reset(pool = "none", network = False, profile = "empty", https = "none", privileged = "no", daemon_config = INCUSOS_API_ONLY)
daemon_config(BOOTSTRAP)

def reported():
    err = server()["host"].get("incus_error", "")
    # First "waiting for Incus to start", then what the setup found.
    assert_contains(err, "failed", "the daemon has not reported the failed setup yet: " + err)
    return err
err = retry(reported, timeout = 120)
assert_contains(err.lower(), "btrfs", "the reported problem says what is wrong")
assert_eq(incus("storage", "list", "-f", "csv")["output"].strip(), "", "no pool was created anyway")

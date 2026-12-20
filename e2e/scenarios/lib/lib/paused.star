# For the scenarios that disturb an environment snapshot while its machines are paused.

load("lib/envsnap.star", "pair", "writer", "blob", "instances", "incus_snapshots")

def paused_save(megabytes = 800):
    """Makes web and db with data enough that a snapshot copy takes seconds, starts an
    environment snapshot and returns once both machines are paused. Returns
    (env name, instances, the operation as started)."""
    env = env_put(pair([writer(), blob(megabytes)]))
    e = env["name"]
    up(e)
    inst = instances(e)
    op = env_snapshot_save(e, "s1", wait = False)
    retry(lambda: assert_eq([status(e, m)["state"] for m in ["web", "db"]], ["saved", "saved"], "both machines are paused"), timeout = 60, every = 0.05)
    return e, inst, op

def all_running(e, inst, within = 120):
    """Both machines run, Incus agrees, and their writers go on."""
    for m in ["web", "db"]:
        wait_state(e, m, "running", timeout = within)
        assert_eq(incus_query("/1.0/instances/" + inst[m])["status"], "Running", m + " is thawed in Incus too")
    for m in ["web", "db"]:
        first = int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1])
        retry(lambda: assert_true(int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1]) > first + 5, m + "'s writer does not advance"), timeout = 30)

def settled(e, inst, snapshot_exists):
    """Nothing temporary is left, and the snapshot is there or not."""
    retry(lambda: assert_eq(leftovers(), []), timeout = 240, every = 2)
    why = "the operation ended as failed and said nothing is changed, yet a snapshot appeared" if not snapshot_exists else "the snapshot is missing"
    assert_eq([s["name"] for s in env_snapshots(e)], ["s1"] if snapshot_exists else [], why)
    for m in ["web", "db"]:
        assert_eq(incus_snapshots(inst[m]), ["s1"] if snapshot_exists else [], "Incus holds on " + m + ": " + why)

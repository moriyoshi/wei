# What a distribution's own journalctl does when the position the daemon remembers is gone (the entries were vacuumed
# away while the agent was away), and that the daemon then says so with a record and goes on without repeating.

load("lib/spec.star", "machine")
load("lib/logs_store.star", "logs_store_on")
load("lib/logs.star", "KILL_AGENT", "entries", "logs_all", "logs_set", "logs_status", "numbered", "wait_records", "wait_state")

def check_cursor(candidates):
    image = None
    for c in candidates:
        if incus("image", "info", c, check = False, timeout = 120)["code"] == 0:
            image = c
            break
    if image == None:
        skip("none of these images exists any more: " + ", ".join(candidates))
    log("using image " + image)
    logs_store_on()
    env = env_put([machine("m", box = image)])
    e = env["name"]
    up(e)
    r = guest_exec(e, "m", "journalctl --version | head -1; command -v systemd-cat logger", check = False)
    log(r["output"])
    if "systemd" not in r["output"]:
        skip("no systemd journal in " + image)

    logs_set(e, "m", True)
    wait_state(e, "m", "following")
    for i in range(10):
        guest_exec(e, "m", "echo 'c %d' | systemd-cat -t cur" % i)
    recs = wait_records(e, "m", "c 9")
    assert_eq(numbered(recs, "c"), list(range(10)))

    # What journalctl itself says about a position that is gone, on this distribution (the numbers go to the log).
    cur = guest_exec(e, "m", "journalctl -o export -n 1 | sed -n 's/^__CURSOR=//p' | head -1")["output"].strip()
    assert_true(cur != "", "journalctl gave no cursor")

    probe = "journalctl -o export -n 1 | grep -E '^(__SEQNUM_ID|__SEQNUM|_BOOT_ID)='; ls -d /var/log/journal /run/log/journal 2>&1; journalctl --disk-usage 2>&1"
    log("journal before: %s" % guest_exec(e, "m", probe, check = False)["output"].replace("\n", " | "))

    # The agent away; lines written, rotated into an archive, and the archive vacuumed away; then more lines.
    guest_exec(e, "m", KILL_AGENT)
    for i in range(10, 20):
        guest_exec(e, "m", "echo 'c %d' | systemd-cat -t cur" % i)
    guest_exec(e, "m", "journalctl --rotate; sleep 2; journalctl --vacuum-time=1s", check = False)
    for i in range(20, 30):
        guest_exec(e, "m", "echo 'c %d' | systemd-cat -t cur" % i)
    log("journal after the vacuum: %s" % guest_exec(e, "m", probe, check = False)["output"].replace("\n", " | "))
    after = guest_exec(e, "m", "journalctl --after-cursor='%s' -o cat -t cur 2>&1 | head -50" % cur.replace("'", ""), check = False)
    log("journalctl --after-cursor with the old position: %s" % after["output"].replace("\n", " | "))

    recs = wait_records(e, "m", "c 29")
    got = numbered(recs, "c")
    assert_eq(got[:10], list(range(10)), "what was kept before changed")
    assert_eq(len(got), len(set(got)), "a line twice: %s" % got)
    assert_eq(got[-1], 29)
    missing = [i for i in range(30) if i not in got]
    gaps = [r for r in recs if r["kind"] == "gap"]
    if missing:
        assert_true(len(gaps) >= 1, "lines %s are missing and no record says so" % missing)
    log("lines missing: %s; gap records: %d" % (missing, len(gaps)))
    st = logs_status(e, "m")
    assert_eq(st["state"], "following")

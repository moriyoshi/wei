describe("With the real store (the store program of the packages): a restart or a kill of the daemon loses no line and repeats none; with the store stopped, the API says 503 log_store_unavailable and the status says failing, and what the machine wrote meanwhile arrives once each when it is back; the same after a kill -9 of the store; with the store's disk full nothing is acknowledged, the status says why, and everything arrives once each when there is room; a restore of a snapshot is marked once and is still marked once after the daemon restarts.")
targets("podman", "host")
requires("incus", "daemon-config", "daemon-control")

load("lib/spec.star", "machine")
load("lib/logs.star", "KILL_AGENT", "entries", "logs_all", "logs_base", "logs_set", "logs_status", "numbered", "wait_records", "wait_state")
load("lib/logs_remote.star", "logd_install", "logd_pid", "logd_remove", "logd_start", "logd_stop", "logd_up")

logd_install()
env = env_put([machine("web")])
e = env["name"]
up(e)

def say(tag, lo, hi):
    guest_exec(e, "web", "for i in $(seq %d %d); do echo \"%s $i\" | systemd-cat -t rem; done" % (lo, hi - 1, tag))

def check(tag, n, why):
    recs = wait_records(e, "web", "%s %d" % (tag, n - 1), timeout = 90)
    got = numbered(recs, tag)
    assert_eq(got, list(range(n)), "%s: %s lines, each once and in order" % (why, tag))
    return recs

logs_set(e, "web", True)
wait_state(e, "web", "following")
say("a", 0, 20)
check("a", 20, "the first lines")

# The daemon restarted: nothing lost, nothing twice, no gap record.
say("b", 0, 10)
daemon_restart()
wait_ready()
say("b", 10, 20)
recs = check("b", 20, "after a restart of the daemon")
assert_eq(numbered(recs, "a"), list(range(20)))
assert_eq([r for r in recs if r["kind"] == "gap"], [], "a restart of the daemon made a gap")

# The daemon killed: the same.
say("c", 0, 10)
daemon_kill()
daemon_start()
wait_ready()
say("c", 10, 20)
recs = check("c", 20, "after the daemon was killed")
assert_eq([r for r in recs if r["kind"] == "gap"], [], "a kill of the daemon made a gap")

# The store stopped: the API says so, the machine goes on writing, and it all arrives when the store is back.
logd_stop()
r = api_request("GET", logs_base(e, "web"))
assert_eq(r["status"], 503, r["body"])
assert_eq(r["json"]["metadata"]["code"], "log_store_unavailable")
retry(lambda: assert_eq(logs_status(e, "web")["state"], "failing"), timeout = 60, every = 1)
assert_true("not running" in logs_status(e, "web").get("reason", ""), "the status: %s" % logs_status(e, "web"))
assert_eq(api_request("PUT", logs_base(e, "web") + "/settings", body = {"enabled": True})["status"], 200, "settings must still work")
say("d", 0, 20)
logd_start()
recs = check("d", 20, "after the store was stopped and started")
assert_eq(numbered(recs, "c"), list(range(20)))
retry(lambda: assert_eq(logs_status(e, "web")["state"], "following"), timeout = 60, every = 1)

# The store killed: the same (what was acknowledged is there; what was not is read again).
say("e", 0, 10)
pid = logd_pid()
sh("kill -9 %d" % pid)
say("e", 10, 20)
logd_up()
recs = check("e", 20, "after the store was killed")
assert_eq(numbered(recs, "d"), list(range(20)))

# The disk of the store full: nothing is acknowledged, the status says why, and nothing is lost when there is room.
logd_stop()
sh("""set -e
mkdir -p /var/lib/wei-logd
mount -t tmpfs -o size=300k,mode=0700 tmpfs /var/lib/wei-logd
chown wei-logd:wei-logd /var/lib/wei-logd
""", timeout = 60)
logd_start()
# A store that is new has no position: the daemon follows from where it connects, so the lines below must not be
# written before it has (it reconnects after a wait, and what came before would never be read): lines are sent until
# one is there.
def connected():
    say("p", 0, 1)
    assert_true(len(numbered(logs_all(e, "web"), "p")) > 0, "no line of the new store yet")
retry(connected, timeout = 150, every = 3)
# Lines that don't compress (the store does), few enough that the machine's own volatile journal keeps them all (it
# rotates out its oldest entries past its size limit, which is not what is tested here) while the store can't.
LINES = 1500
guest_exec(e, "web", "for i in $(seq 0 %d); do echo \"f $i $(head -c 200 /dev/urandom | od -An -tx1 | tr -d ' \\n')\" | systemd-cat -t full; done" % (LINES - 1), timeout = 900)
kept = int(guest_exec(e, "web", "journalctl -t full -o cat | wc -l")["output"].strip())
assert_eq(kept, LINES, "the machine's own journal still has every line (disk: %s)" % guest_exec(e, "web", "journalctl --disk-usage")["output"].strip())
def full():
    st = logs_status(e, "web")
    assert_true(st["state"] == "failing" and "space" in st.get("reason", "").lower(), "not failing for want of space: %s" % st)
retry(full, timeout = 120, every = 2)
sh("mount -o remount,size=512m /var/lib/wei-logd")
def all_in():
    got = numbered(logs_all(e, "web"), "f")
    if got != list(range(LINES)):
        # what the store did meanwhile (a restart of the program, a database set aside), for whoever reads the failure
        diag = sh("systemctl show -p NRestarts,ActiveEnterTimestamp wei-logd.service; ls -la /var/lib/wei-logd /var/lib/wei-logd/quarantine 2>&1 | head -30; journalctl -u wei-logd.service --no-pager | tail -40", check = False)["output"]
        assert_eq(len(got), LINES, "every line once after there is room (%d of %d kept, first %s, last %s)\n%s" % (len(got), LINES, got[:1], got[-1:], diag))
        assert_eq(got, list(range(LINES)), "every line once after there is room")
retry(all_in, timeout = 240, every = 3)
retry(lambda: assert_eq(logs_status(e, "web")["state"], "following"), timeout = 60, every = 1)

# A restore is marked once, and still once after a restart of the daemon.
snapshot_save(e, "web", "s1")
say("g", 0, 5)
snapshot_restore(e, "web", "s1")
wait_state(e, "web", "following", timeout = 120)
say("h", 0, 5)
recs = wait_records(e, "web", "h 4", timeout = 90)
assert_eq(len([r for r in recs if r["kind"] == "restored"]), 1, "the restore is marked once")
daemon_restart()
wait_ready()
say("i", 0, 5)
recs = wait_records(e, "web", "i 4", timeout = 90)
assert_eq(len([r for r in recs if r["kind"] == "restored"]), 1, "the restore is marked again after a restart of the daemon")

logd_remove()

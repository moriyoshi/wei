describe("With the real store (the plugin imbh): a restart or a kill of the daemon loses no line and repeats none; with the plugin off the API says 503 log_store_unavailable and the status says failing, and what the machine wrote meanwhile arrives once each when it is back; the same after a kill -9 of the store's program; a restore of a snapshot is marked once and is still marked once after the daemon restarts. (The old disk-full step is not here: the plugin's volume has a quota, not a mount to shrink; see TODO.md.)")
targets("podman", "host")
requires("incus", "daemon-config", "daemon-control")

load("lib/spec.star", "machine")
load("lib/logs.star", "logs_all", "logs_base", "logs_set", "logs_status", "numbered", "wait_records", "wait_state")
load("lib/logs_plugin.star", "store_config", "store_container", "store_kill", "store_off", "store_on", "store_up")
load("lib/plugin.star", "ppath", "pwait")

env = env_put([machine("web")])
e = env["name"]
up(e)
store_on(e)

# The container is small by default (256 MiB, 1 CPU: one store for each environment), and the setting memory-mib changes the limit of the container
# that is there, which the program's buffers follow when it starts again; nothing of what the plugin keeps is lost by it.
cfg = store_config(e)
assert_eq(cfg.get("limits.memory"), "256MiB", str(cfg))
assert_eq(cfg.get("limits.cpu"), "1", str(cfg))
r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {"memory-mib": "384"}})
assert_eq(r["status"], 200, r["body"])
pwait(e, "imbh", "running")
assert_eq(store_config(e).get("limits.memory"), "384MiB")
assert_eq(incus("exec", store_container(e), "--", "cat", "/sys/fs/cgroup/memory.max")["output"].strip(), str(384 << 20), "the cgroup does not have the limit")
r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {}})
assert_eq(r["status"], 200, r["body"])
pwait(e, "imbh", "running")
assert_eq(store_config(e).get("limits.memory"), "256MiB")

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

# The plugin off: the API says so, the machine goes on writing, and it all arrives when the store is back (its data was kept).
store_off(e)
r = api_request("GET", logs_base(e, "web"))
assert_eq(r["status"], 503, r["body"])
assert_eq(r["json"]["metadata"]["code"], "log_store_unavailable")
assert_true("imbh" in r["body"], "the answer doesn't name the plugin to turn on: %s" % r["body"])
retry(lambda: assert_eq(logs_status(e, "web")["state"], "failing"), timeout = 60, every = 1)
assert_eq(api_request("PUT", logs_base(e, "web") + "/settings", body = {"enabled": True})["status"], 200, "settings must still work")
say("d", 0, 20)
store_on(e)
recs = check("d", 20, "after the store was off and on")
assert_eq(numbered(recs, "c"), list(range(20)))
retry(lambda: assert_eq(logs_status(e, "web")["state"], "following"), timeout = 60, every = 1)

# The program killed: the same (what was acknowledged is there; what was not is read again).
say("e", 0, 10)
killed = store_kill(e)
say("e", 10, 20)
store_up(e, killed)
recs = check("e", 20, "after the store's program was killed")
assert_eq(numbered(recs, "d"), list(range(20)))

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

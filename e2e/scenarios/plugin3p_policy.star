describe("The administrator decides what third-party plugins may be, in plugins.third_party: with mode off nothing is staged or turned on (refused 403 third_party_disabled naming the setting), installed packages stay listed, and (where a daemon that restarts keeps its containers) a plugin that was on is stopped with the setting in its reason and runs again when the mode is any; require_disk_quota refuses a plugin on a pool that can't enforce a disk limit (409 pool_without_quotas) and lets it run on one that can, where the review no longer says the limit is soft; max_per_environment, max_volume_mib and forbid are held at staging and at turning on, naming the field; GET /config/plugins says what is in force.")
targets("fake", "podman", "host")
requires("daemon-config", "egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall")

# (The fake engine keeps its machines in memory: a daemon that restarts forgets them, so each part makes its environment after the restart; the parts that
# need a plugin to be running through a restart are for the real engines.)
def policy():
    r = api_request("GET", "/config/plugins")
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def reconfigure(text):
    daemon_config(text)
    retry(lambda: assert_eq(api_request("GET", "/config/plugins")["status"], 200), timeout = 120)

def fresh():
    env = env_put([machine("web")])
    up(env["name"])
    return env["name"]

def turn_on_body(e, name, digest):
    return {"enabled": True, "accept": pget(e, name)["manifest"]["hash"], "package": digest, "machines": {"all": True}}

pk = p3pack(quota = 2097152)
p3stage(pk)
assert_eq(policy()["mode"], "any")
assert_eq(policy()["sources"], ["file", "url"])

# ---- mode off ----
if TARGET != "fake":
    e = fresh()
    p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
reconfigure("plugins:\n  third_party:\n    mode: \"off\"\n")
assert_eq(policy()["mode"], "off")
if TARGET == "fake":
    e = fresh()
else:
    def parked():
        p = pget(e, "pgbackup")
        assert_eq(p["state"], "error", str(p))
        assert_contains(p["reason"], "plugins.third_party.mode")
    retry(parked, timeout = 120)
r = p3stage(p3pack(name = "other"), expect = 403)
assert_eq(pcode(r), "third_party_disabled")
assert_contains(r["json"]["error"], "plugins.third_party.mode")
if TARGET == "fake":
    bad = api_request("PUT", ppath(e, "pgbackup"), body = turn_on_body(e, "pgbackup", pk["digest"]))
    assert_eq((bad["status"], pcode(bad)), (403, "third_party_disabled"), str(bad)[:300])
assert_eq([x["local_name"] for x in p3packages()], ["pgbackup"], "installed packages stay listed")
assert_eq(pget(e, "probe")["source"]["kind"], "builtin")
reconfigure("plugins:\n  third_party:\n    mode: any\n")
if TARGET != "fake":
    pwait(e, "pgbackup", "running", 180)
    pdisable(e, "pgbackup")
    retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
else:
    e = fresh()

# ---- the disk ----
if TARGET == "fake":
    fake_plugin_pool("dir")
reconfigure("plugins:\n  third_party:\n    require_disk_quota: true\n")
assert_true(policy()["require_disk_quota"])
if TARGET == "fake":
    e = fresh()
soft = policy()["disk_limit"] == "not_enforced"
if soft:
    r = api_request("PUT", ppath(e, "pgbackup"), body = turn_on_body(e, "pgbackup", pk["digest"]))
    assert_eq((r["status"], pcode(r), p3field(r)), (409, "pool_without_quotas", "/volumes"), str(r)[:300])
    assert_eq(pget(e, "pgbackup")["state"], "off")
    if TARGET == "fake":
        fake_plugin_pool("btrfs")
        retry(lambda: assert_eq(policy()["disk_limit"], "enforced"), timeout = 60)
        soft = False
if not soft:
    p = pget(e, "pgbackup")
    assert_eq(p["review"]["disk_limit"], "enforced")
    assert_eq(p["review"].get("disk_note", ""), "")
    assert_true(not p["review"]["elevated"], "an enforced disk limit and no callback: nothing is elevated: " + str(p["review"]))
    p = p3enable(e, "pgbackup", p, machines = {"all": True})
    assert_eq(p["disk_limit"], "enforced")
    pdisable(e, "pgbackup")
    retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
if TARGET == "fake":
    fake_plugin_pool("")

# ---- limits ----
reconfigure("plugins:\n  third_party:\n    max_per_environment: 1\n    max_volume_mib: 4\n    forbid: [machines.list]\n")
pol = policy()
assert_eq((pol["max_per_environment"], pol["max_volume_mib"], pol["forbid"]), (1, 4, ["machines.list"]), str(pol))
r = p3stage(p3pack(name = "bigdata", quota = 8388608), expect = 400)
assert_eq((pcode(r), p3field(r)), ("permission_refused", "/volumes/0/quota_bytes"), str(r)[:300])
r = p3stage(p3pack(name = "caller", callback = True, quota = 2097152), expect = 400)
assert_eq(pcode(r), "permission_refused")
assert_true(p3field(r).startswith("/callbacks"), str(r)[:300])
small = p3pack(name = "small", quota = 2097152)
p3stage(small)
reconfigure("plugins:\n  third_party:\n    max_per_environment: 1\n    max_volume_mib: 4\n")
if TARGET == "fake":
    e = fresh()
p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
r = api_request("PUT", ppath(e, "small"), body = turn_on_body(e, "small", small["digest"]))
assert_eq(r["status"], 400, str(r)[:300])
assert_eq(p3field(r), "/package")
assert_contains(r["json"]["error"], "max_per_environment")
pdisable(e, "pgbackup")
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
p3uninstall(pk["digest"])
p3uninstall(small["digest"])
destroy(e)

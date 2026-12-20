describe("A third-party plugin is updated in place, with a review: a package of the name of one that is installed is another version of it, and staging it beside the one that runs (POST .../:update) shows the diff (what gives the plugin more is marked, the widest first) and changes nothing: an update that widens waits (needs_review) while the old version keeps running, and accepting the hash that was shown switches with the data kept; the previous package is kept, and a rollback goes back to it as it was accepted, no new acceptance; a lower version and another publisher's claim are refused naming /version and /publisher/name until they are said to be meant (allow_downgrade, allow_publisher_change); an update that only narrows needs no widening review; settings are typed (names, bounds): a value outside them is refused naming /config/NAME, a good one reaches the plugin, which is started again to read it, and an update drops the values it no longer takes.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode", "jbody")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall", "p3changes")

SETTINGS = "settings:\n  - {name: workers, title: Workers, description: How many at once, type: int, default: 4, min: 1, max: 16}\n  - {name: mode, type: enum, default: fast, values: [fast, safe]}\n  - {name: banner, type: string, default: hello, max_length: 8}\n"

env = env_put([machine("web")])
e = env["name"]
up(e)

def update(name, body, expect = 200):
    r = api_request("POST", ppath(e, name, "/:update"), body = body)
    assert_eq(r["status"], expect, str(r)[:700])
    return r if expect != 200 else r["json"]["metadata"]

def status():
    return jbody(pcall(e, "GET", "/v1/status", name = "pgbackup"))

v1 = p3pack(version = "1.0.0", extra = SETTINGS)
v2 = p3pack(version = "2.0.0", callback = True, quota = 16777216, extra = SETTINGS)
assert_true(v1["digest"] != v2["digest"])
p3stage(v1)
p = pget(e, "pgbackup")
p3enable(e, "pgbackup", p, machines = {"all": True})
assert_eq(pcall(e, "PUT", "/v1/data", name = "pgbackup", body = "made-by-1.0.0")["status"], 200)
starts1 = status()["starts"]
assert_eq(status()["settings"], {"workers": "4", "mode": "fast", "banner": "hello"}, "the defaults reach the plugin")

# ---- another version is staged beside it ----
p3stage(v2)
assert_eq(sorted([x["version"] for x in p3packages()]), ["1.0.0", "2.0.0"])
p = update("pgbackup", {"package": v2["digest"]})
assert_eq((p["source"]["version"], p["state"], p["enabled"]), ("1.0.0", "running", True), "the old one keeps running: " + str(p)[:300])
u = p["update"]
assert_eq((u["version"], u["digest"], u["widens"], u["elevated"]), ("2.0.0", v2["digest"], True, True), str(u)[:400])
assert_true(p["needs_review"], "an update that widens needs a review")
assert_true("callback:machines.list" in p["unaccepted_permissions"], str(p["unaccepted_permissions"]))
fields = {x["field"]: x for x in u["diff"]}
assert_true(fields["/permissions/callback:machines.list"]["widens"] and fields["/permissions/callback:machines.list"]["change"] == "added", str(u["diff"])[:600])
assert_true(fields["/volumes/data/quota_bytes"]["widens"], str(u["diff"])[:600])
assert_true(u["diff"][0]["widens"], "what widens comes first")
assert_eq(u["blocked"], [])
assert_eq(status()["starts"], starts1, "the running plugin was not touched by staging")
assert_eq(pget(e, "pgbackup")["update"]["digest"], v2["digest"], "the staged update stays across reads")

bad = update("pgbackup", {"package": v2["digest"], "accept": "4" * 64}, expect = 400)
assert_eq(p3field(bad), "/accept", str(bad)[:300])
assert_eq(pget(e, "pgbackup")["source"]["version"], "1.0.0")
p = update("pgbackup", {"package": v2["digest"], "accept": u["hash"]})
p = pwait(e, "pgbackup", "running", 240)
assert_eq((p["source"]["version"], p["source"]["digest"]), ("2.0.0", v2["digest"]))
assert_eq(p.get("update"), None)
assert_eq(p["previous"]["version"], "1.0.0")
assert_true("callback:machines.list" in p["accepted_permissions"], str(p["accepted_permissions"]))
assert_eq(pcall(e, "GET", "/v1/data", name = "pgbackup")["body"], "made-by-1.0.0", "the data is kept across the update")
assert_true(status()["starts"] > starts1, "it is the new package that runs, started again")

# ---- rollback: no new acceptance, the data is not rolled back ----
assert_eq(pcall(e, "PUT", "/v1/data", name = "pgbackup", body = "made-by-2.0.0")["status"], 200)
r = api_request("POST", ppath(e, "pgbackup", "/:rollback"))
assert_eq(r["status"], 200, str(r)[:500])
p = pwait(e, "pgbackup", "running", 240)
assert_eq((p["source"]["version"], p.get("previous")), ("1.0.0", None))
assert_true("callback:machines.list" not in p["accepted_permissions"], "what was accepted for 1.0.0 applies: " + str(p["accepted_permissions"]))
assert_eq(pcall(e, "GET", "/v1/data", name = "pgbackup")["body"], "made-by-2.0.0", "the data is not rolled back")
r = api_request("POST", ppath(e, "pgbackup", "/:rollback"))
assert_eq((r["status"], pcode(r)), (409, "no_previous"), str(r)[:300])

# ---- a lower version, and another publisher's claim ----
v0 = p3pack(version = "0.9.0", extra = SETTINGS)
p3stage(v0)
p = update("pgbackup", {"package": v0["digest"]})
assert_eq([(b["code"], b["pointer"], b["override"]) for b in p["update"]["blocked"]], [("version_lower", "/version", "allow_downgrade")], str(p["update"])[:400])
r = update("pgbackup", {"package": v0["digest"], "accept": p["update"]["hash"]}, expect = 409)
assert_eq((pcode(r), p3field(r)), ("version_lower", "/version"), str(r)[:400])
assert_eq(pget(e, "pgbackup")["source"]["version"], "1.0.0")
r = api_request("POST", ppath(e, "pgbackup", "/:discard-update"))
assert_eq(r["status"], 200, str(r)[:300])
assert_eq(pget(e, "pgbackup").get("update"), None)
r = api_request("POST", ppath(e, "pgbackup", "/:discard-update"))
assert_eq((r["status"], pcode(r)), (409, "no_update"))

other = p3pack(version = "1.1.0", publisher = "Someone Else", extra = SETTINGS)
p3stage(other)
p = update("pgbackup", {"package": other["digest"]})
assert_eq([b["code"] for b in p["update"]["blocked"]], ["publisher_changed"], str(p["update"])[:400])
r = update("pgbackup", {"package": other["digest"], "accept": p["update"]["hash"], "allow_downgrade": True}, expect = 409)
assert_eq((pcode(r), p3field(r)), ("publisher_changed", "/publisher/name"), "a downgrade override is no publisher override: " + str(r)[:400])
update("pgbackup", {"package": other["digest"], "accept": p["update"]["hash"], "allow_publisher_change": True})
p = pwait(e, "pgbackup", "running", 240)
assert_eq((p["source"]["version"], p["source"]["publisher"]), ("1.1.0", "Someone Else"))

# ---- an update that only narrows needs no widening review ----
small = p3pack(version = "1.2.0", publisher = "Someone Else", memory = 32, extra = SETTINGS)
p3stage(small)
p = update("pgbackup", {"package": small["digest"]})
assert_eq((p["update"]["widens"], p["update"]["elevated"], p.get("needs_review", False), p["update"]["blocked"]), (False, False, False, []), str(p["update"])[:500])
update("pgbackup", {"package": small["digest"], "accept": p["update"]["hash"]})
p = pwait(e, "pgbackup", "running", 240)
assert_eq(p["source"]["version"], "1.2.0")

# ---- settings are typed ----
def setting(cfg, expect = 200):
    r = api_request("PUT", ppath(e, "pgbackup", "/settings"), body = {"config": cfg})
    assert_eq(r["status"], expect, str(r)[:500])
    return r
for cfg, field in [({"workers": "17"}, "/config/workers"), ({"workers": "0"}, "/config/workers"), ({"workers": "many"}, "/config/workers"), ({"mode": "slow"}, "/config/mode"),
                   ({"banner": "123456789"}, "/config/banner"), ({"nope": "1"}, "/config/nope")]:
    r = setting(cfg, expect = 400)
    assert_eq(p3field(r), field, str(r)[:300])
assert_eq(status()["settings"]["workers"], "4", "a refused value changed nothing")
starts = status()["starts"]
setting({"workers": "8", "mode": "safe"})
def started_again():
    s = status()
    assert_eq((s["settings"]["workers"], s["settings"]["mode"], s["settings"]["banner"]), ("8", "safe", "hello"))
    assert_true(s["starts"] > starts, "the plugin was started again to read the settings")
retry(started_again, timeout = 120)
assert_eq(pget(e, "pgbackup")["config"], {"workers": "8", "mode": "safe"})
# An update that takes fewer workers drops a value that no longer fits (and says so in the log), and keeps the others.
tight = p3pack(version = "1.3.0", publisher = "Someone Else", memory = 32, extra = SETTINGS.replace("min: 1, max: 16", "min: 1, max: 4"))
p3stage(tight)
p = update("pgbackup", {"package": tight["digest"]})
update("pgbackup", {"package": tight["digest"], "accept": p["update"]["hash"]})
p = pwait(e, "pgbackup", "running", 240)
assert_eq(p["config"], {"mode": "safe"}, str(p["config"]))
assert_contains("\n".join(p3changes(e)), "settings the new package does not take were dropped: workers")
log = "\n".join(p3changes(e) + p3changes())
assert_contains(log, "update-stage pgbackup")
assert_contains(log, "rollback pgbackup")
assert_contains(log, "refuse pgbackup")

# ---- uninstalling: the package that runs is in use; the others are not ----
r = api_request("DELETE", "/plugin-packages/" + tight["digest"])
assert_eq((r["status"], pcode(r)), (409, "plugin_in_use"), str(r)[:300])
p3uninstall(v2["digest"])
pdisable(e, "pgbackup", delete_data = True)
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
for pk in [v1, v0, other, small, tight]:
    p3uninstall(pk["digest"])
assert_eq(len(p3packages()), 0)
destroy(e)

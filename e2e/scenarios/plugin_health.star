describe("A plugin reports its health and the daemon keeps it for diagnosis: the manifest names the health endpoint, the daemon asks it right after the plugin starts, every few seconds while it runs and on demand, and keeps the last answer (overall ok, degraded or failing, with each check's name, state, short detail and numbers) and the changes it has seen; what the plugin says is validated and cleaned (a report that is not understood, one with a state or a field that does not exist, one that is too large and one that is too slow are each a failing probe named probe, never a crash), a failing health does not stop or restart the plugin, and a plugin that is not running shows its last answer marked stale. `wei plugin status` prints it, and the change log has the changes of the whole.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "pprobe", "phealth", "pset_health", "pclear_health")

env = env_put([machine("web")])
e = env["name"]
up(e)
penable(e)

# ---- asked right after it started: ok, with the plugin's own check ----
h = phealth(e, "ok")
assert_eq([c["name"] for c in h["checks"]], ["data"], str(h))
assert_eq(h["checks"][0]["state"], "ok")
assert_true(h["probes"] >= 1 and h["duration_ms"] >= 0 and not h.get("stale", False), str(h))
assert_eq(h["history"], [], "a plugin that starts well has no change to tell")

# ---- degraded, then failing (its check says so, whatever its overall word), then well ----
pset_health(e, {"status": "degraded", "checks": [{"name": "disk", "state": "degraded", "detail": "90% full\n(of 64 MiB)", "value": 90, "unit": "%"}]})
h = phealth(e, "degraded")
disk = h["checks"][0]
assert_eq((disk["name"], disk["detail"], disk["value"], disk["unit"]), ("disk", "90% full (of 64 MiB)", 90, "%"), "the detail is one line: " + str(disk))
pset_health(e, {"status": "ok", "checks": [{"name": "disk", "state": "failing", "detail": "full"}]})
phealth(e, "failing")
pclear_health(e)
h = phealth(e, "ok")
changes = [(c.get("check", ""), c.get("from", ""), c["to"]) for c in h["history"]]
assert_eq(changes, [("", "ok", "degraded"), ("disk", "", "degraded"), ("", "degraded", "failing"), ("disk", "degraded", "failing"), ("", "failing", "ok"), ("disk", "failing", "ok")], str(h["history"]))
assert_eq(pget(e)["state"], "running")

# ---- what the plugin says is validated: each is a failing probe, and the plugin goes on ----
for what, report, query, want in [
    ("a state that does not exist", {"status": "great", "checks": []}, "", "not understood"),
    ("a field that is not known", {"status": "ok", "checks": [], "extra": 1}, "", "unknown field"),
    ("not a report", "<html>hello</html>", "", "not understood"),
    ("a check named badly", {"status": "ok", "checks": [{"name": "Not A Name", "state": "ok"}]}, "", "checks/0/name"),
    ("too large", {"status": "ok", "checks": [{"name": "a", "state": "ok", "detail": "x" * 20000}]}, "", "larger"),
]:
    pset_health(e, report, query)
    h = phealth(e, "failing")
    assert_eq([c["name"] for c in h["checks"]], ["probe"], what + ": " + str(h))
    assert_contains(h["checks"][0]["detail"], want)
    pclear_health(e)
    phealth(e, "ok")
# Too slow: the daemon gives up after a few seconds, and says so.
pset_health(e, "", "?delay_ms=9000")
h = phealth(e, "failing", timeout = 120)
assert_contains(h["checks"][0]["detail"], "did not answer")
pclear_health(e)
phealth(e, "ok")
p = pget(e)
assert_eq((p["state"], p["restarts"]), ("running", 0), "a failing health did not restart the plugin: " + str(p))

# ---- the command line ----
pset_health(e, {"status": "degraded", "checks": [{"name": "disk", "state": "degraded", "detail": "nearly full", "value": 61, "unit": "MiB"}]})
phealth(e, "degraded")
out = cli("plugin", "status", "probe", "--env", e, "--probe")["output"]
for w in ["health: degraded", "disk", "nearly full", "[61 MiB]", "changes seen since the daemon started"]:
    assert_contains(out, w)
pclear_health(e)
phealth(e, "ok")

# ---- the change log has what happened to the plugin as a whole ----
r = api_request("GET", "/changes?environment=" + e + "&kind=plugin&limit=200")
assert_eq(r["status"], 200, str(r))
mine = [(x["action"], x["outcome"]) for x in r["json"]["metadata"]["entries"] if x["action"] == "health"]
assert_true(("health", "failed") in mine and ("health", "ok") in mine, "the change log: " + str(mine))

# ---- not running: the last answer, marked stale ----
halt(e)
p = pwait(e, "probe", "stopped", timeout = 150)
assert_true(p["health"]["stale"], str(p["health"]))
assert_eq(pprobe(e)["health"]["stale"], True, "asking a plugin that does not run asks nothing")
up(e)
pwait(e, "probe", "running", timeout = 150)
h = phealth(e, "ok")
assert_true(not h.get("stale", False), str(h))
pdisable(e)
destroy(e)

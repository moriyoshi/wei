describe("A plugin lives as long as its environment has a running machine, and its data lives as long as the person says: it runs while a machine of the environment runs, stops a little after the last one halts or is destroyed (a call to it then is refused as plugin_down, not hung), starts again with the next machine and finds its data; destroying every machine, the last too, never touches the data volume; turning the plugin off keeps the data and turning it on finds it, unless the person says --delete-data; removing the environment deletes the data, always, and never asks about it (the person is asked only about their own volumes; a request to keep it is refused naming /volumes), and the plugin's container goes first.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")

def vols(e):
    r = api_request("GET", "/environments/" + e + "/volumes")
    assert_eq(r["status"], 200, str(r))
    return {v["name"]: v for v in r["json"]["metadata"]}

def none_left(e):
    r = api_request("GET", "/environments/" + e + "/volumes")
    assert_true(r["status"] == 404 or (r["status"] == 200 and r["json"]["metadata"] == []), str(r))

def starts(e):
    return json.decode(pcall(e, "GET", "/v1/status")["body"])["starts"]

env = env_put([machine("web")])
e = env["name"]
up(e)
penable(e)
assert_eq(pcall(e, "PUT", "/v1/data", body = "first")["status"], 200)
assert_eq(starts(e), 1)

# ---- halting the last running machine stops the plugin after a grace ----
halt(e)
p = pwait(e, "probe", "stopped", timeout = 150)
assert_true(p["enabled"], "stopped is not off: " + str(p))
assert_eq(pcode(pcall(e, "GET", "/v1/status", expect = 503)), "plugin_down", "a call to a plugin that is down is refused, not hung")
assert_true("wei-plugin-probe" in vols(e), "the data volume stayed")

# ---- the next machine starts it again, and it finds its data ----
up(e)
pwait(e, "probe", "running", timeout = 150)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "first")
assert_eq(starts(e), 2, "a second start, with the data of the first")

# ---- destroying the last machine does not touch the data ----
destroy(e)
pwait(e, "probe", "stopped", timeout = 150)
assert_eq(vols(e)["wei-plugin-probe"]["source"], "plugin:probe", "destroying machines kept the data volume: " + str(vols(e).keys()))
up(e)
pwait(e, "probe", "running", timeout = 150)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "first")
assert_eq(starts(e), 3)

# ---- off keeps the data, on finds it ----
off = pdisable(e)
assert_eq((off["enabled"], off["state"]), (False, "off"))
assert_eq(off["data_volume"], "wei-plugin-probe", "off says where the data stays")
assert_true("wei-plugin-probe" in vols(e))
penable(e)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "first", "turned on again, the plugin found its data")
assert_eq(starts(e), 4)

# ---- off with --delete-data does not ----
pdisable(e, delete_data = True)
assert_true("wei-plugin-probe" not in vols(e), "the data was deleted: " + str(vols(e).keys()))
penable(e)
r = pcall(e, "GET", "/v1/data", expect = 200)
assert_eq(r["status"], 404, "a fresh volume has nothing: " + str(r))
assert_eq(starts(e), 1, "and the start counter began again")
assert_eq(pcall(e, "PUT", "/v1/data", body = "second")["status"], 200)

# ---- the command line: off keeps the data unless told, and asks before deleting ----
out = cli("plugin", "disable", "probe", "--env", e)["output"]
assert_contains(out, "stays")
assert_true("wei-plugin-probe" in vols(e))
penable(e)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "second")
asked = cli("plugin", "disable", "probe", "--delete-data", "--env", e, stdin = "n\n", check = False)
assert_true(asked["code"] != 0, "deleting the data needs a yes: " + str(asked))
assert_eq(pget(e)["state"], "running", "a no turned nothing off")
assert_true("wei-plugin-probe" in vols(e))

# ---- removing the environment: the data of a plugin is deleted, always (it is not the person's data, so nothing asks about it) ----
destroy(e)
assert_true("wei-plugin-probe" in vols(e), "destroying the last machine left the data")

# Keep has nothing of the person's to keep here: refused, naming the field and the plugin, and nothing is removed.
r = api_request("DELETE", "/environments/" + e + "?volumes=keep")
assert_eq(r["status"], 400, "a request to keep the data of a plugin is refused: " + str(r))
assert_contains(str(r["json"]), "/volumes")
assert_contains(str(r["json"]), "probe")
assert_eq(api_request("GET", "/environments/" + e)["status"], 200, "a refusal removed the environment")
assert_true("wei-plugin-probe" in vols(e), "a refusal removed the data")

# The person's own volume next to it is the one the question is about; the plugin's is said, not asked.
r = api_request("POST", "/environments/" + e + "/volumes", {"name": "mine", "kind": "shared", "size_bytes": 64 * 1024 * 1024})
assert_eq(r["status"], 200, str(r))
r = api_request("DELETE", "/environments/" + e)
assert_eq(r["status"], 400, "the person's volume needs an answer: " + str(r))
assert_contains(str(r["json"]), "/volumes")
assert_contains(str(r["json"]), "mine")
assert_contains(str(r["json"]), "plugin probe")
assert_true("wei-plugin-probe" not in str(r["json"]), "the plugin's volume is not one the person is asked about: " + str(r["json"]))

# Keep: the person's volume stays, the plugin's data goes (its container first).
env_delete(e, volumes = "keep")
assert_eq(api_request("GET", "/environments/" + e)["status"], 404)
kept = vols(e)
assert_eq(sorted(kept.keys()), ["mine"], "the plugin's data was kept: " + str(kept.keys()))
assert_true(kept["mine"].get("kept") == True, str(kept["mine"]))
log_ = api_request("GET", "/changes?kind=volume&environment=" + e + "&limit=100")["json"]["metadata"]
log_ = log_["entries"] if type(log_) == "dict" else log_
gone = [x for x in log_ if x["action"] == "delete" and x["subject"] == "wei-plugin-probe" and x["outcome"] == "ok" and "environment was removed" in x["detail"]]
assert_eq(len(gone), 1, "the change log has the deletion of the plugin's data with the environment: " + str(log_))
assert_contains(gone[0]["detail"], "for the plugin probe")
assert_eq(api_request("DELETE", "/environments/" + e + "/volumes/mine")["status"], 200)
none_left(e)

# An environment of the same name that is made again has none of the data.
again = env_put([machine("web")], update = env)
assert_eq(again["name"], e)
up(e)
penable(e)
r = pcall(e, "GET", "/v1/data", expect = 200)
assert_eq(r["status"], 404, "the plugin's data did not survive the removal: " + str(r))
assert_eq(starts(e), 1, "and the start counter began again")
# A plugin that has stopped (its machines are gone) is removed with the environment all the same: Incus refuses to stop a stopped container,
# which once left it, and the data on it, behind.
destroy(e)
pwait(e, "probe", "stopped", timeout = 150)
env_delete(e)
none_left(e)

# Delete (and the same with the plugin's data alone, with nothing to ask): it goes with the environment.
e2 = env_put([machine("web")])["name"]
up(e2)
penable(e2)
destroy(e2)
env_delete(e2, volumes = "delete")
none_left(e2)
assert_eq(api_request("GET", "/environments/" + e2)["status"], 404)

# With the plugin's data the only volume there is no question: the removal is not refused, and the data goes.
e3 = env_put([machine("web")])["name"]
up(e3)
penable(e3)
destroy(e3)
assert_true("wei-plugin-probe" in vols(e3))
env_delete(e3)
none_left(e3)
assert_eq(api_request("GET", "/environments/" + e3)["status"], 404)

# The command line says it, and asks only about the person's volumes.
e4 = env_put([machine("web")])["name"]
up(e4)
penable(e4)
destroy(e4)
refused = cli("env", "remove", e4, "--keep-volumes", check = False)
assert_true(refused["code"] != 0, str(refused))
assert_contains(refused["output"], "probe")
assert_true("wei-plugin-probe" in vols(e4), "a refused removal removed the data")
out = cli("env", "remove", e4)["output"]
assert_contains(out, "data of the plugin probe was deleted")
none_left(e4)

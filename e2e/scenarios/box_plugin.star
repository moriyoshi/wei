describe("A launch can turn plugins on in the new environment, as a person does after the fact: the manifest hash the person saw is the word (the plugins the daemon ships are listed with their manifests before any environment exists), every entry is checked before anything is made (an unknown plugin, a stale hash, a plugin listed twice, a scope that names a machine the launch does not make, each refused naming /plugins/N/...), the plugin is on and running when the machine comes up and carries its socket from the first boot, the change log has the same line as for any enable, by the person, a refused launch leaves no environment and no plugin behind, destroying the last machine of the environment keeps it (with the plugin on and its data) until it is removed, and removing it deletes the plugin and its data so that the name can be launched again with the same plugin.")
targets("fake")
load("lib/spec.star", "a_box")
load("lib/plugin.star", "ppath", "pget", "pwait", "pcall", "jbody")

box = a_box()
before = sorted([x["name"] for x in envs()])

# ---- what a person reads before the environment exists ----
r = api_request("GET", "/plugins/shipped")
assert_eq(r["status"], 200, str(r))
shipped = {x["name"]: x for x in r["json"]["metadata"]}
assert_contains(shipped.keys(), "probe")
hash = shipped["probe"]["manifest"]["hash"]
assert_true(len(hash) >= 32, str(shipped["probe"]))
assert_eq(shipped["probe"]["source"]["kind"], "builtin")
assert_true(len(shipped["probe"]["manifest"]["permissions"]) > 0, "the permissions are there to be read")

def refused(name, plugins, pointer, status = 400):
    r = box_launch(box["id"], env = name, plugins = plugins, expect_fail = status)
    assert_eq(r["http_status"], status, str(r))
    assert_contains(str(r), pointer, "the refusal names the field")
    assert_eq(sorted([x["name"] for x in envs()]), before, "a refused launch made an environment")
    return r

# ---- every entry is checked before anything is made ----
refused("nolaunch", [{"name": "probe", "accept": hash}, {"name": "nothing", "accept": hash}], "/plugins/1/name")
refused("nolaunch", [{"name": "probe", "accept": "not-the-hash"}], "/plugins/0/accept")
refused("nolaunch", [{"name": "probe"}], "/plugins/0/accept")
refused("nolaunch", [{"name": "probe", "accept": hash}, {"name": "probe", "accept": hash}], "/plugins/1/name")
refused("nolaunch", [{"name": "probe", "accept": hash, "machines": {"all": True}}], "/plugins/0/machines")
refused("nolaunch", [{"name": "probe", "accept": hash, "machines": {"names": ["other"]}}], "/plugins/0/machines/names/0")
refused("nolaunch", [{"name": "probe", "accept": hash, "package": "a" * 64}], "/plugins/0/package")
assert_eq(api_request("GET", "/environments/nolaunch")["status"], 404)

# ---- a launch with the plugin on ----
r = box_launch(box["id"], plugins = [{"name": "probe", "accept": hash}])
e = r["environment"]
assert_eq(r["status"], "succeeded", str(r))
p = pget(e)
assert_eq(p["enabled"], True, str(p))
assert_eq(p["accepted_hash"], hash, "what the person accepted is stored with the plugin")
assert_eq(sorted(p["accepted_permissions"]), sorted([x["id"] for x in shipped["probe"]["manifest"]["permissions"]]))
assert_eq(env_get(e)["machines"][0]["state"], "running")
p = pwait(e, "probe", "running")

# The guest agent carried the plugin's socket: the machine calls it, and the daemon says which machine did.
def linked():
    links = {l["machine"]: l["state"] for l in pget(e)["links"]}
    assert_eq(links, {e: "connected"}, str(pget(e)["links"]))
retry(linked, timeout = 20)
r = pcall(e, "GET", "/v1/status")
assert_eq(r["status"], 200, str(r))

# The change log has the line of a plugin turned on, by the person, and the launch's own operation.
log_ = api_request("GET", "/changes?environment=" + e + "&kind=plugin&limit=100")["json"]["metadata"]["entries"]
mine = [c for c in log_ if c["action"] == "enable" and c["subject"] == "probe"]
assert_eq(len(mine), 1, str(log_))
assert_eq((mine[0]["by"], mine[0]["by_class"], mine[0]["outcome"]), ("person", "person", "ok"), str(mine[0]))

# The name is short on purpose: a Unix socket's path is limited, and a launch's machine is named like its environment.
# A name that is taken is the launch's conflict, and turns nothing on.
dup = box_launch(box["id"], env = e, plugins = [{"name": "probe", "accept": hash}], expect_fail = 409)
assert_eq(dup["http_status"], 409, str(dup))

# ---- destroying the last machine leaves the plugin and its data, and the environment they are in ----
# An environment launched with no plugin is forgotten with its last machine; one with a plugin on is not (docs/plugins.md, "Where it keeps its
# data"): the plugin's data is deleted only with the environment, so the person removes it with Remove environment. Forgetting it would leave
# the plugin on and its data without an environment to remove them from.
def plugin_data(e):
    r = api_request("GET", "/environments/" + e + "/volumes")
    assert_eq(r["status"], 200, str(r))
    return [v["name"] for v in r["json"]["metadata"] if v["source"] == "plugin:probe"]

assert_eq(plugin_data(e), ["wei-plugin-probe"], "the plugin made its data volume")
d = destroy(e)
env = env_get(e)
assert_true(env.get("launched_from", "") != "", "the environment is still the launched one: " + str(env))
assert_eq([m["state"] for m in env["machines"]], ["not_created"], str(env))
assert_true(e in [x["name"] for x in envs()], "the environment is listed")
assert_eq(pget(e)["enabled"], True, "the plugin is still on")
assert_eq(plugin_data(e), ["wei-plugin-probe"], "its data stays")
assert_contains(str(op_events(d["id"])), "Kept the environment", "the destroy says it kept it")

# Removing the environment stops the plugin and deletes its data (no volume of the person's: nothing to say about volumes); a relaunch of the
# name with the same plugin is then not refused as "on already".
env_delete(e)
env_get(e, expect_fail = 404)
assert_eq(api_request("GET", ppath(e, "probe"))["status"], 404, "the plugin went with the environment")
r = box_launch(box["id"], env = e, plugins = [{"name": "probe", "accept": hash}])
assert_eq(r["status"], "succeeded", str(r))
pwait(e, "probe", "running")

# The scenario's own end (the session removes an environment that is left, with `delete`) is the same path as a person's.

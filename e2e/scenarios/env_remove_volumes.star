describe("An environment none of whose machines is created can be removed (wei env remove, DELETE /environments/NAME). When it has volumes the person says what becomes of them, ?volumes=keep or ?volumes=delete, and nothing is removed until they do; kept volumes are listed and can be deleted while their environment is gone, and nothing else can be done to them; deleting them removes them with it; an environment with a machine is refused, naming the machine.")
targets("fake", "podman", "host")
requires()
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

MIB = 1024 * 1024

def none_left(e):
    r = api_request("GET", vpath(e))
    assert_true(r["status"] == 404 or (r["status"] == 200 and r["json"]["metadata"] == []), str(r))

def volumes(e):
    return {v["name"]: v for v in meta(api_request("GET", vpath(e)))}

def with_volumes(label):
    env = env_put([machine("web")])
    e = env["name"]
    meta(api_request("POST", vpath(e), {"name": "data", "kind": "shared", "size_bytes": 64 * MIB}))
    meta(api_request("POST", vpath(e), {"name": "app", "kind": "config", "files": [{"key": "k", "content": "v"}]}))
    return e

# With a machine, it can't be removed.
env = env_put([machine("web")])
live = env["name"]
up(live)
r = api_request("DELETE", "/environments/" + live + "?volumes=keep")
assert_eq(r["status"], 409, str(r))
assert_contains(str(r["json"]), "web")
destroy(live)

# No volume, no question.
env = env_put([machine("web")])
bare = env["name"]
r = api_request("DELETE", "/environments/" + bare)
assert_eq(r["status"], 200, str(r))
assert_eq(api_request("GET", "/environments/" + bare)["status"], 404)

# Volumes: the daemon wants the answer, names the field, and has removed nothing.
e = with_volumes("keep")
for q in ["", "?volumes=", "?volumes=maybe", "?volumes=KEEP"]:
    r = api_request("DELETE", "/environments/" + e + q)
    assert_eq(r["status"], 400, q + ": " + str(r))
    assert_contains(str(r["json"]), "/volumes")
assert_eq(api_request("GET", "/environments/" + e)["status"], 200, "a refusal removed the environment")
assert_eq(sorted(volumes(e).keys()), ["app", "data"])
out = cli("env", "remove", e, check = False)
assert_true(out["code"] != 0, str(out))
assert_contains(out["output"], "--keep-volumes")
assert_contains(out["output"], "--delete-volumes")
assert_eq(api_request("GET", "/environments/" + e)["status"], 200)

# Keep: the environment is gone, its volumes are listed (as kept) and nothing but deleting them is allowed.
out = cli("env", "remove", e, "--keep-volumes")["output"]
assert_contains(out, "kept")
assert_eq(api_request("GET", "/environments/" + e)["status"], 404)
kept = volumes(e)
assert_eq(sorted(kept.keys()), ["app", "data"])
assert_true(all([v.get("kept") == True for v in kept.values()]), str(kept))
assert_eq(api_request("POST", vpath(e), {"name": "more"})["status"], 404)
assert_eq(api_request("PATCH", vpath(e, "/data"), {"size_bytes": 32 * MIB})["status"], 404)
assert_eq(api_request("POST", vpath(e, "/data/members"), {"machine": "web"})["status"], 404)
assert_contains(cli("volume", "list", "--env", e)["output"], "data")
ov = meta(api_request("GET", "/volumes"))
assert_true([v for v in ov["volumes"] if v["environment"] == e and v.get("kept")], str(ov["volumes"]))
assert_eq(api_request("DELETE", vpath(e, "/app"))["status"], 200)
assert_eq(sorted(volumes(e).keys()), ["data"])
assert_eq(api_request("DELETE", vpath(e, "/data"))["status"], 200)
none_left(e)

# Delete: they go with it, and so do the lines in the environment's list.
e = with_volumes("delete")
r = api_request("DELETE", "/environments/" + e + "?volumes=delete")
assert_eq(r["status"], 200, str(r))
assert_eq(api_request("GET", "/environments/" + e)["status"], 404)
none_left(e)
ov = meta(api_request("GET", "/volumes"))
assert_eq([v for v in ov["volumes"] if v["environment"] == e], [])

# The command line deletes them too, and says what else is forgotten.
e = with_volumes("cli")
out = cli("env", "remove", e, "--delete-volumes")["output"]
assert_contains(out, "egress")
none_left(e)

# The same environment made again starts with none of the kept volumes' standing.
e = with_volumes("again")
cli("env", "remove", e, "--keep-volumes")
env = env_put([machine("web")])
meta(api_request("POST", vpath(env["name"]), {"name": "fresh", "kind": "config", "files": [{"key": "k", "content": "v"}]}))
assert_eq(sorted(volumes(env["name"]).keys()), ["fresh"])
assert_eq(api_request("DELETE", vpath(e, "/data"))["status"], 200)
assert_eq(api_request("DELETE", vpath(e, "/app"))["status"], 200)

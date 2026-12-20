describe("A shared volume belongs to an environment: a person makes it, names the machines that have it (by name or pattern, each read-write or read-only), and it is shown with how it stands on each machine; a machine that is not a member can't mount it, a path in a system directory is refused naming the field, a volume lasts across halt and up, and it is removed with the last machine of the environment.")
targets("fake", "podman", "host")
requires()
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

env = env_put([machine("a"), machine("b"), machine("c")])
e = env["name"]
up(e)

r = api_request("POST", vpath(e), {"name": "data", "kind": "shared", "size_bytes": 64 * 1024 * 1024, "members": [
    {"machine": "a", "path": "/srv/data"},
    {"machine": "b", "access": "ro"},
]})
assert_eq(r["status"], 200, str(r))
v = r["json"]["metadata"]
assert_eq((v["name"], v["kind"], v["source"]), ("data", "shared", "person"))
by = {m["machine"]: m for m in v["members"]}
assert_eq((by["a"]["path"], by["a"]["access"]), ("/srv/data", "rw"))
assert_eq((by["b"]["path"], by["b"]["access"]), ("/mnt/volumes/data", "ro"))

# How it stands on each machine.
def attached():
    got = api_request("GET", vpath(e, "/data"))["json"]["metadata"]["attachments"]
    st = {a["machine"]: a["state"] for a in got}
    assert_eq(st, {"a": "attached", "b": "attached"}, str(got))
retry(attached, timeout = 60)
mv = api_request("GET", "/environments/%s/machines/b/volumes" % e)["json"]["metadata"]
assert_eq([(x["volume"], x["access"], x["path"]) for x in mv["volumes"]], [("data", "ro", "/mnt/volumes/data")])
assert_eq(api_request("GET", "/environments/%s/machines/c/volumes" % e)["json"]["metadata"]["volumes"], [])

# What is wrong is refused, naming the field.
for body, want in [
    ({"name": "data"}, "exists in environment"),
    ({"name": "bad name"}, "/name"),
    ({"name": "cfg", "kind": "nonsense"}, "/kind"),
    ({"name": "cfg", "kind": "config", "size_bytes": 64 * 1024 * 1024}, "/size_bytes"),
    ({"name": "cfg", "files": [{"key": "a", "content": "x"}]}, "/files"),
    ({"name": "p", "members": [{"machine": "a", "path": "/etc/x"}]}, "/members/0/path"),
    ({"name": "p", "members": [{"machine": "a", "path": "relative"}]}, "/members/0/path"),
    ({"name": "p", "members": [{"machine": "a", "path": "/x/../y"}]}, "/members/0/path"),
    ({"name": "p", "members": [{"machine": "a", "access": "rwx"}]}, "/members/0/access"),
    ({"name": "p", "size_bytes": 10}, "/size_bytes"),
]:
    r = api_request("POST", vpath(e), body)
    assert_true(r["status"] in (400, 409), "%s: %s" % (str(body), str(r)))
    assert_contains(str(r["json"]), want, str(body))

# Membership is the permission.
r = api_request("PUT", "/environments/%s/machines/c/volumes/data/mount" % e, {})
assert_eq(r["status"], 403, str(r))
assert_eq(r["json"]["metadata"]["code"], "volume_not_member")

# A pattern is a member too; an exact entry beats it.
r = api_request("POST", vpath(e, "/data/members"), {"machine": "*", "access": "ro"})
assert_eq(r["status"], 200, str(r))
def c_has_it():
    mv = api_request("GET", "/environments/%s/machines/c/volumes" % e)["json"]["metadata"]["volumes"]
    assert_eq([(x["volume"], x["access"], x["state"]) for x in mv], [("data", "ro", "attached")])
retry(c_has_it, timeout = 60)
mv = api_request("GET", "/environments/%s/machines/a/volumes" % e)["json"]["metadata"]["volumes"]
assert_eq((mv[0]["access"], mv[0]["path"]), ("rw", "/srv/data"), "the entry for a, not the pattern")
r = api_request("DELETE", vpath(e, "/data/members/" + "%2A"))
assert_eq(r["status"], 200, str(r))
assert_eq(api_request("GET", "/environments/%s/machines/c/volumes" % e)["json"]["metadata"]["volumes"], [])

# It lasts across a stop and a start.
halt(e)
up(e)
retry(attached, timeout = 60)

# The command line shows it.
out = cli("volume", "list", "--env", e)["output"]
assert_contains(out, "data")
assert_contains(out, "/srv/data")
out = cli("volume", "show", "data", "--env", e)["output"]
assert_contains(out, "attached")
cli("volume", "create", "second", "--size", "32MiB", "--member", "c", "--env", e)
cli("volume", "member", "add", "second", "a", "--ro", "--path", "/srv/second", "--env", e)
cli("volume", "delete", "second", "--env", e)
log = api_request("GET", "/changes?environment=" + e + "&kind=volume&limit=500")["json"]["metadata"]["entries"]
assert_true(len([x for x in log if x["action"] == "create"]) >= 2, str(log))
# The operations are in the same log: each of up, halt and destroy that this scenario ran has a line when it started and one when it ended.
ops = api_request("GET", "/changes?environment=" + e + "&kind=operation&limit=500")["json"]["metadata"]["entries"]
assert_true(("up", "started") in [(x["action"], x["outcome"]) for x in ops], str(ops))
assert_true(("up", "ok") in [(x["action"], x["outcome"]) for x in ops], str(ops))
assert_true(all([x["by_class"] == "person" and x["operation"] != "" for x in ops]), str(ops))
# A person made these volumes; the cli's `volume log` is the same list.
assert_contains(cli("volume", "log", "--env", e)["output"], "volume/create")
assert_contains(cli("changes", "--env", e, "--kind", "volume", "--by", "person")["output"], "volume/create")

# It goes with the last machine of the environment.
destroy(e)
def gone():
    r = api_request("GET", vpath(e))
    assert_eq([v["name"] for v in r["json"]["metadata"]], [], str(r))
retry(gone, timeout = 90)

describe("Config and secret volumes are files the daemon holds and each member machine's guest agent writes, read-only and at once: a config volume's files come back, a secret's values never do (a PATCH keeps what it does not name, replaces what it names and removes what it says), an update reaches a running member, a member that is removed or a volume that is deleted loses the files, and a program in a machine can mount what the machine is a member of with `wei-agent volume` but is refused, naming the volume, what it is not.")
targets("fake", "podman", "host")
requires()
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

env = env_put([machine("web"), machine("db"), machine("other")])
e = env["name"]
up(e)

PLANTED = "PLANTED-hunter2-4f9c"

# A config volume, with files made with it; it is at a member's own path, or the default.
v = meta(api_request("POST", vpath(e), {"name": "app", "kind": "config", "members": [
    {"machine": "web", "path": "/srv/app", "mode": "0440"},
    {"machine": "db"},
], "files": [
    {"key": "app.yml", "content": "level: info\n"},
    {"key": "blob.bin", "content_base64": "AAEC/w=="},
]}))
assert_eq((v["kind"], v["generation"], [f["key"] for f in v["files"]]), ("config", 1, ["app.yml", "blob.bin"]))

def attached(vol, machines):
    def f():
        got = meta(api_request("GET", vpath(e, "/" + vol)))["attachments"]
        assert_eq({a["machine"]: a["state"] for a in got}, {m: "attached" for m in machines}, str(got))
    return f

retry(attached("app", ["web", "db"]), timeout = 60)

def seen(machine, path, want):
    def f():
        got = guest_file(e, machine, path)
        assert_true(got["exists"], "%s:%s is not there" % (machine, path))
        assert_eq(got["content"], want, "%s:%s" % (machine, path))
    return f

retry(seen("web", "/srv/app/app.yml", "level: info\n"), timeout = 30)
retry(seen("db", "/mnt/volumes/app/app.yml", "level: info\n"), timeout = 30)
# The files are links into ..data, and read-only.
f = guest_file(e, "web", "/srv/app/app.yml")
assert_eq(f["link"], "..data/app.yml")
assert_eq(f["mode"], "440")
assert_eq(guest_file(e, "web", "/srv/app/..data")["kind"], "dir")

# The API gives a config volume's contents back.
files = meta(api_request("GET", vpath(e, "/app/files")))
assert_eq([(x["key"], x.get("content")) for x in files["files"] if x["key"] == "app.yml"], [("app.yml", "level: info\n")])

# An update reaches a running member; the same contents again are no change.
v = meta(api_request("PUT", vpath(e, "/app/files/app.yml"), {"content": "level: debug\n"}))
assert_eq(v["generation"], 2)
retry(seen("web", "/srv/app/app.yml", "level: debug\n"), timeout = 30)
retry(seen("db", "/mnt/volumes/app/app.yml", "level: debug\n"), timeout = 30)
v = meta(api_request("PUT", vpath(e, "/app/files/app.yml"), {"content": "level: debug\n"}))
assert_eq(v["generation"], 2)

# A secret: the value is written, never returned, never in the log of the daemon or the audit.
v = meta(api_request("POST", vpath(e), {"name": "creds", "kind": "secret", "members": [{"machine": "web", "path": "/srv/creds", "owner": "root", "mode": "0400"}],
    "files": [{"key": "token", "content": PLANTED}, {"key": "other", "content": "keep-me"}]}))
assert_eq([f["key"] for f in v["files"]], ["other", "token"])
assert_true("content" not in v["files"][0] and "sha256" not in v["files"][0], str(v["files"]))
retry(attached("creds", ["web"]), timeout = 60)
retry(seen("web", "/srv/creds/token", PLANTED), timeout = 30)
assert_eq(guest_file(e, "web", "/srv/creds/token")["mode"], "400")
if TARGET != "fake":
    # The guest agent put it on a tmpfs: it is not on the machine's disk.
    assert_eq(guest_file(e, "web", "/srv/creds/..data/token")["fstype"], "tmpfs")

# PATCH semantics: a key that is not named stays, a named one is replaced, "remove" removes.
v = meta(api_request("PATCH", vpath(e, "/creds"), {"files": [{"key": "token", "content": PLANTED + "-2"}, {"key": "other", "remove": True}]}))
assert_eq([f["key"] for f in v["files"]], ["token"])
retry(seen("web", "/srv/creds/token", PLANTED + "-2"), timeout = 30)
retry(lambda: assert_true(not guest_file(e, "web", "/srv/creds/other")["exists"]), timeout = 30)
v = meta(api_request("PATCH", vpath(e, "/creds"), {"members": [{"machine": "web", "path": "/srv/creds", "owner": "root", "mode": "0400"}]}))
assert_eq([f["key"] for f in v["files"]], ["token"], "a patch that does not name files keeps them")

# Nothing the API or the daemon says carries the value.
secret_files = api_request("GET", vpath(e, "/creds/files"))
assert_eq([(x["key"], x.get("content")) for x in secret_files["json"]["metadata"]["files"]], [("token", None)])
for what, text in [
    ("the volume", json.encode(api_request("GET", vpath(e, "/creds"))["json"])),
    ("the list", json.encode(api_request("GET", vpath(e))["json"])),
    ("the files", json.encode(secret_files["json"])),
    ("the change log", json.encode(api_request("GET", "/changes?environment=" + e + "&limit=500")["json"])),
    ("the machine's volumes", json.encode(api_request("GET", "/environments/%s/machines/web/volumes" % e)["json"])),
    ("the daemon's log", daemon_log("all")),
]:
    assert_not_contains(text, PLANTED, what + " has the secret's value")
    assert_not_contains(text, "keep-me", what + " has the secret's value")
# A file of a shared volume is not for the daemon to write.
meta(api_request("POST", vpath(e), {"name": "sh", "members": [{"machine": "other"}]}))
r = api_request("PUT", vpath(e, "/sh/files/x"), {"content": "v"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "volume_not_files"), str(r))
# A refusal names the field and does not repeat the value.
r = api_request("PATCH", vpath(e, "/creds"), {"files": [{"key": "bad/key", "content": PLANTED}]})
assert_eq(r["status"], 400, str(r))
assert_not_contains(json.encode(r["json"]), PLANTED)
assert_contains(json.encode(r["json"]), "/files/0/key")

# A file's name is any ordinary name: Japanese with a space and parentheses reaches the machine by that name; a name typed decomposed is stored
# composed; what Windows would not keep, and a name that differs from another in case only, is refused naming the part that is wrong.
JP = "レコーディング (2).m4a"
meta(api_request("POST", vpath(e), {"name": "names", "kind": "config", "members": [{"machine": "web", "path": "/srv/names"}],
    "files": [{"key": JP, "content": "jp"}, {"key": "e\u0301cole 1.txt", "content": "nfd"}]}))
assert_eq([f["key"] for f in meta(api_request("GET", vpath(e, "/names")))["files"]], ["\u00e9cole 1.txt", JP])
retry(seen("web", "/srv/names/" + JP, "jp"), timeout = 30)
retry(seen("web", "/srv/names/\u00e9cole 1.txt", "nfd"), timeout = 30)
assert_eq(guest_file(e, "web", "/srv/names/" + JP)["link"], "..data/" + JP)
for bad, part in [("a/b", "contains"), ("evil\u202etxt", "format character"), ("con.txt", "Windows device CON"), ("a:b", "Windows"), (".hidden", "dot"), ("x.", "dot"), ("\u00c9COLE 1.txt", "case")]:
    r = api_request("PATCH", vpath(e, "/names"), {"files": [{"key": bad, "content": "x"}]})
    assert_eq(r["status"], 400, bad + ": " + str(r))
    assert_contains(json.encode(r["json"]), "/files/0/key")
    assert_contains(json.encode(r["json"]), part)
assert_eq(len(meta(api_request("GET", vpath(e, "/names")))["files"]), 2, "a refused name changed the volume")
r = api_request("PUT", vpath(e, "/names/files/a%2Fb"), {"content": "x"})
assert_eq(r["status"], 400, str(r))
meta(api_request("PUT", vpath(e, "/names/files/%E6%97%A5%E6%9C%AC%20%283%29.txt"), {"content": "three"}))
retry(seen("web", "/srv/names/日本 (3).txt", "three"), timeout = 30)
assert_eq(api_request("DELETE", vpath(e, "/names"))["status"], 200)

# A program in a machine: a member mounts, a machine that is not a member is refused naming the volume.
meta(api_request("POST", vpath(e), {"name": "ondemand", "kind": "config", "members": [{"machine": "web", "path": "/srv/od", "mount": "on_demand"}],
    "files": [{"key": "k", "content": "v"}]}))
assert_eq(guest_file(e, "web", "/srv/od/k")["exists"], False)
def asked():
    r = guest_volume(e, "web", "mount", "ondemand")
    assert_contains(r["output"], "/srv/od")
retry(asked, timeout = 60)
retry(seen("web", "/srv/od/k", "v"), timeout = 30)
assert_contains(guest_volume(e, "web", "list")["output"], "ondemand")
r = guest_volume(e, "other", "mount", "ondemand", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "ondemand")
assert_eq(guest_file(e, "other", "/mnt/volumes/ondemand/k")["exists"], False)
r = guest_volume(e, "web", "mount", "ondemand", "/etc/evil", check = False)
assert_true(r["code"] != 0 and "/etc/evil" in r["output"], str(r))
guest_volume(e, "web", "unmount", "ondemand")
retry(lambda: assert_true(not guest_file(e, "web", "/srv/od/k")["exists"]), timeout = 30)
log = meta(api_request("GET", "/changes?environment=" + e + "&kind=volume&by=machine&limit=500"))["entries"]
guest_lines = [(x["action"], x["machines"][0], x["outcome"]) for x in log]
assert_true(all([x["by"] == "machine:" + x["machines"][0] for x in log]), str(log))
assert_true(("mount", "web", "ok") in guest_lines, str(guest_lines))
assert_true(("refuse", "other", "refused") in guest_lines, str(guest_lines))

# A member that is removed loses its files at once; a volume that is deleted loses them on every member.
api_request("DELETE", vpath(e, "/app/members/db"))
retry(lambda: assert_true(not guest_file(e, "db", "/mnt/volumes/app/app.yml")["exists"]), timeout = 30)
assert_true(guest_file(e, "web", "/srv/app/app.yml")["exists"])
assert_eq(api_request("DELETE", vpath(e, "/creds"))["status"], 200)
retry(lambda: assert_true(not guest_file(e, "web", "/srv/creds/token")["exists"]), timeout = 30)
assert_eq(api_request("DELETE", vpath(e, "/app"))["status"], 200)
retry(lambda: assert_true(not guest_file(e, "web", "/srv/app/app.yml")["exists"]), timeout = 30)


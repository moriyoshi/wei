describe("Snapshots of volumes: a shared volume's are Incus custom volume snapshots, taken while the machines run; restoring needs every machine that has the volume stopped (Incus refuses otherwise, and the daemon says so first, naming the machines, and touches nothing); after the restore the files are the snapshot's; a config volume's snapshots are the daemon's copies of its files and restore at once into the running machines; a secret volume has none; a volume's snapshots go with it and stay with it when its environment is removed with the volumes kept; a shared volume is resized.")
targets("podman", "host")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

MIB = 1024 * 1024

def mine(e):
    found = []
    for p in incus_query("/1.0/storage-pools"):
        pool = p.split("/")[-1]
        for v in incus_query("/1.0/storage-pools/%s/volumes/custom?recursion=1" % pool):
            if v["config"].get("user.wei.environment") == e:
                found.append((pool, v))
    return found

def incus_snaps(pool, v):
    return sorted([s["name"].split("/")[-1] for s in incus_query("/1.0/storage-pools/%s/volumes/custom/%s/snapshots?recursion=1" % (pool, v["name"]))])

env = env_put([machine("writer"), machine("reader")])
e = env["name"]
up(e)
meta(api_request("POST", vpath(e), {"name": "data", "size_bytes": 64 * MIB, "members": [
    {"machine": "writer", "path": "/srv/data"},
    {"machine": "reader", "path": "/srv/data", "access": "ro"},
]}))

def attached():
    got = meta(api_request("GET", vpath(e, "/data")))
    assert_eq({a["machine"]: a["state"] for a in got["attachments"]}, {"writer": "attached", "reader": "attached"}, str(got["attachments"]))
retry(attached, timeout = 60)
found = mine(e)
assert_eq(len(found), 1, str(found))
pool, v = found[0]

# A snapshot is taken while the machines run.
guest_exec(e, "writer", "echo one > /srv/data/f.txt && sync")
sn = meta(api_request("POST", vpath(e, "/data/snapshots"), {"name": "clean"}))
assert_eq((sn["name"], sn["kind"]), ("clean", "shared"))
assert_eq(incus_snaps(pool, v), ["clean"])
assert_eq(api_request("POST", vpath(e, "/data/snapshots"), {"name": "clean"})["status"], 409)
assert_eq(api_request("POST", vpath(e, "/data/snapshots"), {"name": "no/slash"})["status"], 400)
assert_eq([s["name"] for s in meta(api_request("GET", vpath(e, "/data/snapshots")))], ["clean"])

# Written after the snapshot; then a restore under running machines is refused, naming them, and nothing is touched.
guest_exec(e, "writer", "echo two > /srv/data/f.txt && echo extra > /srv/data/g.txt && sync")
r = api_request("POST", vpath(e, "/data/snapshots/clean/restore"))
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "volume_machines_running", str(r))
assert_contains(str(r["json"]), "writer")
assert_contains(str(r["json"]), "reader")
assert_eq(guest_exec(e, "reader", "cat /srv/data/f.txt")["output"].strip(), "two")
retry(attached, timeout = 30)
for n in ["writer", "reader"]:
    assert_true("provision-vol-data" in incus_query("/1.0/instances/%s" % instance(e, n))["devices"], n + " lost its device")
    assert_eq(incus_query("/1.0/instances/%s" % instance(e, n))["status"], "Running")

# The other member stopped is not enough either; with all stopped, the restore works.
halt(e, machines = ["reader"])
r = api_request("POST", vpath(e, "/data/snapshots/clean/restore"))
assert_eq(r["status"], 409, str(r))
assert_contains(str(r["json"]), "writer")
halt(e)
meta(api_request("POST", vpath(e, "/data/snapshots/clean/restore")))
up(e)
retry(attached, timeout = 60)
assert_eq(guest_exec(e, "writer", "cat /srv/data/f.txt")["output"].strip(), "one")
assert_eq(guest_exec(e, "writer", "test -e /srv/data/g.txt && echo yes || echo no")["output"].strip(), "no")
assert_eq(incus_snaps(pool, v), ["clean"], "the restore keeps the snapshot")

# The change log has them.
log_ = api_request("GET", "/changes?kind=volume&environment=" + e)["json"]["metadata"]
acts = [(x["action"], x["outcome"]) for x in (log_["entries"] if type(log_) == "dict" else log_)]
assert_true(("snapshot", "ok") in acts and ("restore", "ok") in acts and ("restore", "refused") in acts, str(acts))

# Resize: the quota Incus holds is the one asked for.
meta(api_request("PATCH", vpath(e, "/data"), {"size_bytes": 128 * MIB}))
if v["config"].get("size", "") != "":
    assert_eq(incus_query("/1.0/storage-pools/%s/volumes/custom/%s" % (pool, v["name"]))["config"]["size"], str(128 * MIB))
assert_eq(meta(api_request("GET", vpath(e, "/data")))["size_bytes"], 128 * MIB)
cli_out = cli("volume", "resize", "data", "256MiB", "--env", e)["output"]
assert_contains(cli_out, "256.0 MiB")
assert_eq(cli("volume", "snapshot", "list", "data", "--env", e)["output"].split()[0], "clean")

# A config volume: the daemon's copies; the files come back in the running machine at once.
meta(api_request("POST", vpath(e), {"name": "app", "kind": "config", "members": [{"machine": "writer", "path": "/srv/app"}], "files": [{"key": "app.yml", "content": "level: info\n"}]}))
retry(lambda: assert_eq(guest_exec(e, "writer", "cat /srv/app/app.yml")["output"], "level: info\n"), timeout = 60)
meta(api_request("POST", vpath(e, "/app/snapshots"), {"name": "info"}))
meta(api_request("PATCH", vpath(e, "/app"), {"files": [{"key": "app.yml", "content": "level: debug\n"}, {"key": "extra", "content": "x"}]}))
retry(lambda: assert_eq(guest_exec(e, "writer", "cat /srv/app/app.yml")["output"], "level: debug\n"), timeout = 60)
meta(api_request("POST", vpath(e, "/app/snapshots/info/restore")))
retry(lambda: assert_eq(guest_exec(e, "writer", "cat /srv/app/app.yml")["output"], "level: info\n"), timeout = 60)
retry(lambda: assert_eq(guest_exec(e, "writer", "test -e /srv/app/extra && echo yes || echo no")["output"].strip(), "no"), timeout = 60)

# A secret volume has none.
meta(api_request("POST", vpath(e), {"name": "tok", "kind": "secret", "members": [{"machine": "writer", "path": "/srv/tok"}], "files": [{"key": "t", "content": "PLANTED-s3cret"}]}))
r = api_request("POST", vpath(e, "/tok/snapshots"), {"name": "x"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "volume_no_snapshots"), str(r))
assert_eq(api_request("GET", vpath(e, "/tok/snapshots"))["status"], 409)

# Deleting a snapshot, then the volume with a snapshot: Incus removes both.
meta(api_request("POST", vpath(e, "/data/snapshots"), {"name": "second"}))
assert_eq(api_request("DELETE", vpath(e, "/data/snapshots/clean"))["status"], 200)
assert_eq(incus_snaps(pool, v), ["second"])
assert_eq(api_request("DELETE", vpath(e, "/data/snapshots/clean"))["status"], 404)
assert_eq(api_request("DELETE", vpath(e, "/data"))["status"], 200)
assert_eq([x for x in mine(e) if x[1]["name"] == v["name"]], [])
destroy(e)

# An environment removed with its volumes kept keeps the snapshots (Incus's and the daemon's); they can be listed and deleted there.
env = env_put([machine("web")])
k = env["name"]
meta(api_request("POST", vpath(k), {"name": "data", "size_bytes": 64 * MIB}))
meta(api_request("POST", vpath(k), {"name": "app", "kind": "config", "files": [{"key": "k", "content": "v"}]}))
for n in ["data", "app"]:
    meta(api_request("POST", vpath(k, "/" + n + "/snapshots"), {"name": "s1"}))
kept = mine(k)
assert_eq(len(kept), 1, str(kept))
kpool, kv = kept[0]
assert_eq(api_request("DELETE", "/environments/" + k + "?volumes=keep")["status"], 200)
assert_eq(incus_snaps(kpool, kv), ["s1"], "Incus's snapshot went with the environment")
for n in ["data", "app"]:
    assert_eq([s["name"] for s in meta(api_request("GET", vpath(k, "/" + n + "/snapshots")))], ["s1"], n)
    assert_eq(api_request("POST", vpath(k, "/" + n + "/snapshots"), {"name": "s2"})["status"], 404)
    assert_eq(api_request("POST", vpath(k, "/" + n + "/snapshots/s1/restore"))["status"], 404)
assert_eq(api_request("DELETE", vpath(k, "/data/snapshots/s1"))["status"], 200)
assert_eq(incus_snaps(kpool, kv), [])
assert_eq(api_request("DELETE", vpath(k, "/data"))["status"], 200)
assert_eq(api_request("DELETE", vpath(k, "/app"))["status"], 200)
assert_eq(mine(k), [])

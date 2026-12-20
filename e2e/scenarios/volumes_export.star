describe("A volume leaves as an archive and comes back as another volume: a shared volume is an Incus backup of the custom volume (files and snapshots, streamed through, taken while the machines run), a config volume is an archive of its files and snapshots, a secret volume is not exported (409, its values are write-only), a kept volume still is; an import under another name keeps the files and the snapshots, has no members, and carries the labels and the size of the daemon's own volume; an archive that was compressed again with xz imports like the gzip one (and a 7z file is refused by name), an archive that is not one of ours, or that has a link out of the volume or a name that leaves it, is refused naming /archive and leaves nothing; and with volumes.max_total_bytes set each snapshot counts at its volume's size, so a snapshot, a resize, a new volume and an import that would pass the cap are refused, naming it.")
targets("podman", "host")
requires("incus", "daemon-config")
load("lib/spec.star", "machine")

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def meta(r):
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

MIB = 1024 * 1024
PLANTED = "PLANTED-hunter2-4f9c"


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

work = temp_dir("export")

def attached(e, vol, machines):
    def f():
        got = meta(api_request("GET", vpath(e, "/" + vol)))["attachments"]
        assert_eq({a["machine"]: a["state"] for a in got}, {m: "attached" for m in machines}, str(got))
    return f

env = env_put([machine("writer"), machine("reader")])
e = env["name"]
up(e)
meta(api_request("POST", vpath(e), {"name": "data", "size_bytes": 64 * MIB, "members": [{"machine": "writer", "path": "/srv/data"}]}))
retry(attached(e, "data", ["writer"]), timeout = 60)
guest_exec(e, "writer", "echo one > /srv/data/f.txt && mkdir -p /srv/data/sub && echo deep > /srv/data/sub/g.txt && ln -s f.txt /srv/data/link && sync")
meta(api_request("POST", vpath(e, "/data/snapshots"), {"name": "clean"}))
guest_exec(e, "writer", "echo two > /srv/data/f.txt && sync")

# --- Shared: exported while the machine runs, with its snapshot.
out = work + "/data.tar.gz"
res = cli("volume", "export", "data", out, "--env", e)
assert_contains(res["output"], "written to")
assert_eq(cli("volume", "export", "data", out, "--env", e, check = False)["code"], 1, "an export does not overwrite a file")
listing = sh("tar tzf %s" % out)["output"]
assert_contains(listing, "backup/index.yaml")
assert_contains(listing, "backup/volume/")
assert_contains(listing, "backup/volume/f.txt")
assert_contains(listing, "backup/volume/sub/g.txt")
assert_contains(listing, "backup/volume-snapshots/clean/f.txt")
assert_eq(sh("tar xzOf %s backup/volume/f.txt" % out)["output"].strip(), "two")
assert_eq(sh("tar xzOf %s backup/volume-snapshots/clean/f.txt" % out)["output"].strip(), "one")

# --- Imported under another name: no members, the snapshot, the daemon's own labels and size.
res = cli("volume", "import", out, "--name", "copy", "--env", e)
assert_contains(res["output"], "Volume copy made")
assert_contains(res["output"], "1 snapshot")
copy = meta(api_request("GET", vpath(e, "/copy")))
assert_eq((copy["kind"], copy["size_bytes"], copy["snapshot_count"], copy.get("members") or []), ("shared", 64 * MIB, 1, []), str(copy))
assert_eq(copy["source"], "person")
assert_eq([s["name"] for s in meta(api_request("GET", vpath(e, "/copy/snapshots")))], ["clean"])
found = {v["config"]["user.wei.volume"]: (p, v) for p, v in mine(e)}
assert_eq(sorted(found.keys()), ["copy", "data"], str(found.keys()))
cpool, cv = found["copy"]
assert_eq((cv["config"]["user.wei.managed"], cv["config"]["user.wei.environment"]), ("true", e))
assert_eq(incus_snaps(cpool, cv), ["clean"])
if found["data"][1]["config"].get("size", "") != "":
    assert_eq(incus_query("/1.0/storage-pools/%s/volumes/custom/%s" % (cpool, cv["name"]))["config"]["size"], str(64 * MIB))
meta(api_request("POST", vpath(e, "/copy/members"), {"machine": "reader", "path": "/srv/copy"}))
retry(attached(e, "copy", ["reader"]), timeout = 60)
assert_eq(guest_exec(e, "reader", "cat /srv/copy/f.txt")["output"].strip(), "two")
assert_eq(guest_exec(e, "reader", "cat /srv/copy/sub/g.txt")["output"].strip(), "deep")
assert_eq(guest_exec(e, "reader", "readlink /srv/copy/link")["output"].strip(), "f.txt")

# A name in use is refused, naming the way out, and leaves nothing.
before = len(mine(e))
res = cli("volume", "import", out, "--name", "copy", "--env", e, check = False)
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "--name")
r = api_request("POST", "/environments/%s/volume-import?name=bad%%20name" % e, raw_body = "x", headers = {"Content-Type": "application/gzip"})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/name")
assert_eq(len(mine(e)), before)

# 16 snapshots at most.
meta(api_request("POST", vpath(e), {"name": "many", "size_bytes": 2 * MIB}))
for i in range(16):
    meta(api_request("POST", vpath(e, "/many/snapshots"), {"name": "s%d" % i}))
r = api_request("POST", vpath(e, "/many/snapshots"), {"name": "s16"})
assert_eq(r["status"], 409, str(r))
assert_contains(str(r["json"]), "16")

# --- Config: the files and the snapshots, byte for byte.
meta(api_request("POST", vpath(e), {"name": "app", "kind": "config", "members": [{"machine": "writer", "path": "/srv/app"}], "files": [
    {"key": "app.yml", "content": "level: info\n"},
    {"key": "blob.bin", "content_base64": "AAEC/w=="},
]}))
meta(api_request("POST", vpath(e, "/app/snapshots"), {"name": "info"}))
meta(api_request("PATCH", vpath(e, "/app"), {"files": [{"key": "app.yml", "content": "level: debug\n"}]}))
aout = work + "/app.tar.gz"
cli("volume", "export", "app", aout, "--env", e)
assert_contains(sh("tar tzf %s" % aout)["output"], "wei-volume.json")
cli("volume", "import", aout, "--name", "app2", "--env", e)
got = meta(api_request("GET", vpath(e, "/app2")))
assert_eq((got["kind"], got["snapshot_count"], got.get("members") or []), ("config", 1, []), str(got))
def files_of(vol):
    return {f["key"]: f for f in meta(api_request("GET", vpath(e, "/%s/files" % vol)))["files"]}
assert_eq(files_of("app2")["app.yml"]["content"], "level: debug\n")
assert_eq((files_of("app2")["blob.bin"]["content_base64"], files_of("app2")["blob.bin"]["sha256"]), ("AAEC/w==", files_of("app")["blob.bin"]["sha256"]))
meta(api_request("POST", vpath(e, "/app2/snapshots/info/restore")))
assert_eq(files_of("app2")["app.yml"]["content"], "level: info\n")
# The same archive through standard input and standard output.
cli("volume", "export", "app", "-", "--env", e, stdout_to = work + "/app-stdout.tar.gz")
assert_contains(sh("tar tzf %s/app-stdout.tar.gz" % work)["output"], "wei-volume.json")

# --- An archive that was compressed again with xz imports as the gzip one does: the daemon decodes it and hands Incus gzip. 7z is refused by name.
sh("gzip -dc %s | xz -c > %s/data.tar.xz" % (out, work))
res = cli("volume", "import", work + "/data.tar.xz", "--name", "copy-xz", "--env", e)
assert_contains(res["output"], "1 snapshot")
xpool, xv = {v["config"]["user.wei.volume"]: (p, v) for p, v in mine(e)}["copy-xz"]
assert_eq(incus_snaps(xpool, xv), ["clean"])
sh("gzip -dc %s | xz -c > %s/app.tar.xz" % (aout, work))
cli("volume", "import", work + "/app.tar.xz", "--name", "app-xz", "--env", e)
assert_eq(files_of("app-xz")["app.yml"]["content"], "level: debug\n")
sh("printf '7z\\274\\257\\047\\034\\000\\004abcdefgh' > %s/x.7z" % work)
res = cli("volume", "import", work + "/x.7z", "--name", "from7z", "--env", e, check = False)
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "7z is not taken")

# --- Secret: not exported, by the API or the command line; nothing of it is in the answer.
meta(api_request("POST", vpath(e), {"name": "tok", "kind": "secret", "members": [{"machine": "writer", "path": "/srv/tok"}], "files": [{"key": "t", "content": PLANTED}]}))
r = api_request("GET", vpath(e, "/tok/export"))
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "volume_no_export"), str(r))
assert_not_contains(str(r), PLANTED)
res = cli("volume", "export", "tok", work + "/tok.tar.gz", "--env", e, check = False)
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "secret volume")
assert_eq(sh("test -e %s/tok.tar.gz && echo yes || echo no" % work)["output"].strip(), "no")

# --- What is not an archive of ours.
write_file(work + "/notes.txt", "hello\n")
res = cli("volume", "import", work + "/notes.txt", "--env", e, check = False)
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "archive")
sh("""set -e
cd %(w)s && rm -rf x && mkdir x && cd x
tar xzf ../data.tar.gz
ln -s /etc backup/volume/escape
tar czf ../evil-link.tar.gz backup
rm backup/volume/escape
ln -s ../outside backup/volume/up
tar czf ../evil-up.tar.gz backup
rm backup/volume/up
tar -P -czf ../evil-name.tar.gz --transform='s,^backup/volume/\\(f\\.txt\\|note\\.txt\\),backup/volume/../../x,' backup
tar czf ../plain.tar.gz --transform='s,^,etc/,' backup
""" % {"w": work})
before = len(mine(e))
for name, why in [("evil-link", "absolute or leaves"), ("evil-up", "absolute or leaves"), ("evil-name", "not allowed"), ("plain", "not an export made by wei")]:
    res = cli("volume", "import", "%s/%s.tar.gz" % (work, name), "--name", "hostile", "--env", e, check = False)
    assert_eq(res["code"], 1, name + ": " + str(res))
    assert_contains(res["output"], why, name)
    assert_eq(api_request("GET", vpath(e, "/hostile"))["status"], 404, name + " left a volume")
assert_eq(len(mine(e)), before, "a refused import left an Incus volume")
# And the change log has it all.
log_ = api_request("GET", "/changes?kind=volume&environment=" + e)["json"]["metadata"]
acts = [(x["action"], x["outcome"]) for x in (log_["entries"] if type(log_) == "dict" else log_)]
for want in [("export", "ok"), ("export", "refused"), ("import", "ok"), ("import", "refused")]:
    assert_true(want in acts, "%s is not in %s" % (str(want), str(acts)))
destroy(e)

# --- Kept: the environment goes, the volume stays, and its data can still be got out.
env = env_put([machine("web")])
k = env["name"]
meta(api_request("POST", vpath(k), {"name": "data", "size_bytes": 64 * MIB}))
meta(api_request("POST", vpath(k), {"name": "app", "kind": "config", "files": [{"key": "k", "content": "v"}]}))
meta(api_request("POST", vpath(k, "/data/snapshots"), {"name": "s1"}))
assert_eq(api_request("DELETE", "/environments/" + k + "?volumes=keep")["status"], 200)
for n in ["data", "app"]:
    r = api_request("GET", vpath(k, "/%s/export" % n))
    assert_eq(r["status"], 200, str(r)[:300])
    assert_contains(str(r["headers"]), "application/gzip")
    assert_true(len(r["body"]) > 50, n + ": " + str(len(r["body"])))
assert_eq(api_request("DELETE", vpath(k, "/data"))["status"], 200)
assert_eq(api_request("DELETE", vpath(k, "/app"))["status"], 200)
assert_eq(mine(k), [])

# --- The cap: each snapshot counts at its volume's size.
daemon_config("volumes:\n  max_total_bytes: %d\n" % (100 * MIB))
wait_ready()
env = env_put([machine("web")])
c = env["name"]
meta(api_request("POST", vpath(c), {"name": "cap", "size_bytes": 40 * MIB}))
assert_eq(meta(api_request("GET", "/volumes"))["settings"]["total_bytes"], 40 * MIB)
meta(api_request("POST", vpath(c, "/cap/snapshots"), {"name": "s1"}))
st = meta(api_request("GET", "/volumes"))["settings"]
assert_eq((st["total_bytes"], st["snapshot_bytes"], st["snapshot_count"]), (80 * MIB, 40 * MIB, 1), str(st))
v = meta(api_request("GET", vpath(c, "/cap")))
assert_eq((v["snapshot_count"], v["snapshot_bytes"]), (1, 40 * MIB), str(v))
capout = work + "/cap.tar.gz"
cli("volume", "export", "cap", capout, "--env", c)

def refused(r, status, code = "", field = ""):
    assert_eq(r["status"], status, str(r))
    assert_contains(str(r["json"]), "volumes.max_total_bytes")
    if code:
        assert_eq(r["json"]["metadata"]["code"], code, str(r))
    if field:
        assert_contains(str(r["json"]), field)

refused(api_request("POST", vpath(c, "/cap/snapshots"), {"name": "s2"}), 409, "volume_cap_reached")                    # 80 + 40 > 100
refused(api_request("PATCH", vpath(c, "/cap"), {"size_bytes": 60 * MIB}), 400, field = "/size_bytes")                  # 60 * 2 > 100
refused(api_request("POST", vpath(c), {"name": "more", "size_bytes": 30 * MIB}), 400, field = "/size_bytes")           # 80 + 30 > 100
assert_eq(len(meta(api_request("GET", vpath(c, "/cap/snapshots")))), 1)
r = api_request("POST", "/environments/%s/volume-import?name=again" % c, raw_body = "x", headers = {"Content-Type": "application/gzip"})
assert_eq(r["status"], 400, "an import that is not an archive is refused before the cap: " + str(r))
res = cli("volume", "import", capout, "--name", "again", "--env", c, check = False)   # 80 + 80 > 100
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "volumes.max_total_bytes")
assert_contains(res["output"], "1 snapshot")
assert_eq(api_request("GET", vpath(c, "/again"))["status"], 404)
assert_eq(len([x for x in mine(c) if x[1]["config"]["user.wei.volume"] == "again"]), 0)
# Deleting the snapshot gives the room back; the volume's own export still carries its snapshot, so it needs 40 + 80.
assert_eq(api_request("DELETE", vpath(c, "/cap/snapshots/s1"))["status"], 200)
assert_eq(meta(api_request("GET", "/volumes"))["settings"]["total_bytes"], 40 * MIB)
res = cli("volume", "import", capout, "--name", "again", "--env", c, check = False)   # 40 + 80 > 100
assert_eq(res["code"], 1, str(res))
assert_contains(res["output"], "volumes.max_total_bytes")
meta(api_request("PATCH", vpath(c, "/cap"), {"size_bytes": 20 * MIB}))
res = cli("volume", "import", capout, "--name", "again", "--env", c)               # 20 + 80 = 100
assert_contains(res["output"], "Volume again made")
st = meta(api_request("GET", "/volumes"))["settings"]
assert_eq((st["total_bytes"], st["snapshot_count"]), (100 * MIB, 1), str(st))
destroy(c)

describe("A third-party plugin is a package a person gives the daemon, reviews and turns on: the file is staged by its digest (the same bytes again are the same package, a package of the same name is another version of the plugin, bytes that do not hash to the digest the person gave are refused naming /sha256 and are not kept), nothing of it runs while it is only staged, the review is the daemon's words (the publisher is a claim, the disk limit is soft on a pool that can't enforce it and that makes the review elevated), turning it on needs the manifest's hash, the package's digest and the machines it may serve (named in the refusal), and then it runs in a sandbox of its own: a person and the machines it was turned on for reach it, other machines have no socket, its data is a volume of the environment that outlives the package; uninstalling is refused while any environment has it on (naming the environment) and keeps the data unless asked; the change log says what happened with the digest.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall", "p3changes")

env = env_put([machine("web"), machine("db")])
e = env["name"]
up(e)

# ---- the file is staged by its digest ----
pk = p3pack(readme = "Backs up. <b>Not markup</b>\n")
assert_eq(len(pk["digest"]), 64)
r = p3stage(pk)
v = r["json"]["metadata"]
assert_eq((v["digest"], v["local_name"], v["name"], v["version"], v["publisher"]), (pk["digest"], "pgbackup", "pgbackup", "1.0.0", "Acme Ltd"), str(v))
assert_eq(v["size"], pk["size"])
assert_contains(v["readme"], "<b>Not markup</b>")
rv = v["review"]
assert_true(rv["serves_machines"], str(rv))
assert_eq(rv["limits"]["processes"], 128)
assert_true(len(rv["statements"]) >= 2 and rv["not_allowed"] != "", str(rv))
if TARGET == "fake":
    # A pool of the `dir` driver accepts a disk size and enforces none: the review says so, and a person must mean it.
    assert_eq(rv["disk_limit"], "not_enforced")
    assert_true(rv["elevated"], "a soft disk limit is elevated: " + str(rv))
else:
    assert_eq(rv["elevated"] or rv["disk_limit"] == "enforced", True, str(rv))
assert_eq(rv["disk_note"] != "", rv["disk_limit"] == "not_enforced", str(rv))
mp = {x["id"]: x for x in v["manifest"]["permissions"]}
assert_eq(sorted(mp.keys()), ["serves-machines:big", "serves-machines:echo", "serves-machines:headers", "serves-machines:status", "volume:data"])
assert_eq(v["manifest"]["image"]["kind"], "package")

# The same bytes again are the same package; bytes under a digest they do not have are refused and not kept.
r2 = p3stage(pk, expect = 200)
assert_eq(r2["json"]["metadata"]["digest"], pk["digest"])
assert_eq(len(p3packages()), 1)
other = p3pack(name = "other", version = "2.0.0")
bad = p3stage(other, sha = pk["digest"], expect = 400)
assert_eq((pcode(bad), p3field(bad)), ("digest_mismatch", "/sha256"), str(bad))
assert_eq([x["local_name"] for x in p3packages()], ["pgbackup"], "the mismatched bytes were kept")

# Nothing of it runs while it is staged: the plugin is there, off, with its source and review.
p = pget(e, "pgbackup")
assert_eq((p["enabled"], p["state"]), (False, "off"), str(p))
assert_eq(p["source"]["kind"], "package")
assert_eq((p["source"]["digest"], p["source"]["publisher"], p["source"]["version"]), (pk["digest"], "Acme Ltd", "1.0.0"))
assert_eq(pget(e, "probe")["source"]["kind"], "builtin")
names = {x["name"]: x["source"]["kind"] for x in api_request("GET", ppath(e))["json"]["metadata"]}
assert_eq(names["pgbackup"], "package")
assert_eq(names["probe"], "builtin")
assert_eq(pcode(pcall(e, "GET", "/v1/status", name = "pgbackup", expect = 409)), "plugin_off")

# ---- turning it on says what it needs ----
h = p["manifest"]["hash"]
def refused(body, field, code = ""):
    r = api_request("PUT", ppath(e, "pgbackup"), body = body)
    assert_eq(r["status"] in [400, 409], True, str(body) + ": " + str(r)[:300])
    assert_true(p3field(r).startswith(field), str(r)[:300])
    if code != "":
        assert_eq(pcode(r), code)
refused({"enabled": True, "accept": h, "machines": {"all": True}}, "/package")
refused({"enabled": True, "accept": h, "package": "1" * 64, "machines": {"all": True}}, "/package", "digest_mismatch")
refused({"enabled": True, "accept": h, "package": pk["digest"]}, "/machines")
refused({"enabled": True, "accept": "2" * 64, "package": pk["digest"], "machines": {"all": True}}, "/accept")
refused({"enabled": True, "accept": h, "package": pk["digest"], "machines": {"all": True, "names": ["web"]}}, "/machines")
# What is first-party takes neither.
pr = pget(e, "probe")
refused2 = api_request("PUT", ppath(e, "probe"), body = {"enabled": True, "accept": pr["manifest"]["hash"], "package": pk["digest"]})
assert_eq((refused2["status"], p3field(refused2)), (400, "/package"), str(refused2)[:300])
assert_eq(pget(e, "pgbackup")["state"], "off", "a refusal turned it on")

# ---- on, for one machine ----
p = p3enable(e, "pgbackup", p, machines = {"names": ["web"]})
assert_eq((p["enabled"], p["state"]), (True, "running"), str(p))
assert_eq((p["machines"]["all"], p["machines"]["names"]), (False, ["web"]), str(p))
assert_eq(p["source"]["digest"], pk["digest"])
assert_eq(p["data_volume"], "wei-plugin-pgbackup")
assert_eq(sorted(p["accepted_permissions"]), sorted(mp.keys()), str(p))
assert_eq(p["disk_limit"], rv["disk_limit"])
def linked():
    links = {l["machine"]: l["state"] for l in pget(e, "pgbackup")["links"]}
    assert_eq(links.get("web"), "connected", str(links))
    assert_true("db" not in links or links["db"] != "connected", "a machine outside the scope has the plugin's socket: " + str(links))
retry(linked, timeout = 90)
r = pcall(e, "GET", "/v1/status", name = "pgbackup")
assert_eq((json.decode(r["body"])["caller"], r["status"]), ("person", 200))
r = mcall(e, "web", "GET", "/v1/status", relay = "pgbackup", plugin = "pgbackup")
assert_eq((r["status"], jbody(r)["caller"], jbody(r)["machine"]), (200, "machine", "web"), str(r))
r = guest_plugin(e, "db", "call", "-i", "pgbackup", "GET", "/v1/status", relay = "pgbackup", check = False)
assert_true(r["code"] != 0, "a machine outside the scope reached the plugin: " + str(r))

# Its data is a volume of the environment that a person can't change, and the package does not own it.
assert_eq(pcall(e, "PUT", "/v1/data", name = "pgbackup", body = "kept")["status"], 200)
assert_eq(pcall(e, "GET", "/v1/data", name = "pgbackup")["body"], "kept")
vols = {x["name"]: x for x in api_request("GET", "/environments/" + e + "/volumes")["json"]["metadata"]}
assert_eq(vols["wei-plugin-pgbackup"]["source"], "plugin:pgbackup")

# A package of the same name is another version of the plugin (T2): it is stored beside the one that is on and changes nothing where it runs; it can be removed
# while only the one that runs is in use.
dup = p3stage(p3pack(version = "1.0.1"))
assert_eq(len(p3packages()), 2)
assert_eq(pget(e, "pgbackup")["source"]["digest"], pk["digest"], "a newer package changed what runs")
p3uninstall(dup["json"]["metadata"]["digest"])
assert_eq(len(p3packages()), 1)

# ---- the change log says what happened, with the digest ----
log = "\n".join(p3changes(e) + p3changes())
assert_contains(log, "pgbackup")
assert_contains(log, pk["digest"][:12])
assert_contains(log, "machines web")

# ---- uninstalling needs the plugin off everywhere, and keeps the data ----
r = p3uninstall(pk["digest"], expect = 409)
assert_eq(pcode(r), "plugin_in_use")
assert_contains(r["json"]["error"], e)
pdisable(e, "pgbackup")
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
vols = {x["name"]: x for x in api_request("GET", "/environments/" + e + "/volumes")["json"]["metadata"]}
assert_true("wei-plugin-pgbackup" in vols, "turning it off took its data: " + str(vols.keys()))
p3uninstall(pk["digest"])
assert_eq(p3packages(), [])
assert_eq(api_request("GET", ppath(e, "pgbackup"))["status"], 404, "an uninstalled plugin is still offered")
assert_eq(pcode(api_request("GET", "/plugin-packages/" + pk["digest"])), "package_unknown")
vols = {x["name"]: x for x in api_request("GET", "/environments/" + e + "/volumes")["json"]["metadata"]}
assert_true("wei-plugin-pgbackup" in vols, "uninstalling took the data: " + str(vols.keys()))

# The same file again is staged again, finds its data, and the data can be deleted with the plugin.
p3stage(pk, expect = 201)
p = pget(e, "pgbackup")
p = p3enable(e, "pgbackup", p, machines = {"all": True})
assert_eq(pcall(e, "GET", "/v1/data", name = "pgbackup")["body"], "kept", "the data of the earlier install is not there")
pdisable(e, "pgbackup", delete_data = True)
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
vols = {x["name"]: x for x in api_request("GET", "/environments/" + e + "/volumes")["json"]["metadata"]}
assert_true("wei-plugin-pgbackup" not in vols, str(vols.keys()))
p3uninstall(pk["digest"])
destroy(e)

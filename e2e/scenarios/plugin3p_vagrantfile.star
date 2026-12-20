describe("A Vagrantfile is a project's word and a package is a person's: config.wei.plugins can't list a third-party plugin by its name alone (refused naming /plugins/N, as a name that no plugin has is), it can only propose one by the digest of its file ({name, sha256, url}: the entry is checked naming its field, the url is never fetched), a proposal installs nothing and turns nothing on, it is shown as a card with the state of the package (missing, ready, or on from another build), a person who turns the plugin on with a file that is not the pinned one is refused (digest_mismatch, naming /package, both digests in the words), a hostile Vagrantfile (other fields, a settings value, a built-in with a digest, another digest for a plugin that runs) changes nothing that runs, and the spec put again changes nothing of what runs.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3packages", "p3uninstall", "p3field", "p3enable")

pk = p3pack()
p3stage(pk)
other = p3pack(version = "1.5.0")
d = pk["digest"]

def put(plugins, expect = 400, name = "e2e-3p-listed"):
    r = api_request("PUT", "/environments/" + name, body = {"machines": [machine("web")], "plugins": plugins})
    assert_eq(r["status"], expect, str(r)[:400])
    return r

# A third party's name alone is refused, as a name that no plugin has is.
r = put(["pgbackup"])
assert_contains(str(r["json"]), "/plugins/0")
r = put(["probe", "pgbackup"])
assert_contains(str(r["json"]), "/plugins/1")

# What a proposal may say is checked naming the field: the shape, the name, the digest, the address, the fields it does not have.
for entry, field in [
    ({"name": "pgbackup", "sha256": "zz"}, "/plugins/0/sha256"),
    ({"name": "pgbackup"}, "/plugins/0"),
    ({"name": "pgbackup", "sha256": d, "settings": {"workers": 1}}, "/plugins/0/settings"),
    ({"name": "pgbackup", "sha256": d, "url": "http://example.com/pg.weiplugin"}, "/plugins/0/url"),
    ({"name": "probe", "sha256": d}, "/plugins/0/sha256"),
    ({"name": "certs-cache", "sha256": d}, "/plugins/0/name"),
    ({"name": "Bad Name", "sha256": d}, "/plugins/0/name"),
    ({"sha256": d}, "/plugins/0/name"),
]:
    r = put([entry])
    assert_contains(str(r["json"]), field)
assert_eq(len(p3packages()), 1, "a Vagrantfile installed nothing")

env = env_put([machine("web")], plugins = ["probe"])
e = env["name"]
up(e)
assert_eq(pget(e, "probe")["proposal"], "pending")
p = pget(e, "pgbackup")
assert_eq((p["enabled"], p["state"], p.get("proposal", "")), (False, "off", ""), str(p))
assert_eq(env_spec(e)["plugins"], ["probe"])
ov = api_request("GET", "/plugins")["json"]["metadata"]
assert_eq([x["plugin"] for x in ov["proposals"] if x["environment"] == e], ["probe"])
assert_eq(len(p3packages()), 1)

# ---- a package proposed by its digest: it is not there (missing), then it is (ready); the daemon fetches nothing ----
absent = "ab" * 32
env_put([machine("web")], plugins = ["probe", {"name": "pgbackup", "sha256": absent, "url": "https://127.0.0.1:1/never-fetched.weiplugin"}], update = env)
p = pget(e, "pgbackup")
assert_eq((p["enabled"], p["proposal"], p["proposal_package"]["state"], p["proposal_package"]["sha256"]), (False, "pending", "missing", absent), str(p)[:400])
ov = api_request("GET", "/plugins")["json"]["metadata"]
card = [x for x in ov["proposals"] if x["environment"] == e and x["plugin"] == "pgbackup"]
assert_eq(len(card), 1, str(ov["proposals"]))
assert_eq(card[0]["package"]["state"], "missing")
assert_eq(len(p3packages()), 1, "the daemon fetched or installed what a Vagrantfile named")
# The spec as it was put is what comes back (the url is kept as text, for the person).
assert_eq(env_spec(e)["plugins"][1], {"name": "pgbackup", "sha256": absent, "url": "https://127.0.0.1:1/never-fetched.weiplugin"})

# A person who has another file turns it on: refused while the proposal names the digest of another.
r = api_request("PUT", ppath(e, "pgbackup"), body = {"enabled": True, "accept": pget(e, "pgbackup")["manifest"]["hash"], "package": d, "machines": {"all": True}})
assert_eq((r["status"], pcode(r), p3field(r)), (400, "digest_mismatch", "/package"), str(r)[:500])
assert_contains(str(r["json"]), absent)
assert_contains(str(r["json"]), d)
assert_eq(pget(e, "pgbackup")["enabled"], False, "a wrong digest turned it on")

# The pinned file is the one given: the proposal is ready, and it turns on.
env_put([machine("web")], plugins = ["probe", {"name": "pgbackup", "sha256": d}], update = env)
p = pget(e, "pgbackup")
assert_eq((p["enabled"], p["proposal_package"]["state"]), (False, "ready"), str(p)[:400])
p = p3enable(e, "pgbackup", p, machines = {"all": True})
assert_eq((p["state"], p["source"]["digest"]), ("running", d))
assert_eq(pget(e, "pgbackup").get("proposal_package"), None, "a proposal that is met is not shown")

# ---- a hostile Vagrantfile changes nothing that runs ----
# Another digest for the plugin that runs: it is a proposal the person sees (on from another build), nothing is switched, fetched or installed.
other_stage = p3stage(other)
env_put([machine("web")], plugins = ["probe", {"name": "pgbackup", "sha256": other["digest"]}], update = env)
p = pget(e, "pgbackup")
assert_eq((p["state"], p["source"]["digest"], p["proposal_package"]["state"], p.get("update")), ("running", d, "other_build", None), str(p)[:500])
assert_eq(sorted([x["version"] for x in p3packages()]), ["1.0.0", "1.5.0"])
# A spec put again with the same lines changes nothing of what runs.
env_put([machine("web")], plugins = ["probe", {"name": "pgbackup", "sha256": other["digest"]}], update = env)
assert_eq(pget(e, "pgbackup")["source"]["digest"], d)
# The person says no: the card goes, the plugin is as it was.
r = api_request("POST", ppath(e, "pgbackup", "/:decline"))
assert_eq(r["status"], 200, str(r)[:300])
p = pget(e, "pgbackup")
assert_eq((p["state"], p["source"]["digest"], p.get("proposal_package")), ("running", d, None))
# Taking the lines out of the Vagrantfile takes the proposals back; the plugin keeps running as the person turned it on.
env_put([machine("web")], update = env)
assert_eq(pget(e, "pgbackup")["state"], "running")
assert_eq(pget(e, "probe").get("proposal", ""), "")

pdisable(e, "pgbackup", delete_data = True)
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
p3uninstall(d)
p3uninstall(other["digest"])
destroy(e)

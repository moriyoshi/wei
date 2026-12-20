describe("The name of a third-party plugin is the person's, and it is held to the rules of a name the daemon uses for the plugin's API path, its data volume, its container and its socket in the machines: a package's own name is a suggestion that `as` overrides, a name the daemon ships or keeps (or begins with one and a hyphen, or looks like one) is refused naming /name or /as, two packages can be on side by side under two names, each with its own data and its own socket, the same bytes under a second name are refused (the package is installed as the first), and uninstalling gives the name back; a Vagrantfile can't name a package's plugin in config.wei.plugins (a project is not a person who saw the review).")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall")

env = env_put([machine("web")])
e = env["name"]
up(e)

# A name the daemon ships (the probe is one on this build) is not a package's.
r = p3stage(p3pack(name = "probe"), expect = 400)
assert_eq((pcode(r), p3field(r)), ("plugin_name_reserved", "/name"), str(r)[:300])
r = p3stage(p3pack(name = "probe-x"), expect = 400)
assert_eq((pcode(r), p3field(r)), ("plugin_name_reserved", "/name"), str(r)[:300])
r = p3stage(p3pack(name = "pr0be"), expect = 400)
assert_eq((pcode(r), p3field(r)), ("plugin_name_reserved", "/name"), str(r)[:300])
r = p3stage(p3pack(name = "pgbackup"), as_ = "gossip", expect = 400)
assert_eq((pcode(r), p3field(r)), ("plugin_name_reserved", "/as"), str(r)[:300])
assert_eq(p3packages(), [])

# Two packages side by side, under names the person chose.
a = p3pack(name = "pgbackup", version = "1.0.0")
b = p3pack(name = "pgbackup", version = "2.0.0")
va = p3stage(a, as_ = "backup-a")["json"]["metadata"]
vb = p3stage(b, as_ = "backup-b")["json"]["metadata"]
assert_eq((va["local_name"], va["name"], vb["local_name"], vb["name"]), ("backup-a", "pgbackup", "backup-b", "pgbackup"))
assert_eq(sorted([x["local_name"] for x in p3packages()]), ["backup-a", "backup-b"])
# The same bytes under a second name: they are one package, installed as the first name.
r = p3stage(a, as_ = "backup-c", expect = 409)
assert_eq((pcode(r), p3field(r)), ("name_conflict", "/as"), str(r)[:300])
# Staging again under the same name is the same package.
p3stage(a, as_ = "backup-a", expect = 200)

pa = p3enable(e, "backup-a", pget(e, "backup-a"), machines = {"all": True})
pb = p3enable(e, "backup-b", pget(e, "backup-b"), machines = {"names": ["web"]})
assert_eq((pa["data_volume"], pb["data_volume"]), ("wei-plugin-backup-a", "wei-plugin-backup-b"))
assert_eq(pa["source"]["version"], "1.0.0")
assert_eq(pb["source"]["version"], "2.0.0")
assert_eq(pcall(e, "PUT", "/v1/data", name = "backup-a", body = "from-a")["status"], 200)
assert_eq(pcall(e, "PUT", "/v1/data", name = "backup-b", body = "from-b")["status"], 200)
assert_eq(pcall(e, "GET", "/v1/data", name = "backup-a")["body"], "from-a")
assert_eq(pcall(e, "GET", "/v1/data", name = "backup-b")["body"], "from-b")
def linked():
    for n in ["backup-a", "backup-b"]:
        links = {l["machine"]: l["state"] for l in pget(e, n)["links"]}
        assert_eq(links.get("web"), "connected", n + ": " + str(links))
retry(linked, timeout = 90)
for n in ["backup-a", "backup-b"]:
    r = mcall(e, "web", "GET", "/v1/status", relay = n, plugin = n)
    assert_eq((r["status"], jbody(r)["machine"]), (200, "web"), n + ": " + str(r))

# A Vagrantfile may list the plugins the daemon ships; it can't list a package's: the project is not the person who saw the review.
r = api_request("PUT", "/environments/e2e-nothing-listed-3p", body = {"machines": [machine("web")], "plugins": ["backup-a"]})
assert_eq(r["status"], 400, str(r)[:300])
assert_contains(str(r["json"]), "/plugins/0")
env_put([machine("web")], plugins = ["probe"], update = env)
assert_eq(pget(e, "backup-a")["state"], "running", "the Vagrantfile touched a package's plugin")
assert_true(pget(e, "backup-a").get("proposal", "") == "", str(pget(e, "backup-a")))

# Uninstalling gives the name back.
pdisable(e, "backup-a")
pdisable(e, "backup-b")
retry(lambda: assert_eq(pget(e, "backup-b")["state"], "off"), timeout = 60)
p3uninstall(a["digest"])
assert_eq(api_request("GET", ppath(e, "backup-a"))["status"], 404)
# A package under a name that another package has is another version of it (T2), and its bytes are then installed under that name.
p3stage(a, as_ = "backup-b")
assert_eq(sorted([x["local_name"] for x in p3packages()]), ["backup-b", "backup-b"])
r = p3stage(a, as_ = "backup-a", expect = 409)
assert_eq((pcode(r), p3field(r)), ("name_conflict", "/as"), str(r)[:300])
p3uninstall(a["digest"])
p3stage(a, as_ = "backup-a")
assert_eq(sorted([x["local_name"] for x in p3packages()]), ["backup-a", "backup-b"])
p3uninstall(a["digest"])
p3uninstall(b["digest"])
assert_eq(p3packages(), [])
destroy(e)

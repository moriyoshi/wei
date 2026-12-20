describe("Who made a third-party package, and where it came from (plugins.third_party): a package carries a plugin.sig (an SSH signature, namespace wei-plugin, of the digests of its files) that the daemon verifies, and a person's trust list (POST /plugin-trust) says whose keys count: a signature that checks out is `unknown` until its key is listed and then `trusted` with the name given, and one that does not check out (another package's, another namespace) is refused 400 signature_invalid naming /plugin.sig and keeps nothing; require_signature and mode allowlist admit only trusted keys (or, for allowlist, a digest the configuration lists), refusing 403 signature_required, signature_unknown or source_refused; an update is continuous by key (the key that signed what runs signs the next one, and the claim of a publisher name is not checked then), another key or none is blocked naming /plugin.sig until allow_publisher_change; the daemon fetches an address that url_allow lists (POST /plugin-packages/:fetch, https, the digest pinned, nothing kept that does not hash to it) and refuses every other address, a private one, a redirect off the list and a file that is too large, connecting to nothing it refused.")
targets("fake", "podman", "host")
requires("daemon-config", "egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcode")
load("lib/plugin3p.star", "p3pack", "p3stage", "p3field", "p3enable", "p3packages", "p3uninstall", "p3changes")

def policy():
    r = api_request("GET", "/config/plugins")
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def reconfigure(text):
    daemon_config(text)
    retry(lambda: assert_eq(api_request("GET", "/config/plugins")["status"], 200), timeout = 120)

def trust(name, key, expect = 201):
    r = api_request("POST", "/plugin-trust", body = {"name": name, "key": key["public"]})
    assert_eq(r["status"], expect, str(r)[:500])
    if r["status"] == 201:
        on_cleanup(lambda: api_request("DELETE", "/plugin-trust/" + r["json"]["metadata"]["id"]))
    return r

def package(digest):
    r = api_request("GET", "/plugin-packages/" + digest)
    assert_eq(r["status"], 200, str(r)[:300])
    return r["json"]["metadata"]

def fetch(url, sha, expect = 201, as_ = ""):
    body = {"url": url, "sha256": sha}
    if as_ != "":
        body["as"] = as_
    r = api_request("POST", "/plugin-packages/:fetch", body = body, timeout = 120)
    assert_eq(r["status"], expect, str(r)[:600])
    if r["status"] < 300:
        on_cleanup(lambda: api_request("DELETE", "/plugin-packages/" + r["json"]["metadata"]["digest"] + "?delete_data=true"))
    return r

acme = plugin_key("acme release key")
rival = plugin_key("")
plain_pk = p3pack(version = "1.0.0")
signed = plugin_sign(plain_pk, acme["seed"])
assert_true(signed["digest"] != plain_pk["digest"], "a signed package is another file")

# ---- a signature that checks out says whose key, and the trust list says whether it counts ----
r = p3stage(signed)
pk = r["json"]["metadata"]
assert_eq(pk["signature"]["state"], "unknown", str(pk["signature"]))
assert_eq((pk["signature"]["fingerprint"], pk["signature"]["key_type"]), (acme["fingerprint"], "ssh-ed25519"))
assert_true("name" not in pk["signature"], "a key nobody listed has no name: " + str(pk["signature"]))
r = p3stage(plain_pk)
assert_eq(r["json"]["metadata"]["signature"]["state"], "none")

# The keys that may be listed, and what is refused naming the field.
assert_eq(api_request("GET", "/plugin-trust")["json"]["metadata"], [])
t = trust("acme", acme)
k = t["json"]["metadata"]
assert_eq((k["name"], k["fingerprint"], k["key_type"], k["comment"]), ("acme", acme["fingerprint"], "ssh-ed25519", "acme release key"), str(k))
assert_true("release key" not in k["key"], "the key line is without its comment: " + k["key"])
r = trust("again", acme, expect = 409)
assert_eq((pcode(r), p3field(r)), ("trust_key_exists", "/key"), str(r)[:300])
r = trust("acme", rival, expect = 409)
assert_eq((pcode(r), p3field(r)), ("trust_key_exists", "/name"), str(r)[:300])
for bad, field in [({"name": "x", "key": "not a key"}, "/key"), ({"name": "x", "key": 'command="id" ' + rival["public"]}, "/key"), ({"name": "", "key": rival["public"]}, "/name"), ({"name": "a‮b", "key": rival["public"]}, "/name")]:
    r = api_request("POST", "/plugin-trust", body = bad)
    assert_eq((r["status"], p3field(r)), (400, field), str(bad) + str(r)[:300])
assert_eq(len(api_request("GET", "/plugin-trust")["json"]["metadata"]), 1)

# The same package, now trusted, with the name the person gave and the key's own comment.
pk = package(signed["digest"])
assert_eq((pk["signature"]["state"], pk["signature"]["name"], pk["signature"]["comment"]), ("trusted", "acme", "acme release key"), str(pk["signature"]))

# ---- a signature that does not check out is refused, and nothing is kept ----
before = sorted([x["digest"] for x in p3packages()])
other = p3pack(version = "1.0.1")
for what, bad in [
    ("another namespace", plugin_sign(other, acme["seed"], namespace = "file")),
    ("a signature of another package", plugin_sign(other, acme["seed"], of = plain_pk)),
]:
    r = p3stage(bad, expect = 400)
    assert_eq((pcode(r), p3field(r)), ("signature_invalid", "/plugin.sig"), what + ": " + str(r)[:400])
assert_eq(sorted([x["digest"] for x in p3packages()]), before, "a refused package is not kept")

# ---- an update is continuous by key ----
e = env_put([machine("web")])["name"]
up(e)
p3enable(e, "pgbackup", pk, machines = {"all": True})
assert_eq(pget(e, "pgbackup")["source"]["signed_by"], acme["fingerprint"])
v2 = plugin_sign(p3pack(version = "1.1.0"), acme["seed"])
p3stage(v2)
r = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": v2["digest"]})
assert_eq(r["status"], 200, str(r)[:500])
u = r["json"]["metadata"]["update"]
assert_eq((u["blocked"], u["widens"], u["signature"]["state"], u["signature"]["name"]), ([], False, "trusted", "acme"), str(u)[:500])
assert_eq([l["field"] for l in u["diff"] if l["change"] != "same"], ["/version"], "the version is the one change: " + str(u["diff"]))
# The claimed publisher name is not checked where the same key signs.
v2b = plugin_sign(p3pack(version = "1.2.0", publisher = "Acme Limited"), acme["seed"])
p3stage(v2b)
r = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": v2b["digest"]})
assert_eq(r["json"]["metadata"]["update"]["blocked"], [], str(r)[:500])
# Another key, listed or not, and none at all: blocked naming the signature until it is said to be meant.
trust("rival", rival)
for what, nxt in [("another key", plugin_sign(p3pack(version = "1.3.0"), rival["seed"])), ("no signature", p3pack(version = "1.4.0"))]:
    p3stage(nxt)
    r = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": nxt["digest"]})
    u = r["json"]["metadata"]["update"]
    assert_eq([(b["code"], b["pointer"], b["override"]) for b in u["blocked"]], [("publisher_changed", "/plugin.sig", "allow_publisher_change")], what + ": " + str(u)[:600])
    r = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": nxt["digest"], "accept": u["hash"]})
    assert_eq((r["status"], pcode(r), p3field(r)), (409, "publisher_changed", "/plugin.sig"), what + ": " + str(r)[:500])
rv = plugin_sign(p3pack(version = "1.5.0"), rival["seed"])
p3stage(rv)
u = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": rv["digest"]})["json"]["metadata"]["update"]
r = api_request("POST", ppath(e, "pgbackup", "/:update"), body = {"package": rv["digest"], "accept": u["hash"], "allow_publisher_change": True})
assert_eq(r["status"], 200, str(r)[:500])
p = pwait(e, "pgbackup", "running", 240)
assert_eq((p["source"]["version"], p["source"]["signed_by"]), ("1.5.0", rival["fingerprint"]), str(p["source"]))
assert_contains("\n".join(p3changes()), "signed by " + rival["fingerprint"])
pdisable(e, "pgbackup", delete_data = True)
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "off"), timeout = 60)
for x in p3packages():
    p3uninstall(x["digest"])
destroy(e)

# ---- a policy that no longer lets a package in stops its plugin, with the setting in its reason (where a daemon that restarts keeps its containers) ----
if TARGET != "fake":
    e3 = env_put([machine("web")])["name"]
    up(e3)
    unsigned = p3pack(version = "9.0.0")
    p3stage(unsigned)
    p3enable(e3, "pgbackup", pget(e3, "pgbackup"), machines = {"all": True})
    reconfigure("plugins:\n  third_party:\n    require_signature: true\n")
    def parked():
        p = pget(e3, "pgbackup")
        assert_eq(p["state"], "error", str(p)[:300])
        assert_contains(p["reason"], "require_signature")
    retry(parked, timeout = 120)
    reconfigure("plugins:\n  third_party:\n    mode: any\n")
    pwait(e3, "pgbackup", "running", 180)
    pdisable(e3, "pgbackup", delete_data = True)
    retry(lambda: assert_eq(pget(e3, "pgbackup")["state"], "off"), timeout = 60)
    p3uninstall(unsigned["digest"])
    destroy(e3)

# ---- require_signature: only a key on the trust list ----
reconfigure("plugins:\n  third_party:\n    require_signature: true\n")
pol = policy()
assert_true(pol["require_signature"], str(pol))
r = p3stage(plain_pk, expect = 403)
assert_eq((pcode(r), p3field(r)), ("signature_required", "/plugin.sig"), str(r)[:400])
assert_contains(r["json"]["error"], "require_signature")
r = p3stage(plugin_sign(other, plugin_key("stranger")["seed"]), expect = 403)
assert_eq((pcode(r), p3field(r)), ("signature_unknown", "/plugin.sig"), str(r)[:400])
assert_eq(p3packages(), [], "nothing refused is kept")
good = plugin_sign(p3pack(version = "2.0.0"), acme["seed"])
assert_eq(p3stage(good)["json"]["metadata"]["signature"]["state"], "trusted")
p3uninstall(good["digest"])

# ---- allowlist: a digest the configuration lists, or a key on the trust list ----
reconfigure("plugins:\n  third_party:\n    mode: allowlist\n    allow: [\"sha256:" + plain_pk["digest"] + "\"]\n")
pol = policy()
assert_eq((pol["mode"], pol["allow"]), ("allowlist", ["sha256:" + plain_pk["digest"]]), str(pol))
r = p3stage(p3pack(version = "3.0.0"), expect = 403)
assert_eq((pcode(r), p3field(r)), ("source_refused", "/"), str(r)[:400])
p3stage(plain_pk)
p3stage(plugin_sign(p3pack(version = "3.1.0"), acme["seed"]))
r = p3stage(plugin_sign(p3pack(version = "3.2.0"), plugin_key("stranger")["seed"]), expect = 403)
assert_eq(pcode(r), "source_refused", str(r)[:400])
for x in p3packages():
    p3uninstall(x["digest"])
# Keys named in allow are the only ones that count.
reconfigure("plugins:\n  third_party:\n    mode: allowlist\n    allow: [\"key:" + rival["fingerprint"] + "\"]\n")
r = p3stage(plugin_sign(p3pack(version = "3.3.0"), acme["seed"]), expect = 403)
assert_eq(pcode(r), "source_refused", "a trusted key that allow does not name: " + str(r)[:300])
p3stage(plugin_sign(p3pack(version = "3.4.0"), rival["seed"]))
for x in p3packages():
    p3uninstall(x["digest"])

# ---- the daemon's own fetch ----
reconfigure("plugins:\n  third_party:\n    max_package_mib: 16\n    url_allow:\n      - https://plugins.example.test/pkgs/**\n      - https://mirror.example.test/**\n      - https://10.1.2.3/**\n")
pol = policy()
assert_eq(pol["url_allow"], ["https://plugins.example.test/pkgs/**", "https://mirror.example.test/**", "https://10.1.2.3/**"], str(pol))
assert_eq(pol["sources"], ["file", "url"])
o = origin_start(name = "plugins.example.test", kind = "https")
m = origin_start(name = "mirror.example.test", kind = "https")
elsewhere = origin_start(name = "elsewhere.example.test", kind = "https")
fp = plugin_sign(p3pack(version = "4.0.0"), acme["seed"])
origin_file(o, "/pkgs/p.weiplugin", body = fp["body"])
origin_file(o, "/pkgs/swapped.weiplugin", body = p3pack(version = "4.0.1")["body"])
origin_file(o, "/pkgs/big.weiplugin", body = "x" * (17 * 1024 * 1024))
origin_file(o, "/pkgs/inside", location = "https://mirror.example.test/p.weiplugin")
origin_file(m, "/p.weiplugin", body = fp["body"])
origin_file(o, "/pkgs/off-list", location = "https://elsewhere.example.test/p.weiplugin")
origin_file(elsewhere, "/p.weiplugin", body = fp["body"])
origin_file(o, "/pkgs/to-private", location = "https://10.1.2.3/p.weiplugin")
origin_file(o, "/pkgs/to-http", location = "http://mirror.example.test/p.weiplugin")

r = fetch("https://plugins.example.test/pkgs/p.weiplugin", fp["digest"])
pk = r["json"]["metadata"]
assert_eq((pk["digest"], pk["signature"]["state"], pk["signature"]["name"]), (fp["digest"], "trusted", "acme"), str(pk)[:400])
assert_eq(fetch("https://plugins.example.test/pkgs/p.weiplugin", fp["digest"], expect = 200)["json"]["metadata"]["digest"], fp["digest"], "the same bytes again")
p3uninstall(fp["digest"])
r = fetch("https://plugins.example.test/pkgs/inside", fp["digest"])
p3uninstall(fp["digest"])

# A file that is not the one pinned is never kept.
r = fetch("https://plugins.example.test/pkgs/swapped.weiplugin", fp["digest"], expect = 400)
assert_eq((pcode(r), p3field(r)), ("digest_mismatch", "/sha256"), str(r)[:400])
assert_eq(p3packages(), [], "the bytes of a swapped file were kept")
# Too large.
r = fetch("https://plugins.example.test/pkgs/big.weiplugin", "0" * 64, expect = 413)
assert_eq(p3packages(), [], "the bytes of a file that is too large were kept")
# Every address that no pattern lists, and every redirect that leaves the list or goes somewhere that is never connected to.
seen = len(origin_requests(elsewhere))
for url, code in [
    ("https://plugins.example.test/other/p.weiplugin", "source_refused"),
    ("https://elsewhere.example.test/p.weiplugin", "source_refused"),
    ("http://plugins.example.test/pkgs/p.weiplugin", ""),
    ("https://plugins.example.test/pkgs/../p.weiplugin", "source_refused"),
    ("https://plugins.example.test/pkgs/off-list", "source_refused"),
    ("https://plugins.example.test/pkgs/to-http", "source_refused"),
    ("https://plugins.example.test/pkgs/to-private", "address_refused"),
    ("https://10.1.2.3/p.weiplugin", "address_refused"),
]:
    r = fetch(url, fp["digest"], expect = 403 if code != "" else 400)
    if code != "":
        assert_eq((pcode(r), p3field(r)), (code, "/url"), url + ": " + str(r)[:400])
    else:
        assert_eq(p3field(r), "/url", url + ": " + str(r)[:400])
assert_eq(len(origin_requests(elsewhere)), seen, "the daemon connected to an address that no pattern lists")
assert_eq(p3packages(), [])

# What the configuration does not take at all: no fetch with no pattern, none from a policy that has no url source, none with the mode off.
reconfigure("plugins:\n  third_party:\n    sources: [file]\n    url_allow: []\n")
r = fetch("https://plugins.example.test/pkgs/p.weiplugin", fp["digest"], expect = 403)
assert_eq((pcode(r), p3field(r)), ("source_refused", "/url"), str(r)[:400])
reconfigure("plugins:\n  third_party:\n    sources: [url]\n    url_allow:\n      - https://plugins.example.test/pkgs/**\n")
r = p3stage(plain_pk, expect = 403)
assert_eq((pcode(r), p3field(r)), ("source_refused", "/"), "no uploaded file: " + str(r)[:300])
reconfigure("plugins:\n  third_party:\n    mode: \"off\"\n    url_allow:\n      - https://plugins.example.test/pkgs/**\n")
r = fetch("https://plugins.example.test/pkgs/p.weiplugin", fp["digest"], expect = 403)
assert_eq(pcode(r), "third_party_disabled", str(r)[:300])

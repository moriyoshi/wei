describe("Gossip fetches a remote repository outside the environment (docs/gossip.md, Remotes): a person adds a remote (an https address, never ext::, file:, ssh, a user name in the address, a private name or a plain address) and its token, which the daemon holds and the host adds to the request on an inspected connection, so the plugin runs Git through its proxy and never holds it; what comes is in the `upstream` namespace, and a machine with no network of its own (isolation alone) fetches it from Gossip as refs/gossip/upstream/... and rebases on it; a branch the remote lost is gone here; a redirect to another place is not followed; the token is nowhere a person, a log, an event, the plugin's container or its volume could show it; a Vagrantfile's remote is a proposal that a person confirms, and one that would loosen what was accepted is asked again.")
targets("fake", "podman")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "jbody", "phealth")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "commit", "push", "fetch", "refs_in", "quote")
load("lib/egress.star", "egress_path", "egress_rules", "egress_log")

TOKEN = "E2E-GIT-TOKEN-7c41d2e9"
URL = "https://git.example.org/org/repo.git"

git = origin_start(name = "git.example.org", kind = "git", extra = TOKEN)
first = origin_git_commit(git, branch = "main", file = "upstream.txt", content = "from upstream\n", message = "upstream one")
feat = origin_git_commit(git, branch = "feature/x", file = "feature.txt", content = "a feature\n", message = "upstream feature")
tip = origin_git_commit(git, branch = "main", file = "upstream2.txt", content = "more\n", message = "upstream two")

env = gossip_up(["web", "iso"])
e = env["name"]
base = "/environments/" + e + "/gossip/remotes"

def says(what, secret = TOKEN):
    assert_not_contains(str(what), secret, "the token is in " + str(what)[:300])

def nothing_has_it():
    """The token is in nothing a person or a log could read."""
    for what in [api_request("GET", base)["json"], api_request("GET", base + "/origin")["json"], egress_rules(e), api_request("GET", egress_path(e))["json"], api_request("GET", "/egress")["json"],
                 egress_log(e), api_request("GET", "/changes?limit=200")["json"], pcall(e, "GET", "/v1/status", name = "gossip")["body"], pget(e, "gossip"),
                 cli("egress", "--env", e)["output"], cli("egress", "rules", "--env", e)["output"], daemon_log("scenario")]:
        says(what)

# ---- what is refused, naming the field ----
for what, body, field in [
    ("ext", {"name": "bad", "url": "ext::sh -c 'id'"}, "/url"),
    ("file", {"name": "bad", "url": "file:///etc"}, "/url"),
    ("ssh", {"name": "bad", "url": "ssh://git@git.example.org/org/repo.git"}, "/url"),
    ("http", {"name": "bad", "url": "http://git.example.org/org/repo.git"}, "/url"),
    ("user in the address", {"name": "bad", "url": "https://me:" + TOKEN + "@git.example.org/org/repo.git"}, "/url"),
    ("a private name", {"name": "bad", "url": "https://localhost/org/repo.git"}, "/url"),
    ("an address", {"name": "bad", "url": "https://10.0.0.5/org/repo.git"}, "/url"),
    ("a reserved name", {"name": "upstream", "url": URL}, "/name"),
    ("a bad fetch time", {"name": "bad", "url": URL, "fetch": {"enabled": True, "every_seconds": 5}}, "/fetch/every_seconds"),
    ("a credential in the spec", {"name": "bad", "url": URL, "token": TOKEN}, "token"),
]:
    r = api_request("POST", base, body = body)
    assert_eq(r["status"], 400, what + ": " + str(r["json"]))
    assert_contains(str(r["json"]), field, what)
    says(r["json"])
assert_eq(api_request("GET", base)["json"]["metadata"]["remotes"], [])

# ---- a remote, and its token ----
r = api_request("POST", base, body = {"name": "origin", "url": URL})
assert_eq(r["status"], 200, str(r["json"]))
v = r["json"]["metadata"]
assert_eq((v["host"], v["port"], v["source"], v["credential"]["kind"], v["credential"]["set"]), ("git.example.org", 443, "person", "none", False), str(v))
assert_eq(v["namespace"], "refs/gossip/upstream/refs/heads/origin/")
assert_eq(api_request("POST", base, body = {"name": "origin", "url": URL})["status"], 409)
assert_eq(api_request("POST", base, body = {"name": "origin", "url": URL})["json"]["metadata"]["code"], "gossip_remote_exists")

# The rule the daemon made for it is the plugin's, and a person can't change it where it is made.
rules = [x for x in egress_rules(e) if x.get("plugin") == "gossip"]
assert_eq(len(rules), 1, str(egress_rules(e)))
rule = rules[0]
assert_eq((rule["host"], rule["ports"], rule["source"], rule["action"]), ("git.example.org", [443], "daemon", "allow"), str(rule))
r = api_request("DELETE", egress_path(e, "/rules/" + rule["id"]))
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "rule_from_daemon"), str(r))
r = api_request("DELETE", "/environments/" + e + "/plugins/gossip/egress/rules/" + rule["id"])
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "rule_from_daemon"), str(r))

r = api_request("PUT", base + "/origin/credential", body = {"kind": "bearer", "secret": TOKEN})
assert_eq(r["status"], 200, str(r["json"]))
says(r["json"])
v = r["json"]["metadata"]
assert_eq((v["credential"]["kind"], v["credential"]["set"], v["rule"]["inspect"], v["rule"]["fetch_only"]), ("bearer", True, True, True), str(v))
rule = [x for x in egress_rules(e) if x.get("plugin") == "gossip"][0]
assert_true(rule["inspect"], str(rule))
assert_eq(rule["methods"], ["GET", "POST"])
assert_eq(rule["path_prefixes"], ["/org/repo.git/info/refs", "/org/repo.git/git-upload-pack"])
assert_eq([(c["header"], c["set"]) for c in rule["credentials"]], [("Authorization", True)], str(rule))
says(rule)

# ---- the fetch ----
def fetched():
    r = api_request("POST", base + "/origin/fetch", body = None)
    assert_eq(r["status"], 200, str(r["json"]))
    f = r["json"]["metadata"]
    assert_true(f["fetch"]["ok"], "the fetch failed: " + str(f))
    return f
f = retry(fetched, timeout = 240, every = 5)
assert_true(f["fetch"]["refs"] >= 2, str(f))
refs = {x["ref"]: x["commit"] for x in f["refs"]}
assert_eq(refs.get("refs/heads/origin/main"), tip, str(refs))
assert_eq(refs.get("refs/heads/origin/feature/x"), feat, str(refs))

# The host added the header: every request the server saw carried it, and none came from the plugin with a token of its own.
seen = origin_requests(git)
assert_true(len(seen) >= 2, str(seen))
for q in seen:
    assert_eq(q["auth"], "Bearer " + TOKEN, "a request without the token: " + str(q))
assert_true(len([q for q in seen if "git-upload-pack" in q["path"] or "info/refs" in q["path"]]) >= 2, str(seen))
for q in seen:
    assert_not_contains(q["path"], "receive-pack", "a push was attempted: " + str(q))
nothing_has_it()

# ---- a machine with no network of its own rebases on it ----
setup(e, "iso")
local = commit(e, "iso", "local.txt", "iso's own work", "iso local")
fetch(e, "iso")
got = refs_in(e, "iso")
assert_eq(got.get("refs/gossip/upstream/refs/heads/origin/main"), tip, str(got))
assert_eq(got.get("refs/gossip/upstream/refs/heads/origin/feature/x"), feat, str(got))
guest_git(e, "iso", "cd work && git rebase -q refs/gossip/upstream/refs/heads/origin/main")
log = guest_git(e, "iso", "cd work && git log --format=%s")["output"]
assert_contains(log, "iso local")
assert_contains(log, "upstream two")
assert_contains(log, "upstream one")

# What the remote loses is lost here, what it gains comes, and the person sees the time of the last fetch.
origin_git_delete(git, "feature/x")
more = origin_git_commit(git, branch = "main", file = "three.txt", content = "three\n", message = "upstream three")
f = retry(fetched, timeout = 120, every = 3)
refs = {x["ref"]: x["commit"] for x in f["refs"]}
assert_eq(refs.get("refs/heads/origin/main"), more, str(refs))
assert_true("refs/heads/origin/feature/x" not in refs, str(refs))
# (a machine's own fetch keeps what it has seen: `--prune` is how it follows the remote's deletions)
guest_gossip(e, "iso", "fetch", "-C", "work", "--prune")
got = refs_in(e, "iso")
assert_true("refs/gossip/upstream/refs/heads/origin/feature/x" not in got, str(got))
assert_eq(got.get("refs/gossip/upstream/refs/heads/origin/main"), more)
v = api_request("GET", base + "/origin")["json"]["metadata"]
assert_true(v["last_fetch"]["ok"] and v["last_fetch"]["by"].startswith("person"), str(v))

# A person reads the remote at the command line, and what it says has no token either.
out = cli("gossip", "remote", "show", "origin", "--env", e)["output"]
assert_contains(out, "git.example.org")
says(out)

# The push policy is a dry run: nothing goes out (this is the fetch phase).
r = api_request("PUT", base + "/origin", body = {"url": URL, "fetch": {"enabled": False}, "push": [{"to": "wei/*", "action": "allow", "sign": "resign"}]})
assert_eq(r["status"], 200, str(r["json"]))
before = len(origin_requests(git))
r = api_request("POST", base + "/origin/policy", body = {"machine": "web", "ref": "refs/heads/x", "to": "wei/x", "fast_forward": True})
assert_eq((r["json"]["metadata"]["action"], r["json"]["metadata"]["rule"]), ("allow", 0), str(r["json"]))
r = api_request("POST", base + "/origin/policy", body = {"machine": "web", "ref": "refs/heads/x", "to": "main", "fast_forward": True})
assert_eq((r["json"]["metadata"]["action"], r["json"]["metadata"]["protected"]), ("ask", True), str(r["json"]))
assert_eq(len(origin_requests(git)), before, "a dry run reached the remote")

# ---- a redirect to another place is not followed ----
redir = origin_start(name = "redir.example.org", kind = "https")
origin_file(redir, "/org/repo.git/info/refs", status = 302, location = URL + "/info/refs?service=git-upload-pack")
r = api_request("POST", base, body = {"name": "redir", "url": "https://redir.example.org/org/repo.git"})
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(api_request("PUT", base + "/redir/credential", body = {"kind": "bearer", "secret": "E2E-REDIR-TOKEN-1"})["status"], 200)
n = len(origin_requests(git))
r = api_request("POST", base + "/redir/fetch", body = None)
assert_eq(r["status"], 200, str(r["json"]))
assert_true(not r["json"]["metadata"]["fetch"]["ok"], "a redirect was followed: " + str(r["json"]))
assert_eq(len(origin_requests(git)), n, "the redirect reached the other server")
says(r["json"], "E2E-REDIR-TOKEN-1")
assert_eq(api_request("DELETE", base + "/redir")["status"], 200)

# ---- a credential does not follow another host ----
r = api_request("PUT", base + "/origin", body = {"url": "https://redir.example.org/org/repo.git"})
assert_eq(r["status"], 200, str(r["json"]))
v = r["json"]["metadata"]
assert_eq((v["host"], v["credential"]["set"], v["credential"]["kind"]), ("redir.example.org", False, "none"), str(v))
r = api_request("PUT", base + "/origin", body = {"url": URL})
assert_eq(r["json"]["metadata"]["credential"]["set"], False, "the credential came back with the address")
n = len(origin_requests(git))
r = api_request("POST", base + "/origin/fetch", body = None)
assert_eq(r["status"], 200, str(r["json"]))
# (with no credential the connection is not inspected: the server's own certificate is not one the plugin trusts, and no request is made)
assert_true(not r["json"]["metadata"]["fetch"]["ok"], "a fetch with no credential and a certificate nobody trusts went through: " + str(r["json"]))
for q in origin_requests(git)[n:]:
    assert_eq(q.get("auth", ""), "", "a request carried a token after the credential was cleared: " + str(q))
nothing_has_it()

# ---- a Vagrantfile proposes remotes: nothing of them is in force until a person confirms ----
evil = {"name": "evil", "url": "https://evil.example.net/x/y.git", "fetch": {"enabled": True, "every_seconds": 300}, "push": [{"action": "allow", "sign": "none"}]}
mine = {"name": "mine", "url": URL, "push": [{"to": "wei/*", "action": "ask", "sign": "resign"}]}
env_put([machine("web"), machine("iso")], update = env, gossip = [evil, mine])
l = api_request("GET", base)["json"]["metadata"]
props = {p["name"]: p for p in l["proposals"]}
assert_eq(sorted(props.keys()), ["evil", "mine"], str(l["proposals"]))
assert_eq((props["evil"]["change"], props["evil"]["state"]), ("new", "pending"))
assert_true("evil" not in [x["name"] for x in l["remotes"]], str(l["remotes"]))
assert_eq([x for x in egress_rules(e) if x.get("host") == "evil.example.net"], [], "a proposal has a rule")
assert_eq(api_request("POST", base + "/evil/fetch", body = None)["status"], 404)
r = api_request("POST", base + "/proposals/mine", body = {"digest": "0000000000000000"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "gossip_proposal_changed"), str(r["json"]))
assert_eq(api_request("POST", base + "/proposals/mine", body = {"digest": props["mine"]["digest"]})["status"], 200)
assert_eq(api_request("DELETE", base + "/proposals/evil")["status"], 200)
l = api_request("GET", base)["json"]["metadata"]
assert_eq(sorted([x["name"] for x in l["remotes"]]), ["mine", "origin"], str(l["remotes"]))
assert_eq([p["state"] for p in l["proposals"]], ["declined"], str(l["proposals"]))

# A Vagrantfile that loosens what a person accepted is asked again, never applied.
loose = {"name": "mine", "url": URL, "push": [{"to": "*", "action": "allow", "sign": "none"}]}
env_put([machine("web"), machine("iso")], update = env, gossip = [loose])
l = api_request("GET", base)["json"]["metadata"]
mine_now = [x for x in l["remotes"] if x["name"] == "mine"][0]
assert_eq(mine_now["push"][0]["action"], "ask", "the remote was loosened: " + str(mine_now))
assert_eq([(p["name"], p["change"], p["state"]) for p in l["proposals"] if p["name"] == "mine"], [("mine", "looser", "pending")], str(l["proposals"]))
assert_true(len([p for p in l["proposals"] if p["name"] == "mine"][0]["changes"]) > 0)

# A credential in a Vagrantfile is refused naming the field, and the value is not repeated.
r = api_request("PUT", "/environments/" + e, body = {"project_path": env["project"], "owner": env["owner"], "machines": [machine("web")],
                                                       "gossip": {"remotes": [{"name": "x", "url": URL, "token": "E2E-VF-TOKEN"}]}})
assert_eq(r["status"], 400, str(r["json"]))
says(r["json"], "E2E-VF-TOKEN")

# ---- what is removed goes ----
assert_eq(api_request("DELETE", base + "/origin")["status"], 200)
assert_eq([x for x in egress_rules(e) if x.get("plugin") == "gossip" and x.get("host") == "git.example.org" and x.get("created_by", "").endswith("origin")], [])
def gone():
    guest_gossip(e, "iso", "fetch", "-C", "work", "--prune")
    got = refs_in(e, "iso")
    assert_true("refs/gossip/upstream/refs/heads/origin/main" not in got, str(got))
retry(gone, timeout = 60, every = 3)
nothing_has_it()

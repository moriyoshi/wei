describe("Gossip pushes to a remote (docs/gossip.md, Pushing): a person asks for a machine's ref to go to a branch of a remote, and the remote's push policy decides: a rule lets it go without asking, a card waits for a person, or it is refused and logged. What goes is the machine's commits made again with the person as committer (authors, messages, trees and order kept) and signed, or squashed into one commit whose message lists them; the daemon signs with a key of its own SSH agent (a test agent here, never the person's), only commits of the trees that were shown, and the host adds the remote's token on the way out, so the plugin's container holds neither key nor token. A forced push is asked for and refused by default, a push with something that looks like a secret asks, a rule over its rate asks, a branch that moved on is not a fast-forward, a second push of a branch goes on from the first, and every step is a line of the change log.")
targets("fake", "podman")
requires("egress", "ssh-agent", "daemon-config")
load("lib/spec.star", "machine")
load("lib/plugin.star", "pget", "pcall")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "setup", "push", "quote")
load("lib/sshagent.star", "daemon_with_agent", "fingerprints")
load("lib/egress.star", "egress_rules")

TOKEN = "E2E-GIT-TOKEN-5d02e7a1"
URL = "https://git.example.org/org/repo.git"
SECRET_BODY = "SECRETBODYSECRETBODYSECRETBODY"

# The agent is a test one: real keys of its own, generated for this scenario, in a folder that is removed with it.
agent = ssh_agent_start(keys = 2)
fps = fingerprints(agent["keys"])
daemon_with_agent(agent)

git = origin_start(name = "git.example.org", kind = "git", extra = TOKEN)
base_main = origin_git_commit(git, branch = "main", file = "upstream.txt", content = "from upstream\n", message = "upstream one")

env = gossip_up(["web", "iso"])
e = env["name"]
gossip_wait_leaf(e)
rbase = "/environments/" + e + "/gossip/remotes"
pbase = "/environments/" + e + "/gossip/pushes"
assert_eq(api_request("POST", rbase, body = {"name": "origin", "url": URL})["status"], 200)
assert_eq(api_request("PUT", rbase + "/origin/credential", body = {"kind": "bearer", "secret": TOKEN})["status"], 200)

def fetched():
    r = api_request("POST", rbase + "/origin/fetch", body = None)
    assert_eq(r["status"], 200, str(r["json"]))
    assert_true(r["json"]["metadata"]["fetch"]["ok"], str(r["json"]))
retry(fetched, timeout = 300, every = 5)

# ---- the policy ----
RULES = [
    {"to": "locked/*", "action": "deny"},
    {"to": "wei/*", "action": "allow", "sign": "resign", "key": fps[0], "rate": 4},
    {"to": "squash/*", "action": "ask", "sign": "squash", "key": fps[0]},
    {"to": "other/*", "action": "ask", "sign": "resign", "key": fps[0]},
]
PERSON = {"name": "The Person", "email": "person@example.org"}
cur = api_request("GET", rbase + "/origin")["json"]["metadata"]
assert_eq(cur["committer"] if "committer" in cur else None, None)
def set_policy(rules, committer = PERSON):
    body = {"url": URL, "fetch": cur["fetch"], "push": rules}
    if committer != None:
        body["committer"] = committer
    r = api_request("PUT", rbase + "/origin", body = body)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def push_req(machine_name, ref, to, expect = 200, **kw):
    body = {"remote": "origin", "machine": machine_name, "ref": ref, "to": to}
    body.update(kw)
    r = api_request("POST", pbase, body = body)
    assert_eq(r["status"], expect, str(r["json"]))
    return r["json"]["metadata"]

def get_push(pid):
    r = api_request("GET", pbase + "/" + pid)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def settle(pid, timeout = 180):
    def check():
        p = get_push(pid)
        assert_true(p["state"] not in ["running"], "the push still goes: " + str(p))
        return p
    return retry(check, timeout = timeout, every = 1)

def decide(pid, decision, expect = 200, **kw):
    body = {"decision": decision}
    body.update(kw)
    r = api_request("POST", pbase + "/" + pid + "/decision", body = body)
    assert_eq(r["status"], expect, str(r["json"]))
    return r["json"]["metadata"]

def changes(action):
    ents = api_request("GET", "/changes?environment=" + e + "&limit=500")["json"]["metadata"]["entries"]
    return [x for x in ents if x["kind"] == "plugin" and x["action"] == action and x["subject"] == "gossip origin"]

# Nothing to sign as: the remote does not say who the commits go out as, and the refusal names the field.
set_policy(RULES, committer = None)
setup(e, "iso")
def authored(file, text, msg, author):
    guest_git(e, "iso", "cd work && printf '%%s\\n' %s > %s && git add %s && git commit -q --author=%s -m %s" % (quote(text), file, file, quote(author), quote(msg)))
authored("a.txt", "a", "add a", "Ada <ada@guest.invalid>")
authored("b.txt", "b", "add b", "Bob <bob@guest.invalid>")
authored("c.txt", "c", "add c", "Ada <ada@guest.invalid>")
tip = guest_git(e, "iso", "cd work && git rev-parse HEAD")["output"].strip().split("\n")[-1]
trees = guest_git(e, "iso", "cd work && git log --reverse --format=%T")["output"].strip().split("\n")
push(e, "iso", "HEAD:refs/heads/feature/x")
r = api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "gossip_no_identity"), str(r["json"]))
assert_eq(origin_git_refs(git), {"refs/heads/main": base_main}, "a push that was refused sent something")
set_policy(RULES)

# ---- refused for what is judged before the policy ----
for body, field in [({"to": "--force"}, "/to"), ({"machine": "upstream"}, "/machine"), ({"ref": "refs/wip/private-notes/x"}, "/ref"), ({"to": "refs/notes/x"}, "/to")]:
    q = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x"}
    q.update(body)
    r = api_request("POST", pbase, body = q)
    assert_eq(r["status"], 400, str(r["json"]))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], field, str(r["json"]))
assert_eq(api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x", "color": "red"})["status"], 400)
assert_eq(api_request("POST", pbase, body = {"remote": "nope", "machine": "iso", "ref": "feature/x", "to": "wei/x"})["status"], 404)
assert_eq(api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "nothere", "to": "wei/x"})["status"], 404)
assert_eq(api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x", "sign": "squash"})["status"], 400, "a rule that does not say override: allowed does not let the request choose how to sign")

# ---- 1. a rule lets the push go without asking ----
p = push_req("iso", "feature/x", "wei/x")
assert_eq((p["state"], p.get("decided_by", ""), p["decision"]["action"], p["sign"], p.get("key", "")), ("running", "rule", "allow", "resign", fps[0]), str(p))
assert_eq(p["committer"], PERSON)
assert_eq((p["preview"]["commits"], p["preview"]["fast_forward"], p["preview"].get("flags") or []), (3, True, []), str(p["preview"]))
assert_eq([c["subject"] for c in p["preview"]["list"]], ["add a", "add b", "add c"])
assert_eq([c["author"] for c in p["preview"]["list"]], ["Ada", "Bob", "Ada"])
end = settle(p["id"])
assert_eq((end["state"], end.get("signed", 0)), ("pushed", 3), str(end))
log = origin_git_log(git, "refs/heads/wei/x")
assert_eq([c["subject"] for c in log], ["add a", "add b", "add c"], "the order is the machine's")
assert_eq([c["author"] for c in log], ["Ada", "Bob", "Ada"], "the authors are the machine's")
assert_eq([c["author_email"] for c in log], ["ada@guest.invalid", "bob@guest.invalid", "ada@guest.invalid"])
assert_eq([c["tree"] for c in log], trees, "the trees are the machine's")
for c in log:
    assert_eq((c["committer"], c["committer_email"]), ("The Person", "person@example.org"), str(c))
    assert_eq((c["signed"], c["signature"], c["signer"]), (True, "valid", fps[0]), "signed by the test agent's key, checked by OpenSSH: " + str(c))
assert_eq(origin_git_refs(git)["refs/heads/wei/x"], end.get("pushed", ""))
assert_eq(len(changes("push_allow")), 1, str(changes("push_allow")))
assert_eq(changes("push")[0]["outcome"], "ok", str(changes("push")))

# ---- the machine goes on: the second push brings only what is new, on top of what the remote has ----
authored("d.txt", "d", "add d", "Cy <cy@guest.invalid>")
push(e, "iso", "HEAD:refs/heads/feature/x")
p = push_req("iso", "feature/x", "wei/x")
assert_eq((p["state"], p["preview"]["commits"], p["preview"]["fast_forward"]), ("running", 1, True), str(p))
assert_eq(settle(p["id"])["state"], "pushed")
log = origin_git_log(git, "refs/heads/wei/x")
assert_eq([c["subject"] for c in log], ["add a", "add b", "add c", "add d"])
assert_eq(log[3]["parents"], [log[2]["commit"]], "the new commit is on what the first push left")
assert_eq(log[3]["signature"], "valid")
tip = guest_git(e, "iso", "cd work && git rev-parse HEAD")["output"].strip().split("\n")[-1]

# ---- 2. a push that needs a card waits for a person ----
before = origin_git_refs(git)
p = push_req("iso", "feature/x", "other/x")
assert_eq((p["state"], p["decision"]["action"], p.get("decided_by", "")), ("waiting", "ask", ""), str(p))
assert_true(p.get("expires_at", "") != "", str(p))
sleep(3)
assert_eq(get_push(p["id"])["state"], "waiting", "nobody answered, and it did not go")
assert_eq(origin_git_refs(git), before, "a card that waits sent something")
assert_eq(api_request("GET", pbase)["json"]["metadata"]["waiting"], 1)
out = cli("gossip", "pushes", "--waiting", "--env", e)["output"]
assert_contains(out, p["id"])
assert_contains(out, "waiting")
assert_eq(len(changes("push_ask")), 1)
done = decide(p["id"], "approve")
assert_eq((done["state"], done.get("decided_by", "").startswith("person")), ("running", True), str(done))
assert_eq(api_request("POST", pbase + "/" + p["id"] + "/decision", body = {"decision": "approve"})["status"], 409, "a card is answered once")
assert_eq(settle(p["id"])["state"], "pushed")
other = origin_git_log(git, "refs/heads/other/x")
assert_eq(len(other), 4)
assert_eq([c["signature"] for c in other], ["valid"] * 4)
assert_eq(len(changes("push_decide")), 1)

# ---- 3. a denied push is refused and logged, and nothing is sent ----
before = origin_git_refs(git)
p = push_req("iso", "feature/x", "locked/x")
assert_eq((p["state"], p["decision"]["action"]), ("denied", "deny"), str(p))
assert_true(p.get("error", "") != "", str(p))
sleep(2)
assert_eq(origin_git_refs(git), before, "a denied push sent something")
assert_eq(len(changes("push_deny")), 1)
assert_eq(changes("push_deny")[0]["outcome"], "failed")
assert_contains(changes("push_deny")[0]["detail"], "locked/x")
assert_eq(decide(p["id"], "approve", expect = 409)["code"], "gossip_push_not_waiting", "a card of a denied push can't be approved")

# ---- a rule that names no key, with two keys in the agent: refused, nothing is sent ----
r = api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "nokey/x"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "gossip_no_key"), str(r["json"]))
assert_eq(origin_git_refs(git), before)

# ---- 4. a squash: one commit, its message lists the machine's commits ----
p = push_req("iso", "feature/x", "squash/x")
assert_eq((p["state"], p["sign"]), ("waiting", "squash"), str(p))
r = api_request("POST", pbase + "/" + p["id"] + "/decision", body = {"decision": "approve", "sign": "resign"})
assert_eq((r["status"], r["json"]["metadata"]["fields"][0]["pointer"]), (400, "/sign"), "the rule does not let a person choose: " + str(r["json"]))
decide(p["id"], "approve")
assert_eq(settle(p["id"])["state"], "pushed")
sq = origin_git_log(git, "refs/heads/squash/x")
assert_eq(len(sq), 1, str(sq))
assert_contains(sq[0]["message"], "Squash 4 commits from iso/feature/x")
for line in ["- add a (Ada)", "- add b (Bob)", "- add c (Ada)", "- add d (Cy)"]:
    assert_contains(sq[0]["message"], line)
assert_eq(sq[0]["tree"], log[3]["tree"], "the squash holds the tip's tree")
assert_eq((sq[0]["committer"], sq[0]["author"], sq[0]["signature"], sq[0]["signer"]), ("The Person", "The Person", "valid", fps[0]), str(sq[0]))

# ---- 5. a force push is asked for, and refused by default ----
# (a rule that allows is for a fast-forward only, so a forced push is for the rule after it: one that asks, and names the key)
set_policy(RULES + [{"to": "*", "action": "ask", "sign": "resign", "key": fps[0]}])
origin_git_commit(git, branch = "wei/x", file = "theirs.txt", content = "theirs\n", message = "theirs")
theirs = origin_git_refs(git)["refs/heads/wei/x"]
r = api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "gossip_not_fast_forward"), "the remote's branch has a commit the ref lacks: " + str(r["json"]))
assert_eq(origin_git_refs(git)["refs/heads/wei/x"], theirs)
assert_eq(len(changes("push_refused")), 1)
p = push_req("iso", "feature/x", "wei/x", force = True)
assert_eq((p["state"], p["force"], p["decision"]["action"]), ("waiting", True, "ask"), "a rule never lets a forced push go: " + str(p))
sleep(2)
assert_eq(origin_git_refs(git)["refs/heads/wei/x"], theirs, "a forced push that waits sent something")
d = decide(p["id"], "decline")
assert_eq(d["state"], "declined", str(d))
sleep(2)
assert_eq(origin_git_refs(git)["refs/heads/wei/x"], theirs, "a declined forced push sent something")

# ---- 6. what looks like a secret asks, with the file and the kind and never the text ----
guest_git(e, "iso", "cd work && git checkout -q -b secret && mkdir -p deploy && printf '%s\\n' '-----BEGIN OPENSSH PRIVATE KEY-----' " + SECRET_BODY + " '-----END OPENSSH PRIVATE KEY-----' > deploy/id_rsa && git add deploy/id_rsa && git commit -q --author='Ada <ada@guest.invalid>' -m 'add a key'")
push(e, "iso", "HEAD:refs/heads/feature/secret")
before = origin_git_refs(git)
p = push_req("iso", "feature/secret", "wei/secret")
assert_eq(p["state"], "waiting", "a rule that allows is not for a push with a secret in it: " + str(p))
kinds = sorted([f["kind"] + " " + f["file"] for f in p["preview"]["flags"]])
assert_true("private-key deploy/id_rsa" in kinds and "secret-file deploy/id_rsa" in kinds, str(kinds))
assert_contains(p["decision"]["reason"], "secret")
for what in [str(p), str(api_request("GET", pbase)["json"]), cli("gossip", "pushes", p["id"], "--env", e)["output"], str(api_request("GET", "/changes?limit=500")["json"])]:
    assert_not_contains(what, SECRET_BODY, "the text of the secret is shown")
assert_eq(decide(p["id"], "decline")["state"], "declined")
sleep(2)
assert_eq(origin_git_refs(git), before, "a push with a secret sent something")

# ---- 7. the rate: four pushes an hour by the rule, the fifth asks ----
guest_git(e, "iso", "cd work && git checkout -q main")
for n in ["r1", "r2"]:
    p = push_req("iso", "feature/x", "wei/" + n)
    assert_eq(p["state"], "running", n + ": " + str(p))
    assert_eq(settle(p["id"])["state"], "pushed")
p = push_req("iso", "feature/x", "wei/r3")
assert_eq(p["state"], "waiting", "the rule had let four go in the hour (wei/x twice, wei/r1, wei/r2): " + str(p))
assert_contains(p["decision"]["reason"], "an hour")
assert_eq(decide(p["id"], "decline")["state"], "declined")

# ---- the log has every step, and the egress rule is a fetch rule again ----
# allowed by a rule: wei/x twice, r1, r2. Cards: other/x, squash/x, wei/x forced, wei/secret, wei/r3. Answered: five. Pushed: those four and two cards.
for action, n in [("push_allow", 4), ("push_ask", 5), ("push_deny", 1), ("push_decide", 5), ("push", 6), ("push_refused", 1)]:
    assert_eq(len(changes(action)), n, "%s: %s" % (action, str(changes(action))[:800]))
rules = [r for r in egress_rules(e) if "git.example.org" in str(r)]
assert_true(len(rules) > 0, str(egress_rules(e))[:600])
for r in rules:
    assert_not_contains(str(r), "git-receive-pack", "the remote's rule carries the push path after the pushes: " + str(r))
reqs = origin_requests(git)
receive = [q for q in reqs if "git-receive-pack" in q["path"]]
assert_true(len(receive) > 0, "the pushes went to the remote")
for q in receive:
    assert_eq(q["auth"], "Bearer " + TOKEN, "the host adds the token on the way out: " + str(q))
assert_true([q for q in reqs if "service=git-receive-pack" in str(q)] != [], "the discovery of a push is a request of its own")

# ---- the token and the key are in nothing a person or the plugin can read (the plugin's container is scanned by gossip_push_secret) ----
for what in [api_request("GET", pbase)["json"], api_request("GET", rbase)["json"], pget(e, "gossip"), pcall(e, "GET", "/v1/status", name = "gossip")["body"], api_request("GET", "/changes?limit=500")["json"], daemon_log("scenario")]:
    assert_not_contains(str(what), TOKEN)
    assert_not_contains(str(what), "BEGIN OPENSSH PRIVATE KEY", "a private key is shown")

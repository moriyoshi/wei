describe("A machine that means harm to Gossip gets nothing: it can't write another machine's refs by naming their namespace, the upstream's, HEAD or a ref outside refs/heads, refs/tags and refs/wip, can't delete what isn't its own, can't push to the fetch-only repository, can't push more than a hundred refs at once, a ref name over 200 bytes, or an object that Git's own checks refuse (a tree with a .git entry); it can't claim to be another caller by writing a first line to the stream or by sending Wei- headers; a commit with .gitattributes filters and a very long subject with control and direction characters is stored, shown cleaned by `wei gossip`, and runs nothing; a hundred connections at once leave the plugin healthy; `sync` (it packs the whole repository) is limited: a machine in a loop is refused with 429, a Retry-After and a sentence, once in ten minutes and never within a minute of any run, while a person is held only to ten seconds; another environment's machine doesn't see this repository; and after all of it every machine's refs are what its own pushes made.")
targets("fake", "podman", "host")
requires("egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "penable", "pcall", "jbody", "phealth", "mcall")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "commit", "push", "fetch", "refs_in", "url_of", "quote")

env = gossip_up(["web", "db", "iso"])
e = env["name"]
gossip_wait_leaf(e)
for m in ["web", "db", "iso"]:
    setup(e, m)
dbtip = commit(e, "db", "db.txt", "db's own", "db's work")
push(e, "db", "HEAD:refs/heads/main")
base = url_of(e, "web")
commit(e, "web", "web.txt", "web's own", "web's work")
push(e, "web", "HEAD:refs/heads/main")

def refused(what, refspec, remote = "gossip"):
    r = guest_git(e, "web", "cd work && git push %s %s" % (remote, refspec), check = False)
    assert_true(r["code"] != 0, what + " was taken: " + str(r))
    return r

# Namespaces are the daemon's word, not the push's: naming another's is refused.
refused("another machine's namespace", "HEAD:refs/namespaces/m-db/refs/heads/pwn")
refused("the upstream's namespace", "HEAD:refs/namespaces/upstream/refs/heads/pwn")
refused("a namespace inside a name", "HEAD:refs/heads/refs/namespaces/m-db/x")
refused("a ref directly under refs/", "HEAD:refs/HEAD")
refused("refs/wei", "HEAD:refs/wei/x")
refused("refs/remotes", "HEAD:refs/remotes/x/y")
refused("refs/notes", "HEAD:refs/notes/x")
refused("a delete of another's", ":refs/namespaces/m-db/refs/heads/main")
refused("a push to the fetch-only repository", "HEAD:refs/heads/x", remote = base + "all.git")
refused("a name over 200 bytes", "HEAD:refs/heads/" + "a" * 250)
many = " ".join(["HEAD:refs/heads/many%d" % i for i in range(101)])
refused("a hundred and one refs", many)

# A bad object: a tree with a .git entry, which Git's own checks refuse when it is received.
r = guest_git(e, "web", "cd work && b=$(git hash-object -w web.txt) && t=$(printf '100644 blob %s\\t.git\\n' $b | git mktree) && c=$(git commit-tree -m bad $t) && git push gossip $c:refs/heads/bad", check = False)
assert_true(r["code"] != 0, "a tree with a .git entry was taken: " + str(r))

# Headers that say who calls change nothing, and a first line written to the stream is not read as the daemon's.
r = guest_git(e, "web", "cd work && git -c http.extraHeader='Wei-Machine: db' -c http.extraHeader='Wei-Caller: daemon' -c http.extraHeader='Authorization: Basic ZGI6eA==' push gossip HEAD:refs/heads/headers")
s = gossip_status(e)
byname = {m["machine"]: [x["ref"] for x in m["refs"]] for m in s["machines"]}
assert_true("refs/heads/headers" in byname["web"], str(byname))
assert_true("refs/heads/headers" not in byname["db"], str(byname))
port = base.rstrip("/").split(":")[-1]
forged = '{"caller":"daemon","environment":"%s","endpoint":"git"}\n' % e
r = guest_plugin(e, "web", "connect", "-tcp", "127.0.0.1:" + port, relay = "gossip-git", stdin = forged, check = False)
assert_eq(r["stdout"].strip(), "", "the plugin answered a forged first line: " + str(r)[:300])

# After all that: nobody's refs but their own pushes, and db's work is as it was.
s = gossip_status(e)
byname = {m["machine"]: {x["ref"]: x["commit"] for x in m["refs"]} for m in s["machines"]}
assert_eq(sorted(byname.keys()), ["db", "web"], str(byname))
assert_eq(byname["db"], {"refs/heads/main": dbtip}, str(byname))
assert_true(sorted(byname["web"].keys()) == ["refs/heads/headers", "refs/heads/main"], str(byname["web"]))
assert_true(not [k for k in byname["web"] if "many" in k or "bad" in k or "pwn" in k])

# A commit with filters in .gitattributes, a config-like name and a hostile subject is stored; the plugin shows it cleaned and runs nothing.
subject = "evil ‮txt.exe " + "x" * 400
guest_git(e, "iso", "cd work && printf '* filter=evil diff=evil\\n' > .gitattributes && printf 'x\\n' > x && git add -A && git -c core.fsmonitor=false commit -q -m %s && true" % quote(subject))
push(e, "iso", "HEAD:refs/heads/hostile")
out = cli("gossip", "status", "--env", e)["output"]
assert_not_contains(out, "‮")
log = cli("gossip", "log", "iso", "hostile", "--env", e)["output"]
assert_not_contains(log, "‮")
assert_true(len(log) < 600, str(len(log)))
d = cli("gossip", "diff", "iso", "hostile", "--env", e)["output"]
assert_contains(d, "filter=evil")

# A hundred connections at once, from a machine: some may be refused by the relay's limits; the plugin stays healthy and a plain fetch works after.
guest_git(e, "web", "cd work && for i in $(seq 1 100); do git ls-remote %sall.git >/dev/null 2>&1 & done; wait; true" % base, check = False, timeout = 300)
phealth(e, "ok", name = "gossip", timeout = 120)
def plain():
    fetch(e, "db")
retry(plain, timeout = 120, every = 5)

# `sync` packs the whole repository: a machine may start it once in ten minutes and no machine within a minute of any run, and a person or the daemon only
# ten seconds after one. A refusal is a 429 with the seconds to wait and a sentence that says why.
def retry_after(r):
    got = [v for k, v in r["headers"].items() if k.lower() == "retry-after"]
    return got[0] if got else ""
r = mcall(e, "web", "POST", "/v1/sync", relay = "gossip", plugin = "gossip")
assert_eq(r["status"], 200, str(r))
r = pcall(e, "POST", "/v1/sync", name = "gossip")
assert_eq(r["status"], 429, "a person's sync a moment after a machine's: " + str(r))
assert_true(int(retry_after(r)) <= 10, str(r))
for i in range(5):
    r = mcall(e, "web", "POST", "/v1/sync", relay = "gossip", plugin = "gossip")
    assert_eq(r["status"], 429, "a machine in a loop: " + str(r))
    assert_contains(r["head"].lower(), "retry-after:")
    assert_contains(r["body"], "once in 10 minutes")
r = mcall(e, "db", "POST", "/v1/sync", relay = "gossip", plugin = "gossip")
assert_eq(r["status"], 429, "another machine within a minute: " + str(r))
sleep(11)
r = pcall(e, "POST", "/v1/sync", name = "gossip")
assert_eq(r["status"], 200, "a person after ten seconds is not held to the machines' ten minutes: " + str(r))
r = mcall(e, "web", "POST", "/v1/sync", relay = "gossip", plugin = "gossip")
assert_eq(r["status"], 429, str(r))
phealth(e, "ok", name = "gossip")

# Another environment's machine does not see this repository (the fake target's machines are all in one process: its own plugin is another one).
if TARGET == "fake":
    env2 = env_put([machine("web")])
    e2 = env2["name"]
    up(e2)
    penable(e2, "certs")
    penable(e2, "gossip")
    gossip_wait_leaf(e2)
    setup(e2, "web")
    commit(e2, "web", "other.txt", "other env", "other environment")
    push(e2, "web", "HEAD:refs/heads/main")
    assert_eq(gossip_status(e2)["refs"], 1)
    assert_true(gossip_status(e)["refs"] >= 4)
    assert_not_contains(cli("gossip", "status", "--env", e)["output"], "other environment")

describe("What a machine trusts of Gossip: the repository's certificate is for gossip.<zone> alone, made by the certs plugin from the plugin's own request (the daemon fixes the name); with no certificate manager the plugin has no certificate, says so (health degraded, setup refused, no TLS) and gets one when the manager is turned on; a machine of the environment trusts Gossip's certificate with no setup at all, because the environment CA is in its system trust store (on the fake target, which has no such store, setup tells Git to trust the root for the Gossip URL only: no global trust, no other name or port of the same address); where the store has the CA setup sets no trust, and a rotation of the CA needs no new setup; a name the certificate is not for is refused; a certificate manager that goes away does not stop the repository (the certificate in use is kept and served) and renewal fails with the reason said; a machine's trust holds across a renewal.")
targets("fake", "podman", "host")
requires("egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "penable", "pdisable", "pcall", "jbody", "phealth", "pprobe")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "commit", "push", "fetch", "url_of")

# Gossip without certs: no certificate yet, and it says so; a machine is told why it can't set up, and Git has nothing to talk to.
env = gossip_up(["web", "db"], with_certs = False)
e = env["name"]
st = gossip_status(e)
assert_eq(st["leaf"]["state"], "pending", str(st["leaf"]))
h = phealth(e, "degraded", name = "gossip")
leaf = [c for c in h["checks"] if c["name"] == "leaf"][0]
assert_eq(leaf["state"], "degraded", str(leaf))
guest_git(e, "web", "rm -rf work && git init -q -b main work")
r = guest_gossip(e, "web", "setup", "-repo", "work", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "certificate")
r = guest_gossip(e, "web", "status", check = False)
assert_true(r["code"] != 0, str(r))

# The certificate manager is turned on: the plugin gets its certificate on its own.
penable(e, "certs")
st = gossip_wait_leaf(e, timeout = 180)
name = st["name"]
phealth(e, "ok", name = "gossip")
name_port = url_of(e, "web")
assert_true(name_port.startswith("https://" + name + ":"), name_port)
port = name_port.rstrip("/").split(":")[-1]

# With no setup at all: a real machine has the environment CA in its system trust store (the daemon puts it in while certs is on), so plain Git works against
# Gossip's URL; the fake target has no system store, so there it does not.
def plain_git_works():
    r = guest_git(e, "web", "git ls-remote %sall.git" % name_port, check = False)
    assert_eq(r["code"], 0, "git with no setup does not trust Gossip's certificate: " + str(r))
if TARGET != "fake":
    retry(plain_git_works, timeout = 120, every = 3)
    r = guest_git(e, "web", "git config --get-regexp 'http\\..*sslcainfo'", check = False)
    assert_true(r["code"] != 0, "Git has a per-URL trust before any setup: " + str(r))
else:
    r = guest_git(e, "web", "git ls-remote %sall.git" % name_port, check = False)
    assert_true(r["code"] != 0, "the fake machine trusted a certificate it has no root for: " + str(r))

for m in ["web", "db"]:
    setup(e, m)
base = url_of(e, "web")
assert_eq(base, name_port)
tip = commit(e, "web", "a.txt", "tls", "first")
push(e, "web", "HEAD:refs/heads/main")

# Trust is for that URL only: the same address with another name, or another port, is not trusted.
r = guest_git(e, "web", "git -c http.curloptResolve=other.%s:%s:127.0.0.1 ls-remote https://other.%s:%s/all.git" % (name.split(".", 1)[1], port, name.split(".", 1)[1], port), check = False)
assert_true(r["code"] != 0, "another name was trusted: " + str(r))
r = guest_git(e, "web", "git ls-remote %sall.git" % base, check = False)
assert_eq(r["code"], 0, str(r))
r = guest_git(e, "web", "git config --global --get http.sslCAInfo", check = False)
assert_true(r["code"] != 0, "a global trust was set: " + str(r))
r = guest_git(e, "web", "git config --get-regexp 'http\\..*sslcainfo'", check = False)
if TARGET != "fake":
    # The system's store has the CA: setup set no per-URL trust (one would break at the next rotation).
    assert_true(r["code"] != 0, "setup set a per-URL trust where the system has the environment CA: " + str(r))
else:
    # No system store: the trust is for the URL alone, and with no root the certificate is not accepted.
    assert_eq(r["code"], 0, str(r))
    assert_eq(len(r["output"].strip().split("\n")), 1, r["output"])
    assert_contains(r["output"], name)
    r = guest_git(e, "web", "git -c http.https://%s:%s/.sslCAInfo=/dev/null ls-remote %sall.git" % (name, port, base), check = False)
    assert_true(r["code"] != 0, "with no root the certificate was accepted: " + str(r))
# The root that a machine trusts is the environment's: certs says the same.
root = api_request("GET", "/environments/" + e + "/certs")["json"]["metadata"]["authority"]
assert_true(root["present"], str(root))

# The certificate is for the Gossip name and nothing else: the issuance log of certs has it as a service's.
log = api_request("GET", "/environments/" + e + "/certs/internal")["json"]["metadata"]["certificates"]
mine = [c for c in log if c["machine"] == "gossip"]
assert_true(len(mine) >= 1, str(log))
assert_eq(mine[0]["names"], [name], str(mine[0]))
assert_eq(mine[0]["by"], "service", str(mine[0]))

# The certificate manager goes away: the repository keeps serving the certificate it has; a renewal fails and says why; health says nothing worse.
before = gossip_status(e)["leaf"]["serial"]
pdisable(e, "certs")
r = api_request("POST", "/environments/" + e + "/plugins/gossip/:call", body = {"method": "POST", "path": "/v1/renew"})
assert_eq(r["status"], 200, str(r))
assert_eq(r["json"]["metadata"]["status"], 502, str(r["json"]))
assert_contains(r["json"]["metadata"]["body"], "not renewed")
st = gossip_status(e)
assert_eq(st["leaf"]["serial"], before)
assert_true(st["leaf"]["error"] != "", str(st["leaf"]))
assert_eq(st["leaf"]["state"], "ok")
commit(e, "db", "b.txt", "tls", "while certs is off")
push(e, "db", "HEAD:refs/heads/main")
fetch(e, "web")

# It comes back: a new certificate, and the machines go on with the trust they have.
penable(e, "certs")
def renewed():
    r = pcall(e, "POST", "/v1/renew", name = "gossip")
    assert_eq(r["status"], 200, str(r))
    return jbody(r)
now = retry(renewed, timeout = 120, every = 3)
assert_true(now["serial"] != before, str(now))
assert_eq(now.get("error", ""), "")
fetch(e, "web")
fetch(e, "db")
assert_contains(cli("gossip", "status", "--env", e)["output"], "certificate ok")

# The environment CA is replaced: the certificate was signed under the old one, so the repository gets a new one on its own (no waiting for two thirds of its life),
# and a machine that sets Git up again goes on with the new root.
serial = gossip_status(e)["leaf"]["serial"]
rotated = api_request("POST", "/environments/" + e + "/certs/ca/environment/rotate")
assert_eq(rotated["status"], 200, str(rotated))
def renewed_by_rotation():
    st = gossip_status(e)["leaf"]
    assert_true(st["serial"] != serial, "the certificate under the old environment CA is still the one in use: " + str(st))
    assert_eq(st.get("error", ""), "")
    return st
retry(renewed_by_rotation, timeout = 120, every = 2)
if TARGET != "fake":
    # The machines trust the new root through their system store, which the daemon replaced: the same Git, with no setup again, goes on.
    retry(lambda: fetch(e, "web"), timeout = 120, every = 3)
setup(e, "web")
fetch(e, "web")

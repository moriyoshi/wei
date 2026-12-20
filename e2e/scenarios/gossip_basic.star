describe("Gossip, the environment's own Git repository (a plugin from a box image): the machines of an environment push to their own place in it and fetch what the others pushed over HTTPS, at gossip.<zone>:8418 in each machine, with a certificate from the certs plugin that Git trusts for that URL only; it works for an ordinary machine, one with isolation alone (no network card) and one with no way out at all; a machine's refs are in its own namespace (/me.git), and every machine's refs are readable (/all.git, fetch only); a person reads it with `wei gossip status|log|diff`; a machine can't be named like a plugin of the daemon; the repository survives the plugin and the daemon being restarted, and a certificate renewed while the machines work.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "jbody", "phealth")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "commit", "push", "fetch", "refs_in", "url_of")

# A machine can't be named like a first-party plugin: its name in the zone would be the plugin's.
for n in ["gossip", "certs", "Gossip"]:
    r = api_request("PUT", "/environments/e2e-reserved-" + n.lower(), body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine(n)]})
    assert_eq(r["status"], 400, n + ": " + str(r))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/name", str(r))

env = gossip_up()
e = env["name"]
NAMES = ["web", "db", "iso", "dark"]

p = pget(e, "gossip")
assert_eq(p["state"], "running", str(p))
eps = {ep["name"]: ep for ep in p["manifest"]["endpoints"]}
assert_eq((eps["git"]["kind"], eps["git"]["zone_name"], eps["git"]["port_setting"]), ("stream", True, "port"), str(eps["git"]))
assert_contains(str(p["manifest"]["permissions"]), "callback:certs.issue-service")

# The certificate comes from the certs plugin for gossip.<zone> and nothing else.
st = gossip_wait_leaf(e)
name = st["name"]
assert_true(name.startswith("gossip.") and name.endswith(".wei.internal"), name)
assert_eq(st["leaf"]["name"], name)
h = phealth(e, "ok", name = "gossip")
assert_eq(sorted([c["name"] for c in h["checks"]]), ["egress", "image", "leaf", "refs", "repo"], str(h["checks"]))

# Each machine sets Git up (the root comes through the daemon-authenticated socket, and Git is told to trust it for the Gossip URL only), pushes to its own
# place and fetches the others'.
tips = {}
for m in NAMES:
    setup(e, m)
    tips[m] = commit(e, m, m + ".txt", "written by " + m, "from " + m)
    push(e, m, "HEAD:refs/heads/main")
assert_contains(url_of(e, "web"), name + ":8418" if TARGET != "fake" else name)
for m in NAMES:
    fetch(e, m)
    got = refs_in(e, m)
    for o in NAMES:
        assert_eq(got.get("refs/gossip/m-%s/refs/heads/main" % o), tips[o], "%s does not see %s's main: %s" % (m, o, got))

# A person reads it.
s = gossip_status(e)
assert_eq(sorted([x["machine"] for x in s["machines"]]), sorted(NAMES), str(s["machines"]))
assert_eq(s["refs"], 4)
out = cli("gossip", "status", "--env", e)["output"]
for m in NAMES:
    assert_contains(out, m + ":")
assert_contains(out, "refs/heads/main")
assert_contains(cli("gossip", "log", "web", "--env", e)["output"], "from web")
assert_contains(cli("gossip", "diff", "web", "--env", e)["output"], "+written by web")
assert_contains(cli("gossip", "diff", "web", "--against", "db", "--env", e)["output"], "-written by db")

# A machine's own namespace is where its pushes go: db pushes a branch and web does not see it under its own name.
commit(e, "db", "extra.txt", "db only", "db's extra")
push(e, "db", "HEAD:refs/heads/feature/x")
fetch(e, "web")
got = refs_in(e, "web")
assert_true("refs/gossip/m-db/refs/heads/feature/x" in got, str(got))
assert_true("refs/gossip/m-web/refs/heads/feature/x" not in got, str(got))

# The plugin restarted keeps the repository (and so does the daemon); the machines go on.
pdisable(e, "gossip")
penable(e, "gossip", timeout = 600)
gossip_wait_leaf(e)
assert_eq(gossip_status(e)["refs"], 5)
commit(e, "web", "after.txt", "after the plugin restarted", "web again")
def pushes_again():
    push(e, "web", "HEAD:refs/heads/main")
retry(pushes_again, timeout = 120, every = 3)
if TARGET != "fake":
    # (the fake daemon keeps nothing across a restart: its environments are in its memory)
    daemon_restart()
    def after_daemon():
        fetch(e, "dark")
        assert_true("refs/gossip/m-web/refs/heads/main" in refs_in(e, "dark"))
    retry(after_daemon, timeout = 240, every = 3)
assert_contains(cli("gossip", "log", "web", "--env", e)["output"], "web again")

# A certificate renewed while the machines work: a new one, the same name and root; nothing to set up again.
before = gossip_status(e)["leaf"]["serial"]
def renewed():
    # (the daemon's callback socket in the plugin's container is made again a moment after a daemon restart)
    r = pcall(e, "POST", "/v1/renew", name = "gossip")
    assert_eq(r["status"], 200, str(r))
    return jbody(r)
after = retry(renewed, timeout = 90, every = 3)
assert_true(after["serial"] != before, "the certificate was not renewed: " + str(after))
assert_eq(gossip_status(e)["leaf"]["serial"], after["serial"])
for m in NAMES:
    fetch(e, m)
commit(e, "iso", "late.txt", "after the renewal", "iso after")
push(e, "iso", "HEAD:refs/heads/main")
assert_contains(cli("gossip", "log", "iso", "--env", e)["output"], "iso after")

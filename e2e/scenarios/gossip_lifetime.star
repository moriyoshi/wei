describe("The life of the Gossip repository: it stays when every machine is destroyed (the namespaces of machines that are gone are still there, and new machines of the same names push into them), when the plugin is turned off and on (its volume stays), and when the daemon restarts; turning it off with delete_data removes the repository and the next time it is empty; the port is a setting of the plugin (a person sets it with the plugin's config, the agent's name and port follow, and Git is set up again for the new URL); a certificate is renewed while machines work and the machines keep going.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "jbody")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "commit", "push", "fetch", "refs_in", "url_of", "gmachine")

env = gossip_up(["web", "db"])
e = env["name"]
gossip_wait_leaf(e)
for m in ["web", "db"]:
    setup(e, m)
    commit(e, m, m + ".txt", m, "from " + m)
    push(e, m, "HEAD:refs/heads/main")
assert_eq(gossip_status(e)["refs"], 2)

# Destroy every machine: the repository stays, with what they pushed.
destroy(e)
assert_eq(gossip_status(e)["refs"], 2)
assert_contains(cli("gossip", "log", "web", "--env", e)["output"], "from web")

# New machines of the same names push into the same namespaces (a fast-forward of what the old ones pushed is the new one's to make; they start from a fetch).
env = env_put([gmachine("web"), gmachine("db")], update = env)
up(e)
def again():
    setup(e, "web")
    setup(e, "db")
retry(again, timeout = 120, every = 3)
fetch(e, "web")
assert_true("refs/gossip/m-db/refs/heads/main" in refs_in(e, "web"))
guest_git(e, "web", "cd work && git checkout -q -B main refs/gossip/m-web/refs/heads/main")
commit(e, "web", "again.txt", "again", "web, a second life")
push(e, "web", "HEAD:refs/heads/main")
assert_contains(cli("gossip", "log", "web", "--env", e)["output"], "a second life")
assert_contains(cli("gossip", "log", "web", "--env", e)["output"], "from web")

# The daemon restarts, and so does the plugin: the repository and the machines' trust are as they were.
if TARGET != "fake":
    # (the fake daemon keeps nothing across a restart: its environments are in its memory)
    daemon_restart()
    def after_daemon():
        assert_eq(guest_gossip(e, "web", "status", check = False)["code"], 0)
    retry(after_daemon, timeout = 240, every = 3)
pdisable(e, "gossip")
penable(e, "gossip", timeout = 600)
gossip_wait_leaf(e)
assert_eq(gossip_status(e)["refs"], 2)
fetch(e, "web")

# Renewal while they work.
before = gossip_status(e)["leaf"]["serial"]
r = pcall(e, "POST", "/v1/renew", name = "gossip")
assert_eq(r["status"], 200, str(r))
assert_true(jbody(r)["serial"] != before)
fetch(e, "web")
commit(e, "db", "renewed.txt", "r", "db after the renewal")
fetch(e, "db")

# The port is a setting: the agent's name and port follow, and a new setup is for the new URL (the trust is for the URL).
p = pget(e, "gossip")
r = api_request("PUT", ppath(e, "gossip"), body = {"enabled": True, "accept": p["manifest"]["hash"], "config": {"port": "8419"}})
assert_eq(r["status"], 200, str(r))
def moved():
    assert_contains(url_of(e, "web"), ":8419")
if TARGET != "fake":
    # (the fake target maps every machine's port to one of its own: the port a machine sees there is not the setting)
    retry(moved, timeout = 120, every = 2)
bad = api_request("PUT", ppath(e, "gossip"), body = {"enabled": True, "accept": p["manifest"]["hash"], "config": {"port": "80"}})
assert_eq(bad["status"], 400, str(bad))
assert_eq(bad["json"]["metadata"]["fields"][0]["pointer"], "/config/port", str(bad))
bad = api_request("PUT", ppath(e, "gossip"), body = {"enabled": True, "accept": p["manifest"]["hash"], "config": {"nope": "1"}})
assert_eq(bad["status"], 400, str(bad))
if TARGET != "fake":
    setup(e, "web")
    fetch(e, "web")
    assert_eq(len(refs_in(e, "web")) >= 1, True)

# Turned off with delete_data: the repository is gone, and the next time it is empty.
pdisable(e, "gossip", delete_data = True)
penable(e, "gossip", timeout = 600)
gossip_wait_leaf(e)
assert_eq(gossip_status(e)["refs"], 0)

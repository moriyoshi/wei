describe("A push out of Gossip signs with a key the plugin never has and authenticates with a token the plugin never has: after a signed push the plugin's container (every file of it, the data volume among them, the environment and command line of each process, its logs and its Git configuration) holds neither the remote's token nor any part of the private key of the daemon's SSH agent, the instance has no network card, and the daemon's log, the API's answers and the change log have neither. The key is a test one, made for this scenario.")
targets("podman", "host")
requires("egress", "incus", "ssh-agent", "daemon-config")
load("lib/spec.star", "machine")
load("lib/plugin.star", "pget", "pcall")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "setup", "push", "quote")
load("lib/sshagent.star", "daemon_with_agent", "fingerprints")

TOKEN = "E2E-GIT-TOKEN-3c8a0d47"
URL = "https://git.example.org/org/repo.git"

agent = ssh_agent_start(keys = 1)
fps = fingerprints(agent["keys"])
daemon_with_agent(agent)
git = origin_start(name = "git.example.org", kind = "git", extra = TOKEN)
origin_git_commit(git, branch = "main", file = "upstream.txt", content = "from upstream\n", message = "upstream one")

env = gossip_up(["web", "iso"])
e = env["name"]
gossip_wait_leaf(e)
rbase = "/environments/" + e + "/gossip/remotes"
pbase = "/environments/" + e + "/gossip/pushes"
assert_eq(api_request("POST", rbase, body = {"name": "origin", "url": URL})["status"], 200)
assert_eq(api_request("PUT", rbase + "/origin/credential", body = {"kind": "bearer", "secret": TOKEN})["status"], 200)
r = api_request("PUT", rbase + "/origin", body = {"url": URL, "fetch": {"enabled": False}, "committer": {"name": "The Person", "email": "person@example.org"}, "push": [{"to": "wei/*", "action": "allow", "sign": "resign", "key": fps[0]}]})
assert_eq(r["status"], 200, str(r["json"]))

def fetched():
    r = api_request("POST", rbase + "/origin/fetch", body = None)
    assert_eq(r["status"], 200, str(r["json"]))
    assert_true(r["json"]["metadata"]["fetch"]["ok"], str(r["json"]))
retry(fetched, timeout = 300, every = 5)

setup(e, "iso")
guest_git(e, "iso", "cd work && printf '%s\\n' one > one.txt && git add one.txt && git commit -q -m 'add one'")
push(e, "iso", "HEAD:refs/heads/feature/x")
r = api_request("POST", pbase, body = {"remote": "origin", "machine": "iso", "ref": "feature/x", "to": "wei/x"})
assert_eq((r["status"], r["json"]["metadata"]["state"]), (200, "running"), str(r["json"]))
pid = r["json"]["metadata"]["id"]
def done():
    p = api_request("GET", pbase + "/" + pid)["json"]["metadata"]
    assert_true(p["state"] != "running", str(p))
    return p
p = retry(done, timeout = 180, every = 1)
assert_eq(p["state"], "pushed", str(p))
log = origin_git_log(git, "refs/heads/wei/x")
assert_eq((len(log), log[0]["signature"], log[0]["signer"]), (1, "valid", fps[0]), str(log))
for q in [q for q in origin_requests(git) if "git-receive-pack" in q["path"]]:
    assert_eq(q["auth"], "Bearer " + TOKEN, "the host did not add the header: " + str(q))

key_text = sh("cat " + agent["dir"] + "/key1")["output"]
body_lines = [l.strip() for l in key_text.split("\n") if l.strip() != "" and not l.startswith("-----")]
# The first line of every OpenSSH key is the same text (the format's header, which a host's own keys have too): the key's own material is in the next ones.
assert_true(len(body_lines) >= 4, "a key with no body to look for: " + str(len(body_lines)) + " lines")
frags = [body_lines[2][:40], body_lines[3][:40]]
for f in frags:
    assert_true(len(f) == 40, f)

inst = [i["name"] for i in incus_query("/1.0/instances?recursion=1") if i["config"].get("user.wei.plugin") == "gossip" and i["config"].get("user.wei.environment", "") == e]
assert_eq(len(inst), 1, str(inst))
c = [i for i in incus_query("/1.0/instances?recursion=1") if i["name"] == inst[0]][0]
assert_eq([k for k, d in c["expanded_devices"].items() if d["type"] == "nic"], [], "the plugin has no network card, only the proxy: " + str(c["expanded_devices"]))
for secret, label in [(TOKEN, "the token"), (frags[0], "the agent's key (a line of it)"), (frags[1], "the agent's key (another line)")]:
    assert_not_contains(str(c["config"]), secret, label + " is in the instance's config")
    half = len(secret) // 2
    # The pattern is put together in the shell: this command's own command line is in /proc, and must not hold the secret whole.
    scan = incus("exec", inst[0], "--", "sh", "-c", "P=\"%s\"\"%s\"; grep -rIl --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev -F \"$P\" / 2>/dev/null; for p in /proc/[0-9]*; do tr '\\0' '\\n' < $p/environ 2>/dev/null | grep -F \"$P\"; tr '\\0' '\\n' < $p/cmdline 2>/dev/null | grep -F \"$P\"; done; true" % (secret[:half], secret[half:]), check = False)["output"]
    assert_eq(scan.strip(), "", label + " is in the plugin's container: " + scan)
    logs = incus("exec", inst[0], "--", "sh", "-c", "journalctl --no-pager 2>/dev/null; cat /var/log/* 2>/dev/null; true", check = False)["output"]
    assert_not_contains(logs, secret)
    assert_not_contains(daemon_log("scenario"), secret)
    for what in [api_request("GET", pbase)["json"], api_request("GET", rbase)["json"], pget(e, "gossip"), pcall(e, "GET", "/v1/status", name = "gossip")["body"], api_request("GET", "/changes?environment=" + e + "&limit=500")["json"]]:
        assert_not_contains(str(what), secret)
for what in [api_request("GET", pbase)["json"], api_request("GET", "/changes?environment=" + e + "&limit=500")["json"], daemon_log("scenario")]:
    assert_not_contains(str(what), "PRIVATE KEY")

# No ssh key, no signing configuration and no ssh agent in the container: what signs is the daemon.
cfg = incus("exec", inst[0], "--", "sh", "-c", "git config --system --list 2>/dev/null; git config --global --list 2>/dev/null; ls -a /root/.ssh /home/*/.ssh 2>/dev/null; env | grep -i SSH_AUTH_SOCK; true", check = False)["output"]
for bad in ["signingkey", "gpg.", "id_ed25519", "SSH_AUTH_SOCK", "gpgsign"]:
    assert_not_contains(cfg, bad)

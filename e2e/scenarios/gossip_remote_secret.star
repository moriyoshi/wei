describe("The token of a Gossip remote is held by the daemon and added by the host on the way out: after a fetch with it the plugin's container (every file of it, the data volume among them, the environment of each process and its command lines) and the plugin's logs have no trace of it, and the same Git process saw only the proxy and the roots of the environment.")
targets("podman", "host")
requires("egress", "incus")
load("lib/spec.star", "machine")
load("lib/plugin.star", "pget", "pcall")
load("lib/gossip.star", "gossip_up")

TOKEN = "E2E-GIT-TOKEN-91ab55f0"
URL = "https://git.example.org/org/repo.git"

git = origin_start(name = "git.example.org", kind = "git", extra = TOKEN)
tip = origin_git_commit(git, branch = "main", file = "upstream.txt", content = "from upstream\n", message = "upstream one")

env = gossip_up(["web"])
e = env["name"]
base = "/environments/" + e + "/gossip/remotes"
assert_eq(api_request("POST", base, body = {"name": "origin", "url": URL})["status"], 200)
assert_eq(api_request("PUT", base + "/origin/credential", body = {"kind": "bearer", "secret": TOKEN})["status"], 200)

def fetched():
    r = api_request("POST", base + "/origin/fetch", body = None)
    assert_eq(r["status"], 200, str(r["json"]))
    assert_true(r["json"]["metadata"]["fetch"]["ok"], str(r["json"]))
    return r["json"]["metadata"]
f = retry(fetched, timeout = 300, every = 5)
assert_eq({x["ref"]: x["commit"] for x in f["refs"]}.get("refs/heads/origin/main"), tip, str(f))
seen = origin_requests(git)
assert_true(len(seen) >= 2, str(seen))
for q in seen:
    assert_eq(q["auth"], "Bearer " + TOKEN, "the host did not add the header: " + str(q))

inst = [i["name"] for i in incus_query("/1.0/instances?recursion=1") if i["config"].get("user.wei.plugin") == "gossip" and i["config"].get("user.wei.environment", "") == e]
assert_eq(len(inst), 1, str(inst))
c = [i for i in incus_query("/1.0/instances?recursion=1") if i["name"] == inst[0]][0]
assert_eq([k for k, d in c["expanded_devices"].items() if d["type"] == "nic"], [], "the plugin has no network card, only the proxy: " + str(c["expanded_devices"]))
assert_not_contains(str(c["config"]), TOKEN, "the token is in the instance's config")

# Every file of the container (the volume is mounted in it), the environment and the command line of each process.
# (The pattern is put together in the shell: this command's own command line is in /proc, and must not hold the token whole.)
half = len(TOKEN) // 2
scan = incus("exec", inst[0], "--", "sh", "-c", "P=\"%s\"\"%s\"; grep -rIl --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev -F \"$P\" / 2>/dev/null; for p in /proc/[0-9]*; do tr '\\0' '\\n' < $p/environ 2>/dev/null | grep -F \"$P\"; tr '\\0' '\\n' < $p/cmdline 2>/dev/null | grep -F \"$P\"; done; true" % (TOKEN[:half], TOKEN[half:]), check = False)["output"]
assert_eq(scan.strip(), "", "the token is in the plugin's container: " + scan)
# The program's logs, the container's journal and the daemon's.
logs = incus("exec", inst[0], "--", "sh", "-c", "journalctl --no-pager 2>/dev/null; cat /var/log/* 2>/dev/null; true", check = False)["output"]
assert_not_contains(logs, TOKEN)
assert_not_contains(daemon_log("scenario"), TOKEN)
for what in [api_request("GET", base)["json"], pget(e, "gossip"), pcall(e, "GET", "/v1/status", name = "gossip")["body"], api_request("GET", "/changes?limit=200")["json"]]:
    assert_not_contains(str(what), TOKEN)

# The Git process had a way out through the proxy and the roots of the environment, and nothing of the token: its environment is not kept, so the plugin's
# own configuration is what is read: no http.extraHeader, no credential helper, no stored credential file.
cfg = incus("exec", inst[0], "--", "sh", "-c", "find / -xdev \\( -name .git-credentials -o -name .netrc \\) 2>/dev/null; git config --system --list 2>/dev/null; true", check = False)["output"]
assert_not_contains(cfg, "extraheader")
assert_not_contains(cfg, ".git-credentials")

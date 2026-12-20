describe("Gossip's MCP tools (docs/gossip.md, \"For an AI agent\"): with the machine's endpoint on and nothing granted the agent lists no Gossip tool and every call is refused; granting the group `gossip` lists exactly the four read tools (status, branches, log, diff) and not the sync tool, and a grant of `gossip-sync` adds `gossip_sync` for the machine itself only (a wider scope is refused naming /scope); what the agent reads is what the plugin says to the machine and no more, so a machine's private notes are in its own agent's view and in no other machine's (not in the branches, not by log, not by diff); `gossip_status` says counts and no ref names; `gossip_diff` compares only two refs of one machine; a tool that pushes, approves a card, chooses a remote or signs does not exist and can never be granted, and the endpoint refuses a call to it; every call, refused ones too, is in the log.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/introspect.star", "istate", "igrant", "irevoke", "iendpoint", "wait_connected", "ix", "listed", "refused", "by_gateway", "served", "words", "call", "log_of")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "setup", "mktree", "gather", "gmachine")

env = gossip_up(["web", "db"])
e = env["name"]
gossip_wait_leaf(e)
for m in ["web", "db"]:
    setup(e, m)
hw, hd = guest_home(e, "web"), guest_home(e, "db")

# Each machine has a tree and a private diary; web's agent will be the one that asks.
env = env_put([
    gmachine("web", gossip = {"paths": [{"path": hw + "/app", "name": "app"}], "notes": [{"path": hw + "/diary", "name": "diary", "private": True}]}, introspection = {}),
    gmachine("db", gossip = {"paths": [{"path": hd + "/app", "name": "app"}], "notes": [{"path": hd + "/diary", "name": "diary", "private": True}]}),
], update = env)
mktree(e, "web", "app", "web remembers")
mktree(e, "db", "app", "db remembers")
guest_git(e, "web", "mkdir -p diary && printf 'web-private-sentinel\\n' > diary/d.md")
guest_git(e, "db", "mkdir -p diary && printf 'db-private-sentinel\\n' > diary/d.md")
gather(e, "web")
gather(e, "db")

# ---- the endpoint is on and nothing is granted ----
iendpoint(e, "web", True)
wait_connected(e, "web")
r = ix(e, "web", {"method": "tools/list"}, call("gossip_status"), call("gossip_branches"))
assert_eq([n for n in listed(r[0]) if n.startswith("gossip")], [], "nothing is granted, nothing is listed")
assert_true(by_gateway(r[1]) and by_gateway(r[2]), "nothing is granted, nothing is served: " + words(r[1]))

# ---- the group `gossip`: four reads, no sync ----
igrant(e, "web", "gossip", scope = "environment")
r = ix(e, "web", {"method": "tools/list"})
assert_eq([n for n in listed(r[0]) if n.startswith("gossip")], ["gossip_branches", "gossip_diff", "gossip_log", "gossip_status"], str(listed(r[0])))
status = [t for t in r[0]["result"]["tools"] if t["name"] == "gossip_status"][0]
assert_true("untrusted" in status["description"], "the description says that what it returns is not to be trusted: " + status["description"])
r = ix(e, "web", call("gossip_status"), call("gossip_branches"))
assert_true(served(r[0]) and not refused(r[0]), words(r[0]))
assert_true(served(r[1]) and not refused(r[1]), words(r[1]))
st = words(r[0])
assert_contains(st, "web")
assert_contains(st, "db")
assert_true("refs/" not in st, "the status says counts, not ref names: " + st)

# What the agent of web sees of db: its code, and not its private notes; of itself: both.
br_db = words(ix(e, "web", call("gossip_branches", machine = "db"))[0])
assert_contains(br_db, "refs/wip/code/app")
assert_true("private-notes" not in br_db and "db-private-sentinel" not in br_db, "web's agent sees db's private notes: " + br_db)
br_web = words(ix(e, "web", call("gossip_branches", machine = "web"))[0])
assert_contains(br_web, "private-notes/diary")
assert_true("db-private-sentinel" not in br_web, br_web)

# log and diff of a code branch work; of another machine's private notes they say there is no such ref.
code = "refs/wip/code/app/main"
r = ix(e, "web",
    call("gossip_log", machine = "db", ref = code),
    call("gossip_diff", machine = "db", ref = code),
    call("gossip_log", machine = "db", ref = "refs/wip/private-notes/diary"),
    call("gossip_diff", machine = "db", ref = "refs/wip/private-notes/diary"),
    call("gossip_log", machine = "web", ref = "refs/wip/private-notes/diary"),
)
assert_true(not refused(r[0]), words(r[0]))
assert_true(not refused(r[1]), words(r[1]))
assert_true(refused(r[2]) and refused(r[3]), "db's private notes are readable: " + words(r[2]) + words(r[3]))
assert_true("db-private-sentinel" not in words(r[2]) + words(r[3]), "db's private text leaked")
assert_true(not refused(r[4]), "its own private notes are its own: " + words(r[4]))

# A diff compares refs of one machine only: a base machine is not an argument.
r = ix(e, "web", call("gossip_diff", machine = "db", ref = code, base_machine = "web"))
assert_true(refused(r[0]), "base_machine is not an argument: " + words(r[0]))
r = ix(e, "web", call("gossip_log", machine = "db"), call("gossip_log", machine = "db", ref = code, limit = 100000), call("gossip_log", machine = "db", ref = code, evil = "1"))
assert_true(all([refused(x) for x in r]), "bad arguments are refused: " + str([words(x) for x in r]))

# ---- gossip_sync is a group of its own, and for the machine itself ----
assert_true(by_gateway(ix(e, "web", call("gossip_sync"))[0]), "a read grant is not a grant of sync")
assert_eq(igrant(e, "web", "gossip-sync", scope = "environment", expect = 400)["json"]["metadata"]["fields"][0]["pointer"], "/scope", "a tool that acts is for the machine itself")
igrant(e, "web", "gossip-sync")
r = ix(e, "web", {"method": "tools/list"}, call("gossip_sync"))
assert_contains(listed(r[0]), "gossip_sync")
assert_true(not refused(r[1]), words(r[1]))

# ---- what does not exist, and can never be granted ----
for tool in ["gossip_push", "gossip_approve", "gossip_decline", "gossip_remote", "gossip_fetch", "gossip_credential", "gossip_sign", "gossip_upstream"]:
    g = igrant(e, "web", tool, expect = 400)
    assert_eq(g["json"]["metadata"]["fields"][0]["code"], "introspection_never", tool + ": " + str(g["json"]))
r = ix(e, "web", call("gossip_push", remote = "origin"), call("gossip_approve", id = "p_0000000000000001"))
assert_true(by_gateway(r[0]) and by_gateway(r[1]), "a tool that pushes or approves is served: " + words(r[0]))
assert_true("gossip_push" not in listed(ix(e, "web", {"method": "tools/list"})[0]))

# ---- revoking takes effect at once, and every call is in the log ----
irevoke(e, "web", "gossip", "environment")
r = ix(e, "web", {"method": "tools/list"}, call("gossip_branches"))
assert_true("gossip_branches" not in listed(r[0]) and by_gateway(r[1]), "revoked, still served: " + words(r[1]))
entries = [x for x in log_of(e, "web") if x.get("tool", "").startswith("gossip")]
assert_true(len(entries) >= 8, "the log has the Gossip calls: " + str(len(entries)))
assert_true(any([x["result"] != "ok" for x in entries]), "refused calls are in the log too")

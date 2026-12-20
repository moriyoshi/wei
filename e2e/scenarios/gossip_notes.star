describe("Gossip's notes (docs/gossip.md, \"Notes\"): what an AI agent keeps in a machine's memory/ folder, CLAUDE.md or AGENTS.md, or in a folder or file the spec names (`gossip.notes`), is gathered as notes sources of its own, never in a code branch; the daemon's word about the machine (its spec: the trees, the notes, which are private) reaches the agent through the plugin, so `wei-agent gossip gather` with no arguments gathers what the spec says; the plugin composes the notes of every machine into one branch, `wei/notes`, with each machine's sources under `<machine>/<source>/` (so two machines' memories never conflict), adds a commit only when something changed, and no machine can write it; a notes source that the spec marks private is kept in the plugin and is in no other machine's view: not in `/all.git` (not the ref, not the commit by its id), not in `wei/notes`, not in the export, while a person sees it; the names `wei` and `upstream` can't be a machine's.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "penable", "pcall", "jbody")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "setup", "fetch", "refs_in", "mktree", "gather", "ls_tree", "show", "gmachine")

# The names of the pseudo-machines of the repository are not a machine's.
for n in ["wei", "upstream"]:
    r = api_request("PUT", "/environments/e2e-notes-" + n, body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine(n)]})
    assert_eq(r["status"], 400, n + ": " + str(r))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/name", str(r))

env = gossip_up(["web", "db"])
e = env["name"]
gossip_wait_leaf(e)
for m in ["web", "db"]:
    setup(e, m)
hw, hd = guest_home(e, "web"), guest_home(e, "db")

# The spec says what each machine gathers: web a tree and a private diary, db a tree and a file of lessons.
env = env_put([
    gmachine("web", gossip = {"paths": [{"path": hw + "/app", "name": "app"}], "notes": [{"path": hw + "/diary", "name": "diary", "private": True}]}),
    gmachine("db", gossip = {"paths": [{"path": hd + "/app", "name": "app", "notes": ["memory", "CLAUDE.md"]}], "notes": [{"path": hd + "/lessons.md", "name": "lessons"}]}),
], update = env)

mktree(e, "web", "app", "web remembers")
mktree(e, "db", "app", "db remembers")
guest_git(e, "web", "mkdir -p diary && printf 'dear diary, the password is hunter2\\n' > diary/d.md")
guest_git(e, "db", "printf 'always run the tests\\n' > lessons.md")

# Both machines gather with no arguments: the spec decides.
w = gather(e, "web")["output"]
assert_contains(w, "app: code snapshot")
assert_contains(w, "app/memory: notes snapshot refs/wip/notes/app/memory")
assert_contains(w, "diary: private notes snapshot refs/wip/private-notes/diary")
assert_contains(w, "wei/notes:")
d = gather(e, "db")["output"]
assert_contains(d, "lessons: notes snapshot refs/wip/notes/lessons")

# wei/notes has both memories under their machine's prefix, the CLAUDE.md of both, the lessons, and nothing private.
fetch(e, "web")
fetch(e, "db")
NOTES = "refs/gossip/wei/refs/heads/notes"
want = ["db/app/CLAUDE.md/CLAUDE.md", "db/app/memory/MEMORY.md", "db/app/memory/sub/more.md", "db/lessons/lessons.md",
        "web/app/CLAUDE.md/CLAUDE.md", "web/app/memory/MEMORY.md", "web/app/memory/sub/more.md"]
for m in ["web", "db"]:
    assert_eq(sorted(ls_tree(e, m, NOTES)), want, m + " sees: " + str(ls_tree(e, m, NOTES)))
assert_eq(show(e, "db", NOTES + ":web/app/memory/MEMORY.md"), "web web remembers")
assert_eq(show(e, "web", NOTES + ":db/app/memory/MEMORY.md"), "db db remembers")
assert_eq(show(e, "web", NOTES + ":db/lessons/lessons.md"), "always run the tests")
notes1 = show(e, "web", "-s --format=%H " + NOTES)

# None of the notes is in a code branch: the code is on each machine's refs, whole, without them.
for m in ["web", "db"]:
    code = "refs/gossip/m-%s/refs/wip/code/app/main" % m
    files = ls_tree(e, "web", code)
    assert_true("main.go" in files and "new.txt" in files, str(files))
    for f in files:
        assert_true(not f.startswith("memory/") and f != "CLAUDE.md" and "diary" not in f, "a note is in the code of %s: %s" % (m, f))

# The private diary is in the plugin, in web's own namespace, and in no other machine's view.
assert_true("refs/gossip/m-web/refs/wip/private-notes/diary" not in refs_in(e, "db"), str(refs_in(e, "db")))
for k in refs_in(e, "db"):
    assert_true("private" not in k, k)
assert_eq(guest_git(e, "db", "cd work && git ls-remote gossip | grep -c private-notes || true")["output"].strip(), "0")
s = gossip_status(e)
person_refs = [r["ref"] for m in s["machines"] for r in m["refs"]]
assert_true("refs/wip/private-notes/diary" in person_refs, "a person sees the private source: " + str(person_refs))
assert_true(any([m["machine"] == "wei" for m in s["machines"]]), "the status has wei/notes: " + str(s["machines"]))
tip = [r["commit"] for m in s["machines"] if m["machine"] == "web" for r in m["refs"] if r["ref"] == "refs/wip/private-notes/diary"][0]
r = guest_git(e, "db", "cd work && git fetch gossip %s 2>&1; git cat-file -e %s 2>&1" % (tip, tip), check = False)
assert_true(r["code"] != 0, "db has the private commit: " + r["output"])
# (the person's `wei gossip status` tells of it too)
assert_contains(cli("gossip", "status", "--env", e)["output"], "private-notes/diary")

# Nothing changed: the same commit, and no new one is made.
gather(e, "web")
gather(e, "db")
fetch(e, "web")
assert_eq(show(e, "web", "-s --format=%H " + NOTES), notes1)

# A memory changes on db: one new commit on top, with that folder's files alone changed.
guest_git(e, "db", "printf 'db remembers more\\n' > app/memory/MEMORY.md")
gather(e, "db")
fetch(e, "web")
notes2 = show(e, "web", "-s --format=%H " + NOTES)
assert_true(notes2 != notes1)
assert_eq(show(e, "web", "-s --format=%P " + NOTES), notes1)
assert_eq(guest_git(e, "web", "cd work && git diff --name-only %s %s" % (notes1, notes2))["output"].strip(), "db/app/memory/MEMORY.md")
assert_eq(show(e, "web", NOTES + ":db/app/memory/MEMORY.md"), "db remembers more")

# No machine can write wei/notes, whatever it pushes.
for dst in ["refs/namespaces/wei/refs/heads/notes", "refs/heads/notes"]:
    r = guest_git(e, "db", "cd work && git commit -q --allow-empty -m x && git push -f gossip HEAD:%s 2>&1" % dst, check = False)
fetch(e, "web")
assert_eq(show(e, "web", "-s --format=%H " + NOTES), notes2)
assert_contains(cli("gossip", "log", "wei", "notes", "--env", e)["output"], "Compose notes from")

describe("Gossip gathers a machine's working tree without touching it (docs/gossip.md, \"Gathering\"): `wei-agent gossip gather` takes a snapshot of a Git working tree on top of its HEAD (the committed, the staged, the edited and the untracked files; not what .gitignore leaves out, not a file over the size cap, not a nested repository, not a folder that is synced from the host) in a repository of the agent's own, sends it to the machine's own place as refs/wip/code/<tree>/<branch>, and leaves the person's index, stash, branches, status and every file of .git exactly as they were; a second gather with nothing new makes no new snapshot; the notes found by name in the tree (memory/, CLAUDE.md) are their own sources and are not in the code; a path under a folder that is synced from the host is refused, naming it, both in the spec and when the agent is told of one.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine", "folder")
load("lib/plugin.star", "penable", "pcall", "jbody")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "setup", "fetch", "refs_in", "mktree", "tree_state", "gather", "ls_tree", "show", "quote")

# A path under a folder that the machine shares with the host is refused by the spec, naming the field: it is the host's own files.
r = api_request("PUT", "/environments/e2e-gossip-synced", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("w", synced_folders = [folder("/tmp", "/vagrant")], gossip = {"paths": [{"path": "/vagrant/app"}]})]})
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/gossip/paths/0/path", str(r))
assert_contains(r["json"]["metadata"]["fields"][0]["reason"], "synced from the host")
r = api_request("PUT", "/environments/e2e-gossip-relative", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("w", gossip = {"notes": [{"path": "notes", "name": "n"}]})]})
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/gossip/notes/0/path", str(r))

env = gossip_up(["web", "db"])
e = env["name"]
gossip_wait_leaf(e)
for m in ["web", "db"]:
    setup(e, m)

before = mktree(e, "web")
guest_git(e, "web", "cd app && head -c 6291456 /dev/zero > big.bin && mkdir -p vendor/lib && cd vendor/lib && git init -q . && printf nested > n.txt")
before = tree_state(e, "web")

# The tree is gathered: the notes by name are their own sources (so they are not in the code), the big file and the nested repository are named as left out.
out = gather(e, "web", "-C", "app")["output"]
assert_contains(out, "refs/wip/code/app/main")
assert_contains(out, "big.bin")
assert_contains(out, "vendor/lib/")
assert_contains(out, "refs/wip/notes/app/memory")
assert_contains(out, "refs/wip/notes/app/CLAUDE.md")
assert_eq(tree_state(e, "web"), before, "the gather changed the tree or its .git")

# Another machine has it, as a branch of the machine's own place: HEAD's files and the person's uncommitted work on top; the ignored files are not there.
fetch(e, "db")
code = "refs/gossip/m-web/refs/wip/code/app/main"
assert_true(code in refs_in(e, "db"), str(refs_in(e, "db")))
files = ls_tree(e, "db", code)
for want in [".gitignore", "main.go", "staged.txt", "new.txt"]:
    assert_true(want in files, "%s is not in the snapshot: %s" % (want, files))
for bad in ["build/out.bin", "debug.log", "big.bin", "stashed.txt", "vendor/lib/n.txt"]:
    assert_true(bad not in files, "%s is in the snapshot: %s" % (bad, files))
for note in files:
    assert_true(not note.startswith("memory/") and note != "CLAUDE.md", "a note is in the code: " + note)
assert_contains(show(e, "db", code + ":main.go"), "edited, not staged")
# It sits on top of the tree's HEAD: the tree's history is the snapshot's history.
head = guest_git(e, "web", "cd app && git rev-parse HEAD")["output"].strip()
assert_eq(guest_git(e, "db", "cd work && git rev-parse %s^" % code)["output"].strip(), head)
# The notes are their own refs, and the memory is whole.
assert_eq(sorted(ls_tree(e, "db", "refs/gossip/m-web/refs/wip/notes/app/memory")), ["MEMORY.md", "sub/more.md"])
assert_eq(show(e, "db", "refs/gossip/m-web/refs/wip/notes/app/CLAUDE.md:CLAUDE.md"), "rules v2, edited")

# Nothing new: the same snapshot, nothing is made or sent again.
again = gather(e, "web", "-C", "app")["output"]
assert_contains(again, "unchanged")
assert_eq(tree_state(e, "web"), before)
fetch(e, "db")
assert_true(code in refs_in(e, "db"))

# A change makes a new snapshot on the same parent, and a removed file is out of it.
guest_git(e, "web", "cd app && printf 'again\\n' > new.txt && rm staged.txt")
gather(e, "web", "-C", "app")
fetch(e, "db")
files = ls_tree(e, "db", code)
assert_true("staged.txt" not in files and "new.txt" in files, str(files))
assert_eq(show(e, "db", code + ":new.txt"), "again")
assert_eq(guest_git(e, "db", "cd work && git rev-parse %s^" % code)["output"].strip(), head)

# A tree that is under a folder synced from the host is refused, naming the folder, and nothing of it is sent.
r = gather(e, "web", "-C", "app", "-skip", ".", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "synced from the host")

# Something that is not a tree is refused with what to do about it.
guest_git(e, "web", "mkdir -p plain && printf x > plain/a.txt")
r = gather(e, "web", "-C", "plain", check = False)
assert_true(r["code"] != 0 and "notes" in r["output"], str(r))

describe("Gossip's shared mount: a container whose spec says `gossip: {transport: mount}` has the plugin's export repository read-only at /mnt/gossip and a folder of its own, its inbox, at /mnt/gossip-inbox (a volume that the daemon made and gave only to it, which the plugin reads read-only); it fetches from /mnt/gossip/repo.git with Git's local transport and pushes by dropping a bundle in its inbox, which the plugin takes into the machine's own namespace; a machine that uses HTTPS and the machines that use the mount see the same refs; a machine can't write the export (not a file, not a hook, not a config), can't see another machine's inbox, and a user that is not root can still drop a bundle; a hostile inbox (a bundle with a bad pack, a huge file, refs outside the machine's namespace, a repository in place of a bundle, a link, more than sixteen files, which are remembered once refused so that they hold nothing back) is refused file by file, changes no ref and leaves the plugin healthy; a reader fetching while pushes land never sees a half-made repository; a virtual machine is told it can't use the mount, naming the field; the mount works for a machine with no network card at all, and the volumes stay when a machine leaves the mount and go with `disable --delete-data`.")
targets("podman")
requires("egress", "daemon-control")
load("lib/spec.star", "machine", "vm")
load("lib/plugin.star", "penable", "pdisable", "pcall", "pget", "jbody", "phealth", "mcall")
load("lib/gossip.star", "gossip_up", "gossip_wait_leaf", "gossip_status", "commit", "push", "fetch", "refs_in", "quote", "MOUNT", "intake", "setup", "gossip_skip")

# A virtual machine can't have the mount: the spec says so, naming the field (and the same machine on https is fine).
r = api_request("PUT", "/environments/e2e-mount-vm", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [vm("v", gossip = {"transport": "mount"})]})
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/gossip/transport", str(r))
assert_contains(r["json"]["metadata"]["fields"][0]["reason"], "containers")
r = api_request("PUT", "/environments/e2e-mount-name", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("m" * 40, gossip = {"transport": "mount"})]})
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/gossip/transport", str(r))
r = api_request("PUT", "/environments/e2e-mount-bad", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("w", gossip = {"transport": "ftp"})]})
assert_eq(r["status"], 400, str(r))

NAMES = ["web", "db", "cache", "iso"]
env = gossip_up(NAMES, fields = {"web": MOUNT, "db": MOUNT, "iso": MOUNT})
e = env["name"]
gossip_wait_leaf(e)

p = pget(e, "gossip")
tmpl = {t["name"]: t for t in p["manifest"]["volume_templates"]}
assert_eq(sorted(tmpl.keys()), ["export", "inbox"], str(tmpl))
assert_eq((tmpl["export"]["per"], tmpl["export"]["machine_access"], tmpl["export"]["plugin_access"]), ("environment", "ro", "rw"), str(tmpl["export"]))
assert_eq((tmpl["inbox"]["per"], tmpl["inbox"]["machine_access"], tmpl["inbox"]["plugin_access"]), ("machine", "rw", "ro"), str(tmpl["inbox"]))
perms = [x["id"] for x in p["manifest"]["permissions"]]
for want in ["volume:export", "volume:inbox", "serves-machines:intake"]:
    assert_true(want in perms, want + " is not among " + str(perms))

def mounted(m, path):
    r = guest_git(e, m, "grep ' %s ' /proc/mounts || true" % path)["output"]
    return r

def set_up(m):
    def go():
        guest_gossip(e, m, "setup", "-repo", "work")
    guest_git(e, m, "rm -rf work && git init -q -b main work")
    retry(go, timeout = 300, every = 3)

# The mount is there, as the daemon says: the export read-only, the inbox read-write, and only for the machines that asked.
def attached():
    for m in ["web", "db", "iso"]:
        assert_contains(mounted(m, "/mnt/gossip"), "ro", m)
        assert_contains(mounted(m, "/mnt/gossip-inbox"), "rw", m)
retry(attached, timeout = 300, every = 3)
assert_eq(mounted("cache", "/mnt/gossip").strip(), "", "a machine that uses https has the export")
assert_eq(mounted("cache", "/mnt/gossip-inbox").strip(), "", "a machine that uses https has an inbox")
vols = [v["name"] for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]]
for want in ["wei-plugin-gossip-export", "wei-plugin-gossip-inbox-web", "wei-plugin-gossip-inbox-db", "wei-plugin-gossip-inbox-iso"]:
    assert_true(want in vols, want + " is not among " + str(vols))
assert_true("wei-plugin-gossip-inbox-cache" not in vols, str(vols))
# A person can't give or take a member of the plugin's volumes.
r = api_request("DELETE", "/environments/%s/volumes/wei-plugin-gossip-export/members/web" % e)
assert_eq(r["status"], 409, str(r))

for m in NAMES:
    set_up(m)

# What a machine can't do to the export: the read-only property holds for root.
for script in [
    "touch /mnt/gossip/x",
    "rm -rf /mnt/gossip/repo.git/refs",
    "printf '#!/bin/sh\\ntouch /tmp/pwned\\n' > /mnt/gossip/repo.git/hooks/post-update",
    "printf '[core]\\n\\tfsmonitor = touch /tmp/pwned\\n' >> /mnt/gossip/repo.git/config",
    "mv /mnt/gossip/repo.git /mnt/gossip/old.git",
    "cd work && git -c safe.directory='*' push /mnt/gossip/repo.git HEAD:refs/heads/x",
]:
    r = guest_git(e, "web", script, check = False)
    assert_true(r["code"] != 0, "this worked on the read-only export: " + script + ": " + r["output"])
assert_eq(guest_git(e, "web", "test -e /tmp/pwned; echo $?")["output"].strip(), "1")
phealth(e, "ok", name = "gossip")

# The inbox is the machine's alone: web's file is not in db's, and a user that is not root can drop a bundle too.
guest_git(e, "web", "echo web > /mnt/gossip-inbox/marker-web")
assert_eq(guest_git(e, "db", "ls /mnt/gossip-inbox")["output"].strip(), "", "db sees web's inbox")
guest_git(e, "web", "rm /mnt/gossip-inbox/marker-web")
r = guest_git(e, "web", "setpriv --reuid=1000 --regid=1000 --clear-groups sh -c 'echo hi > /mnt/gossip-inbox/user.txt && rm /mnt/gossip-inbox/user.txt'", check = False)
assert_eq(r["code"], 0, "a user that is not root can't use the inbox: " + r["output"])

# Pushes: the mount machines by bundle, the https machine by Git. Every machine then has every machine's main.
tips = {}
for m in NAMES:
    tips[m] = commit(e, m, m + ".txt", "written by " + m, "from " + m)
    r = push(e, m, "HEAD:refs/heads/main")
    if m != "cache":
        assert_contains(r["output"], "pushed HEAD -> refs/heads/main")
for m in NAMES:
    fetch(e, m)
    got = refs_in(e, m)
    for o in NAMES:
        assert_eq(got.get("refs/gossip/m-%s/refs/heads/main" % o), tips[o], "%s does not see %s's main: %s" % (m, o, got))
# The same refs by either road.
assert_eq(refs_in(e, "web"), refs_in(e, "cache"))
assert_eq(refs_in(e, "iso"), refs_in(e, "db"))
# The bundle's file is gone from the inbox (the agent removes what the plugin took), and the machine's repository has no temporary ref.
assert_eq(guest_git(e, "web", "ls -A /mnt/gossip-inbox")["output"].strip(), "")
assert_eq(guest_git(e, "web", "cd work && git for-each-ref refs/wei-push/")["output"].strip(), "")

# A second push is a thin bundle on what the machine has fetched; a push of what is there is the refs alone; a tag; a ref of another kind.
commit(e, "web", "more.txt", "web again", "web's second")
push(e, "web", "HEAD:refs/heads/main")
guest_git(e, "web", "cd work && git tag -a -m v1 v1")
push(e, "web", "v1")
push(e, "web", "HEAD:refs/wip/save")
for m in ["db", "cache"]:
    fetch(e, m)
    got = refs_in(e, m)
    for ref in ["refs/gossip/m-web/refs/tags/v1", "refs/gossip/m-web/refs/wip/save"]:
        assert_true(ref in got, "%s lacks %s: %s" % (m, ref, got))
assert_eq(refs_in(e, "db"), refs_in(e, "cache"))
# What Git's push has that a bundle can't be is refused by name.
r = guest_gossip(e, "web", "push", "-C", "work", "--tags", check = False)
assert_true(r["code"] != 0 and "--tags" in r["output"], str(r))
r = guest_gossip(e, "web", "push", "-C", "work", ":refs/heads/main", check = False)
assert_true(r["code"] != 0 and "deletes a ref" in r["output"], str(r))

# A person sees the mount.
st = gossip_status(e)
assert_eq(st["mount"]["export"]["state"], "ok", str(st["mount"]))
assert_eq(sorted([i["machine"] for i in st["mount"]["inboxes"]]), ["db", "iso", "web"], str(st["mount"]))
out = cli("gossip", "status", "--env", e)["output"]
assert_contains(out, "shared mount: export ok")
assert_contains(out, "inbox of web")

# The transport of the https machine did not change: its agent says https and its repository's URL is the relay's.
assert_contains(guest_gossip(e, "cache", "status")["output"], "reachable: yes")
assert_not_contains(guest_gossip(e, "web", "status")["output"], "https://")

# ---- a hostile inbox ----
before = {m["machine"]: {x["ref"]: x["commit"] for x in m["refs"]} for m in gossip_status(e)["machines"]}
guest_git(e, "web", """cd work && git commit -q --allow-empty -m unpushed && git bundle create -q /tmp/ok.bundle main && git reset -q --hard HEAD~1
head -c $(( $(wc -c < /tmp/ok.bundle) - 40 )) /tmp/ok.bundle > /mnt/gossip-inbox/badpack.bundle && head -c 40 /dev/urandom >> /mnt/gossip-inbox/badpack.bundle
head -c 5000 /dev/urandom > /mnt/gossip-inbox/garbage.bundle
truncate -s 300M /mnt/gossip-inbox/huge.bundle
git update-ref refs/namespaces/m-db/refs/heads/pwn HEAD && git bundle create -q /mnt/gossip-inbox/othernamespace.bundle refs/namespaces/m-db/refs/heads/pwn
git update-ref -d refs/namespaces/m-db/refs/heads/pwn
git init -q --bare /mnt/gossip-inbox/repo.bundle
ln -s /etc/passwd /mnt/gossip-inbox/link.bundle
mkfifo /mnt/gossip-inbox/pipe.bundle
echo not-a-bundle > /mnt/gossip-inbox/notes.txt
""")
r = intake(e, "web")
assert_eq(r["status"], 200, str(r))
res = {b["name"]: b for b in jbody(r)["bundles"]}
for name, why in {"badpack.bundle": "git did not take it", "garbage.bundle": "not a git bundle", "huge.bundle": "larger", "othernamespace.bundle": "not a place",
                  "repo.bundle": "not a regular file", "link.bundle": "link", "pipe.bundle": "not a regular file"}.items():
    assert_true(name in res, name + " was not looked at: " + str(res))
    assert_eq(res[name]["state"], "rejected", str(res[name]))
    assert_contains(res[name]["reason"], why, name + ": " + str(res[name]))
assert_true("notes.txt" not in res, "a file that is not a bundle by name was looked at")
after = {m["machine"]: {x["ref"]: x["commit"] for x in m["refs"]} for m in gossip_status(e)["machines"]}
assert_eq(after, before, "the hostile files changed the refs")
phealth(e, "ok", name = "gossip")
# More than sixteen files: sixteen at a time, and a good bundle behind them is taken by a later call.
guest_git(e, "web", "cd /mnt/gossip-inbox && rm -f badpack.bundle garbage.bundle huge.bundle othernamespace.bundle link.bundle pipe.bundle && rm -rf repo.bundle && for i in $(seq 1 20); do { echo junk; head -c 100 /dev/urandom; } > a$i.bundle; done")
commit(e, "web", "late.txt", "after the flood", "web after the flood")
guest_git(e, "web", "cd work && git update-ref refs/wei-push/refs/heads/main HEAD && git bundle create -q /mnt/gossip-inbox/zz-good.bundle refs/wei-push/refs/heads/main --not --glob='refs/gossip/*'; git update-ref -d refs/wei-push/refs/heads/main")
# Sixteen files a call that are read, in the order of their names. A file that was refused is remembered (by its size, its time and the digest of what was read), so
# the junk that sorts first is read once: the next call skips it (it is not in the answer and does not use the sixteen) and takes the good bundle behind it.
r = intake(e, "web")
assert_eq(r["status"], 200, str(r))
first = [b["name"] for b in jbody(r)["bundles"]]
assert_eq(len(first), 16, "more or fewer than sixteen files in one call: " + str(r))
assert_true("zz-good.bundle" not in first, "a seventeenth file was looked at")
r = intake(e, "web")
assert_eq(r["status"], 200, str(r))
second = {b["name"]: b for b in jbody(r)["bundles"]}
for n in first:
    assert_true(n not in second, "the junk %s was read again" % n)
assert_eq(second["zz-good.bundle"]["state"], "accepted", "the good bundle behind the flood was not taken at the next call: " + str(r))
# The machine's user sees what is skipped and why.
ib = [i for i in gossip_status(e)["mount"]["inboxes"] if i["machine"] == "web"][0]
assert_eq(len(ib["refused"]), 20, str(ib))
assert_contains(ib["refused"][0]["reason"], "not a git bundle")
assert_contains(cli("gossip", "status", "--env", e)["output"], "skipped a1.bundle")
# A skipped file that changes is read again (here it becomes the same bundle that was taken: "seen"), and a removed file is forgotten.
guest_git(e, "web", "cd /mnt/gossip-inbox && cp zz-good.bundle a1.bundle && rm -f a2.bundle")
r = intake(e, "web")
assert_eq({b["name"]: b["state"] for b in jbody(r)["bundles"]}.get("a1.bundle"), "seen", str(r))
ib = [i for i in gossip_status(e)["mount"]["inboxes"] if i["machine"] == "web"][0]
assert_eq(len(ib["refused"]), 18, str(ib))
guest_git(e, "web", "rm -f /mnt/gossip-inbox/*")
# And the intake is the calling machine's: another machine's call looks at its own inbox, which is empty.
r = intake(e, "db")
assert_eq(jbody(r)["bundles"], [], str(r))
# A machine that uses https has no inbox: the intake is refused for it.
r = mcall(e, "cache", "POST", "/v1/intake", relay = "gossip", plugin = "gossip")
assert_eq(r["status"], 409, str(r))
fetch(e, "web")

# ---- a reader that fetches while pushes land ----
guest_git(e, "db", "cd work && rm -f /tmp/reader.done /tmp/reader.log && (nohup sh -c 'for i in $(seq 1 40); do git -c safe.directory=/mnt/gossip/repo.git fetch -q gossip >>/tmp/reader.log 2>&1 || echo FAIL >>/tmp/reader.log; done; touch /tmp/reader.done' >/dev/null 2>&1 &)")
for i in range(8):
    commit(e, "web", "burst.txt", "burst %d" % i, "burst %d" % i)
    push(e, "web", "HEAD:refs/heads/burst")
def reader_done():
    assert_eq(guest_git(e, "db", "test -e /tmp/reader.done; echo $?")["output"].strip(), "0", "the reader is still running")
retry(reader_done, timeout = 300, every = 3)
assert_eq(guest_git(e, "db", "cat /tmp/reader.log")["output"].strip(), "", "a fetch of the export failed while pushes landed")
fetch(e, "db")
assert_true("refs/gossip/m-web/refs/heads/burst" in refs_in(e, "db"))

# ---- the mount follows the spec, and the volumes outlive it ----
# iso has no network card at all and still has its mount (it pushed above). cache asks for the mount now; db no longer does.
env2 = env_put([machine("web", gossip = {"transport": "mount"}), machine("db"), machine("cache", gossip = {"transport": "mount"}), machine("iso", gossip = {"transport": "mount"}, egress = {"isolation": "alone", "via": "proxy"})], update = env)
def follows():
    assert_contains(mounted("cache", "/mnt/gossip-inbox"), "rw")
    assert_eq(mounted("db", "/mnt/gossip-inbox").strip(), "", "db still has its inbox")
    assert_eq(mounted("db", "/mnt/gossip").strip(), "", "db still has the export")
retry(follows, timeout = 300, every = 3)
vols = [v["name"] for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]]
assert_true("wei-plugin-gossip-inbox-db" in vols, "what db put in its inbox is gone with its membership")
set_up("cache")
commit(e, "cache", "c2.txt", "cache by bundle", "cache by bundle")
push(e, "cache", "HEAD:refs/heads/main")
fetch(e, "web")
assert_true(refs_in(e, "web")["refs/gossip/m-cache/refs/heads/main"] != tips["cache"], "cache's new main was not seen")

# Turning the plugin off keeps the data and takes the machines from the volumes; with the data's deletion everything goes.
pdisable(e, "gossip")
assert_eq(mounted("web", "/mnt/gossip").strip(), "", "the export is still in web after disable")
vols = [v["name"] for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]]
assert_true("wei-plugin-gossip-export" in vols, str(vols))
penable(e, "gossip", timeout = 600)
def back():
    assert_contains(mounted("web", "/mnt/gossip"), "ro")
retry(back, timeout = 300, every = 3)
pdisable(e, "gossip", delete_data = True)
vols = [v["name"] for v in api_request("GET", "/environments/%s/volumes" % e)["json"]["metadata"]]
assert_eq([v for v in vols if v.startswith("wei-plugin-gossip")], [], str(vols))

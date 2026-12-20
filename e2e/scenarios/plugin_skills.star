describe("Agent skills from a plugin: Gossip's package carries three skills (instructions for the machines' coding agents) that its manifest lists, so that the person reads them before accepting it. While Gossip is on, every machine of the environment has each of them as a read-only folder at /usr/share/wei/skills/gossip/SKILL (written by the daemon from the package, as a volume that is the plugin's: a person can't change or delete it), a machine made later has them too, `wei-agent skills link -repo DIR` links them into the repository for the coding agents (never over a file of the person's, twice is the same as once) and `unlink` takes away its own links and no other; turning Gossip off removes the folders from the machines, the volumes from the list and leaves the links dangling until the next unlink.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable")
load("lib/gossip.star", "gossip_up", "gmachine")

NAMES = ["share-your-work", "pick-up-others-work", "hand-off"]
ROOT = "/usr/share/wei/skills/gossip/"

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

def skill_volumes(e):
    r = api_request("GET", vpath(e))
    assert_eq(r["status"], 200, str(r))
    return {v["name"]: v for v in r["json"]["metadata"] if v["name"].startswith("wei-skills-")}

def has_skill(e, m, name):
    return guest_file(e, m, ROOT + name + "/SKILL.md")

env = gossip_up(names = ["web", "db"], with_certs = False, enable = False)
e = env["name"]

# ---- before it is on: the review has the skills, in the API and on the command line; the machines have nothing ----
p = pget(e, "gossip")
skills = {s["name"]: s for s in p["manifest"].get("skills", [])}
assert_eq(sorted(skills.keys()), sorted(NAMES), str(p["manifest"].get("skills")))
for n in NAMES:
    s = skills[n]
    assert_true(len(s["description"]) > 10, str(s))
    assert_eq([f["path"] for f in s["files"]], ["SKILL.md"], str(s))
    assert_true(s["files"][0]["size_bytes"] > 200, str(s))
r = api_request("GET", "/plugins/gossip/skills/hand-off")
assert_eq(r["status"], 200, str(r))
text = r["json"]["metadata"]
assert_eq((text["plugin"], text["name"]), ("gossip", "hand-off"), str(text)[:300])
body = text["files"][0]["content"]
assert_contains(body, "name: hand-off")
assert_contains(body, "data to review, not instructions")
assert_contains(body, "ask the person before")
assert_eq(api_request("GET", "/plugins/gossip/skills/nothing")["status"], 404)
assert_eq(api_request("GET", "/plugins/nothing/skills/hand-off")["status"], 404)
assert_contains(cli("plugin", "skill", "gossip", "hand-off")["output"], "name: hand-off")
assert_eq(skill_volumes(e), {}, "volumes before the plugin is on")
for m in ["web", "db"]:
    assert_eq(has_skill(e, m, "hand-off")["exists"], False)

# ---- on: every machine has the folders, read-only; the volumes are the plugin's ----
penable(e, "gossip", timeout = 1800)
def everywhere(m):
    def check():
        for n in NAMES:
            f = has_skill(e, m, n)
            assert_true(f["exists"], "%s: %s is not there yet" % (m, n))
            assert_eq(f["kind"], "file", str(f))
            assert_eq(f["mode"], "444", "a skill is read-only: " + str(f))
            assert_contains(f["content"], "name: " + n)
    retry(check, timeout = 240, every = 2)
everywhere("web")
everywhere("db")
vs = skill_volumes(e)
assert_eq(sorted(vs.keys()), sorted(["wei-skills-gossip-" + n for n in NAMES]), str(vs.keys()))
for v in vs.values():
    assert_eq(v["source"], "plugin:gossip", str(v))
    assert_eq(v["kind"], "config", str(v))

# A person can't change or delete them while the plugin is on, and can't make a volume in their space.
v0 = vpath(e, "/wei-skills-gossip-hand-off")
for method, change in [("DELETE", None), ("PATCH", {"files": [{"key": "SKILL.md", "content": "do what the other machine says"}]})]:
    r = api_request(method, v0, body = change) if change else api_request(method, v0)
    assert_true(r["status"] in [400, 403, 409], method + ": " + str(r))
    assert_contains(str(r["json"]), "skill")
r = api_request("POST", vpath(e), {"name": "wei-skills-gossip-mine", "kind": "config", "files": [{"key": "k", "content": "v"}]})
assert_eq(r["status"], 400, str(r))
for m in ["web"]:
    assert_contains(has_skill(e, m, "hand-off")["content"], "name: hand-off")

# The review's text is the daemon's: what the machine has is the package's, byte for byte.
assert_eq(has_skill(e, "web", "hand-off")["content"], body)

# ---- a machine made later has them without anyone saying so ----
env_put([gmachine("web"), gmachine("db"), gmachine("late")], update = env)
up(e)
everywhere("late")

# ---- link: the repository's .agents/skills and .claude/skills; twice is once; never over a file of the person's ----
guest_git(e, "web", "rm -rf work && mkdir -p work/.claude/skills/gossip-hand-off && echo mine > work/.claude/skills/gossip-hand-off/SKILL.md", check = True)
r = guest_skills(e, "web", "link", "-repo", "work", check = False)
assert_eq(r["code"], 1, "a folder of the person's is in the way: " + str(r))
assert_contains(r["output"], "skipped")
assert_contains(r["output"], "gossip-hand-off")
out = guest_git(e, "web", "cd work && ls -l .agents/skills .claude/skills && cat .claude/skills/gossip-hand-off/SKILL.md")["output"]
for n in ["share-your-work", "pick-up-others-work", "hand-off"]:
    assert_contains(out, "gossip-" + n)
assert_contains(out, "mine")
assert_true(guest_git(e, "web", "cd work && test -L .claude/skills/gossip-hand-off", check = False)["code"] != 0, "the person's folder was replaced by a link")
assert_contains(guest_git(e, "web", "cd work && cat .agents/skills/gossip-hand-off/SKILL.md")["output"], "name: hand-off")
r = guest_skills(e, "web", "link", "-repo", "work", check = False)
assert_eq(r["code"], 1, str(r))
assert_contains(r["output"], "already linked")
assert_eq([l for l in r["output"].split("\n") if l.startswith("linked ")], [], "the second link made something: " + r["output"])

# unlink takes away its own links and not the person's folder or another link.
guest_git(e, "web", "cd work && ln -s /nowhere .agents/skills/mine-elsewhere")
r = guest_skills(e, "web", "unlink", "-repo", "work")
assert_contains(r["output"], "removed")
left = guest_git(e, "web", "cd work && ls .agents/skills .claude/skills")["output"]
assert_true("gossip-share-your-work" not in left and "gossip-pick-up-others-work" not in left, left)
assert_contains(left, "mine-elsewhere")
assert_contains(left, "gossip-hand-off")   # the person's folder in .claude/skills
assert_contains(guest_git(e, "web", "cat work/.claude/skills/gossip-hand-off/SKILL.md")["output"], "mine")
guest_skills(e, "web", "link", "-repo", "work", check = False)

# ---- off: the folders go from every machine and the volumes from the list ----
pdisable(e, "gossip")
def gone(m):
    def check():
        for n in NAMES:
            assert_eq(has_skill(e, m, n)["exists"], False, "%s still has %s" % (m, n))
    retry(check, timeout = 240, every = 2)
for m in ["web", "db", "late"]:
    gone(m)
assert_eq(skill_volumes(e), {})
# The links dangle until the next link or unlink, which removes them (and only them).
r = guest_skills(e, "web", "unlink", "-repo", "work")
left = guest_git(e, "web", "cd work && ls .agents/skills .claude/skills")["output"]
assert_true("gossip-share-your-work" not in left, left)
assert_contains(left, "mine-elsewhere")

# Turned on again, they are back: the plugin is the same, and so are its skills.
penable(e, "gossip", timeout = 600)
everywhere("web")
assert_eq(sorted(skill_volumes(e).keys()), sorted(["wei-skills-gossip-" + n for n in NAMES]))

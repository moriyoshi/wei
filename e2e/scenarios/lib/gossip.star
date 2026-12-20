# Helpers of the Gossip scenarios (docs/gossip.md): the environment's own Git repository, a plugin of a box image. The machines are web and db
# (ordinary), iso (isolation alone: no network card at all) and dark (isolation peers, no way out). Git is in each: on the fake target the host's own,
# on a real target a provisioner installs it while the machine still has a network, and the machine's isolation is set afterwards.

load("lib/spec.star", "machine", "shell")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "jbody", "mcall")
load("lib/egress.star", "egress_ready")

GIT_INSTALL = "export DEBIAN_FRONTEND=noninteractive\nif ! command -v git >/dev/null 2>&1; then apt-get update -qq && apt-get install -y -qq git; fi\n"

ISOLATION = {
    "iso": {"isolation": "alone", "via": "proxy"},
    "dark": {"isolation": "peers", "via": "none"},
}

def gossip_skip():
    """Skips a scenario that can't run here: the fake target runs the host's own Git, and a real one builds the plugin's box from Debian's packages."""
    if TARGET == "fake":
        if sh("command -v git >/dev/null 2>&1", check = False)["code"] != 0:
            skip("git is not installed here: the fake target's plugin runs the host's real Git")
    elif CAPS["incus"] and not CAPS["internet"]:
        skip("the plugin's box is built from Debian's packages and git is installed in the machines: the host has no way to the network")

def gmachine(name, isolated = True, **fields):
    """A machine that has Git. On the fake target it has its isolation from the start; on a real one it is ordinary until Git is installed."""
    if TARGET == "fake":
        if isolated and name in ISOLATION:
            fields["egress"] = ISOLATION[name]
        return machine(name, **fields)
    return machine(name, provisioners = [shell("git", GIT_INSTALL)], **fields)

def gossip_up(names = ["web", "db", "iso", "dark"], with_certs = True, enable = True, accept = True, fields = {}):
    """Makes the environment with those machines, brings it up, turns on certs and Gossip, and (on a real target) isolates iso and dark. fields gives
    machines more of their spec by name (for example {"web": {"gossip": {"transport": "mount"}}}). Returns the environment's dict. The box of the
    plugin is built from Debian's packages through a mirror the harness provides."""
    gossip_skip()
    catalog_list()
    env = env_put([gmachine(n, **fields.get(n, {})) for n in names])
    e = env["name"]
    up(e)
    if CAPS["incus"]:
        origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")
    if with_certs:
        penable(e, "certs")
    if enable:
        penable(e, "gossip", timeout = 1800)
    if TARGET != "fake":
        isolate(env, names, fields)
    return env

def isolate(env, names, fields = {}):
    """Gives iso and dark their isolation: it takes effect at the next restarting up."""
    changed = [n for n in names if n in ISOLATION]
    if not changed:
        return
    ms = []
    for n in names:
        f = dict(fields.get(n, {}))
        if n in ISOLATION:
            f["egress"] = ISOLATION[n]
        ms.append(machine(n, **f))
    env_put(ms, update = env)
    halt(env["name"])
    up(env["name"])

def gossip_wait_leaf(e, state = "ok", timeout = 150):
    """Waits until the plugin's certificate is in the state, and returns the status."""
    def check():
        st = json.decode(pcall(e, "GET", "/v1/status", name = "gossip")["body"])
        assert_eq(st["leaf"]["state"], state, str(st["leaf"]))
        return st
    return retry(check, timeout = timeout, every = 2)

def gossip_status(e):
    return json.decode(pcall(e, "GET", "/v1/status", name = "gossip")["body"])

def setup(e, m, repo = "work"):
    """Makes the machine's repository, and sets Git up for Gossip in it (retried: the machine's relay may not be there at once)."""
    guest_git(e, m, "rm -rf %s && git init -q -b main %s" % (repo, repo))
    def go():
        guest_gossip(e, m, "setup", "-repo", repo)
    retry(go, timeout = 120, every = 2)

def commit(e, m, file, text, msg, repo = "work"):
    """Commits a file in the machine's repository and returns the commit."""
    return guest_git(e, m, "cd %s && printf '%%s\\n' %s > %s && git add %s && git commit -q -m %s && git rev-parse HEAD" % (repo, quote(text), file, file, quote(msg)))["output"].strip().split("\n")[-1]

def quote(s):
    return "'" + s.replace("'", "'\\''") + "'"

def push(e, m, refspec, repo = "work", check = True):
    return guest_gossip(e, m, "push", "-C", repo, refspec, check = check)

def fetch(e, m, repo = "work"):
    return guest_gossip(e, m, "fetch", "-C", repo)

def refs_in(e, m, repo = "work"):
    """The refs a machine has of the others' (refs/gossip/m-<machine>/refs/heads/...), as {ref: commit}."""
    out = guest_git(e, m, "cd %s && git for-each-ref --format='%%(refname) %%(objectname)' refs/gossip/" % repo)["output"].strip()
    got = {}
    for l in out.split("\n"):
        if l.strip() != "":
            k, v = l.strip().split(" ")
            got[k] = v
    return got

def url_of(e, m):
    """The machine's URL of the repository, as its agent says it: https://gossip.<zone>:<port>/ ."""
    out = guest_gossip(e, m, "status", check = False)["output"]
    for l in out.split("\n"):
        if l.startswith("repository: "):
            return l[len("repository: "):].split("all.git")[0]
    fail("the agent says no URL: " + out)

MOUNT = {"gossip": {"transport": "mount"}}

def inbox_put(e, m, script):
    """Runs a shell script in the machine (root, in its home folder) that leaves files in its inbox."""
    return guest_git(e, m, script, check = False)

def intake(e, m):
    """A program in the machine asks the plugin to take its inbox: returns the plugin's answer ({status, body, ...}), and jbody of it when it is 200."""
    return mcall(e, m, "POST", "/v1/intake", relay = "gossip", plugin = "gossip")

# ---- gathering (G3) ----

def mktree(e, m, name = "app", note = "remembers"):
    """Makes a working tree in the machine's home like the one an AI agent works in: a commit, a stash, a staged file, an edit that is not staged, an
    untracked file, ignored files, a memory/ folder and a CLAUDE.md that is not committed (a note that is committed is in the repository's own history, which is code). Returns what the tree looks like before anything is gathered (see tree_state)."""
    guest_git(e, m, """set -e
rm -rf {t}; git init -q -b main {t}; cd {t}
printf 'build/\\n*.log\\n' > .gitignore
printf 'package main\\n' > main.go
git add -A; git commit -q -m first
printf 'stashed\\n' > stashed.txt; git add stashed.txt; git stash -q
printf 'package main // edited, not staged\\n' > main.go
printf 'staged\\n' > staged.txt; git add staged.txt
printf 'untracked\\n' > new.txt
mkdir -p build memory/sub; printf 'ignored\\n' > build/out.bin; printf 'ignored\\n' > debug.log
printf '{m} {note}\\n' > memory/MEMORY.md; printf 'deeper\\n' > memory/sub/more.md
printf 'rules v2, edited\\n' > CLAUDE.md
""".format(t = name, m = m, note = note))
    return tree_state(e, m, name)

def tree_state(e, m, name = "app"):
    """Everything of the tree's .git folder and its status, as one string: it must not change when the tree is gathered."""
    return guest_git(e, m, "cd %s && git status --porcelain=v2 --branch --show-stash && git stash list && git for-each-ref && git ls-files --stage && (find .git -type f | sort | xargs cat | md5sum 2>/dev/null || find .git -type f | sort | xargs cat | cksum)" % name)["output"]

def gather(e, m, *args, **kw):
    """`wei-agent gossip gather ...` in the machine. A gather asks the plugin three times (the machine's settings, the setup, the composition) through the
    machine's relay, which admits a burst of ten opens and then two a second: scenarios that gather again and again wait a little in between, as a person does."""
    sleep(3)
    return guest_gossip(e, m, "gather", *args, **kw)

def ls_tree(e, m, ref, repo = "work"):
    """The files of a commit that a machine has fetched (a list of paths), or [] when the ref is not there."""
    r = guest_git(e, m, "cd %s && git ls-tree -r --name-only %s 2>/dev/null || true" % (repo, ref))["output"].strip()
    return [l for l in r.split("\n") if l != ""]

def show(e, m, spec, repo = "work"):
    return guest_git(e, m, "cd %s && git show %s" % (repo, spec))["output"].strip()

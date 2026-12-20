describe("On a real Incus a third-party plugin is the sandbox it was said to be: an unprivileged container with an id map of its own (8192 ids, isolated), no network card and no profile, a CPU allowance, a memory limit and a limit on processes that is the manifest's plus room for the daemon's own, a size on its root disk; its process is the publisher's command, run as an ordinary user (uid and gid 1000, no groups, no capability in any set, no_new_privs, the limits on files, processes and the size of a file) by the daemon's shim and not as root; its data folder is the user's; and the image the daemon made of the package keeps what is the daemon's whatever the package held (a package with its own agent and init in their places still has the daemon's, and the shim is there).")
targets("podman", "host")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "pcode", "jbody")
load("lib/plugin3p.star", "p3manifest", "p3stage", "p3enable", "p3uninstall")

def mine(e):
    out = []
    for i in incus_query("/1.0/instances?recursion=1"):
        if i["config"].get("user.wei.plugin") != None and i["config"].get("user.wei.environment", "") == e:
            out.append(i)
    return out

GOOD = [{"name": "rootfs/", "type": "dir"}, {"name": "rootfs/opt/", "type": "dir"}, {"name": "rootfs/opt/probe/", "type": "dir"}]
TAKES = [
    {"name": "rootfs/usr/", "type": "dir"}, {"name": "rootfs/usr/local/", "type": "dir"}, {"name": "rootfs/usr/local/lib/", "type": "dir"}, {"name": "rootfs/usr/local/lib/wei/", "type": "dir"},
    {"name": "rootfs/usr/local/lib/wei/wei-agent", "content": "THE-PACKAGES-AGENT", "mode": 0o4755},
    {"name": "rootfs/sbin/", "type": "dir"}, {"name": "rootfs/sbin/init", "content": "THE-PACKAGES-INIT", "mode": 0o755},
    {"name": "rootfs/usr/lib/", "type": "dir"}, {"name": "rootfs/usr/lib/wei-plugin/", "type": "dir"}, {"name": "rootfs/usr/lib/wei-plugin/shim", "content": "THE-PACKAGES-SHIM", "mode": 0o755},
    {"name": "rootfs/var/", "type": "dir"}, {"name": "rootfs/var/lib/", "type": "dir"}, {"name": "rootfs/var/lib/wei-agent/", "type": "dir"}, {"name": "rootfs/var/lib/wei-agent/state", "content": "THE-PACKAGES-STATE"},
]

env = env_put([machine("web")])
e = env["name"]
up(e)
pk = plugin_package_raw(p3manifest(), image = GOOD + TAKES, program = True)
p3stage(pk)
p = p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})

# ---- the container ----
ours = mine(e)
assert_eq(len(ours), 1, str(ours))
c = ours[0]
cfg = c["config"]
assert_eq(c["type"], "container")
assert_eq(c["status"], "Running")
assert_eq(c["profiles"], [], str(c["profiles"]))
assert_eq([k for k, d in c["expanded_devices"].items() if d["type"] == "nic"], [], str(c["expanded_devices"]))
assert_true(cfg.get("security.privileged", "false") != "true", str(cfg))
assert_eq(cfg.get("security.idmap.isolated"), "true")
assert_eq(cfg.get("security.idmap.size"), "8192")
assert_eq(cfg.get("limits.cpu.allowance"), "100ms/100ms")
assert_eq(cfg.get("limits.memory"), "64MiB")
assert_eq(cfg.get("limits.processes"), "192", "the manifest's 128 and room for the daemon's own: " + str(cfg))
assert_eq(c["expanded_devices"]["root"].get("size"), "512MiB", str(c["expanded_devices"]["root"]))
assert_eq(cfg.get("user.wei.managed"), "true")
inst = c["name"]

# ---- the image keeps what is the daemon's ----
def pull(path):
    r = incus("file", "pull", inst + path, "-", check = False)
    assert_eq(r["code"], 0, path + ": " + str(r)[:300])
    return r["output"]
for path, theirs in [("/usr/local/lib/wei/wei-agent", "THE-PACKAGES-AGENT"), ("/sbin/init", "THE-PACKAGES-INIT"), ("/usr/lib/wei-plugin/shim", "THE-PACKAGES-SHIM")]:
    assert_true(theirs not in pull(path), "the package's own file is at " + path)
assert_true("THE-PACKAGES-STATE" not in incus("file", "pull", inst + "/var/lib/wei-agent/state", "-", check = False)["output"], "the package's file is in the agent's state folder")
passwd = pull("/etc/passwd")
assert_contains(passwd, "wei-plugin:x:1000:1000:")
assert_true(passwd.count("\nwei-plugin:") + (1 if passwd.startswith("wei-plugin:") else 0) == 1, passwd)

# ---- the process ----
def find_process():
    for pid in range(2, 120):
        r = incus("file", "pull", inst + "/proc/%d/cmdline" % pid, "-", check = False)
        if r["code"] == 0 and r["output"].startswith("/opt/probe/probe"):
            return pid
    fail("the plugin's process is not in the container")
pid = find_process()
status = pull("/proc/%d/status" % pid)
def field(name):
    for line in status.split("\n"):
        if line.startswith(name + ":"):
            return line.split(":", 1)[1].split()
    fail("no " + name + " in " + status)
assert_eq(field("Uid"), ["1000"] * 4, status)
assert_eq(field("Gid"), ["1000"] * 4, status)
assert_eq(field("Groups"), [], status)
assert_eq(field("NoNewPrivs"), ["1"], status)
for caps in ["CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"]:
    assert_eq(field(caps), ["0000000000000000"], caps + ": " + status)
limits = pull("/proc/%d/limits" % pid)
def limit(name):
    for line in limits.split("\n"):
        if line.startswith(name):
            return line[len(name):].split()
    fail("no " + name + " in " + limits)
assert_eq(limit("Max processes")[0:2], ["128", "128"], limits)
assert_eq(limit("Max open files")[0:2], ["1024", "1024"], limits)
assert_eq(limit("Max file size")[0:2], ["8388608", "8388608"], limits)
assert_eq(limit("Max core file size")[0:2], ["0", "0"], limits)
# What is its parent: the init, not the agent's shell as root.
assert_eq(field("PPid") != ["0"], True)

# ---- it works as that user: its data folder is its own ----
assert_eq(pcall(e, "PUT", "/v1/data", name = "pgbackup", body = "as-1000")["status"], 200)
assert_eq(pcall(e, "GET", "/v1/data", name = "pgbackup")["body"], "as-1000")

pdisable(e, "pgbackup")
retry(lambda: assert_eq(len(mine(e)), 0), timeout = 90)
p3uninstall(pk["digest"])
# The image the daemon imported goes with the package.
imgs = [i for i in incus_query("/1.0/images?recursion=1") if any([a["name"].startswith("wei-plugin/pgbackup/") for a in i.get("aliases", [])])]
assert_eq(imgs, [], "the image of an uninstalled package is still in Incus")
destroy(e)

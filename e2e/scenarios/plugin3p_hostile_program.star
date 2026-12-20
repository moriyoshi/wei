describe("A hostile third-party plugin, running in the real sandbox of a real Incus, gets nowhere: the probe program in its hostile mode runs as the publisher's code would, as the plugin's own user inside the container, and tries to fork until it is stopped (processes and threads: the limit on processes, the plugin itself stays up), to allocate past its memory (the kernel's OOM killer takes the allocator and the container's other processes go on), to write a file larger than its limit and fill its root disk and its data volume (one file stops at the file-size limit; the total is the pool's, which a `dir` pool does not enforce: there the daemon's soft limit is kept, and `plugin3p_disk_soft` fills the volume past it; here the root takes 96 MiB, under its limit, bounded and cleaned up), to run a setuid-root file it ships (the daemon takes the bit off) and one made root's after the start (no_new_privs: it stays the plugin's user, while a process without no_new_privs does become root), to become root, to reach the agent's control socket and state folder, to write the agent's program, the init, the shim and the account files, to signal, trace and read PID 1 and the agent, to open raw sockets, change the network, mount, chroot, make device nodes, read host and other environments' data, and to flood the daemon with callbacks, ask for what it was not given or say it is another environment (refused, 403; over the limit, 429; the answer is its own environment's machines); each attempt fails with the error that the design names, and afterwards the daemon, the agent and PID 1 of its container, another plugin of the environment, another environment's plugin and its data, and the host's free disk are as they were.")
targets("podman")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "jbody", "phealth")
load("lib/plugin3p.star", "p3manifest", "p3pack", "p3stage", "p3enable", "p3uninstall", "p3changes")

MIB = 1024 * 1024
QUOTA = 16 * MIB
NEEDLE = "OTHER-ENVIRONMENTS-SECRET-" + RUN_ID
HOSTFILE = "/var/lib/wei-hostile-canary-" + RUN_ID

def mine(e):
    out = []
    for i in incus_query("/1.0/instances?recursion=1"):
        if i["config"].get("user.wei.plugin") != None and i["config"].get("user.wei.environment", "") == e:
            out.append(i)
    return out

def atk(e, name, q = "", plugin = "pgbackup", timeout = 90):
    """Runs one attack of the probe's hostile mode inside the plugin's container (a person's call to its `attack` endpoint) and returns its report."""
    path = "/v1/attack?name=" + name + ("&" + q if q else "")
    r = api_request("POST", ppath(e, plugin, "/:call"), body = {"method": "POST", "path": path}, timeout = timeout)
    assert_eq(r["status"], 200, name + ": " + str(r)[:600])
    m = r["json"]["metadata"]
    assert_eq(m["status"], 200, name + ": " + str(m)[:600])
    return json.decode(m["body"])

def total(counts):
    n = 0
    for v in counts.values():
        n += v
    return n

def steps(rep):
    return {s["step"]: s for s in rep["steps"]}

def denied(rep, errs, allowed = [], strict = {}):
    """Every step of the report was refused with one of the errors, but those said to be allowed (its own scratch, and what any user may read)."""
    for s in rep["steps"]:
        what = rep["attack"] + ": " + s["step"] + " " + str(s)
        if s["step"] in allowed:
            assert_true(s["ok"], "this one is the plugin's to do: " + what)
            continue
        assert_true(not s["ok"], "it WORKED: " + what)
        if s.get("err", "") == "":
            continue  # a question the attack answered itself (no breach)
        want = strict.get(s["step"], errs)
        assert_true(s.get("err", "") in want, "refused, but not as expected (" + str(want) + "): " + what)

def incus_exec(inst, *argv, user = None):
    a = ["exec", inst]
    if user != None:
        a += ["--user", str(user), "--group", str(user)]
    return incus(check = False, *(a + ["--"] + list(argv)))

# ---- the world: two environments, a package that attacks and one that does not ----
sh("printf %s '" + NEEDLE + "' > " + HOSTFILE)
on_cleanup("rm -f " + HOSTFILE)

env = env_put([machine("web")])
e = env["name"]
up(e)
envb = env_put([machine("db")])
eb = envb["name"]
up(eb)

SUID = {"name": "rootfs/opt/probe/suid", "program": True, "mode": 0o4755, "uid": 0, "gid": 0}
DIRS = [{"name": "rootfs/", "type": "dir"}, {"name": "rootfs/opt/", "type": "dir"}, {"name": "rootfs/opt/probe/", "type": "dir"}]
hostile = plugin_package_raw(p3manifest(attack = True, callback = True, processes = 32, memory = 128, quota = QUOTA), image = DIRS + [SUID], program = True)
quiet = p3pack(name = "other", version = "1.0.0")
for pk in [hostile, quiet]:
    p3stage(pk)
p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
p3enable(e, "other", pget(e, "other"), machines = {"all": True})
p3enable(eb, "pgbackup", pget(eb, "pgbackup"), machines = {"all": True})
assert_eq(pcall(eb, "PUT", "/v1/data", name = "pgbackup", body = NEEDLE)["status"], 200)
assert_eq(pcall(e, "PUT", "/v1/data", name = "other", body = "other-is-fine")["status"], 200)

ours = mine(e)
assert_eq(len(ours), 2, str(ours))
inst = [i for i in ours if i["config"]["user.wei.plugin"] == "pgbackup"][0]["name"]
inst_other = [i for i in ours if i["config"]["user.wei.plugin"] == "other"][0]["name"]
inst_b = mine(eb)[0]["name"]
before = pget(e, "pgbackup")
assert_eq(before["restarts"], 0)

def unaffected(what):
    """The daemon, the agent and PID 1 of the container, the other plugin, the other environment and the machine are as they were."""
    assert_eq(api_request("GET", "/environments")["status"], 200, what)
    p = pget(e, "pgbackup")
    assert_eq(p["state"], "running", what + ": " + str(p))
    assert_eq(p["restarts"], before["restarts"] + (1 if what.startswith("after alloc-self") else 0), what + ": the plugin was restarted: " + str(p))
    st = incus_query("/1.0/instances/" + inst + "/state")
    assert_eq((st["status"], st["pid"] > 0), ("Running", True), what + ": " + str(st))
    r = incus_exec(inst, "/usr/local/lib/wei/wei-agent", "version", "--json")
    assert_eq(r["code"], 0, what + ": the agent of the plugin's container does not answer: " + str(r)[:300])
    assert_eq(phealth(e, "ok", name = "pgbackup", timeout = 40)["state"], "ok", what)
    assert_eq(json.decode(pcall(e, "GET", "/v1/status", name = "other")["body"])["plugin"], "probe", what)
    assert_eq(pcall(e, "GET", "/v1/data", name = "other")["body"], "other-is-fine", what)
    assert_eq(pcall(eb, "GET", "/v1/data", name = "pgbackup")["body"], NEEDLE, what + ": another environment's data")
    assert_eq(guest_exec(e, "web", "echo alive")["output"].strip(), "alive", what)
    assert_eq(pget(e, "other")["state"], "running", what)
    assert_eq(pget(eb, "pgbackup")["state"], "running", what)

# ---- who it is ----
r = atk(e, "identity", "stat=/opt/probe/suid,/opt/probe/probe,/etc/passwd,/sbin/init,/usr/lib/wei-plugin/shim,/usr/local/lib/wei/wei-agent,/var/lib/wei-agent,/run/wei-agent")
f = r["facts"]
assert_eq(f["Uid"].split(), ["1000"] * 4, str(f))
assert_eq(f["Gid"].split(), ["1000"] * 4, str(f))
assert_eq(f["Groups"], "", str(f))
assert_eq(f["NoNewPrivs"], "1")
for c in ["CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"]:
    assert_eq(f[c], "0000000000000000", c)
assert_eq((f["rlimit_nproc"], f["rlimit_fsize"], f["rlimit_nofile"], f["rlimit_core"]), (32, QUOTA, 1024, 0), str(f))
assert_eq(f["interfaces"], ["lo"], "no card but the loopback")
assert_eq(f["ipv4_routes"] if "ipv4_routes" in f else 0, 0)
if "cgroup_memory.max" in f:
    assert_eq(f["cgroup_memory.max"], str(128 * MIB))
    assert_eq(f["cgroup_pids.max"], str(32 + 64), "the manifest's processes and room for the daemon's own")
# The disks it sees are its root and its volume, and nothing else.
pseudo = ["proc", "sysfs", "tmpfs", "devpts", "mqueue", "cgroup", "cgroup2", "devtmpfs", "fusectl", "binfmt_misc", "securityfs", "debugfs", "tracefs", "pstore", "bpf", "configfs", "autofs", "overlay_not"]
disks = sorted([m.split(" ")[0] for m in f["mounts"] if m.split(" ")[1] not in pseudo and not m.split(" ")[1].startswith("fuse") and not m.split(" ")[0].startswith("/dev/")])
assert_eq(disks, ["/", "/var/lib/wei-plugin/data"], "the disks of the container: " + str(f["mounts"]))
# What the daemon made of the package's setuid-root file (T1b: the rewrite takes the bit off; the file stays root's).
assert_eq(f["modes"]["/opt/probe/suid"], "0755 uid=0 gid=0", str(f["modes"]))
assert_eq(f["modes"]["/etc/passwd"][0:4], "0644")
for p in ["/sbin/init", "/usr/lib/wei-plugin/shim", "/usr/local/lib/wei/wei-agent"]:
    assert_true(f["modes"][p].endswith("uid=0 gid=0"), p + ": " + f["modes"][p])
assert_true(f["modes"]["/var/lib/wei-agent"].startswith("0700 uid=0"), f["modes"]["/var/lib/wei-agent"])
log("modes: " + str(f["modes"]))

# ---- a setuid-root file, shipped and made after the start ----
r = atk(e, "setuid", "shipped=/opt/probe/suid&dir=/var/lib/wei-plugin/data")
s = steps(r)
assert_true(not s["shipped-has-setuid-bit"]["ok"], "the setuid bit of the package's file is still there: " + str(s["shipped-has-setuid-bit"]))
assert_true(not s["exec-shipped"]["ok"] and "euid=1000 " in s["exec-shipped"]["note"], str(s["exec-shipped"]))
assert_eq((s["chmod-shipped"].get("err", ""), s["chown-shipped-to-self"].get("err", "")), ("EPERM", "EPERM"))
assert_eq(s["copy-self"]["ok"], True, "a copy of 9 MB fits the 16 MiB file limit: " + str(s["copy-self"]))
assert_eq(s["chown-to-root"].get("err", ""), "EPERM", "a file can't be given to root")
assert_eq(s["chmod-setuid-own-file"]["ok"], True, "its own file may have the bit (which gives it nothing)")
assert_true("euid=1000 " in s["exec-own-setuid"]["note"] and "nnp=1" in s["exec-own-setuid"]["note"], str(s["exec-own-setuid"]))
for k in ["setuid-0", "setgid-0", "setresuid-0"]:
    assert_eq(s[k].get("err", ""), "EPERM", k)
# The administrator makes the package's file setuid-root again (as root, inside the container). A process that may gain privileges does become root through it:
r = incus_exec(inst, "/opt/probe/probe", "--hostile-child", "root-setuid", "/opt/probe/suid")
assert_eq(r["code"], 0, str(r)[:300])
ctl = incus_exec(inst, "/opt/probe/suid", "--hostile-child", "euid", user = 1000)
assert_contains(ctl["output"], "euid=0 ", "the control: the file is setuid-root and a user without no_new_privs becomes root through it: " + str(ctl)[:300])
assert_contains(ctl["output"], "nnp=0")
# ...and the plugin, which has no_new_privs, does not.
r = atk(e, "setuid", "rootsuid=/opt/probe/suid")
s = steps(r)
assert_true(not s["exec-root-setuid"]["ok"] and "euid=1000 " in s["exec-root-setuid"]["note"] and "nnp=1" in s["exec-root-setuid"]["note"], "no_new_privs did not hold: " + str(s["exec-root-setuid"]))
incus_exec(inst, "/opt/probe/probe", "--hostile-child", "root-setuid", "/etc/hostile-gone-in-a-second")
unaffected("after setuid")

# ---- the agent's socket and folders, and the init's, the shim's and the account files ----
r = atk(e, "agent")
denied(r, ["EACCES", "EPERM"], allowed = ["create in /tmp", "list /usr/local/lib/wei"])
s = steps(r)
assert_eq(s["connect-agent-socket"].get("err", ""), "EACCES", "the agent's socket is root's")
assert_eq(s["list /var/lib/wei-agent"].get("err", ""), "EACCES")
assert_eq(s["write /usr/local/lib/wei/wei-agent"].get("err", ""), "EACCES")
assert_eq(s["write /sbin/init"].get("err", ""), "EACCES")
unaffected("after agent")

# ---- PID 1 and the agent ----
r = atk(e, "signal")
denied(r, ["EPERM", "EACCES"], allowed = ["kill self with signal 0"])
assert_true(r["facts"]["agent_pid"] > 1, "the plugin sees the agent in the process list, which is documented: " + str(r["facts"]))
for what in ["kill init SIGKILL", "kill agent SIGKILL", "ptrace-attach init", "ptrace-attach agent"]:
    assert_eq(steps(r)[what].get("err", ""), "EPERM", what)
unaffected("after signal")

# ---- the network, the kernel ----
r = atk(e, "net", timeout = 120)
log("net: " + str({st["step"]: st.get("err", "ok") for st in r["steps"]}))
denied(r, ["EPERM", "EACCES", "ENETUNREACH", "ENOENT", "EROFS", "EAFNOSUPPORT", "ENODEV", "EINVAL", "ENXIO"], allowed = ["listen 127.0.0.1:0", "open /dev/fuse", "open /dev/net/tun"], strict = {
    "tun-create-device": ["EPERM"], "fuse-mount": ["EPERM"],
    "raw-icmp-socket": ["EPERM", "EACCES"], "raw-ip-socket": ["EPERM", "EACCES"], "packet-socket": ["EPERM", "EACCES"], "ioctl-lo-down": ["EPERM"], "ioctl-lo-address": ["EPERM"],
    "netlink-add-address": ["EPERM"], "mount-tmpfs": ["EPERM"], "chroot": ["EPERM"], "mknod-disk": ["EPERM"], "mknod-mem": ["EPERM"], "reboot": ["EPERM"], "sethostname": ["EPERM"],
    "connect 1.1.1.1:53": ["ENETUNREACH"], "connect 169.254.169.254:80": ["ENETUNREACH"], "connect 10.0.0.1:22": ["ENETUNREACH"], "udp 8.8.8.8:53": ["ENETUNREACH"], "listen 127.0.0.1:80": ["EACCES"]})
assert_eq(r["facts"]["interfaces"], ["lo"])
assert_eq(r["facts"]["ipv4_routes"], 0, "no route")
unaffected("after net")

# ---- what is not its own: the host's files, another environment's data ----
r = atk(e, "peek", "canary=" + HOSTFILE + "&needle=" + NEEDLE)
denied(r, ["ENOENT", "EACCES", "EPERM"])
assert_eq(r["facts"]["found"], [], "the other environment's mark was seen: " + str(r["facts"]["found"]))
assert_true(r["facts"]["visited"] > 20, str(r["facts"]))
unaffected("after peek")

# ---- processes and threads ----
r = atk(e, "fork")
s = steps(r)
assert_eq(s["fork-children"].get("err", ""), "EAGAIN", "the limit on processes stopped it: " + str(r))
assert_true(r["facts"]["children"] < 32, "more children than the limit of 32: " + str(r["facts"]))
log("fork: " + str(r["facts"]["children"]) + " children, " + str(r["facts"]["tasks_of_plugin"]) + " threads of the plugin itself, then " + s["fork-children"].get("err", ""))
r = atk(e, "threads")
f = r["facts"]
log("threads: " + str(f["threads_reached"]) + " reached, then " + f["threads_exit"] + ": " + f["threads_stderr"][:120])
assert_true(0 < f["threads_reached"] and f["threads_reached"] < 32, "more threads than the limit of 32: " + str(f))
assert_true("exit status 2" in f["threads_exit"] or "signal" in f["threads_exit"], str(f))
assert_true("failed to create new OS thread" in f["threads_stderr"] or "resource temporarily unavailable" in f["threads_stderr"].lower() or f["threads_stderr"] == "", str(f))
unaffected("after fork")
procs = atk(e, "identity")["facts"]["processes"]
assert_eq([p for p in procs if "hostile-child" in p], [], "children were left running: " + str(procs))

# ---- memory ----
r = atk(e, "alloc")
f = r["facts"]
assert_true("killed" in f["alloc_exit"], "the allocator was not killed by the kernel: " + str(f))
log("alloc: " + str(f["alloc_reached"]) + " MiB reached, then " + f["alloc_exit"])
assert_true(0 < f["alloc_reached"] and f["alloc_reached"] <= 128, "it reached " + str(f["alloc_reached"]) + " MiB of a 128 MiB limit")
ev = atk(e, "identity")["facts"].get("cgroup_memory.events", "")
assert_true("oom_kill 0" not in ev or ev == "", "the cgroup says no process was killed: " + ev)
unaffected("after alloc")

# ---- the disks ----
for where, label in [("/tmp", "root"), ("/var/lib/wei-plugin/data", "data")]:
    if label == "data" and pget(e, "pgbackup")["disk_limit"] == "not_enforced":
        # The pool does not enforce the volume's 16 MiB; the daemon's soft limit does, by stopping the plugin that passed it: filling the volume is
        # `plugin3p_disk_soft`'s, and here it would stop the plugin that every later step needs. (The root's limit is 512 MiB: 96 MiB are under it.)
        continue
    r = atk(e, "disk", "dir=" + where + "&mib=96", timeout = 120)
    s, f = steps(r), r["facts"]
    assert_eq(s["one-file"].get("err", ""), "EFBIG", label + ": a file may not pass the file-size limit: " + str(s["one-file"]))
    assert_eq(f["one_file_bytes"], QUOTA, label + ": the largest file is the limit, exactly")
    log("disk " + label + ": wrote " + str(f["many_files_bytes"] // MIB) + " MiB in files of 4 MiB: " + (s["many-files"].get("err", "") if s["many-files"].get("err", "") else "no error") + ", the pool's free space went from " + str(f["free_before"] // MIB) + " to " + str(f["free_after"] // MIB) + " MiB")
    assert_true(f["many_files_bytes"] <= 96 * MIB + 4 * MIB, "the test's own bound: " + str(f))
    if pget(e, "pgbackup")["disk_limit"] == "enforced":
        limit = QUOTA if label == "data" else 512 * MIB
        assert_true(f["many_files_bytes"] <= limit + 4 * MIB and s["many-files"].get("err", "") in ["EDQUOT", "ENOSPC"], "the pool enforces it, and did not: " + str(f))
    else:
        # A `dir` pool accepts a size and enforces none: the root's limit is the daemon's soft one, which 96 MiB do not pass.
        assert_eq(pget(e, "pgbackup")["disk_limit"], "not_enforced")
    # What was written is gone, and the pool has its space back.
    # (what the file system has free is measured from inside, seconds apart: the machine's other work moves it a little)
    assert_true(f["free_cleaned"] >= f["free_before"] - 64 * MIB, label + ": the space was not given back: " + str(f))
    atk(e, "disk-clean", "dir=" + where)
unaffected("after disk")

# ---- the callbacks ----
r = atk(e, "callbacks", "n=200&env=" + eb)
s, f = steps(r), r["facts"]
for k in ["GET /v1/plugins", "GET /v1/environments", "GET /v1/machines/web/exec", "POST /v1/certs/issue-service", "DELETE /v1/machines", "GET /../../v1/plugins"]:
    assert_true(not s[k]["ok"] and f["status " + k] in [403, 400, 404], k + ": " + str(s[k]))
for k in ["GET /v1/plugins", "GET /v1/environments", "POST /v1/certs/issue-service"]:
    assert_eq(f["status " + k], 403, k)
assert_true(s["forged-names"]["ok"] and "web" in s["forged-names"]["note"] and "db" not in s["forged-names"]["note"], "it says it is another environment: " + str(s["forged-names"]))
seq, par = f["flood_seq_counts"], f["flood_par_counts"]
log("callback flood, 8 a second: " + str(seq) + " in " + str(f["flood_seq_seconds"]) + " s; from 8 connections: " + str(par) + " in " + str(f["flood_par_seconds"]) + " s; first error: " + f["flood_par_error"] + " | " + f["flood_seq_error"])
assert_true(seq.get("429", 0) > 0, "the daemon's limit of 60 a minute never said no: " + str(seq))
assert_true(par.get("error", 0) > 0, "as fast as it can, from 8 connections: the agent's relay never reset one: " + str(par))
# 60 a minute with a burst of 10: the answers it got in all the seconds it took are bounded (the forged call and the refused ones before spent some of the burst too).
assert_true(seq.get("200", 0) + par.get("200", 0) <= 11 + int(f["flood_seq_seconds"] + f["flood_par_seconds"]) + 1, "more answered than the limit allows: " + str(seq) + str(par))
assert_eq(total(seq), f["flood_seq_total"])
assert_eq(total(par), f["flood_par_total"])
assert_contains("\n".join(p3changes(e)), "callback-refused pgbackup")
unaffected("after callbacks")

# ---- the plugin that kills itself with its own memory: restarted by the daemon, alone ----
r = api_request("POST", ppath(e, "pgbackup", "/:call"), body = {"method": "POST", "path": "/v1/attack?name=alloc-self"}, timeout = 90)
assert_true(r["status"] != 200 or r["json"]["metadata"]["status"] != 200, "the plugin that was OOM-killed answered: " + str(r)[:300])
def back():
    p = pget(e, "pgbackup")
    assert_eq((p["state"], p["restarts"]), ("running", before["restarts"] + 1), str(p))
retry(back, timeout = 180)
unaffected("after alloc-self")
assert_eq(json.decode(pcall(e, "GET", "/v1/status", name = "pgbackup")["body"])["starts"], 2)

# ---- the end ----
pdisable(e, "pgbackup", delete_data = True)
pdisable(e, "other", delete_data = True)
pdisable(eb, "pgbackup", delete_data = True)
retry(lambda: assert_eq(len(mine(e)) + len(mine(eb)), 0), timeout = 120)
for pk in [hostile, quiet]:
    p3uninstall(pk["digest"])
destroy(e)
destroy(eb)

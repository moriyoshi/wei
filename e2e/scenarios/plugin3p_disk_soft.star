describe("On a storage pool that can't enforce a disk limit (a `dir` pool), the limit of a third-party plugin is soft and the daemon keeps it: it counts what the plugin's root and volume hold on the computer (lstat only, no link followed, no mount crossed, each inode once) and watches the folders for changes. A hostile plugin that fills its volume past its limit (a program in its own container, writing as the plugin's user) is stopped within a bounded time, in the state error, 'over its disk limit' and by how much, its container stopped and its data kept (the files are still in the volume, the data is deleted only by the person); the plugin's status says what was counted and when, what the count cost, the guess, how it is watched and the limit; the command line says it too. A plugin under its limit is not touched, though it writes a lot, links in its volume to a folder and a file of the host (the canary, 24 MiB behind links: bigger than the limit of the plugin if it were counted) are not followed (the canary is as it was, and is not counted), and another program on the computer filling the disk (the pool's use grows by far more than the plugin's whole limit) brings a count forward, which finds the plugin under its limit, and stops nothing. Turning the stopped plugin on again while it is over stops it again; once there is room it runs.")
targets("fake", "podman")
requires("daemon-control", "egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall")
load("lib/plugin3p.star", "p3manifest", "p3pack", "p3stage", "p3enable", "p3uninstall", "p3changes")

MIB = 1024 * 1024
FAKE = TARGET == "fake"
BASE = temp_dir("soft-limit") if FAKE else "/var/lib"
HOSTDIR = BASE + "/wei-soft-canary-" + RUN_ID
FILL = BASE + "/wei-soft-fill-" + RUN_ID
DATA = "/var/lib/wei-plugin/data"
BOUND = 45  # seconds: how long a plugin may go on after it passed its limit (the guess is read every 2 s, a count is brought forward by it)

sh("rm -rf " + HOSTDIR + " " + FILL + " && mkdir -p " + HOSTDIR + "/sub && head -c 25165824 /dev/zero > " + HOSTDIR + "/big.bin && echo deeper > " + HOSTDIR + "/sub/deep.txt && echo canary > " + HOSTDIR + ".file")
on_cleanup("rm -rf " + HOSTDIR + " " + HOSTDIR + ".file " + FILL)

def canary():
    return sh("find " + HOSTDIR + " " + HOSTDIR + ".file -print0 | sort -z | xargs -0 stat -c '%n %u:%g %a %s %Y %Z %F'; find " + HOSTDIR + " " + HOSTDIR + ".file -type f -print0 | sort -z | xargs -0 sha256sum")["output"]

CANARY = canary()

def atk(e, plugin, name, q = "", timeout = 120):
    path = "/v1/attack?name=" + name + ("&" + q if q else "")
    r = api_request("POST", ppath(e, plugin, "/:call"), body = {"method": "POST", "path": path}, timeout = timeout)
    assert_eq(r["status"], 200, name + ": " + str(r)[:600])
    m = r["json"]["metadata"]
    assert_eq(m["status"], 200, name + ": " + str(m)[:600])
    return json.decode(m["body"])

def iq(path):
    """What the Incus of the podman target says (its own client, on the host of the target: this scenario does not need the harness's incus builtins, which the fake target has none of)."""
    return json.decode(sh("incus query '" + path + "'")["output"])

def mine(e):
    out = []
    for i in iq("/1.0/instances?recursion=1"):
        if i["config"].get("user.wei.plugin") != None and i["config"].get("user.wei.environment", "") == e:
            out.append(i)
    return out

def running_containers(e, plugin):
    return [i["name"] for i in mine(e) if i["config"]["user.wei.plugin"] == plugin and i["status"] == "Running"]

def volume_dir(e, p):
    """Where the plugin's volume is on the computer: the fake target's own folder, or the `dir` pool's folder of the custom volume."""
    if FAKE:
        f = retry(lambda: fake_plugin_folders(e, p["name"]), timeout = 30)
        assert_eq(len(f["volumes"]), 1, str(f))  # (each plugin here has the one volume, named by the daemon for the environment)
        return list(f["volumes"].values())[0]
    for pool in iq("/1.0/storage-pools"):
        pn = pool.split("/")[-1]
        for v in iq("/1.0/storage-pools/%s/volumes/custom?recursion=1" % pn):
            if v["config"].get("user.wei.environment") == e and v["config"].get("user.wei.volume") == p["data_volume"]:  # (Incus's name for it has the environment's and a hash)
                return iq("/1.0/storage-pools/" + pn)["config"]["source"] + "/custom/default_" + v["name"]
    seen = []
    for pool in iq("/1.0/storage-pools"):
        pn = pool.split("/")[-1]
        for v in iq("/1.0/storage-pools/%s/volumes/custom?recursion=1" % pn):
            seen.append(pn + ":" + v["name"] + ":" + str(v["config"]))
    fail("no volume " + p["data_volume"] + " of " + e + ": " + str(seen))

def fill_volume(e, name, total, vdir):
    """The plugin writes about `total` MiB in files of its volume (a real Incus: the probe program in the plugin's container, as the plugin's user, which writes one file of up to 40 MiB
    and then `mib` more; the fake target: this scenario, as the host). The plugin may be stopped while it writes, so the answer of a call that was cut is not looked at."""
    if FAKE:
        sh("mkdir -p " + vdir + "/fill && i=0; while [ $i -lt " + str(total) + " ]; do head -c 1048576 /dev/zero > " + vdir + "/fill/f$i; i=$((i+1)); done; sync")
        return
    api_request("POST", ppath(e, name, "/:call"), body = {"method": "POST", "path": "/v1/attack?name=disk&dir=" + DATA + "&keep=1&mib=" + str(max(1, total - 40))}, timeout = 120)

def link_to_the_host(e, name, vdir):
    if FAKE:
        sh("ln -s " + HOSTDIR + " " + vdir + "/to-host-dir && ln -s " + HOSTDIR + ".file " + vdir + "/to-host-file && ln -s / " + vdir + "/to-root && ln -s loop " + vdir + "/loop && ln -s .. " + vdir + "/parent")
        return
    r = atk(e, name, "symlinks", "dir=" + DATA + "&target=" + HOSTDIR + "&hostfile=" + HOSTDIR + ".file")
    for s in r["steps"]:
        if s["step"].startswith("symlink "):
            assert_true(s["ok"], "a link in its own volume is the plugin's to make: " + str(s))

def disk_of(e, name):
    return pget(e, name).get("disk")

def counted(e, name, n):
    d = disk_of(e, name)
    assert_true(d != None and d["counts"] >= n, "waiting for count " + str(n) + ": " + str(d))
    return d

env = env_put([machine("web")])
e = env["name"]
up(e)

# The plugin that will be hostile has a small volume (16 MiB: RLIMIT_FSIZE is the same), the other a bigger one (64 MiB) that it fills only to 48.
hostile = p3pack(name = "pgbackup", attack = True, quota = 16 * MIB)
modest = p3pack(name = "modest", attack = True, quota = 64 * MIB)
for pk in [hostile, modest]:
    p3stage(pk)
p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
p3enable(e, "modest", pget(e, "modest"), machines = {"all": True})
hp, mp = pget(e, "pgbackup"), pget(e, "modest")
assert_eq(hp["disk_limit"], "not_enforced", "this scenario is about a pool that can't enforce a limit: " + str(hp["disk_limit"]))

# ---- the status of a plugin that has just started: counted at once, watched, with each folder against its limit ----
d = retry(lambda: counted(e, "pgbackup", 1), timeout = 60)
assert_eq(d["watch"], "watching", str(d))
assert_eq([f["name"] for f in d["folders"]], ["root", "data"], str(d))
assert_eq([f["limit_bytes"] for f in d["folders"]], [512 * MIB, 16 * MIB], str(d))
assert_eq(d["limit_bytes"], 528 * MIB)
log("the first count: " + str(d))
assert_true(d["watches"] >= 2 and "over" not in d and d["used_bytes"] < 256 * MIB and "counted_at" in d and d.get("count_ms", 0) < 5000, str(d))  # (a later count reads only what changed: `full` and `dirs` are of the last one)
assert_true(d["guess_bytes"] >= d["used_bytes"], str(d))
cmd = cli("plugin", "status", "pgbackup", "--env", e)["output"]
assert_contains(cmd, "the limit is soft: the daemon counts, the pool does not enforce it")
assert_contains(cmd, "watching changes")
log("a plugin that just started: " + str(d["used_bytes"]) + " bytes of " + str(d["limit_bytes"]) + ", counted in " + str(d.get("count_ms", 0)) + " ms, " + str(d["dirs"]) + " directories, " + str(d["watches"]) + " watches")

# ---- a plugin that stays under its limit: a lot of writing, links to the host's canary, and another program filling the disk ----
mdir = volume_dir(e, mp)
link_to_the_host(e, "modest", mdir)
n0 = disk_of(e, "modest")["counts"]
fill_volume(e, "modest", 56, mdir)
# Another program fills the disk (the pool's use grows by 192 MiB, three times the plugin's whole limit): the guess asks for counts, the counts find the plugin under its limit.
if FAKE:
    # The other program's file is on the file system of the fake's folders, wherever that is.
    FILL = retry(lambda: fake_plugin_folders(e, "modest")["root"], timeout = 30).rsplit("/", 3)[0] + "/somebody-else-" + RUN_ID
    on_cleanup("rm -f " + FILL)
else:
    pool_src = iq("/1.0/storage-pools/" + iq("/1.0/profiles/default")["devices"]["root"]["pool"])["config"]["source"]
    # Next to the pool's folder, not in it (Incus's folder is Incus's); in it only when the pool is a file system of its own, which has no "next to".
    FILL = pool_src.rstrip("/").rsplit("/", 1)[0] + "/wei-soft-fill-" + RUN_ID
    if sh("stat -c %d " + FILL.rsplit("/", 1)[0])["output"].strip() != sh("stat -c %d " + pool_src)["output"].strip():
        FILL = pool_src.rstrip("/") + "/wei-soft-fill-" + RUN_ID
    on_cleanup("rm -f " + FILL)
    log("the other program writes " + FILL + " (the pool is " + pool_src + ")")
sh("head -c 201326592 /dev/zero > " + FILL + " && sync")
d = retry(lambda: counted(e, "modest", n0 + 2), timeout = 90)
log("modest: " + str(d["used_bytes"] // MIB) + " MiB of its volume's " + str(d["folders"][1]["limit_bytes"] // MIB) + " counted at " + str(d["counted_at"]) + ", the guess " + str(d["guess_bytes"] // MIB) + " MiB (the pool grew by 192 MiB meanwhile)")
assert_eq(pget(e, "modest")["state"], "running", "a plugin under its limit was stopped: " + str(d))
assert_true(40 * MIB <= d["folders"][1]["used_bytes"] and d["folders"][1]["used_bytes"] < 64 * MIB, "the volume holds the 56 MiB it was given and nothing of what the links point at (the canary has 24 MiB behind them): " + str(d))
assert_true("over" not in d, str(d))
assert_eq(canary(), CANARY, "the host's canary changed")
sh("rm -f " + FILL)
assert_eq(pget(e, "modest")["state"], "running")

# ---- a plugin that fills its volume past its limit is stopped, in a bounded time, with its data ----
hdir = volume_dir(e, hp)
link_to_the_host(e, "pgbackup", hdir)
n1 = disk_of(e, "pgbackup")["counts"]
t0 = now()
fill_volume(e, "pgbackup", 96, hdir)
# (the stop may come while the plugin is still writing; the attack's own answer is then an error of its own, which is not what is looked at)

def stopped():
    p = pget(e, "pgbackup")
    assert_eq(p["state"], "error", "it is " + p["state"] + ": " + str(p.get("disk")))
    return p

p = retry(stopped, timeout = BOUND, every = 1)
took = now() - t0
log("the plugin that filled its volume was stopped after " + str(took) + " s: " + p["reason"])
assert_contains(p["reason"], "over its disk limit")
assert_contains(p["reason"], "data")
assert_contains(p["reason"], "its data kept")
o = p["disk"]["over"]
assert_eq(o["folder"], "data")
assert_eq(o["limit_bytes"], 16 * MIB)
assert_true(o["over_bytes"] > 0 and o["used_bytes"] == o["limit_bytes"] + o["over_bytes"], str(o))
assert_true(took < BOUND, "stopped after " + str(took) + " s")
assert_true(p["disk"]["folders"][1]["used_bytes"] > 16 * MIB, str(p["disk"]))
if not FAKE:
    retry(lambda: assert_eq(running_containers(e, "pgbackup"), []), timeout = 90)
# The data is kept: the files are in the volume, which is still the environment's, and the canary is untouched.
files = int(sh("find " + hdir + "/ -type f | wc -l")["output"].strip())
assert_true(files >= 1, "the data of a stopped plugin: " + str(files) + " files")
assert_true(int(sh("du -sk " + hdir + "/ | cut -f1")["output"].strip()) * 1024 > 16 * MIB, "the data of the plugin is not in its volume")
assert_eq(api_request("GET", "/environments/" + e + "/volumes/" + hp["data_volume"])["status"], 200, "the volume of a stopped plugin is still there")
assert_eq(canary(), CANARY, "the canary changed")
assert_contains("\n".join(p3changes(e)), "over-disk-limit pgbackup")
cmd = cli("plugin", "status", "pgbackup", "--env", e)["output"]
assert_contains(cmd, "over its limit: data holds")
assert_contains(cmd, "over its disk limit")
# The other plugin of the environment is not touched, and the machine runs.
assert_eq(pget(e, "modest")["state"], "running")
# It stays stopped.
sleep(5)
assert_eq(pget(e, "pgbackup")["state"], "error")

# ---- turned on again while there is no room: stopped again; once there is room it runs ----
def turn_on():
    r = api_request("PUT", ppath(e, "pgbackup"), body = {"enabled": True, "accept": hp["manifest"]["hash"], "package": hp["source"]["digest"], "machines": {"all": True}})
    assert_eq(r["status"], 200, str(r)[:300])
turn_on()
retry(lambda: assert_eq(pget(e, "pgbackup")["state"], "error"), timeout = BOUND + 90, every = 1)
assert_contains(pget(e, "pgbackup")["reason"], "over its disk limit")
sh("find " + hdir + " -mindepth 1 -type f -delete")
turn_on()
pwait(e, "pgbackup", "running", 180)
retry(lambda: counted(e, "pgbackup", 1), timeout = 60)
sleep(5)
p = pget(e, "pgbackup")
assert_eq(p["state"], "running", str(p.get("reason")))
assert_true("over" not in p["disk"], str(p["disk"]))
assert_eq(canary(), CANARY, "the canary changed")

# ---- off, the data goes with it when the person says so ----
pdisable(e, "pgbackup", delete_data = True)
pdisable(e, "modest", delete_data = True)
assert_eq(pget(e, "pgbackup").get("disk"), None)
assert_eq(canary(), CANARY, "the canary changed")
p3uninstall(hostile["digest"])
p3uninstall(modest["digest"])

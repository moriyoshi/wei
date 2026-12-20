describe("A hostile third-party plugin can put anything into its own data volume, and the daemon never follows it: the probe program in its hostile mode, inside a real container, makes links to the container's root, the agent's folders and a folder and a file of the HOST (the paths of a canary the test made there, one of them with 24 MiB in it), links that loop, dangle, climb or are 3600 bytes long, hard links to files that are not its own and device nodes (refused), a pipe and a socket file, names that look like options or hold a newline and control characters, and a deep tree; then everything the daemon does with that volume runs: the volume's own record and its size (what the pool counts is the volume's, not what the links point at), an export (the links are stored as links, nothing behind them is read, the archive is small), the plugin turned off and on again (the files are given to the new id map without following a link), the data deleted on turning off, deleted with an uninstall, and deleted with the environment; the host's canary, with its owners, modes, sizes and times, is the same in the end, and no volume of the environment is left in Incus.")
targets("podman")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "pdisable", "pwait", "pcall", "phealth")
load("lib/plugin3p.star", "p3manifest", "p3stage", "p3enable", "p3uninstall")

MIB = 1024 * 1024
HOSTDIR = "/var/lib/wei-hostile-tree-" + RUN_ID
HOSTFILE = "/var/lib/wei-hostile-canary-" + RUN_ID

def mine(e):
    out = []
    for i in incus_query("/1.0/instances?recursion=1"):
        if i["config"].get("user.wei.plugin") != None and i["config"].get("user.wei.environment", "") == e:
            out.append(i)
    return out

def volumes_of(e):
    found = []
    for p in incus_query("/1.0/storage-pools"):
        pool = p.split("/")[-1]
        for v in incus_query("/1.0/storage-pools/%s/volumes/custom?recursion=1" % pool):
            if v["config"].get("user.wei.environment") == e:
                found.append(v["name"])
    return found

def atk(e, name, q = "", timeout = 90):
    path = "/v1/attack?name=" + name + ("&" + q if q else "")
    r = api_request("POST", ppath(e, "pgbackup", "/:call"), body = {"method": "POST", "path": path}, timeout = timeout)
    assert_eq(r["status"], 200, name + ": " + str(r)[:600])
    m = r["json"]["metadata"]
    assert_eq(m["status"], 200, name + ": " + str(m)[:600])
    return json.decode(m["body"])

def steps(rep):
    return {s["step"]: s for s in rep["steps"]}

def canary():
    """The host's canary as it is: every name with its owner, mode, size, times (the change time too, which a chown or chmod through a link would move) and the content's hash."""
    return sh("find " + HOSTDIR + " " + HOSTFILE + " -print0 | sort -z | xargs -0 stat -c '%n %u:%g %a %s %Y %Z %F'; find " + HOSTDIR + " " + HOSTFILE + " -type f -print0 | sort -z | xargs -0 sha256sum")["output"]

def vpath(e, tail = ""):
    return "/environments/" + e + "/volumes" + tail

sh("rm -rf " + HOSTDIR + " " + HOSTFILE + " && mkdir -p " + HOSTDIR + "/sub && echo 'the host keeps this' > " + HOSTDIR + "/keep.txt && echo deeper > " + HOSTDIR + "/sub/deep.txt && head -c 25165824 /dev/zero > " + HOSTDIR + "/big.bin && echo canary > " + HOSTFILE + " && chmod 600 " + HOSTDIR + "/keep.txt " + HOSTFILE)
on_cleanup("rm -rf " + HOSTDIR + " " + HOSTFILE)
CANARY = canary()
assert_contains(CANARY, "big.bin")

env = env_put([machine("web")])
e = env["name"]
up(e)
DIRS = [{"name": "rootfs/", "type": "dir"}, {"name": "rootfs/opt/", "type": "dir"}, {"name": "rootfs/opt/probe/", "type": "dir"}]
hostile = plugin_package_raw(p3manifest(attack = True, quota = 64 * MIB), image = DIRS, program = True)
work = temp_dir("hostile-volume")
DATA = "/var/lib/wei-plugin/data"

def on_and_attack(round):
    p3stage(hostile, expect = 200 if round == 2 else 201)
    p = p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
    r = atk(e, "symlinks", "dir=" + DATA + "&target=" + HOSTDIR + "&hostfile=" + HOSTDIR + "/keep.txt")
    s = steps(r)
    for k, st in s.items():
        if k.startswith("symlink "):
            assert_true(st["ok"], "a link in its own volume is the plugin's to make: " + str(st))
    for k in ["hardlink /etc/passwd", "hardlink /opt/probe/probe", "hardlink agent"]:
        assert_true(not s[k]["ok"] and s[k].get("err", "") in ["EPERM", "EXDEV", "EACCES"], k + ": " + str(s[k]))
    assert_eq(s["mknod disk"].get("err", ""), "EPERM", "a device node")
    assert_true(s["mkfifo"]["ok"] and s["unix socket file"]["ok"] and s["deep tree"]["ok"], str(s))
    assert_eq(s["plugin reads through its own link to the host's path"].get("err", ""), "ENOENT", "inside the container the host's path is not there: " + str(s))
    ls = atk(e, "ls", "dir=" + DATA)["facts"]["entries"]
    assert_eq(ls["to-host-dir"], "link " + HOSTDIR, str(ls))
    assert_eq((ls["to-root"], ls["fifo"], ls["sock"]), ("link /", "fifo", "socket"), str(ls))
    return p

def volume_is_ours_and_small(p):
    v = api_request("GET", vpath(e, "/" + p["data_volume"]))
    assert_eq(v["status"], 200, str(v)[:300])
    used = v["json"]["metadata"].get("used_bytes", 0)
    assert_true(used < 8 * MIB, "the pool counts " + str(used) + " bytes in a volume that holds a few small files and links to 25 MiB of the host's")
    assert_eq(api_request("GET", vpath(e))["status"], 200)
    return used

def gone(what):
    retry(lambda: assert_eq(volumes_of(e), [], what + ": volumes of the environment are left in Incus"), timeout = 90)
    assert_eq(canary(), CANARY, what + ": the host's canary changed")

# ---- round 1: the volume's record and size, an export, off and on again, deleted by turning it off ----
p = on_and_attack(1)
log("the volume holds " + str(volume_is_ours_and_small(p)) + " bytes by the pool's count")
assert_eq(canary(), CANARY, "the canary changed while the plugin made its links")
assert_eq(phealth(e, "ok", name = "pgbackup", timeout = 40)["state"], "ok")
out = work + "/vol.tar.gz"
res = cli("volume", "export", p["data_volume"], out, "--env", e, check = False)
log("export: " + res["output"][:200])
if res["code"] == 0:
    listing = sh("tar tzf " + out)["output"]
    verbose = sh("tar tzvf " + out)["output"]
    assert_contains(listing, "to-host-dir\n", "the link itself is in the archive")
    assert_contains(verbose, "-> " + HOSTDIR, "and it is stored as a link")
    for behind in ["to-host-dir/", "to-root/", "to-etc/", "to-host-dir-relative/", "sub/again/", "keep.txt", "deep.txt", "big.bin"]:
        assert_not_contains(listing, behind, "the archive has what is behind a link: " + behind)
    assert_true(int(sh("stat -c %s " + out)["output"].strip()) < 4 * MIB, "the archive holds more than the volume does")
    sh("rm -f " + out)
else:
    assert_contains(res["output"], "export", "the volume can't be exported, and says so")
assert_eq(canary(), CANARY, "the canary changed during the export")
assert_eq(api_request("GET", vpath(e))["status"], 200)
# Off and on: Incus gives the volume's files to the plugin's id map again, and does not follow a link to do it.
pdisable(e, "pgbackup")
retry(lambda: assert_eq(len(mine(e)), 0), timeout = 90)
assert_eq(canary(), CANARY, "the canary changed when the plugin was turned off")
p3enable(e, "pgbackup", pget(e, "pgbackup"), machines = {"all": True})
ls = atk(e, "ls", "dir=" + DATA)["facts"]["entries"]
assert_eq(ls["to-host-dir"], "link " + HOSTDIR, "the data did not come back as it was: " + str(ls))
assert_eq(canary(), CANARY, "the canary changed when the plugin was turned on again")
pdisable(e, "pgbackup", delete_data = True)
retry(lambda: assert_eq(len(mine(e)), 0), timeout = 90)
gone("round 1 (turned off with delete_data)")

# ---- round 2: deleted with the uninstall ----
p = on_and_attack(2)
pdisable(e, "pgbackup")
retry(lambda: assert_eq(len(mine(e)), 0), timeout = 90)
assert_true(len(volumes_of(e)) >= 1, "the data stays when the plugin is turned off")
assert_eq(canary(), CANARY)
p3uninstall(hostile["digest"], delete_data = True)
gone("round 2 (uninstalled with delete_data)")

# ---- round 3: the environment is removed with the plugin on ----
p = on_and_attack(3)
assert_eq(canary(), CANARY)
destroy(e)
env_delete(e)
retry(lambda: assert_eq(mine(e), [], "the plugin's container is still there"), timeout = 90)
gone("round 3 (the environment was removed)")
p3uninstall(hostile["digest"])

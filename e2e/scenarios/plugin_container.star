describe("On a real Incus a plugin is a container we made and nothing else: no network card (its expanded devices have none, and no profile adds one), no profile, a disk for the data volume of the environment (an Incus custom volume that carries our mark) and our own marks in its config, and it is never one of the environment's machines; its data is really in that volume (a file the plugin wrote is in the container, and survives the container being removed and made again); it stops after the last machine halts and is removed with the environment, whose volume goes with it (never kept); a daemon that restarts finds the container running and uses it as it is, without starting the plugin again.")
targets("podman", "host")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")

def mine(e):
    """The plugin containers of the environment, as Incus has them."""
    out = []
    for i in incus_query("/1.0/instances?recursion=1"):
        if i["config"].get("user.wei.plugin") != None and i["config"].get("user.wei.environment", "") == e:
            out.append(i)
    return out

def custom(e):
    found = []
    for p in incus_query("/1.0/storage-pools"):
        for v in incus_query("/1.0/storage-pools/%s/volumes/custom?recursion=1" % p.split("/")[-1]):
            if v["config"].get("user.wei.environment") == e:
                found.append(v)
    return found

env = env_put([machine("web")])
e = env["name"]
up(e)
penable(e)

# ---- what it is ----
ours = mine(e)
assert_eq(len(ours), 1, str(ours))
c = ours[0]
assert_eq(c["type"], "container")
assert_eq(c["status"], "Running")
assert_eq(c["profiles"], [], "no profile: " + str(c["profiles"]))
assert_eq([k for k, d in c["expanded_devices"].items() if d["type"] == "nic"], [], "no network card: " + str(c["expanded_devices"]))
assert_eq(c["config"].get("user.wei.managed"), "true")
assert_true(c["config"].get("user.wei.machine") == None, "a plugin has no machine key: " + str(c["config"]))
assert_eq(c["config"].get("limits.memory"), "64MiB")
disks = {k: d for k, d in c["expanded_devices"].items() if d["type"] == "disk" and k != "root"}
assert_eq(len(disks), 1, str(c["expanded_devices"]))
assert_eq(sorted([m["name"] for m in status(e)["machines"]]), ["web"], "the environment's machines are its own")
vs = custom(e)
assert_eq(len(vs), 1, str(vs))
assert_eq(vs[0]["config"].get("user.wei.volume"), "wei-plugin-probe")

# ---- the data is in the volume ----
assert_eq(pcall(e, "PUT", "/v1/data", body = "in-the-volume")["status"], 200)
inst = c["name"]
# (The container has the plugin's program and nothing else: no cat. The file is read through Incus.)
assert_eq(incus("file", "pull", inst + "/var/lib/wei-plugin/data/value", "-")["output"].strip(), "in-the-volume")

# ---- a daemon that restarts finds it and uses it as it is ----
before = json.decode(pcall(e, "GET", "/v1/status")["body"])["starts"]
daemon_restart()
retry(lambda: assert_eq(pget(e)["state"], "running"), timeout = 120)
assert_eq(json.decode(pcall(e, "GET", "/v1/status")["body"])["starts"], before, "the plugin was started again by a daemon that found it running")
assert_eq(len(mine(e)), 1)
assert_eq(mine(e)[0]["name"], inst)

# ---- off removes the container, and keeps the volume ----
pdisable(e)
retry(lambda: assert_eq(len(mine(e)), 0), timeout = 60)
assert_eq(len(custom(e)), 1, "the data stays")
penable(e)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "in-the-volume", "the new container found the old data")

# ---- it stops with the last machine ----
halt(e)
def stopped():
    got = mine(e)
    assert_eq([x["status"] for x in got], ["Stopped"], str(got))
retry(stopped, timeout = 120)
up(e)
pwait(e, "probe", "running", timeout = 150)

# ---- and goes with the environment ----
destroy(e)
assert_eq(len(custom(e)), 1, "destroying the last machine left the data")
env_delete(e)
assert_eq(len(mine(e)), 0, "the container went with the environment")
assert_eq(len(custom(e)), 0, "and so did the data: it is not the person's, so it is not asked about and not kept")

describe("Two containers share a volume, one read-write and one read-only: what the first writes the second reads, the second can't write, the volume is an Incus custom volume that carries our mark, it lasts across a restart of the machines and of the daemon, a volume of the same name that we did not make is never touched, and it is removed with the environment.")
targets("podman", "host")
requires("incus", "daemon-control")
load("lib/spec.star", "machine")

def vols():
    """Custom volumes whose name starts with vol-, by pool: {pool: [volume object]}."""
    out = {}
    for p in incus_query("/1.0/storage-pools"):
        name = p.split("/")[-1]
        vs = incus_query("/1.0/storage-pools/%s/volumes/custom?recursion=1" % name)
        out[name] = vs
    return out

def mine(e):
    found = []
    for pool, vs in vols().items():
        for v in vs:
            if v["config"].get("user.wei.environment") == e:
                found.append((pool, v))
    return found

env = env_put([machine("writer"), machine("reader"), machine("other")])
e = env["name"]
up(e)

r = api_request("POST", "/environments/%s/volumes" % e, {"name": "data", "size_bytes": 256 * 1024 * 1024, "members": [
    {"machine": "writer", "path": "/srv/data"},
    {"machine": "reader", "path": "/srv/data", "access": "ro"},
]})
assert_eq(r["status"], 200, str(r))

def attached():
    got = api_request("GET", "/environments/%s/volumes/data" % e)["json"]["metadata"]
    assert_eq({a["machine"]: a["state"] for a in got["attachments"]}, {"writer": "attached", "reader": "attached"}, str(got["attachments"]))
retry(attached, timeout = 60)

# It is an Incus custom volume with our mark, shifted, and the instances use it.
found = mine(e)
assert_eq(len(found), 1, str(found))
pool, v = found[0]
assert_eq(v["config"]["user.wei.managed"], "true")
assert_eq(v["config"]["user.wei.volume"], "data")
assert_true(len(v["used_by"]) == 2, str(v["used_by"]))
# What the API says about the size is what Incus holds: a pool that can't hold a quota gets a volume with none, and the API says so.
shown = api_request("GET", "/environments/%s/volumes/data" % e)["json"]["metadata"]
assert_eq(shown["size_enforced"], v["config"].get("size", "") != "", "size_enforced: %s, the volume's config: %s" % (shown["size_enforced"], v["config"]))
log("the pool %s (%s) holds the quota: %s" % (pool, incus_query("/1.0/storage-pools/" + pool)["driver"], shown["size_enforced"]))
assert_true("security.shifted" not in v["config"], str(v["config"]))
inst = {n: instance(e, n) for n in ["writer", "reader"]}

# What the writer writes the reader reads; the reader can't write.
guest_exec(e, "writer", "echo hello-from-writer > /srv/data/note.txt && sync")
assert_contains(guest_exec(e, "reader", "cat /srv/data/note.txt")["output"], "hello-from-writer")
r = guest_exec(e, "reader", "echo no > /srv/data/refused.txt", check = False)
assert_true(r["code"] != 0, "the read-only member wrote: " + str(r))
assert_contains(guest_exec(e, "reader", "findmnt -no OPTIONS /srv/data || mount | grep /srv/data")["output"], "ro")
# A machine that is not a member has nothing there.
assert_eq(guest_exec(e, "other", "test -e /srv/data/note.txt && echo yes || echo no")["output"].strip(), "no")

# The mount is a device we made, and is gone from the instance when the member goes.
dev = incus_query("/1.0/instances/%s" % inst["reader"])["devices"]
assert_true("provision-vol-data" in dev, str(dev.keys()))
assert_eq((dev["provision-vol-data"]["readonly"], dev["provision-vol-data"]["source"]), ("true", v["name"]))

# It lasts across a restart of the machines and of the daemon.
halt(e)
up(e)
retry(attached, timeout = 60)
assert_contains(guest_exec(e, "reader", "cat /srv/data/note.txt")["output"], "hello-from-writer")
daemon_restart()
retry(attached, timeout = 60)
assert_contains(guest_exec(e, "reader", "cat /srv/data/note.txt")["output"], "hello-from-writer")
assert_eq(len(mine(e)), 1)

# A member removed loses the mount at once (a container takes the change while it runs).
api_request("DELETE", "/environments/%s/volumes/data/members/reader" % e)
def detached():
    assert_eq(guest_exec(e, "reader", "test -e /srv/data/note.txt && echo yes || echo no")["output"].strip(), "no")
retry(detached, timeout = 30)
assert_true("provision-vol-data" not in incus_query("/1.0/instances/%s" % inst["reader"])["devices"])
assert_eq(len(mine(e)), 1, "the volume stays while it has a machine to belong to")

# A deletion refused by Incus while an instance uses it is not a way to lose data: delete the volume with a member still attached.
r = api_request("DELETE", "/environments/%s/volumes/data" % e)
assert_eq(r["status"], 200, str(r))
assert_eq(mine(e), [])
assert_true("provision-vol-data" not in incus_query("/1.0/instances/%s" % inst["writer"])["devices"], "the writer lost the device with the volume")

# A volume that was not made by us is never touched, even with our name: ours is gone now, so make one of the same name.
incus("storage", "volume", "create", pool, v["name"])
incus("storage", "volume", "set", pool, v["name"], "user.note", "mine")
r = api_request("POST", "/environments/%s/volumes" % e, {"name": "data"})
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "volume_foreign", str(r))
assert_eq(incus("storage", "volume", "get", pool, v["name"], "user.note")["output"].strip(), "mine")
assert_eq(mine(e), [], "the foreign volume was not taken for ours")
incus("storage", "volume", "delete", pool, v["name"])

# It goes with the environment: the volume and the devices.
api_request("POST", "/environments/%s/volumes" % e, {"name": "last", "members": [{"machine": "writer"}]})
retry(lambda: assert_eq(len(mine(e)), 1), timeout = 30)
destroy(e)
retry(lambda: assert_eq(mine(e), []), timeout = 90)

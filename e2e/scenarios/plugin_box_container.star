describe("The container of a plugin that is made from a box of the catalogue is what the requirements say, as a real Incus has it: no profile, no network card, no raw.lxc, made from the fingerprint of the box that is pinned; the program in it is the daemon's own, pushed in, and says what it finds when it is asked (the account, the init that is running, git); the volume's files are the plugin's account's; and the box is never changed by the plugin (the box's image is the same after the plugin ran).")
targets("podman", "host")
requires("incus", "egress", "internet")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode")

NAME = "probebox"
ENTRY = "probe-image"

catalog_list()
env = env_put([machine("web")])
e = env["name"]
up(e)
mirror = origin_start(name = "deb.debian.org", kind = "forward", port = 80, extra = "deb.debian.org:80")
p = penable(e, NAME, timeout = 1800)
fp = p["image"]["fingerprint"]

got = [i for i in incus_query("/1.0/instances?recursion=1") if i["config"].get("user.wei.plugin") == NAME and i["config"].get("user.wei.environment", "") == e]
assert_eq(len(got), 1, str(got))
c = got[0]
assert_eq(c["type"], "container")
assert_eq(c["status"], "Running")
assert_eq(c["profiles"], [], "no profile: " + str(c["profiles"]))
assert_eq([k for k, d in c["expanded_devices"].items() if d["type"] == "nic"], [], "no network card: " + str(c["expanded_devices"]))
assert_true(c["config"].get("raw.lxc") == None, "no raw.lxc")
assert_true(c["config"].get("security.privileged") in [None, "false"])
assert_eq(c["config"].get("volatile.base_image"), fp, "made from the box that is pinned")
assert_eq(c["config"].get("user.wei.plugin"), NAME)

# The program is in the box's place, and says what it finds when it is asked.
st = json.decode(incus("exec", c["name"], "--", "/usr/local/libexec/wei-plugin/" + NAME, "--selftest", "--need", "git>=2.30")["output"])
assert_eq(st["account"]["uid"], 10001)
assert_eq(st["account"]["name"], "wei-plugin")
assert_eq(st["init"]["state"], "running")
assert_eq(st["programs"][0]["name"], "git")
assert_true(st["loopback"])
assert_eq(st["nics"], [])

# The volume is the plugin's, and the plugin can write in it.
assert_eq(pcall(e, "PUT", "/v1/data", name = NAME, body = "in-the-volume")["status"], 200)
assert_eq(incus("file", "pull", c["name"] + "/var/lib/wei-plugin/data/value", "-")["output"].strip(), "in-the-volume")

# The box is as it was: the plugin ran in a container made from it, and the image was not touched.
box = [i for i in incus_query("/1.0/images?recursion=1") if i["fingerprint"] == fp]
assert_eq(len(box), 1, "the image of the plugin's box is in the store")
assert_eq(box[0]["properties"].get("provision.plugin_image"), NAME)

pdisable(e, NAME)
destroy(e)
env_delete(e, volumes = "delete")

describe("On a real Incus, what the list of safe Incus options holds back is not on the instance: a Vagrantfile's `user.note` and `limits.processes` reach it, `raw.lxc`, a sysctl and a key with a value outside the list's bounds do not, whatever the machine is made or reloaded with; a key that a person allows reaches the instance at the next reload and not before, and the old value leaves it when the Vagrantfile changes the value.")
targets("podman", "host")
requires("incus")
load("lib/spec.star", "machine")

SYSCTL = "linux.sysctl.net.ipv4.ip_forward"

def cget(e, key):
    return incus("config", "get", instance(e, "web"), key)["output"].strip()

def decide(e, decision, key, value):
    r = api_request("POST", "/environments/" + e + "/machines/web/incus-config/:decide", body = {"decision": decision, "keys": [{"key": key, "value": value}]})
    assert_eq(r["status"], 200, str(r["json"]))

cfg = {"user.note": "hello", "limits.processes": "4096", SYSCTL: "1", "raw.lxc": "lxc.cap.drop=", "limits.kernel.nofile": "999999999999"}
env = env_put([machine("web", incus_config = cfg)])
e = env["name"]
up(e)
assert_eq(status(e, "web")["state"], "running", "a held key does not keep the machine from being made")
assert_eq(cget(e, "user.note"), "hello")
assert_eq(cget(e, "limits.processes"), "4096")
for k in ["raw.lxc", SYSCTL, "limits.kernel.nofile"]:
    assert_eq(cget(e, k), "", k + " must not reach the instance")

decide(e, "allow", SYSCTL, "1")
assert_eq(cget(e, SYSCTL), "", "an allowance reaches the instance at the next reload, not before")
reload(e, machines = ["web"])
assert_eq(cget(e, SYSCTL), "1")
assert_eq(cget(e, "raw.lxc"), "", "raw.lxc was never allowed")

cfg[SYSCTL] = "0"
env_put([machine("web", incus_config = cfg)], update = env)
reload(e, machines = ["web"])
assert_eq(cget(e, SYSCTL), "", "a changed value is a new question: the old value left, the new one waits")
assert_eq(cget(e, "user.note"), "hello")

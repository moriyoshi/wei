describe("A Vagrantfile's `incus_config` is applied only for the keys on the daemon's list of safe Incus options: a key on the list (`user.note`, `limits.processes` within its bounds) reaches the instance; one that is not (`raw.lxc`, `linux.sysctl.*`, a typing mistake, `limits.processes` out of bounds) is held, the machine is made and started without it, and the machine's view and `GET .../incus-config` say which and why; nothing outside the list is applied until a person allows that key with the value that was shown (a value that changed since is `409 incus_config_changed`, nothing changes), and then it reaches the instance at the next reload; a changed value asks again and the old value leaves the instance; revoking takes it back; a decline is remembered until the value changes; the daemon's own keys (`user.wei.*`) are refused naming the field, and so are `raw.*` and the other escapes for an isolated machine; the change log has the kind `incus-config`.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")

NAME = "e2e-" + RUN_ID + "-incuscfg"
GOOD = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}}
SYSCTL = "linux.sysctl.net.ipv4.ip_forward"

def cpath(e, tail = ""):
    return "/environments/" + e + "/machines/web/incus-config" + tail

def state(e):
    r = api_request("GET", cpath(e))
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def held(e):
    return dict([(h["key"], h) for h in state(e)["held"]])

def decide(e, decision, keys, expect = 200):
    r = api_request("POST", cpath(e, "/:decide"), body = {"decision": decision, "keys": keys})
    assert_eq(r["status"], expect, str(r["json"]))
    return r

# ---- a Vagrantfile with keys on the list and keys that are not ----
cfg = {
    "user.note": "hello",
    "limits.processes": "4096",
    SYSCTL: "1",
    "raw.lxc": "lxc.cap.drop=",
    "limits.kernel.nofile": "999999999999",
    "securty.nesting": "true",
}
env = env_put([machine("web", incus_config = cfg)])
e = env["name"]
up(e)

h = held(e)
assert_eq(sorted(h.keys()), sorted([SYSCTL, "raw.lxc", "limits.kernel.nofile", "securty.nesting"]), str(h))
assert_eq((h["raw.lxc"]["class"], h[SYSCTL]["class"], h["securty.nesting"]["class"], h["limits.kernel.nofile"]["class"]), ("raw", "host", "unknown", "value"), str(h))
assert_true(len(h["raw.lxc"]["reason"]) > 10, "a key that waits says why: " + str(h["raw.lxc"]))
assert_eq(sorted([k["key"] for k in state(e)["applied"]]), ["limits.processes", "user.note"], str(state(e)))
assert_eq(status(e, "web")["incus_config"]["held"][0]["state"], "pending")
assert_eq(status(e, "web")["state"], "running", "a held key does not stop the machine from being made")

# ---- the list itself ----
al = api_request("GET", "/incus-config/allowlist")
assert_eq(al["status"], 200, str(al["json"]))
assert_true("user.wei." in str(al["json"]["metadata"]["never"]), str(al["json"]["metadata"]))

# ---- a person allows one key, with the value that was shown ----
decide(e, "allow", [{"key": SYSCTL, "value": "0"}], expect = 409)
assert_eq(api_request("POST", cpath(e, "/:decide"), body = {"decision": "allow", "keys": [{"key": SYSCTL, "value": "0"}]})["json"]["metadata"]["code"], "incus_config_changed")
assert_true(SYSCTL in held(e), "a decision that was refused changed nothing")
decide(e, "allow", [{"key": SYSCTL, "value": "1"}])
assert_true(SYSCTL not in held(e) and "raw.lxc" in held(e), str(held(e)))
assert_true(status(e, "web")["spec_pending"], "an allowance reaches the machine at its next reload")
reload(e, machines = ["web"])
assert_eq(status(e, "web")["spec_pending"], False)

# ---- a Vagrantfile that changes the value asks again; the old value leaves ----
cfg[SYSCTL] = "0"
env_put([machine("web", incus_config = cfg)], update = env)
assert_eq(held(e)[SYSCTL]["value"], "0", "a changed value is a new question: " + str(held(e)))
assert_eq([a["key"] for a in state(e)["allowed"]], [], "the allowance was for the value that was shown")
reload(e, machines = ["web"])

# ---- a decline is remembered until the value changes; revoke takes an allowance back ----
decide(e, "decline", [{"key": "raw.lxc", "value": "lxc.cap.drop="}])
assert_eq(held(e)["raw.lxc"]["state"], "declined")
decide(e, "allow", [{"key": SYSCTL, "value": "0"}])
decide(e, "revoke", [{"key": SYSCTL, "value": "0"}])
assert_eq(held(e)[SYSCTL]["state"], "pending", "a revoked key waits again")
decide(e, "revoke", [{"key": "user.note", "value": "hello"}], expect = 409)

# ---- the change log ----
log = api_request("GET", "/changes?kind=incus-config&environment=" + e)
assert_eq(log["status"], 200, str(log["json"]))
actions = [x["action"] for x in log["json"]["metadata"]["entries"]]
assert_true("allow" in actions and "decline" in actions and "revoke" in actions, str(actions))

# ---- what is refused outright, naming the field ----
def put(machines):
    return api_request("PUT", "/environments/" + NAME, body = dict(GOOD, machines = machines))

def pointers(r):
    return sorted([f["pointer"] for f in r["json"]["metadata"]["fields"]])

r = put([{"name": "a", "box": "images:debian/13/cloud", "incus_config": {"user.wei.managed": "false", "user.ok": "1"}}])
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(pointers(r), ["/machines/0/incus_config/user.wei.managed"])
r = put([{"name": "a", "box": "images:debian/13/cloud", "incus_config": {"limits.cpu": "64"}}])
assert_eq(pointers(r), ["/machines/0/incus_config/limits.cpu"])
r = put([{"name": "a", "box": "images:debian/13/cloud", "egress": {"isolation": "peers"}, "incus_config": {"raw.lxc": "lxc.net.1.type=phys", "security.privileged": "true", "user.ok": "1"}}])
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(pointers(r), ["/machines/0/incus_config/raw.lxc", "/machines/0/incus_config/security.privileged"])
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "incus_config_refused")
# Not isolated, the same keys are only held.
r = put([{"name": "a", "box": "images:debian/13/cloud", "incus_config": {"raw.lxc": "lxc.net.1.type=phys", "security.privileged": "true"}}])
assert_eq(r["status"], 200, str(r["json"]))
api_request("DELETE", "/environments/" + NAME)

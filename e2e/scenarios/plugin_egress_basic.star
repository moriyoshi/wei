describe("A plugin that the daemon gave a way out (the Gossip plugin, for its remotes) is a subject of egress of its own, `plugin:gossip` in the person's environment: it is listed beside the machines with what its manifest asks for (nothing of its own: only the daemon's rules), its container's agent listens on the proxy port and the host judges what goes through, a rule the daemon made for a remote is shown as the daemon's and cannot be removed or changed where it is made, a person's rule for a destination the plugin did not declare is refused naming /host, a machine can't be given the plugin's name, a rule for a machine can't name a plugin, and what an environment-wide allow says never reaches the plugin.")
targets("fake", "podman")
requires("egress")
load("lib/spec.star", "machine")
load("lib/plugin.star", "pget", "penable", "phealth")
load("lib/gossip.star", "gossip_up")
load("lib/egress.star", "egress_path", "egress_rules", "egress_allow")

env = gossip_up(["web"])
e = env["name"]
base = "/environments/" + e + "/gossip/remotes"

# The plugin has a way out, and the environment's egress lists it.
def attached():
    v = api_request("GET", "/environments/" + e + "/plugins/gossip/egress")
    assert_eq(v["status"], 200, str(v))
    m = v["json"]["metadata"]
    assert_eq(m["state"], "ok", str(m))
    return m
m = retry(attached, timeout = 120, every = 1)
assert_eq((m["plugin"], m["kind"], m["port"], m["declared"], m["daemon_rules"]), ("gossip", "first_party", 3128, [], True), str(m))
whole = api_request("GET", egress_path(e))["json"]["metadata"]
assert_eq([p["plugin"] for p in whole["plugins"]], ["gossip"], str(whole["plugins"]))
assert_true("gossip" not in [x["machine"] for x in whole["machines"]] and "plugin:gossip" not in [x["machine"] for x in whole["machines"]], "the plugin is not one of the machines: " + str(whole["machines"]))

# The plugin's health says its way out is there.
h = phealth(e, "ok", name = "gossip")
assert_true("egress" in [c["name"] for c in h["checks"]], str(h))
assert_eq([c["state"] for c in h["checks"] if c["name"] == "egress"], ["ok"], str(h))

# A plugin that has no way out of its own has no route.
r = api_request("GET", "/environments/" + e + "/plugins/certs/egress")
assert_eq(r["status"], 404, str(r))

# A rule the daemon made for a remote is the daemon's.
assert_eq(api_request("POST", base, body = {"name": "origin", "url": "https://git.example.org/org/repo.git"})["status"], 200)
mine = [x for x in egress_rules(e) if x.get("plugin") == "gossip"]
assert_eq(len(mine), 1, str(egress_rules(e)))
rule = mine[0]
assert_eq((rule["source"], rule["host"], rule["plugin"]), ("daemon", "git.example.org", "gossip"), str(rule))
assert_true("machine" not in rule or rule["machine"] == "", str(rule))
assert_contains(rule.get("created_by", ""), "origin")
for method, path, body in [("DELETE", egress_path(e, "/rules/" + rule["id"]), None), ("PATCH", egress_path(e, "/rules/" + rule["id"]), {"host": "other.example.org"}),
                           ("DELETE", "/environments/" + e + "/plugins/gossip/egress/rules/" + rule["id"], None),
                           ("PATCH", "/environments/" + e + "/plugins/gossip/egress/rules/" + rule["id"], {"host": "other.example.org"})]:
    r = api_request(method, path, body = body)
    assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "rule_from_daemon"), method + " " + path + ": " + str(r["json"]))
assert_eq(len([x for x in egress_rules(e) if x.get("plugin") == "gossip"]), 1)

# The change log says the daemon made it.
ch = api_request("GET", "/changes?limit=100")["json"]["metadata"]["entries"]
assert_true(len([c for c in ch if c["kind"] == "egress-rule" and c["action"] == "daemon_add" and c["by"] == "daemon"]) >= 1, str(ch[:5]))

# A person's rule for a destination the plugin did not ask for is refused, naming the field, and none is made.
r = api_request("POST", "/environments/" + e + "/plugins/gossip/egress/rules", body = {"host": "example.org", "ports": [443]})
assert_eq(r["status"], 400, str(r["json"]))
f = r["json"]["metadata"]["fields"][0]
assert_eq((f["pointer"], f["code"]), ("/host", "egress_not_declared"), str(f))
assert_eq(len([x for x in egress_rules(e) if x.get("plugin") == "gossip"]), 1)
# And one that names a machine is refused naming /machine.
r = api_request("POST", "/environments/" + e + "/plugins/gossip/egress/rules", body = {"host": "example.org", "machine": "web"})
assert_eq(r["status"], 400, str(r["json"]))
assert_contains(str(r["json"]), "/machine")
# A rule for a machine of the environment can't name a plugin.
r = api_request("POST", egress_path(e, "/rules"), body = {"host": "example.org", "machine": "plugin:gossip"})
assert_true(r["status"] >= 400 and r["status"] < 500, str(r["json"]))

# The environment-wide allow of a person does not reach the plugin: it is not a rule of the plugin's.
egress_allow(e, "*.example.org")
assert_eq(len([x for x in egress_rules(e) if x.get("plugin") == "gossip"]), 1, "the rules of the plugin are its own")
v = api_request("GET", "/environments/" + e + "/plugins/gossip/egress")["json"]["metadata"]
assert_eq(v["declared"], [])

# A machine can't be given the plugin's name.
r = api_request("PUT", "/environments/e2e-pe-name-" + e[-6:], body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("plugin:gossip")]})
assert_eq(r["status"], 400, str(r["json"]))

# The remote goes, and its rule with it.
assert_eq(api_request("DELETE", base + "/origin")["status"], 200)
assert_eq(len([x for x in egress_rules(e) if x.get("plugin") == "gossip"]), 0)

# Turning the plugin off ends its way out; its rules stay with the plugin until its data is deleted.

describe("The rules between the machines of an environment through the API, with no firewall: an environment on routed peers takes rules (an allow rule is inert while the mode is open), the mode is a switch of its own, the refusals name the field (an unknown machine on /from or /to, the same machine, ports of icmp, a protocol, a level other than routed while there are rules, an environment that is not routed on /egress/peer_network), at most egress.peers.max_rules rules, every change is in the change log, and an environment that is destroyed takes its rules with it. The firewall's side is isolate_peers_rules.")
targets("fake")
requires("egress", "daemon-config")
load("lib/spec.star", "machine")

def peers_env(level):
    eg = {"isolation": "peers", "via": "none", "peer_network": level}
    return env_put([machine("a", egress = eg), machine("b", egress = eg), machine("c", egress = eg)])

daemon_config("""
egress:
  peers:
    max_rules: 3
""")
wait_ready()
envp = peers_env("routed")
e = envp["name"]
up(e)
base = "/environments/%s/peers" % e

def get():
    r = api_request("GET", base)
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def post(body, status = 200):
    r = api_request("POST", base + "/rules", body = body)
    assert_eq(r["status"], status, str(body) + ": " + str(r["json"]))
    return r

def pointer(r):
    return [f["pointer"] for f in r["json"]["metadata"]["fields"]]

pol = get()
assert_eq((pol["mode"], pol["mode_source"], pol["state"], pol["rules"]), ("open", "default", "enforced", []), str(pol))
r1 = post({"from": "a", "to": "b", "ports": [{"from": 5432}, {"from": 6000, "to": 6010}]})["json"]["metadata"]
assert_eq((r1["action"], r1["proto"], r1["inert"], r1["created_by"]), ("allow", "tcp", True, "socket"), str(r1))
assert_matches(r1["id"], "^pr_[0-9a-f]{8}$")
assert_eq(post({"from": "a", "to": "b", "ports": [{"from": 5432}, {"from": 6000, "to": 6010}]})["json"]["metadata"]["id"], r1["id"], "the same rule is the rule that is there")

# the refusals name the field
for body, ptr in [({"from": "nobody", "to": "b"}, "/from"), ({"from": "a", "to": "10.0.0.1"}, "/to"), ({"from": "a", "to": "a"}, "/to"),
                  ({"from": "a", "to": "b", "proto": "icmp", "ports": [{"from": 1}]}, "/ports"), ({"from": "a", "to": "b", "proto": "any", "ports": [{"from": 1}]}, "/ports"),
                  ({"from": "a", "to": "b", "proto": "ftp"}, "/proto"), ({"from": "a", "to": "b", "ports": [{"from": 70000}]}, "/ports/0/from"),
                  ({"from": "a", "to": "b", "action": "reject"}, "/action"), ({"from": "a"}, "/to")]:
    assert_eq(pointer(post(body, 400)), [ptr], str(body))

# the mode is its own act
pol = api_request("PUT", base + "/mode", body = {"mode": "restricted"})["json"]["metadata"]
assert_eq((pol["mode"], pol["mode_source"], pol["rules"][0]["inert"]), ("restricted", "person", False), str(pol))
assert_eq(api_request("PUT", base + "/mode", body = {"mode": "sideways"})["status"], 400)

# the cap
post({"from": "b", "to": "a", "proto": "udp"})
post({"from": "*", "to": "*", "proto": "icmp"})
r = post({"from": "b", "to": "*", "action": "deny"}, 409)
assert_eq(r["json"]["metadata"]["code"], "too_many_rules", str(r["json"]))

# a level other than routed is refused while the environment has rules, and says what to do first
spec = api_request("GET", "/environments/%s/spec" % e)["json"]["metadata"]
for m in spec["machines"]:
    m["egress"]["peer_network"] = "filtered"
r = api_request("PUT", "/environments/" + e, body = spec)
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(pointer(r)[0], "/machines/0/egress/peer_network")
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "peer_network_not_routed")
assert_contains(r["json"]["metadata"]["fields"][0]["reason"], "3 rule(s)")

# a rule that is gone is a 200, and the change log has what happened
assert_eq(api_request("DELETE", base + "/rules/" + r1["id"])["status"], 200)
assert_eq(api_request("DELETE", base + "/rules/" + r1["id"])["status"], 200)
assert_eq(len(get()["rules"]), 2)
chg = api_request("GET", "/changes?environment=" + e + "&kind=peer-rule&limit=500")["json"]["metadata"]["entries"]
got = [(x["action"], x["by_class"]) for x in chg]
assert_true(("add", "person") in got and ("mode", "person") in got and ("delete", "person") in got, str(chg))
assert_eq(api_request("GET", "/changes?kind=nonsense")["status"], 400)

# the environment that is destroyed takes them with it
destroy(e)
env_delete(e)
envp = peers_env("routed")
e2 = envp["name"]
up(e2)
pol = api_request("GET", "/environments/%s/peers" % e2)["json"]["metadata"]
assert_eq((pol["mode"], pol["rules"]), ("open", []), "a new environment has none: " + str(pol))

# an environment whose peers are filtered takes none
envf = peers_env("filtered")
up(envf["name"])
r = api_request("POST", "/environments/%s/peers/rules" % envf["name"], body = {"from": "a", "to": "b"})
assert_eq(r["status"], 400)
assert_eq(pointer(r), ["/egress/peer_network"])
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "peer_network_not_routed")
assert_eq(api_request("GET", "/environments/%s/peers" % envf["name"])["json"]["metadata"]["state"], "not_routed")


# ---- a spec that gives rules between the machines (peer_rules, peer_default): the Vagrantfile's, as proposals under egress.spec_rules ----
def spec_env(default, rules):
    eg = {"isolation": "peers", "via": "none", "peer_network": "routed"}
    if default != None:
        eg["peer_default"] = default
    a = dict(eg)
    if rules != None:
        a["peer_rules"] = rules
    return env_put([machine("a", egress = a), machine("b", egress = eg), machine("c", egress = eg)])

def rules_of(e):
    return api_request("GET", "/environments/%s/peers/rules" % e)["json"]["metadata"]

for mode in ["honor", "propose", "ignore"]:
    daemon_config("egress:\n  spec_rules: %s\n  peers:\n    max_rules: 5\n" % mode)
    wait_ready()
    es = spec_env("deny", [{"from": "a", "to": "b", "ports": [{"from": 5432}]}, {"action": "deny", "from": "c", "to": "*"}])["name"]
    up(es)
    pol = api_request("GET", "/environments/%s/peers" % es)["json"]["metadata"]
    assert_eq((pol["mode"], pol["mode_source"], pol["state"]), ("restricted", "vagrantfile", "enforced"), mode + ": " + str(pol))
    rs = {x["action"]: x for x in pol["rules"]}
    assert_eq((rs["allow"]["source"], rs["allow"]["declared_by"], rs["deny"]["source"]), ("vagrantfile", "a", "vagrantfile"), str(rs))
    held = rs["allow"].get("held", "")
    if mode == "honor":
        assert_eq(held, "", str(rs))
    else:
        assert_true(held.startswith("proposed" if mode == "propose" else "ignored"), mode + ": " + held)
    assert_eq(rs["deny"].get("held", ""), "", "a deny rule is in force under " + mode)
    # not removable, and the person can't open what the Vagrantfile closes
    r = api_request("DELETE", "/environments/%s/peers/rules/%s" % (es, rs["allow"]["id"]))
    assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "rule_from_vagrantfile"), str(r))
    r = api_request("PUT", "/environments/%s/peers/mode" % es, body = {"mode": "open"})
    assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "mode_from_vagrantfile"), str(r))
    # the list of what was denied answers (there is no firewall here: it is empty)
    r = api_request("GET", "/environments/%s/peers/denied" % es)
    assert_eq((r["status"], r["json"]["metadata"]["environment"]), (200, es), str(r))
    if mode == "propose":
        r = api_request("POST", "/environments/%s/egress/adopt" % es)
        assert_eq((r["status"], r["json"]["metadata"]["peer_rules"]), (200, 1), str(r))
        mine = [x for x in rules_of(es) if x["action"] == "allow"][0]
        assert_eq((mine["source"], mine.get("declared_by", "")), ("person", ""), str(mine))
        # the same spec again: the person's rule stays and is not made twice
        spec = api_request("GET", "/environments/%s/spec" % es)["json"]["metadata"]
        assert_eq(api_request("PUT", "/environments/" + es, body = spec)["status"], 200)
        assert_eq(len([x for x in rules_of(es) if x["action"] == "allow"]), 1)
    destroy(es)
    env_delete(es)

# the refusals of a spec name the key
for default, rules, ptr, code in [
    (None, [{"from": "a", "to": "b"}], "/machines/0/egress/peer_default", ""),
    ("deny", [{"from": "a", "to": "nobody"}], "/machines/0/egress/peer_rules/0/to", ""),
    ("deny", [{"from": "a", "to": "a"}], "/machines/0/egress/peer_rules/0/to", ""),
    ("deny", [{"from": "a", "to": "b", "proto": "icmp", "ports": [{"from": 1}]}], "/machines/0/egress/peer_rules/0/ports", ""),
]:
    spec = {"project_path": "/home/u/x", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("a", egress = {"isolation": "peers", "via": "none", "peer_network": "routed", "peer_default": default, "peer_rules": rules}), machine("b", egress = {"isolation": "peers", "via": "none", "peer_network": "routed", "peer_default": default})]}
    r = api_request("PUT", "/environments/refused", body = spec)
    assert_eq(r["status"], 400, str(r["json"]))
    assert_eq(pointer(r)[0], ptr, str(r["json"]))
filtered = {"isolation": "peers", "via": "none", "peer_network": "filtered", "peer_rules": [{"from": "a", "to": "b"}]}
r = api_request("PUT", "/environments/refused", body = {"project_path": "/home/u/x", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("a", egress = filtered), machine("b", egress = filtered)]})
assert_eq((r["status"], pointer(r)[0], r["json"]["metadata"]["fields"][0]["code"]), (400, "/machines/0/egress/peer_rules", "peer_network_not_routed"), str(r["json"]))

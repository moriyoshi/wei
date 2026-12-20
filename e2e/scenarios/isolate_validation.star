describe("The API takes egress.isolation none, peers and alone with the proxy or the transparent way out (peers only), refuses what can't be had (transparent for alone, a proxy port with transparent, a private network, an unknown level, a peers' network level without peers or that differs within an environment, and routed peers on a computer that can't route) naming the field, and stores nothing of what it refuses.")
targets("fake", "host", "podman")

NAME = "e2e-" + RUN_ID + "-isovalid"
GOOD = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}}

def put(egress, extra = {}):
    m = {"name": "a", "box": "images:debian/13/cloud"}
    m.update(extra)
    if egress != None:
        m["egress"] = egress
    return api_request("PUT", "/environments/" + NAME, body = dict(GOOD, machines = [m]))

def pointers(r):
    return sorted([f["pointer"] for f in r["json"]["metadata"]["fields"]])

def messages(r):
    return " | ".join([f["reason"] for f in r["json"]["metadata"]["fields"]])

# What is refused names the field, and says why.
r = put({"isolation": "sometimes"})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/isolation"])

r = put({"isolation": "peers", "via": "proxy"})
assert_eq(r["status"], 200, str(r["json"]))

r = put({"isolation": "alone", "via": "transparent"})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/via"])
assert_contains(messages(r), "needs isolation peers")

# peers has the transparent way out, said or not; a proxy port means nothing to it
r = put({"isolation": "peers", "via": "transparent"})
assert_eq(r["status"], 200, str(r["json"]))
r = put({"isolation": "peers"})
assert_eq(r["status"], 200, str(r["json"]))
r = put({"isolation": "peers", "via": "transparent", "proxy_port": 3129})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/proxy_port"])

r = put({"via": "none"})
assert_eq(r["status"], 400)  # a machine that is not isolated has the host's network: there is no "way out" to choose
assert_eq(pointers(r), ["/machines/0/egress/via"])

r = put({"isolation": "peers"}, {"networks": [{"type": "private_network", "ip": "192.168.70.10"}]})
assert_eq(r["status"], 400)
assert_contains(messages(r), "private_network")

r = put({"isolation": "alone", "bogus": 1})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/bogus"])

# peer_network: the level of the peers' network. filtered is the default of peers, open is taken, routed is taken where the computer can route
# between the machines (and refused naming the field and what is lacking where it can't); it means nothing without peers; an environment has one level.
for level in ["filtered", "open"]:
    r = put({"isolation": "peers", "peer_network": level})
    assert_eq(r["status"], 200, level + ": " + str(r["json"]))
    got = api_request("GET", "/environments/" + NAME + "/spec")
    assert_eq(got["json"]["metadata"]["machines"][0]["egress"]["peer_network"], level)
r = put({"isolation": "peers", "peer_network": "routed"})
if r["status"] == 200:
    got = api_request("GET", "/environments/" + NAME + "/spec")
    assert_eq(got["json"]["metadata"]["machines"][0]["egress"]["peer_network"], "routed")
else:
    assert_eq(r["status"], 400, str(r["json"]))
    assert_eq(pointers(r), ["/machines/0/egress/peer_network"])
    assert_contains(messages(r), "cannot route")
r = put({"isolation": "peers", "peer_network": "bridged"})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/peer_network"])
r = put({"isolation": "alone", "via": "none", "peer_network": "open"})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/0/egress/peer_network"])
assert_contains(messages(r), "needs isolation peers")
r = api_request("PUT", "/environments/" + NAME, body = dict(GOOD, machines = [
    {"name": "a", "box": "images:debian/13/cloud", "egress": {"isolation": "peers", "peer_network": "open"}},
    {"name": "b", "box": "images:debian/13/cloud", "egress": {"isolation": "peers"}},
]))
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/machines/1/egress/peer_network"], "the machine that differs from the first is named")
assert_contains(messages(r), "one level")

# The levels that exist are taken, and come back as they were given.
for level in ["none", "peers", "alone"]:
    r = put({"isolation": level} if level == "none" else {"isolation": level, "via": "none"})
    assert_eq(r["status"], 200, level + ": " + str(r["json"]))
    got = api_request("GET", "/environments/" + NAME + "/spec")
    assert_eq(got["json"]["metadata"]["machines"][0]["egress"]["isolation"], level)
# Rules between the machines (wei peers) are for routed peers only: where the peers are filtered (or open, or the machines are not made) they are
# refused naming /egress/peer_network, never kept and left to do nothing, and the environment says so.
r = put({"isolation": "peers", "peer_network": "filtered"})
assert_eq(r["status"], 200, str(r["json"]))
for method, path, body in [("POST", "/peers/rules", {"from": "*", "to": "*"}), ("PUT", "/peers/mode", {"mode": "restricted"})]:
    r = api_request(method, "/environments/" + NAME + path, body = body)
    assert_eq(r["status"], 400, path + ": " + str(r["json"]))
    assert_eq(pointers(r), ["/egress/peer_network"], path)
    assert_eq(r["json"]["metadata"]["fields"][0]["code"], "peer_network_not_routed", path)
r = api_request("GET", "/environments/" + NAME + "/peers")
assert_eq((r["status"], r["json"]["metadata"]["state"], r["json"]["metadata"]["mode"]), (200, "not_routed", "open"), str(r["json"]))
assert_eq(r["json"]["metadata"]["rules"], [])
r = api_request("POST", "/environments/" + NAME + "/peers/rules", body = {"from": "*"})
assert_eq(r["status"], 400)
assert_eq(pointers(r), ["/to"], "a rule that names no destination")
api_request("DELETE", "/environments/" + NAME)

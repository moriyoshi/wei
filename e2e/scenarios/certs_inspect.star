describe("HTTPS inspection runs on the environment's certs plugin: a rule that inspects is refused (naming /inspect) where the plugin is not on; once it is, the plugin makes the environment's CA, the machine's agent puts its root in the machine's trust store and says which programs trust it, the host asks the plugin for a certificate for each name (the keys of the CA never leave the plugin's volume), every request is judged and carried, the issuance log says which names were issued for which machine and never holds a key, and a rotation gives the machine the new root and leaves requests working.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_path", "machine_egress")
load("lib/plugin.star", "penable", "pcall", "jbody")

api = origin_start(name = "api.example.org", kind = "https")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")

# The plugin is off: a rule that inspects is refused, naming the field and saying what to do, and there is no CA.
r = api_request("POST", egress_path(e, "/rules"), body = {"host": "api.example.org", "ports": [443], "inspect": True})
assert_eq(r["status"], 400, str(r))
f = r["json"]["metadata"]["fields"][0]
assert_eq((f["pointer"], f["code"]), ("/inspect", "plugin_off"), str(f))
assert_contains(f["reason"], "certs")
r = cli("egress", "allow", "api.example.org", "--env", e, "--port", "443", "--inspect", check = False)
assert_true(r["code"] != 0, "the command line made a rule that inspects without the plugin: " + str(r))
assert_contains(r["output"], "certs")
assert_eq(api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]["present"], False)

# The plugin is on: the rule is made, and the machine trusts the root of the plugin's authority.
penable(e, "certs")
rule = egress_allow(e, "api.example.org", ports = [443], inspect = True, methods = ["GET"])
def trusting():
    st = machine_egress(e, "lab")["inspection"]
    assert_eq(st["state"], "ok", "the machine does not trust the CA yet: " + str(st))
    return st
st = retry(trusting, timeout = 90, every = 1)
ca = api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]
assert_true(ca["present"] and ca["in_use"], str(ca))
auth = jbody(pcall(e, "GET", "/v1/ca", name = "certs"))
root = auth["inspection"]
assert_eq(root["fingerprint"], ca["fingerprint"], "the inspection CA of the environment is the plugin's inspection root")
assert_eq(st["fingerprint"], root["fingerprint"], "the machine trusts the plugin's inspection root")
assert_true(auth["zone"].endswith(".wei.internal") and auth["zone"].startswith(e[:8]), "the zone of the environment: " + auth["zone"])
assert_true(root.get("issuer") != None, str(root))
assert_eq(root["constraints"]["excluded_dns"], [auth["zone"]], "the inspection CA signs nothing in the zone")
assert_ne(auth["environment"]["fingerprint"], root["fingerprint"], "two authorities, two roots")
assert_not_contains(str(auth), "PRIVATE")
# The environment CA is in the machine as well, from the moment the plugin was on, and is another root.
et = machine_egress(e, "lab")["environment_trust"]
assert_eq((et["state"], et["fingerprint"]), ("ok", auth["environment"]["fingerprint"]), str(et))

# The agent says which programs trust it (what it found, for a person to read).
covered = [c for c in st["coverage"] if c["state"] == "covered"]
assert_true(len(covered) >= 1, "the machine's report of trust: " + str(st))
assert_true(len([c for c in st["coverage"] if c["state"] == "not_covered"]) >= 1, "the programs that don't trust it are named: " + str(st["coverage"]))

# Requests are carried, and the host's certificate for the name chains to the plugin's CA (the program trusts the CA of the machine's store).
r = proxy_https(e, "lab", "api.example.org", requests = [{"path": "/v1/a"}, {"path": "/v1/b"}, {"path": "/v1/c", "method": "POST", "body": "x"}], timeout = 60)
assert_eq([x["status"] for x in r["results"]], [200, 200, 403], str(r))
assert_eq(len(origin_requests(api)), 2)

# The issuance log: a leaf for the name, for this machine, with no key, no certificate and no request.
log = api_request("GET", "/environments/" + e + "/certs/issued?kind=inspection")["json"]["metadata"]["entries"]
mine = [x for x in log if x["name"] == "api.example.org"]
assert_eq(len(mine), 1, "one line for a name and a day: " + str(log))
assert_eq((mine[0]["machine"], mine[0]["by"]), ("lab", "egress"), str(mine[0]))
assert_true(mine[0].get("serial", "") != "" and mine[0].get("not_after", "") != "", str(mine[0]))
everything = str(api_request("GET", "/environments/" + e + "/certs/issued")["json"])
assert_not_contains(everything, "PRIVATE")
assert_not_contains(everything, "BEGIN")
out = cli("certs", "issued", "--env", e)["output"]
assert_contains(out, "api.example.org")
out = cli("certs", "--env", e)["output"]
for w in ["running", "SHA-256 " + root["fingerprint"], "SHA-256 " + auth["environment"]["fingerprint"]]:
    assert_contains(out, w)

# The plugin's own data is the environment's volume: the keys are in it and in no other place (not in the daemon's answers).
assert_not_contains(str(api_request("GET", egress_path(e))["json"]), "PRIVATE")

# The CA is made again: the machine gets the new root, requests still work, and the log says who did it.
new = api_request("POST", egress_path(e, "/ca/rotate"))["json"]["metadata"]
assert_ne(new["fingerprint"], root["fingerprint"])
def new_root_in_place():
    s = machine_egress(e, "lab")["inspection"]
    assert_eq((s["state"], s["fingerprint"]), ("ok", new["fingerprint"]), str(s))
retry(new_root_in_place, timeout = 90, every = 1)
r = proxy_https(e, "lab", "api.example.org", path = "/v1/after", timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin api.example.org GET /v1/after"), str(r))
cas = api_request("GET", "/environments/" + e + "/certs/issued?kind=ca")["json"]["metadata"]["entries"]
assert_true(len([x for x in cas if "person" in x.get("by", "")]) >= 1, "a rotation by a person is in the log: " + str(cas))
assert_eq(jbody(pcall(e, "GET", "/v1/ca", name = "certs"))["inspection"]["fingerprint"], new["fingerprint"])
assert_eq(jbody(pcall(e, "GET", "/v1/ca", name = "certs"))["environment"]["fingerprint"], auth["environment"]["fingerprint"], "making the inspection CA again leaves the environment CA alone")
assert_eq(machine_egress(e, "lab")["environment_trust"]["fingerprint"], auth["environment"]["fingerprint"])
# Either CA is downloaded by kind, and the environment CA made again is another root (the inspection CA stays).
assert_eq(api_request("GET", "/environments/" + e + "/certs/ca/inspection")["json"]["metadata"]["fingerprint"], new["fingerprint"])
env_new = api_request("POST", "/environments/" + e + "/certs/ca/environment/rotate")["json"]["metadata"]
assert_ne(env_new["fingerprint"], auth["environment"]["fingerprint"])
def env_root_in_place():
    s = machine_egress(e, "lab")["environment_trust"]
    assert_eq((s["state"], s["fingerprint"]), ("ok", env_new["fingerprint"]), str(s))
retry(env_root_in_place, timeout = 90, every = 1)
assert_eq(api_request("POST", "/environments/" + e + "/certs/ca/other/rotate")["status"], 400)
assert_contains(cli("certs", "ca", "--environment", "--pem", "--env", e)["output"], "BEGIN CERTIFICATE")
destroy(e)

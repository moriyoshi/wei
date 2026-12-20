describe("The machines of an environment get certificates for their own names from its certs plugin, under an issuer that can sign nothing else: a machine owns <machine>.<zone> and what a person's grant adds, never what its request says; a Vagrantfile's `certificates` is a proposal that a person adopts or declines (a name outside the zone is refused where the spec is put, naming the field); `wei-agent cert get` makes the key in the machine, sends only a request, and writes cert.pem, key.pem (0600), chain.pem, fullchain.pem and root.pem; a person's issue shows a key it made once and keeps none; revoking a certificate or taking the grant away makes the agent remove the files; the lifetime is a policy of 1 to 90 days; everything is in the issuance log.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "penable", "pcall", "mcall", "jbody")

env = env_put([machine("web", certificates = {"names": ["api"]}), machine("db")])
e = env["name"]
up(e)
penable(e, "certs")
certs = "/environments/" + e + "/certs"

def linked():
    r = mcall(e, "web", "GET", "/v1/internal/mine", relay = "certs", plugin = "certs")
    assert_eq(r["status"], 200, str(r))
    return jbody(r)
mine = retry(linked, timeout = 90)
zone = mine["zone"]
assert_true(zone.endswith(".wei.internal"), zone)
assert_eq((mine["machine"], mine["granted"], mine["own"], mine["lifetime_days"]), ("web", False, "web." + zone, 7), str(mine))

# A machine reaches its own two endpoints and nothing else of the plugin's.
# (The relay of a machine opens at most a burst of ten connections and then one a second, so a scenario that plays a hostile program asks little.)
for path in ["/v1/grants", "/v1/ca/rotate"]:
    assert_eq(mcall(e, "web", "GET", path, relay = "certs", plugin = "certs")["status"], 403, path)

# What the Vagrantfile asks for is a proposal: nothing is granted.
ov = api_request("GET", certs)["json"]["metadata"]
assert_eq(ov["grants"], [])
assert_eq([(p["machine"], p["names"], p["state"]) for p in ov["proposals"]], [("web", ["api." + zone], "pending")], str(ov["proposals"]))
assert_eq(ov["policy"]["lifetime_days"], 7)
assert_contains(cli("certs", "grants", "--env", e)["output"], "asks for api." + zone)

# A name outside the zone is refused where the spec is put, naming the field; so is a wildcard.
bad = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [machine("web", certificates = {"names": ["www.example.org"]}), machine("db")]}
r = api_request("PUT", "/environments/" + e, body = bad)
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/certificates/names/0", str(r))

# Without a grant the machine gets nothing, and is told how to get one.
r = guest_cert(e, "web", "get", "web", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "no grant")
assert_eq(guest_file(e, "web", "/run/wei-agent/certs/web/cert.pem")["exists"], False)

# Granting is a person's: a name outside the zone, another environment's zone and a wildcard are refused naming the field; a name held by another machine is 409.
for names in [["www.example.org"], ["x.other.wei.internal"], ["*.api"], ["10.0.0.1"]]:
    r = api_request("PUT", certs + "/grants/web", body = {"names": names})
    assert_eq(r["status"], 400, str(names) + ": " + str(r))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/names/0", str(r))
adopted = api_request("POST", certs + "/grants/web/adopt")
assert_eq(adopted["status"], 200, str(adopted))
g = adopted["json"]["metadata"]
assert_eq((g["machine"], g["own"], g["names"], g["source"]), ("web", "web." + zone, ["api." + zone], "vagrantfile"), str(g))
assert_eq(api_request("GET", certs + "/grants")["json"]["metadata"]["proposals"], [], "an adopted proposal is no proposal")
assert_eq(api_request("POST", certs + "/grants/web/adopt")["status"], 404, "nothing is left to adopt")
r = api_request("PUT", certs + "/grants/db", body = {"names": ["api"]})
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "cert_name_taken")

# The machine makes its key and its request, and gets a certificate for exactly its names.
r = guest_cert(e, "web", "get", "web", "--name", "api")
assert_contains(r["output"], "web." + zone)
assert_contains(r["output"], "api." + zone)
base = "/run/wei-agent/certs/web/"
key = guest_file(e, "web", base + "key.pem")
assert_eq((key["exists"], key["mode"]), (True, "600"), str(key))
assert_contains(key["content"], "PRIVATE KEY")
for f in ["cert.pem", "chain.pem", "fullchain.pem", "root.pem"]:
    p = guest_file(e, "web", base + f)
    assert_eq((p["exists"], p["mode"]), (True, "644"), f + ": " + str(p))
    assert_contains(p["content"], "BEGIN CERTIFICATE")
auth = api_request("GET", certs)["json"]["metadata"]
root = auth["authority"]["environment"]
assert_eq(guest_file(e, "web", base + "root.pem")["content"].strip(), root["certificate"].strip(), "the root in the machine is the environment CA")
assert_true(root["issuer"]["subject"] != auth["authority"]["inspection"]["issuer"]["subject"], "the internal issuer is not the inspection issuer")
assert_eq(auth["authority"]["peer_range"][:6], "10.99.")
assert_eq((root["constraints"]["permitted_dns"], root["issuer"]["constraints"]["permitted_dns"]), ([zone], [zone]), "the root and its issuer sign only the zone")
assert_eq(auth["authority"]["inspection"]["constraints"]["excluded_dns"], [zone], "the inspection CA signs none of the zone")

# The plugin lists it (no certificate, no key), the log says who asked.
li = api_request("GET", certs + "/internal?machine=web")["json"]["metadata"]["certificates"]
assert_eq(len(li), 1, str(li))
c = li[0]
assert_eq((c["machine"], c["names"], c["by"], c["revoked"]), ("web", ["web." + zone, "api." + zone], "agent", False), str(c))
assert_true("PRIVATE" not in str(li) and "certificate" not in c, "the plugin keeps no key and no certificate: " + str(c))
log = api_request("GET", certs + "/issued?kind=internal")["json"]["metadata"]["entries"]
assert_eq([(x["machine"], x["by"]) for x in log], [("web", "agent")], str(log))
assert_eq(log[0]["serial"], c["serial"])
assert_contains(cli("certs", "list", "--env", e)["output"], c["serial"])
assert_contains(guest_cert(e, "web", "list")["output"], c["serial"])

# A name that is not the machine's is refused by the plugin, naming the field: here the other machine's.
r = guest_cert(e, "web", "get", "other", "--name", "db", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "dns_names")

# A person's issue: for the machine's own or granted names only; the key is made by the plugin, shown once and kept nowhere.
r = api_request("POST", certs + "/issue", body = {"machine": "db", "names": ["web"]})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "names")
r = api_request("POST", certs + "/issue", body = {"machine": "db", "client_auth": True, "lifetime_days": 1})
assert_eq(r["status"], 200, str(r))
res = r["json"]["metadata"]
assert_contains(res["private_key"], "PRIVATE KEY")
assert_eq(res["names"], ["db." + zone])
assert_true("no-store" in r["headers"].get("cache-control", ""), str(r["headers"]))
assert_true(res["not_after"] != "" and res["root"] != "")
dbc = [x for x in api_request("GET", certs + "/internal?machine=db")["json"]["metadata"]["certificates"]]
assert_eq((len(dbc), dbc[0]["by"], dbc[0]["client_auth"]), (1, "person", True), str(dbc))
assert_true("PRIVATE" not in str(api_request("GET", certs + "/issued")["json"]), "the log has no key")
assert_eq(api_request("POST", certs + "/issue", body = {"machine": "db", "lifetime_days": 91})["status"], 400)
# The environment CA signs only the zone: a name outside it is refused, naming the field, even for a person.
r = api_request("POST", certs + "/issue", body = {"machine": "db", "names": ["registry.example.org"]})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "names")

# The policy: 1 to 90 days.
for d in [0, 91]:
    r = api_request("PUT", certs + "/policy", body = {"lifetime_days": d})
    assert_eq(r["status"], 400, str(r))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/lifetime_days", str(r))
assert_eq(api_request("PUT", certs + "/policy", body = {"lifetime_days": 30})["json"]["metadata"]["lifetime_days"], 30)
assert_contains(cli("certs", "policy", "--env", e)["output"], "30 day")

# Revoking a certificate: the plugin says so, and the agent takes the files out (it looks every half minute; the fake looks sooner).
assert_eq(api_request("POST", certs + "/internal/" + "00" + "/revoke")["status"], 404)
assert_eq(api_request("POST", certs + "/internal/" + "00" + "/revoke")["json"]["metadata"]["code"], "no_such_certificate")
assert_eq(api_request("POST", certs + "/internal/" + c["serial"] + "/revoke")["status"], 200)
assert_true(api_request("GET", certs + "/internal?machine=web")["json"]["metadata"]["certificates"][0]["revoked"])
def gone():
    assert_eq(guest_file(e, "web", base + "cert.pem")["exists"], False, "the revoked certificate is still in the machine")
retry(gone, timeout = 150, every = 2)
assert_eq(guest_file(e, "web", base + "key.pem")["exists"], False)
assert_contains(guest_cert(e, "web", "list")["output"], "NAME")
assert_true(c["serial"] not in guest_cert(e, "web", "list")["output"], "the agent forgot it")

# A new certificate, then the grant goes: everything the machine holds is revoked and removed, and it can get no more.
guest_cert(e, "web", "get", "web")
assert_eq(guest_file(e, "web", base + "cert.pem")["exists"], True)
assert_eq(api_request("DELETE", certs + "/grants/web")["status"], 200)
assert_eq(api_request("DELETE", certs + "/grants/web")["status"], 200, "taking away what is not there is not an error")
assert_true(all([x["revoked"] for x in api_request("GET", certs + "/internal?machine=web")["json"]["metadata"]["certificates"]]))
retry(gone, timeout = 150, every = 2)
r = guest_cert(e, "web", "get", "web", check = False)
assert_true(r["code"] != 0 and "no grant" in r["output"], str(r))
# Declining: the proposal stays, declined, until the Vagrantfile changes.
assert_eq(api_request("POST", certs + "/grants/web/decline")["status"], 200)
pr = api_request("GET", certs + "/grants")["json"]["metadata"]["proposals"]
assert_eq([(p["machine"], p["state"]) for p in pr], [("web", "declined")], str(pr))
log = api_request("GET", certs + "/issued?kind=grant")["json"]["metadata"]["entries"]
assert_true(len(log) >= 3, str(log))

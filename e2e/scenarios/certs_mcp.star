describe("The certificate manager's MCP tools (docs/certificates.md, \"For an AI agent\"): with the machine's endpoint on and nothing granted the agent lists no certs tool and every call is refused; while the plugin is off a granted tool says so; granting the group `certs` lists exactly `certs_status` and `certs_list` (up to the whole environment) and not the trust report, and the group `certs-coverage` is for the machine itself only (a wider scope is refused naming /scope); what the agent reads is fingerprints, serial numbers, the machines' own names and dates, and never a private key (not the one a person's issue showed once), never a certificate in PEM, never what HTTPS inspection issued (the sites a machine visited), never what a person trusts (a pinned host) and never who revoked a certificate; the trust report is the machine's own agent's account of its own machine and no other's; a tool that issues, imports, revokes, grants or trusts does not exist and can never be granted, and the endpoint refuses a call to it; every call, refused ones too, is in the log.")
targets("fake", "podman", "host")
requires("egress", "daemon-control")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "machine_egress")
load("lib/plugin.star", "penable")
load("lib/introspect.star", "igrant", "irevoke", "iendpoint", "wait_connected", "ix", "listed", "refused", "by_gateway", "served", "words", "call", "log_of")

api = origin_start(name = "private-site.example.org", kind = "https")
env = env_put([proxy_machine("web", introspection = {}), proxy_machine("db")])
e = env["name"]
up(e)
egress_ready(e, "web")
certs = "/environments/" + e + "/certs"

# ---- the endpoint is on and nothing is granted ----
iendpoint(e, "web", True)
wait_connected(e, "web")
r = ix(e, "web", {"method": "tools/list"}, call("certs_status"), call("certs_list"), call("certs_trust_coverage"))
assert_eq([n for n in listed(r[0]) if n.startswith("certs")], [], "nothing is granted, nothing is listed")
assert_true(all([by_gateway(x) for x in r[1:]]), "nothing is granted, nothing is served: " + words(r[1]))

# ---- granted, and the plugin is off: the tool says what to do ----
igrant(e, "web", "certs", scope = "environment")
r = ix(e, "web", call("certs_status"))
assert_true(served(r[0]) and refused(r[0]), "the plugin is off: " + words(r[0]))
assert_contains(words(r[0]), "wei plugin enable certs")

# ---- the plugin is on, with what an agent must never learn of ----
penable(e, "certs")
egress_allow(e, "private-site.example.org", ports = [443], inspect = True)
def trusting():
    st = machine_egress(e, "web")["inspection"]
    assert_eq(st["state"], "ok", "the machine does not trust the CA yet: " + str(st))
    return st
inspection = retry(trusting, timeout = 90, every = 1)
r = proxy_https(e, "web", "private-site.example.org", requests = [{"path": "/diary"}], timeout = 60)
assert_eq(r["results"][0]["status"], 200, str(r))
pin = api_request("POST", certs + "/trust/pins", body = {"host": "corp-internal.example.net", "spki_sha256": "ab" * 32})
assert_eq(pin["status"], 200, str(pin))
assert_eq(api_request("PUT", certs + "/grants/web", body = {"names": ["api"]})["status"], 200)
assert_eq(api_request("PUT", certs + "/grants/db", body = {"names": []})["status"], 200)
guest_cert(e, "web", "get", "web")
issued = api_request("POST", certs + "/issue", body = {"machine": "db"})
assert_eq(issued["status"], 200, str(issued))
key = issued["json"]["metadata"]["private_key"]
serial = issued["json"]["metadata"]["serial"]
assert_contains(key, "PRIVATE KEY")
assert_eq(api_request("POST", certs + "/internal/" + serial + "/revoke")["status"], 200)
authority = api_request("GET", certs)["json"]["metadata"]["authority"]
zone = authority["zone"]

def clean(text):
    for secret in ["PRIVATE KEY", "BEGIN", key[40:80], "private-site.example.org", "corp-internal.example.net", "ab" * 32, "revoked_by"]:
        assert_true(secret not in text, "the answer holds " + secret[:20] + ": " + text)

# ---- the group `certs`: two reads, no trust report ----
r = ix(e, "web", {"method": "tools/list"})
assert_eq([n for n in listed(r[0]) if n.startswith("certs")], ["certs_list", "certs_status"], str(listed(r[0])))
status = [t for t in r[0]["result"]["tools"] if t["name"] == "certs_status"][0]
assert_true("only a person grants" in status["description"], status["description"])
# The endpoint runs at most two calls at once: two at a time.
r = ix(e, "web", call("certs_status"), call("certs_status", machine = "web")) + ix(e, "web", call("certs_list"), call("certs_list", machine = "db")) + ix(e, "web", call("certs_list", limit = 1))
for x in r:
    assert_true(served(x) and not refused(x), words(x))
    clean(words(x))
st = json.decode(words(r[0]))
assert_eq((st["present"], st["zone"], st["root"]["fingerprint"]), (True, zone, authority["environment"]["fingerprint"]), words(r[0]))
assert_eq((st["live_certificates"], st["revoked_certificates"], st["machines_with_a_grant"], st["pinned_upstream_keys"]), (2, 1, 2, 1), words(r[0]))
me = json.decode(words(r[1]))["machine"]
assert_eq((me["granted"], me["own"], me["names"], me["live_certificates"]), (True, "web." + zone, ["api." + zone], 1), words(r[1]))
every = json.decode(words(r[2]))["certificates"]
assert_eq(sorted([(c["machine"], c["state"], c["by"]) for c in every]), [("db", "revoked", "person"), ("web", "live", "agent")], words(r[2]))
assert_true(all([c["serial"] != "" and len(c["names"]) > 0 for c in every]), words(r[2]))
assert_eq([c["serial"] for c in json.decode(words(r[3]))["certificates"]], [serial], words(r[3]))
assert_true(json.decode(words(r[4]))["truncated"], words(r[4]))
assert_true(by_gateway(ix(e, "web", call("certs_trust_coverage"))[0]), "a grant of certs is not a grant of the trust report")
bad = ix(e, "web", call("certs_list", limit = 100000), call("certs_list", evil = "1")) + ix(e, "web", call("certs_status", machine = "../x"), call("certs_status", environment = "other"))
assert_true(all([refused(x) for x in bad]), "bad arguments are refused: " + str([words(x) for x in bad]))

# ---- the group `certs-coverage`: the machine itself, and its own report ----
assert_eq(igrant(e, "web", "certs-coverage", scope = "environment", expect = 400)["json"]["metadata"]["fields"][0]["pointer"], "/scope", "the trust report is for the machine itself")
assert_eq(igrant(e, "web", "certs_trust_coverage", scope = "machines", machines = ["db"], expect = 400)["json"]["metadata"]["fields"][0]["pointer"], "/scope")
igrant(e, "web", "certs-coverage")
r = ix(e, "web", {"method": "tools/list"}, call("certs_trust_coverage"), call("certs_trust_coverage", machine = "web"), call("certs_trust_coverage", machine = "db"))
assert_contains(listed(r[0]), "certs_trust_coverage")
assert_true(served(r[1]) and not refused(r[1]), words(r[1]))
cov = json.decode(words(r[1]))
assert_eq(cov["root_fingerprint"], authority["environment"]["fingerprint"], words(r[1]))
assert_eq([m["machine"] for m in cov["machines"]], ["web"], "an agent has its own machine's report alone: " + words(r[1]))
assert_true(cov["machines"][0]["holds_current_root"], words(r[1]))
assert_eq(cov["machines"][0]["state"], machine_egress(e, "web")["environment_trust"]["state"], words(r[1]))
assert_true(len([p for p in cov["machines"][0]["programs"] if p["state"] == "covered"]) >= 1, "the report says which programs trust the root: " + words(r[1]))
assert_eq(len(cov["machines"][0]["programs"]), len(machine_egress(e, "web")["environment_trust"]["coverage"]), "the report is the one the person sees")
clean(words(r[1]))
assert_true(by_gateway(r[3]), "another machine's report is not reachable at scope self: " + words(r[3]))

# ---- what does not exist, and can never be granted ----
for tool in ["certs_issue", "certs_import", "certs_client", "certs_revoke", "certs_grant", "certs_adopt", "certs_policy", "certs_rotate", "certs_trust_add", "certs_trust_pin", "certs_key", "certs_sign"]:
    g = igrant(e, "web", tool, expect = 400)
    assert_eq(g["json"]["metadata"]["fields"][0]["code"], "introspection_never", tool + ": " + str(g["json"]))
r = ix(e, "web", call("certs_issue", machine = "web"), call("certs_revoke", serial = serial), call("certs_trust_add", host = "x.example.org"))
assert_true(all([by_gateway(x) for x in r]), "a tool that issues, revokes or trusts is served: " + str([words(x) for x in r]))
assert_true(len([n for n in listed(ix(e, "web", {"method": "tools/list"})[0]) if n.startswith("certs")]) == 3)
# Nothing the agent did changed anything: the same certificates, the same trust, the same log.
assert_eq(len(api_request("GET", certs + "/internal")["json"]["metadata"]["certificates"]), 2)
assert_eq(len(api_request("GET", certs)["json"]["metadata"]["trust"]["pins"]), 1)

# ---- revoking takes effect at once, and every call is in the log ----
irevoke(e, "web", "certs", "environment")
r = ix(e, "web", {"method": "tools/list"}, call("certs_status"), call("certs_trust_coverage"))
assert_true("certs_status" not in listed(r[0]) and by_gateway(r[1]), "revoked, still served: " + words(r[1]))
assert_true(served(r[2]) and not refused(r[2]), "the other group is still granted: " + words(r[2]))
entries = [x for x in log_of(e, "web") if x.get("tool", "").startswith("certs")]
assert_true(len(entries) >= 10, "the log has the certs calls: " + str(len(entries)))
assert_true(any([x["result"] != "ok" for x in entries]), "refused calls are in the log too")

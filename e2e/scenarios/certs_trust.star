describe("What an environment trusts of the servers it talks to, kept by its certs plugin: a server whose authority the host does not know is refused and makes a request that a person can answer (the certificate is the one the host saw, never one that a machine sent), trusting it makes an anchor for that name only and the next connection is carried, dismissing it forgets it; a pin on a server's key must match as well (any of a name's pins is enough, a wrong one refuses the connection before anything is sent, and makes no request); removing an anchor or a pin takes effect at once; the changes are in the issuance log.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_path", "machine_egress")
load("lib/plugin.star", "penable", "pcall", "jbody")

api = origin_start(name = "api.example.org", kind = "https")
corp = origin_start(name = "corp.example.org", kind = "https", trusted = False)
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")
egress_allow(e, "api.example.org", ports = [443], inspect = True)
egress_allow(e, "corp.example.org", ports = [443], inspect = True)
def trusting():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok")
retry(trusting, timeout = 90, every = 1)
certs = "/environments/" + e + "/certs"

# An upstream with an authority the host does not know: refused, and a request is made.
r = proxy_https(e, "lab", "corp.example.org", path = "/x", timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_eq(origin_requests(corp), [], "the server that could not be verified saw nothing")
def asked():
    reqs = api_request("GET", certs + "/requests")["json"]["metadata"]
    assert_eq(len(reqs), 1, str(reqs))
    return reqs[0]
card = retry(asked, timeout = 30, every = 1)
assert_eq((card["host"], card["port"], card["self_signed"], card["machines"]), ("corp.example.org", 443, True, ["lab"]), str(card))
assert_eq(card["certificate"].strip(), corp["certificate"].strip(), "the certificate is the one the host saw")
assert_eq(len(api_request("GET", "/egress")["json"]["metadata"]["upstream_requests"]), 1)
assert_eq(len(api_request("GET", egress_path(e))["json"]["metadata"]["upstream_requests"]), 1)
assert_contains(cli("certs", "requests", "--env", e)["output"], "corp.example.org")

# Dismissed: forgotten, and made again by the next failure.
assert_eq(api_request("POST", certs + "/requests/" + card["id"], body = {"decision": "dismiss"})["status"], 200)
assert_eq(api_request("GET", certs + "/requests")["json"]["metadata"], [])
proxy_https(e, "lab", "corp.example.org", path = "/y", timeout = 60)
card = retry(asked, timeout = 30, every = 1)
# A certificate that comes with the answer is not a field of it.
assert_eq(api_request("POST", certs + "/requests/" + card["id"], body = {"decision": "trust", "certificate": "x"})["status"], 400)

# Trusted: an anchor for that name, and the next connection is carried.
out = cli("certs", "requests", "trust", card["id"], "--env", e)["output"]
assert_contains(out, "Trusted")
assert_eq(api_request("GET", certs + "/requests")["json"]["metadata"], [])
r = proxy_https(e, "lab", "corp.example.org", path = "/z", timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin corp.example.org GET /z"), str(r))
trust = api_request("GET", certs)["json"]["metadata"]["trust"]
assert_eq(len(trust["anchors"]), 1, str(trust))
assert_eq(trust["anchors"][0]["hosts"], ["corp.example.org"])
assert_contains(cli("certs", "trust", "--env", e)["output"], "corp.example.org")

# A pin: the wrong key refuses the connection before anything is sent, and makes no request.
wrong = "ab" * 32
r = api_request("POST", certs + "/trust/pins", body = {"host": "api.example.org", "spki_sha256": wrong})
assert_eq(r["status"], 200, str(r))
wrong_id = r["json"]["metadata"]["id"]
before = len(origin_requests(api))
r = proxy_https(e, "lab", "api.example.org", path = "/pinned", timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_contains(r["body"], "pin")
assert_eq(len(origin_requests(api)), before, "nothing was sent to the server")
assert_eq(api_request("GET", certs + "/requests")["json"]["metadata"], [], "a pin that does not match is not mended by trusting an authority")
# The right key as well: any of the name's pins is enough.
out = cli("certs", "trust", "pin", "api.example.org", "--spki-sha256", api["spki_sha256"], "--env", e)["output"]
assert_contains(out, api["spki_sha256"])
r = proxy_https(e, "lab", "api.example.org", path = "/pinned-ok", timeout = 60)
assert_eq(r["status"], 200, str(r))
# Removed: effective at once.
assert_eq(api_request("DELETE", certs + "/trust/" + wrong_id)["status"], 200)
r = proxy_https(e, "lab", "api.example.org", path = "/one-pin", timeout = 60)
assert_eq(r["status"], 200, str(r))
anchor_id = api_request("GET", certs)["json"]["metadata"]["trust"]["anchors"][0]["id"]
assert_eq(api_request("DELETE", certs + "/trust/" + anchor_id)["status"], 200)
r = proxy_https(e, "lab", "corp.example.org", path = "/gone", timeout = 60)
assert_eq(r["status"], 502, "the anchor is gone: " + str(r))

# Limits: a name is a name or one label of one; never everything.
r = api_request("POST", certs + "/trust/anchors", body = {"certificate": corp["certificate"], "hosts": ["*"]})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/hosts")

# The changes are in the log, with who made them.
log = api_request("GET", certs + "/issued?kind=trust")["json"]["metadata"]["entries"]
assert_true(len(log) >= 4, str(log))
assert_not_contains(str(log), "PRIVATE")
destroy(e)

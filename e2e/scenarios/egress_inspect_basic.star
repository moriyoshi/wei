describe("A rule with inspect has the host look inside HTTPS: the agent puts the environment's CA in the machine's trust store, the host ends the machine's TLS with a certificate for the name, judges the method and path of each request of a kept-alive connection, and talks to the real server over TLS of its own, which it verifies. A server it can't verify gets nothing; a client that needs HTTP/2 can't complete; removing the last rule that inspects takes the CA out again.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_log", "egress_path", "machine_egress")
load("lib/plugin.star", "penable")

api = origin_start(name = "api.example.org", kind = "https")
untrusted = origin_start(name = "self.example.org", kind = "tls")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")  # the CA of inspection is the certs plugin's: it has to be on

# No rule inspects: the inspection CA is in no machine and in no use (the plugin has made it, with the environment CA that the machines trust at once).
ca = api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]
assert_eq(ca["in_use"], False, str(ca))
assert_eq(machine_egress(e, "lab")["inspection"]["state"], "off")
def env_trusted():
    assert_eq(machine_egress(e, "lab")["environment_trust"]["state"], "ok")
retry(env_trusted, timeout = 90, every = 1)

# A rule that inspects: GET under /v1/ only.
rule = egress_allow(e, "api.example.org", ports = [443], inspect = True, methods = ["GET"], path_prefixes = ["/v1/"])
assert_true(rule["inspect"], str(rule))
egress_allow(e, "self.example.org", ports = [443], inspect = True)

def trusting():
    st = machine_egress(e, "lab")["inspection"]
    assert_eq(st["state"], "ok", "the machine does not trust the CA yet: " + str(st))
    return st
retry(trusting, timeout = 90, every = 1)
ca = api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]
assert_true(ca["present"] and ca["in_use"], str(ca))
assert_contains(ca["certificate"], "BEGIN CERTIFICATE")
assert_not_contains(ca["certificate"], "PRIVATE")
assert_not_contains(str(api_request("GET", egress_path(e))["json"]), "PRIVATE")

# Each request of a connection that is kept alive is judged: two go through on one CONNECT, the others are answered by the host.
r = proxy_https(e, "lab", "api.example.org", requests = [
    {"path": "/v1/a"},
    {"path": "/v1/b"},
    {"path": "/v1/a", "method": "POST", "body": "x"},
    {"path": "/admin"},
    {"path": "/v1/../admin"},
], timeout = 60)
rs = r["results"]
assert_eq([x["status"] for x in rs], [200, 200, 403, 403, 403], str(rs))
assert_eq(rs[0]["body"], "origin api.example.org GET /v1/a", str(rs[0]))
assert_eq(rs[2]["egress"], "denied", "the host's answer says so: " + str(rs[2]))
assert_contains(rs[2]["body"], "POST")
assert_eq(r["tunnels"], 3, "two requests shared a connection, each refusal ended one: " + str(r["tunnels"]))
seen = origin_requests(api)
assert_eq([(q["method"], q["path"]) for q in seen], [("GET", "/v1/a"), ("GET", "/v1/b")], "only the allowed requests reached the server: " + str(seen))
assert_eq(seen[0]["kind"], "https")
assert_true(len(egress_log(e, "restrict")) >= 3, "the audit says what was refused: " + str(egress_log(e)))

# A server whose certificate the host can't verify gets nothing, and the machine is told.
r = proxy_https(e, "lab", "self.example.org", path = "/x", timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_contains(r["body"], "verify")
assert_eq(origin_requests(untrusted), [], "the server that did not verify saw a handshake only")

# A program that needs HTTP/2 only can't complete its handshake with the host's certificate.
r = proxy_https(e, "lab", "api.example.org", path = "/v1/a", alpn = ["h2"], timeout = 60)
assert_true(r.get("error", "") != "", "an h2-only client completed: " + str(r))
assert_eq(len(origin_requests(api)), 2)

# The CA is made again: the machine gets the new one, and requests still work.
old = ca["fingerprint"]
new = api_request("POST", egress_path(e, "/ca/rotate"))["json"]["metadata"]
assert_ne(new["fingerprint"], old)
def new_ca_in_place():
    st = machine_egress(e, "lab")["inspection"]
    assert_eq((st["state"], st["fingerprint"]), ("ok", new["fingerprint"]), str(st))
retry(new_ca_in_place, timeout = 90, every = 1)
r = proxy_https(e, "lab", "api.example.org", path = "/v1/after-rotation", timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin api.example.org GET /v1/after-rotation"), str(r))

# No rule inspects any more: the CA goes out of the machine and is not in use.
rules = api_request("GET", egress_path(e, "/rules"))["json"]["metadata"]
for x in rules:
    assert_eq(api_request("DELETE", egress_path(e, "/rules/" + x["id"]))["status"], 200)
def gone():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "off")
retry(gone, timeout = 90, every = 1)
assert_eq(api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]["in_use"], False)
destroy(e)

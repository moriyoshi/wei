describe("HTTPS inspection on the transparent way out (the machine has no proxy settings): a rule with inspect makes the host end the machine's TLS with a certificate of the environment's CA (put in the machine's trust store by the agent) and judge the path of each request; the host adds the rule's header, which the machine never sees; a server the host can't verify gets nothing; removing the last inspecting rule takes the CA out. Same engine as the proxy way out (egress_inspect_basic), reached by the redirect of wei-isolate.")
targets("podman", "host")
requires("egress", "incus")
load("lib/egress.star", "transparent_machine", "egress_ready", "egress_allow", "egress_log", "egress_path", "machine_egress")
load("lib/plugin.star", "penable")

api = origin_start(name = "api.example.org", kind = "https")
untrusted = origin_start(name = "self.example.org", kind = "tls")
env = env_put([transparent_machine("lab")])
e = env["name"]
up(e)
st = egress_ready(e, "lab")
penable(e, "certs")  # the CA of inspection is the certs plugin's: it has to be on
assert_eq(st["via"], "transparent")
assert_eq(machine_egress(e, "lab")["inspection"]["state"], "off")
assert_eq(guest_exec(e, "lab", "env | grep -ci proxy; true")["output"].strip(), "0", "the machine has no proxy setting: the redirect is all there is")

# A rule that inspects: only paths under /v1/, and the host puts a header on every request.
rule = egress_allow(e, "api.example.org", ports = [443], inspect = True, path_prefixes = ["/v1/"], credentials = [{"header": "Authorization", "value": "Bearer E2E-TRANSPARENT-SECRET"}])
assert_true(rule["inspect"], str(rule))
egress_allow(e, "self.example.org", ports = [443], inspect = True)

def trusting():
    s = machine_egress(e, "lab")["inspection"]
    assert_eq(s["state"], "ok", "the machine does not trust the CA yet: " + str(s))
    return s
retry(trusting, timeout = 90, every = 1)
ca = api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]
assert_true(ca["present"] and ca["in_use"], str(ca))

# A program with no proxy: the name is looked up by the host's resolver, the connection is redirected, the host answers the TLS
# handshake with its own certificate, and judges the request after it.
r = direct_http(e, "lab", "api.example.org", 443, path = "/v1/a", tls = True, timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin api.example.org GET /v1/a"), str(r))
seen = origin_requests(api)
assert_eq([(q["method"], q["path"]) for q in seen], [("GET", "/v1/a")], str(seen))
assert_eq(seen[0]["kind"], "https")
assert_eq(seen[0]["auth"], "Bearer E2E-TRANSPARENT-SECRET", "the host added the rule's header: " + str(seen[0]))

# A path the rule does not cover is answered by the host; the server sees nothing of it.
r = direct_http(e, "lab", "api.example.org", 443, path = "/admin", tls = True, timeout = 60)
assert_eq(r["status"], 403, str(r))
assert_eq(len(origin_requests(api)), 1, "only the allowed request reached the server")
assert_true(len(egress_log(e, "restrict")) >= 1, "the audit says what was refused: " + str(egress_log(e)))

# The header never reaches the machine: not in the answer, not in the log.
assert_not_contains(str(r), "E2E-TRANSPARENT-SECRET")
assert_not_contains(str(api_request("GET", egress_path(e, "/log"))["json"]), "E2E-TRANSPARENT-SECRET")

# A server whose certificate the host can't verify gets nothing but a handshake.
r = direct_http(e, "lab", "self.example.org", 443, path = "/x", tls = True, timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_contains(r["body"], "verify")
assert_eq(origin_requests(untrusted), [], "the server that did not verify saw a handshake only")

# The CA is made again: the machine gets the new one, and the way out still works.
new = api_request("POST", egress_path(e, "/ca/rotate"))["json"]["metadata"]
assert_ne(new["fingerprint"], ca["fingerprint"])
def new_ca_in_place():
    s = machine_egress(e, "lab")["inspection"]
    assert_eq((s["state"], s["fingerprint"]), ("ok", new["fingerprint"]), str(s))
retry(new_ca_in_place, timeout = 90, every = 1)
r = direct_http(e, "lab", "api.example.org", 443, path = "/v1/after-rotation", tls = True, timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin api.example.org GET /v1/after-rotation"), str(r))

# No rule inspects any more: the CA goes out of the machine.
for x in api_request("GET", egress_path(e, "/rules"))["json"]["metadata"]:
    assert_eq(api_request("DELETE", egress_path(e, "/rules/" + x["id"]))["status"], 200)
def gone():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "off")
retry(gone, timeout = 90, every = 1)
assert_eq(api_request("GET", egress_path(e, "/ca"))["json"]["metadata"]["in_use"], False)
destroy(e)

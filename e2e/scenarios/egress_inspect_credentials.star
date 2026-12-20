describe("A rule of a person's own may have the host add a header (an API key) to the requests it lets through, for plain HTTP or inspected HTTPS: the header the machine sent is replaced, the value is write-only (never in a rule, the audit, an event or the machine), it can be replaced and cleared from the command line, and it is refused where it could go to another destination, in a Vagrantfile, and for a rule that does not inspect.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_log", "egress_path", "egress_rules", "machine_egress")
load("lib/plugin.star", "penable")

api = origin_start(name = "api.example.org", kind = "https")
mirror = origin_start(name = "mirror.example.org", kind = "http")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")  # the CA of inspection is the certs plugin's: it has to be on

def says_secret(what, secret):
    assert_not_contains(str(what), secret, "the value is in " + str(what)[:200])

# A rule with a header, made at the command line: the value comes from standard input, never from an argument.
r = cli("egress", "allow", "api.example.org", "--env", e, "--port", "443", "--inspect", "--method", "GET", "--header-stdin", "Authorization", stdin = "Bearer E2E-SECRET-1")
assert_contains(r["output"], "adds Authorization")
says_secret(r["output"], "E2E-SECRET-1")
rule = egress_rules(e)[0]
assert_eq([(c["header"], c["set"]) for c in rule["credentials"]], [("Authorization", True)], str(rule))
def trusting():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok")
retry(trusting, timeout = 90, every = 1)

# The machine sends its own Authorization; the server sees the host's, once.
r = proxy_https(e, "lab", "api.example.org", path = "/v1/x", headers = {"Authorization": "Bearer from-the-machine", "X-Wei-Record": "1"}, timeout = 60)
assert_eq(r["status"], 200, str(r))
q = origin_requests(api)[-1]
assert_eq(q["auth"], "Bearer E2E-SECRET-1", "the server saw " + str(q))
assert_not_contains(q["headers"]["authorization"], "from-the-machine")

# Nothing the daemon says has the value.
for what in [egress_rules(e), api_request("GET", egress_path(e))["json"], api_request("GET", "/egress")["json"], egress_log(e), machine_egress(e, "lab"),
             cli("egress", "rules", "--env", e)["output"], cli("egress", "--env", e)["output"], cli("egress", "log", "--env", e)["output"]]:
    says_secret(what, "E2E-SECRET")

# Replaced from the command line, then cleared.
cli("egress", "rules", "headers", rule["id"], "--env", e, "--header-stdin", "Authorization", stdin = "Bearer E2E-SECRET-2")
r = proxy_https(e, "lab", "api.example.org", path = "/v1/y", headers = {"Authorization": "guest"}, timeout = 60)
assert_eq(origin_requests(api)[-1]["auth"], "Bearer E2E-SECRET-2", str(r))
cli("egress", "rules", "headers", rule["id"], "--env", e, "--clear")
r = proxy_https(e, "lab", "api.example.org", path = "/v1/z", headers = {"Authorization": "guest"}, timeout = 60)
assert_eq(r["status"], 200, str(r))
assert_eq(origin_requests(api)[-1]["auth"], "guest", "a rule without headers leaves the machine's own alone")

# A value as an argument is refused, and not repeated.
r = cli("egress", "allow", "api.example.org", "--env", e, "--inspect", "--header", "Authorization=Bearer E2E-SECRET-3", check = False)
assert_ne(r["code"], 0)
says_secret(r["output"], "E2E-SECRET-3")

# Plain HTTP: the same, for a rule with protocol http.
r = api_request("POST", egress_path(e, "/rules"), body = {"host": "mirror.example.org", "ports": [80], "protocol": "http", "credentials": [{"header": "X-Api-Key", "value": "E2E-SECRET-4"}]})
assert_eq(r["status"], 200, str(r["json"]))
says_secret(r["json"], "E2E-SECRET-4")
r = proxy_http(e, "lab", "http://mirror.example.org/x", headers = {"X-Api-Key": "guest", "X-Wei-Record": "1"})
assert_eq(r["status"], 200, str(r))
q = origin_requests(mirror)[-1]
assert_eq(q.get("auth", ""), "")
assert_eq(q["headers"]["x-api-key"], "E2E-SECRET-4", str(q))

# Refused, naming the field: a rule that does not inspect, every host, an address, a header that frames the request.
for name, body, field in [
    ("not inspected", {"host": "api.example.org", "ports": [443], "protocol": "tls", "credentials": [{"header": "Authorization", "value": "E2E-SECRET-5"}]}, "/credentials"),
    ("every host", {"host": "*", "inspect": True, "credentials": [{"header": "Authorization", "value": "E2E-SECRET-5"}]}, "/credentials"),
    ("an address", {"host": "203.0.113.5", "inspect": True, "credentials": [{"header": "Authorization", "value": "E2E-SECRET-5"}]}, "/credentials"),
    ("a header of framing", {"host": "api.example.org", "inspect": True, "credentials": [{"header": "Content-Length", "value": "E2E-SECRET-5"}]}, "/credentials"),
]:
    r = api_request("POST", egress_path(e, "/rules"), body = body)
    assert_true(r["status"] >= 400 and r["status"] < 500, name + ": " + str(r["json"]))
    assert_contains(str(r["json"]), field, name)
    says_secret(r["json"], "E2E-SECRET-5")

# A Vagrantfile (a spec) can't carry one: there is no such member, and the answer does not repeat the value. (The raw request: the
# helper env_put builds the spec from the fields it knows and would drop the unknown one before the daemon saw it.)
def spec_with(rule):
    return {"project_path": env["project"], "owner": env["owner"], "machines": [proxy_machine("lab", allow = [rule])]}
r = api_request("PUT", "/environments/" + e, body = spec_with({"host": "api.example.org", "ports": [443], "inspect": True, "credentials": [{"header": "Authorization", "value": "E2E-SECRET-6"}]}))
assert_true(r["status"] >= 400 and r["status"] < 500, "a spec with credentials was accepted: " + str(r["json"]))
assert_contains(str(r["json"]), "credentials")
says_secret(r["json"], "E2E-SECRET-6")
# ... but the spec may say inspect.
r = api_request("PUT", "/environments/" + e, body = spec_with({"host": "api.example.org", "ports": [443], "inspect": True}))
assert_eq(r["status"], 200, str(r["json"]))
destroy(e)

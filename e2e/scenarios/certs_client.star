describe("A rule that inspects HTTPS may name a client certificate that a person imported (certificate and key, kept by the daemon: write-only, never in an answer, the audit log or a machine): the host presents it when the server asks for one (mutual TLS), only on the rule that names it, a server that refuses it is a readable 502 with an audit line, a rule from a Vagrantfile may name one that is not imported yet (its connections are refused with client_cert_missing until it is) and can never carry one, a certificate that rules use is not removed without force, and what ends within two weeks is a warning.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_path", "egress_rules", "egress_log", "machine_egress")
load("lib/plugin.star", "penable")

secure = origin_start(name = "mtls.example.org", kind = "https", client_auth = "require")
optional = origin_start(name = "optional.example.org", kind = "https", client_auth = "request")
refusing = origin_start(name = "refusing.example.org", kind = "https", client_auth = "require")
plain = origin_start(name = "api.example.org", kind = "https")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")
certs = "/environments/" + e + "/certs"

def says_key(what, key):
    for line in key.strip().split("\n")[1:-1]:
        assert_not_contains(str(what), line, "the key is in " + str(what)[:200])
    assert_not_contains(str(what), "PRIVATE KEY", "a key is in " + str(what)[:200])

# Import: the certificate from a file, the key from standard input (never an argument).
good = origin_client_cert(secure, name = "e2e-client")
dir = "/tmp/wei-e2e-client-cert"
sh("rm -rf %s && mkdir -p %s && cat > %s/cert.pem <<'WEI_PEM'\n%sWEI_PEM\n" % (dir, dir, dir, good["certificate"]))
r = cli("certs", "client", "import", "corp", "--cert", dir + "/cert.pem", "--key", "-", "--env", e, stdin = good["key"])
assert_contains(r["output"], "corp")
says_key(r["output"], good["key"])
listed = api_request("GET", certs + "/client")["json"]["metadata"]
assert_eq([c["name"] for c in listed], ["corp"], str(listed))
assert_eq((listed[0]["chain"], listed[0]["expired"], listed[0]["expires_soon"], listed[0]["rules"]), (1, False, False, []), str(listed))
assert_true("last_used" not in listed[0], "it has not been presented yet")
out = cli("certs", "client", "list", "--env", e)["output"]
assert_contains(out, "corp")
assert_not_contains(out, "WARNING")

# A rule must name a certificate that exists, naming the field; one that inspects may name it, and one that does not may not.
r = api_request("POST", egress_path(e, "/rules"), body = {"host": "mtls.example.org", "ports": [443], "inspect": True, "client_cert": "nope"})
assert_eq(r["status"], 400, str(r["json"]))
assert_contains(str(r["json"]), "/client_cert")
assert_contains(str(r["json"]), "no_such_client_cert")
r = api_request("POST", egress_path(e, "/rules"), body = {"host": "mtls.example.org", "ports": [443], "client_cert": "corp"})
assert_eq(r["status"], 400, str(r["json"]))
assert_contains(str(r["json"]), "/client_cert")
out = cli("egress", "allow", "mtls.example.org", "--env", e, "--port", "443", "--inspect", "--client-cert", "corp")["output"]
assert_contains(out, "client certificate corp")
cli("egress", "allow", "optional.example.org", "--env", e, "--port", "443", "--inspect")  # asks, goes on without; names none
cli("egress", "allow", "api.example.org", "--env", e, "--port", "443", "--inspect", "--client-cert", "corp")  # never asks
def trusting():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok")
retry(trusting, timeout = 90, every = 1)

# The host presents it to the server that asks, and the server (which requires one) answers.
r = proxy_https(e, "lab", "mtls.example.org", path = "/who", timeout = 60)
assert_eq(r["status"], 200, str(r))
assert_eq(origin_requests(secure)[-1]["client"], "e2e-client", str(origin_requests(secure)))
# The rule that names none presents none, though its server asked; the one that names it presents it only where it is asked.
r = proxy_https(e, "lab", "optional.example.org", path = "/who", timeout = 60)
assert_eq(r["status"], 200, str(r))
assert_eq(origin_requests(optional)[-1].get("client", ""), "", str(origin_requests(optional)))
assert_eq(proxy_https(e, "lab", "api.example.org", path = "/who", timeout = 60)["status"], 200)
assert_eq(origin_requests(plain)[-1].get("client", ""), "")
# The machine can't choose: its own headers say nothing about certificates, and it has no way to name one.
c = [x for x in api_request("GET", certs + "/client")["json"]["metadata"] if x["name"] == "corp"][0]
assert_true("last_used" in c, "the use is kept: " + str(c))
assert_eq(len(c["rules"]), 2, str(c))
# One line of the audit log for the certificate, the host and the day.
proxy_https(e, "lab", "mtls.example.org", path = "/again", timeout = 60)
used = [x for x in egress_log(e, "client_cert")]
assert_eq(len(used), 1, str(used))
assert_eq(used[0]["destination"], "mtls.example.org")
assert_contains(used[0]["detail"], "corp")

# A server that does not accept it: a readable 502 and an audit line, and the server saw no request.
bad = origin_client_cert(refusing, name = "e2e-stranger", rogue = True)
assert_eq(api_request("POST", certs + "/client", body = {"name": "stranger", "certificate": bad["certificate"], "private_key": bad["key"]})["status"], 200)
rogue_rule = api_request("POST", egress_path(e, "/rules"), body = {"host": "refusing.example.org", "ports": [443], "inspect": True, "client_cert": "stranger"})["json"]["metadata"]
before = len(origin_requests(refusing))
r = proxy_https(e, "lab", "refusing.example.org", path = "/refused", timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_contains(r["body"], "did not accept the client certificate stranger")
assert_eq(len(origin_requests(refusing)), before, "the server saw nothing")
def audited():
    assert_true(len([x for x in egress_log(e, "restrict") if "stranger" in x["detail"]]) > 0, str(egress_log(e)))
retry(audited, timeout = 20, every = 0.5)
assert_eq(api_request("DELETE", egress_path(e, "/rules/" + rogue_rule["id"]))["status"], 200)
assert_eq(api_request("DELETE", certs + "/client/stranger")["status"], 200)

# A server that asks, and a rule that names no certificate: it says so.
plain_rule = [x for x in egress_rules(e) if x["host"] == "mtls.example.org" and x.get("client_cert") == "corp"][0]
assert_eq(api_request("PATCH", egress_path(e, "/rules/" + plain_rule["id"]), body = {"host": "mtls.example.org", "ports": [443], "inspect": True})["status"], 200)
r = proxy_https(e, "lab", "mtls.example.org", path = "/none", timeout = 60)
assert_eq(r["status"], 502, str(r))
assert_contains(r["body"], "client_cert")
assert_eq(api_request("PATCH", egress_path(e, "/rules/" + plain_rule["id"]), body = {"host": "mtls.example.org", "ports": [443], "inspect": True, "client_cert": "corp"})["status"], 200)
assert_eq(proxy_https(e, "lab", "mtls.example.org", path = "/back", timeout = 60)["status"], 200)

# Removing what rules use is refused, naming them; forced, the rules keep the name and their connections are refused until it is imported again.
r = api_request("DELETE", certs + "/client/corp")
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "client_cert_in_use")
assert_contains(str(r["json"]), "mtls.example.org")
r = cli("certs", "client", "rm", "corp", "--env", e, check = False)
assert_ne(r["code"], 0)
assert_eq(cli("certs", "client", "rm", "corp", "--env", e, "--force")["code"], 0)
assert_eq(api_request("GET", certs + "/client/corp")["status"], 404)
missing = [x for x in egress_rules(e) if x.get("client_cert") == "corp"]
assert_true(len(missing) == 2 and all([x.get("client_cert_missing") for x in missing]), str(missing))
assert_contains(cli("egress", "rules", "--env", e)["output"], "NOT IMPORTED")
before = len(origin_requests(secure))
r = proxy_https(e, "lab", "mtls.example.org", path = "/missing", timeout = 60)
assert_eq((r["status"], r["egress"]), (503, "client_cert_missing"), str(r))
assert_contains(r["body"], "corp")
assert_eq(len(origin_requests(secure)), before, "the server saw nothing")
r = cli("certs", "client", "import", "corp", "--cert", dir + "/cert.pem", "--key", "-", "--env", e, stdin = good["key"])
assert_eq(proxy_https(e, "lab", "mtls.example.org", path = "/restored", timeout = 60)["status"], 200)

# What is refused, naming the field: nothing is kept.
other = origin_client_cert(secure, name = "e2e-other")
for what, body, field in [
    ("a key that does not match", {"name": "x", "certificate": good["certificate"], "private_key": other["key"]}, "/private_key"),
    ("the key as the certificate", {"name": "x", "certificate": good["key"], "private_key": good["key"]}, "/certificate"),
    ("an expired certificate", {"name": "x", "certificate": origin_client_cert(secure, days = -3)["certificate"], "private_key": good["key"]}, "/certificate"),
    ("a PKCS#12 file", {"name": "x", "certificate": "PK\u0003\u0004 not pem", "private_key": good["key"]}, "/certificate"),
    ("an encrypted key", {"name": "x", "certificate": good["certificate"], "private_key": "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n"}, "/private_key"),
    ("a name that is a path", {"name": "../x", "certificate": good["certificate"], "private_key": good["key"]}, "/name"),
]:
    r = api_request("POST", certs + "/client", body = body)
    assert_eq(r["status"], 400, what + ": " + str(r["json"]))
    assert_contains(str(r["json"]), field, what)
    says_key(r["json"], good["key"])
    says_key(r["json"], other["key"])
assert_eq([c["name"] for c in api_request("GET", certs + "/client")["json"]["metadata"]], ["corp"])

# A Vagrantfile (a spec) may name a certificate that is not imported yet and can never carry one: the rule is kept and says it is missing.
def spec_with(rule):
    return {"project_path": env["project"], "owner": env["owner"], "machines": [proxy_machine("lab", allow = [rule])]}
for field in ["private_key", "key", "pem", "pkcs12", "certificate"]:
    rule = {"host": "later.example.org", "ports": [443], "inspect": True, "client_cert": "later"}
    rule[field] = "x"
    r = api_request("PUT", "/environments/" + e, body = spec_with(rule))
    assert_true(r["status"] >= 400 and r["status"] < 500, field + ": a spec with key material was accepted: " + str(r["json"]))
    assert_contains(str(r["json"]), field)
r = api_request("PUT", "/environments/" + e, body = spec_with({"host": "later.example.org", "ports": [443], "inspect": True, "client_cert": "later"}))
assert_eq(r["status"], 200, str(r["json"]))
later = [x for x in egress_rules(e) if x["host"] == "later.example.org"]
assert_eq(len(later), 1, str(later))
assert_eq((later[0]["source"], later[0]["client_cert"], later[0].get("client_cert_missing")), ("spec", "later", True), str(later))
r = api_request("PUT", "/environments/" + e, body = spec_with({"host": "later.example.org", "ports": [443], "client_cert": "later"}))
assert_true(r["status"] >= 400 and r["status"] < 500, "a client certificate without inspect: " + str(r["json"]))
assert_contains(str(r["json"]), "client_cert")

# What ends within two weeks is a warning, in the list and at the command line.
soon = origin_client_cert(secure, name = "e2e-soon", days = 5)
assert_eq(api_request("POST", certs + "/client", body = {"name": "soon", "certificate": soon["certificate"], "private_key": soon["key"]})["status"], 200)
s = [c for c in api_request("GET", certs + "/client")["json"]["metadata"] if c["name"] == "soon"][0]
assert_eq((s["expires_soon"], s["expired"]), (True, False), str(s))
assert_contains(cli("certs", "client", "list", "--env", e)["output"], "WARNING")

# Nothing the daemon says has the key.
for what in [api_request("GET", certs)["json"], api_request("GET", certs + "/client")["json"], api_request("GET", certs + "/client/corp")["json"], egress_rules(e),
             api_request("GET", egress_path(e))["json"], api_request("GET", "/egress")["json"], egress_log(e), machine_egress(e, "lab"),
             cli("certs", "client", "list", "--env", e)["output"], cli("certs", "client", "show", "corp", "--env", e)["output"],
             cli("egress", "rules", "--env", e)["output"], cli("egress", "log", "--env", e)["output"]]:
    says_key(what, good["key"])
assert_contains(cli("certs", "client", "show", "corp", "--pem", "--env", e)["output"], "BEGIN CERTIFICATE")
sh("rm -rf " + dir)
destroy(e)

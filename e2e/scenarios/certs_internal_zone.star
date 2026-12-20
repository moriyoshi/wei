describe("Two machines of an environment reach each other by name over HTTPS: one gets a certificate for its own name with `wei-agent cert get` (the key is made in the machine and never leaves it), the other resolves that name in the environment's zone with the daemon's DNS (the zone is never looked up outside and no rule can name it) and verifies the certificate against the environment's root that the agent put in its trust store; by address the same certificate is refused, and what the plugin revoked is removed from the machine.")
targets("podman", "host")
requires("egress", "incus")
load("lib/egress.star", "transparent_machine", "egress_ready", "egress_path", "machine_egress")
load("lib/plugin.star", "penable", "mcall", "jbody")

env = env_put([transparent_machine("web"), transparent_machine("db")])
e = env["name"]
up(e)
egress_ready(e, "web")
egress_ready(e, "db")
penable(e, "certs")
certs = "/environments/" + e + "/certs"
zone = jbody(mcall(e, "web", "GET", "/v1/internal/mine", relay = "certs", plugin = "certs"))["zone"]
addr = json.decode(incus_query("/1.0/instances/" + instance(e, "web"))["config"]["user.wei.egress"])["address"]
assert_true(addr.startswith("10.99."), addr)

# No rule can make the host inspect (or allow) what is the environment's own: a name of its zone, an address of its peers range.
for host in ["web." + zone, "*." + zone, addr, "10.99.0.0/16"]:
    r = api_request("POST", egress_path(e, "/rules"), body = {"host": host, "ports": [8443], "inspect": True})
    assert_eq(r["status"], 400, host + ": " + str(r))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/host", str(r))

# The plugin being on makes the machines hold the environment CA (they verify each other's certificates against it) with no setup step; no rule inspects anything, so
# they do not hold the inspection CA.
assert_eq(api_request("PUT", certs + "/grants/web", body = {"names": []})["status"], 200)
assert_contains(cli("certs", "grant", "db", "--env", e)["output"], "db." + zone)
def trusting():
    for m in ["web", "db"]:
        s = machine_egress(e, m)["environment_trust"]
        assert_eq(s["state"], "ok", m + ": " + str(s))
        assert_eq(machine_egress(e, m)["inspection"]["state"], "off", m + " holds the inspection CA with no rule that inspects")
retry(trusting, timeout = 150, every = 2)
root = api_request("GET", certs)["json"]["metadata"]["authority"]
assert_true(root["present"], str(root))
assert_eq(machine_egress(e, "db")["environment_trust"]["fingerprint"], root["environment"]["fingerprint"], "the machine holds the environment CA")
assert_eq(root["environment"]["constraints"]["permitted_dns"], [zone], str(root["environment"]["constraints"]))

# The daemon's DNS answers the zone: a machine's own name resolves to its address on the peers network; what is not a machine does not exist.
out = guest_exec(e, "db", "getent hosts web." + zone)["output"]
assert_contains(out, addr)
assert_eq(guest_exec(e, "db", "getent hosts nobody." + zone + " >/dev/null 2>&1; echo $?")["output"].strip() != "0", True, "a name of the zone that is no machine's does not resolve")

# The certificate: the key is made in the machine, and the files are what the agent says.
r = guest_cert(e, "web", "get", "web")
assert_contains(r["output"], "web." + zone)
key = guest_file(e, "web", "/run/wei-agent/certs/web/key.pem")
assert_eq((key["exists"], key["mode"]), (True, "600"), str(key))
assert_true(key["content"] not in str(api_request("GET", certs + "/internal")["json"]), "the plugin does not hold the key")

server = """import http.server, ssl
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        b = b"hello-from-web\\n"
        self.send_response(200); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain("/run/wei-agent/certs/web/fullchain.pem", "/run/wei-agent/certs/web/key.pem")
s = http.server.HTTPServer(("0.0.0.0", 8443), H)
s.socket = ctx.wrap_socket(s.socket, server_side=True)
s.serve_forever()
"""
guest_exec(e, "web", "cat > /tmp/https_srv.py <<'PY'\n" + server + "PY\nsetsid nohup python3 /tmp/https_srv.py >/tmp/https_srv.log 2>&1 < /dev/null &\nsleep 1")
client = """import ssl, sys, urllib.request
try:
    print(urllib.request.urlopen(sys.argv[1], timeout=10).read().decode().strip())
except Exception as x:
    print("FAILED", type(x).__name__, x)
"""
guest_exec(e, "db", "cat > /tmp/https_cli.py <<'PY'\n" + client + "PY")
def reached():
    out = guest_exec(e, "db", "python3 -I /tmp/https_cli.py https://web.%s:8443/" % zone)["output"]
    assert_contains(out, "hello-from-web")
retry(reached, timeout = 60, every = 2)

# By address the same certificate is refused: it has no address in it, and a name is what it vouches for.
out = guest_exec(e, "db", "python3 -I /tmp/https_cli.py https://%s:8443/" % addr)["output"]
assert_contains(out, "FAILED")
assert_true("hello-from-web" not in out, out)

# The machine can't have a name that is not its own, whatever its request says.
r = guest_cert(e, "db", "get", "web", check = False)
assert_true(r["code"] != 0, str(r))
assert_contains(r["output"], "dns_names")
assert_eq(guest_file(e, "db", "/run/wei-agent/certs/web/cert.pem")["exists"], False)

# What the plugin revokes is removed from the machine by its agent (it looks every half minute).
serial = api_request("GET", certs + "/internal?machine=web")["json"]["metadata"]["certificates"][0]["serial"]
assert_eq(api_request("POST", certs + "/internal/" + serial + "/revoke")["status"], 200)
def gone():
    assert_eq(guest_file(e, "web", "/run/wei-agent/certs/web/cert.pem")["exists"], False, "the revoked certificate is still in the machine")
retry(gone, timeout = 120, every = 3)

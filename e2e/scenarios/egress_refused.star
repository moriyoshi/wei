describe("What is never reachable stays unreachable whatever anyone says: private, loopback, link-local and metadata addresses, the host's own addresses, names that end in .local or .internal or resolve to such an address. A machine is refused at once with no question; a person can't save a rule that allows them, a rule for `*` does not reach them, and nothing connects to them.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_rules", "egress_path", "egress_allow", "egress_log")

# A name that resolves to private addresses (rebinding): the daemon refuses at the address, after resolving.
rebind = origin_start(name = "rebind.example.org", addr = "10.9.9.9", kind = "http")
mixed_ok = origin_start(name = "mixed.example.org", kind = "http")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")

# Even an allow-everything rule does not reach them.
egress_allow(e, "*")
egress_allow(e, "*.example.org")

def refused(host, port = 80):
    r = proxy_connect(e, "lab", host, port, timeout = 20)
    assert_eq(r["status"], 403, "%s:%d: %s" % (host, port, str(r)))
    assert_eq(r["egress"], "refused", "%s:%d is refused as never reachable: %s" % (host, port, str(r)))

for host in ["10.0.0.1", "10.255.255.254", "127.0.0.1", "127.1.2.3", "169.254.169.254", "172.16.0.1", "192.168.1.1", "100.64.0.1", "0.0.0.0",
             "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "fd12:3456::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "ff02::1", "localhost",
             "printer.local", "db.internal", "x.localhost"]:
    refused(host)
refused("169.254.169.254", 443)

# The addresses of the computer the daemon runs on, each of them.
mine = sh("ip -o addr show 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | sort -u")["output"].split()
assert_true(len(mine) >= 1, "the host has addresses")
for a in mine:
    refused(a)
    refused(a, 8443)

# A name that resolves to a private address is refused, and nothing was dialed.
r = proxy_http(e, "lab", "http://rebind.example.org/")
assert_eq(r["status"], 403, str(r))
assert_eq(r["egress"], "refused")
assert_eq(origin_requests(rebind), [])
r = proxy_http(e, "lab", "http://mixed.example.org/")
assert_eq(r["status"], 200, "a name with a public answer works: " + str(r))

# Nobody was asked about any of it, and the audit says what was refused.
assert_eq([p for p in api_request("GET", egress_path(e, "/pending"))["json"]["metadata"] if p["state"] == "waiting"], [])
assert_true(len(egress_log(e, "refuse")) >= 1)

# A rule can't allow them either: the API names the field and says why.
for host in ["10.0.0.0/8", "127.0.0.1", "169.254.169.254", "192.168.0.0/16", "100.64.0.0/10", "::1", "fe80::/10", "224.0.0.0/4", "localhost", "*.localhost", "**.localhost", "**.local", "**.internal", "printer.local"] + mine:
    r = api_request("POST", egress_path(e, "/rules"), body = {"host": host})
    assert_eq(r["status"], 400, host + ": " + str(r["json"]))
    f = r["json"]["metadata"]["fields"][0]
    assert_eq(f["pointer"], "/host")
    assert_eq(f["code"], "egress_refused_destination", host)
# A star anywhere but the whole host or the first label (`*.` one label, `**.` any depth) is refused, naming the field.
for host in ["a*.example.org", "*x.example.org", "x.*.example.org", "***.example.org", "**", "**.", "*."]:
    r = api_request("POST", egress_path(e, "/rules"), body = {"host": host})
    assert_eq(r["status"], 400, host + ": " + str(r["json"]))
    assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/host", host)
# ... and not through the spec of an environment.
bad = proxy_machine("bad", allow = [{"host": "10.0.0.0/8"}])
r = api_request("PUT", "/environments/" + e, body = {"project_path": env["project"], "owner": {"uid": 1000, "gid": 1000}, "machines": [bad]})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machines/0/egress/allow/0/host")

# Nothing ever reached an origin of the private addresses.
assert_eq(origin_requests(mixed_ok)[0]["path"], "/")
destroy(e)

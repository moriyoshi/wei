describe("A machine whose only way out is the proxy of its guest agent reaches an origin that a rule allows (a plain request, a big download, an upload), is refused where no rule says yes, and the daemon counts and logs what happened. The origin is a server the scenario started outside the machine; the daemon's policy treats its address as any public address.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_log", "egress_path")

mirror = origin_start(name = "mirror.example.org", kind = "http")
env = env_put([proxy_machine("lab", allow = [{"host": "mirror.example.org", "ports": [80]}])])
e = env["name"]
up(e)
st = egress_ready(e, "lab")
assert_eq(st["via"], "proxy")
assert_eq(st["isolation"], "alone")

# A plain request through the proxy, as a program that has http_proxy set makes it.
r = proxy_http(e, "lab", "http://mirror.example.org/debian/dists/x")
assert_eq(r["status"], 200, str(r))
assert_eq(r["body"], "origin mirror.example.org GET /debian/dists/x")
seen = origin_requests(mirror)
assert_eq(len(seen), 1)
assert_eq(seen[0]["host"], "mirror.example.org")
assert_eq(seen[0]["path"], "/debian/dists/x")

# A big download and an upload: the bytes arrive whole.
size = 20 * 1024 * 1024
r = proxy_http(e, "lab", "http://mirror.example.org/bulk/%d" % size, timeout = 120)
assert_eq(r["status"], 200)
assert_eq(r["length"], size, "the download is whole")
r = proxy_http(e, "lab", "http://mirror.example.org/echo", method = "POST", body_size = 100000)
assert_eq(r["status"], 200)
assert_eq(r["length"], 100000)

# What the host looked up for the machine is kept (it names the destination of a prompt for a bare address).
m = api_request("GET", "/environments/" + e + "/machines/lab/egress")["json"]["metadata"]
assert_true("mirror.example.org" in [l["name"] for l in m["lookups"]], "the lookup: " + str(m["lookups"]))
assert_true(m["counters"]["allowed"] >= 3, str(m["counters"]))

# No rule, nobody to ask (ask is off for this machine): refused with the reason, and nothing reaches the origin.
other = origin_start(name = "other.example.org", kind = "http")
env_put([proxy_machine("lab", allow = [{"host": "mirror.example.org", "ports": [80]}], ask = False)], update = env)
r = proxy_http(e, "lab", "http://other.example.org/")
assert_eq(r["status"], 403)
assert_eq(r["egress"], "denied")
assert_contains(r["body"], "wei egress:")
assert_eq(origin_requests(other), [])

# The rules and the audit are the daemon's.
rules = api_request("GET", egress_path(e, "/rules"))["json"]["metadata"]
assert_eq([x["host"] for x in rules], ["mirror.example.org"])
assert_eq(rules[0]["source"], "spec")
assert_true(len(egress_log(e, "deny")) >= 1, "the denial is in the log")
destroy(e)

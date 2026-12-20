describe("HTTPS inspection fails closed while the certs plugin is not running: a plugin that crashes once is started again with its data (the same CA); one that keeps failing is given up on, and then a connection that a rule inspects is carried only for a name whose leaf the daemon holds and that is still valid (a name visited before keeps working, nothing is renewed meanwhile), and every other is refused at once with X-Wei-Egress: inspection_down (HTTP 503), never carried uninspected or with another authority's certificate; an environment that opts out (`wei certs outage --strict`) refuses all of them; the machine's inspection state is down naming the plugin, the egress overview lists the environment (serving_cached) and the log says why and that the cache is serving; a plugin turned off is refused the same way whatever is cached, and says how to turn it on, and a rule that inspects can't be made; turning it on again finds the same CA and the connections are carried.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_path", "egress_log", "machine_egress")
load("lib/plugin.star", "penable", "pdisable", "pget", "pwait", "pcall", "jbody")

api = origin_start(name = "api.example.org", kind = "https")
other = origin_start(name = "other.example.org", kind = "https")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")
egress_allow(e, "api.example.org", ports = [443], inspect = True)
egress_allow(e, "other.example.org", ports = [443], inspect = True)
def trusting():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok")
retry(trusting, timeout = 90, every = 1)
root = jbody(pcall(e, "GET", "/v1/ca", name = "certs"))["inspection"]["fingerprint"]
r = proxy_https(e, "lab", "api.example.org", path = "/v1/before", timeout = 60)
assert_eq(r["status"], 200, str(r))
assert_eq(len(origin_requests(api)), 1)

# The plugin crashes once: the daemon starts it again with its data, and the same CA is there.
r = pcall(e, "POST", "/v1/crash", name = "certs")
assert_eq(r["status"], 202, str(r))
def restarted():
    p = pget(e, "certs")
    assert_eq((p["state"], p["restarts"]), ("running", 1), str(p))
retry(restarted, timeout = 150)
assert_eq(jbody(pcall(e, "GET", "/v1/ca", name = "certs"))["inspection"]["fingerprint"], root, "the authority is in the plugin's volume: the same root after a crash")
r = proxy_https(e, "lab", "api.example.org", path = "/v1/after-crash", timeout = 60)
assert_eq(r["status"], 200, str(r))

# It keeps failing and is given up on. The daemon holds a leaf for api.example.org (visited above) and none for other.example.org.
def crash_until_error():
    p = pget(e, "certs")
    if p["state"] == "error":
        return p
    if p["state"] == "running":
        api_request("POST", "/environments/" + e + "/plugins/certs/:call", body = {"method": "POST", "path": "/v1/crash"})
    fail("still " + p["state"])
p = retry(crash_until_error, timeout = 300, every = 0.5)
seen = len(origin_requests(api))
seen_other = len(origin_requests(other))

# The default: a name with a cached leaf that is still valid goes on (verified against the machine's trust, as before), and nothing asks the plugin.
r = proxy_https(e, "lab", "api.example.org", path = "/v1/while-down", timeout = 60)
assert_eq(r["status"], 200, str(r))
assert_eq(len(origin_requests(api)), seen + 1, "the cached name was carried")
# A name the daemon holds no leaf for is refused at once with the word, never carried uninspected and never with another authority's certificate.
r = proxy_https(e, "lab", "other.example.org", path = "/v1/uncached", ca = "insecure", timeout = 60)
assert_eq((r["status"], r["egress"]), (503, "inspection_down"), str(r))
assert_contains(r["body"], "certs")
assert_eq(len(origin_requests(other)), seen_other, "nothing reached the server of the name with no leaf")
def down():
    st = machine_egress(e, "lab")["inspection"]
    assert_eq(st["state"], "down", str(st))
    assert_contains(st["reason"], "certs")
retry(down, timeout = 60, every = 1)
ov = api_request("GET", "/egress")["json"]["metadata"]
auth = [a for a in ov["authorities"] if a["environment"] == e]
assert_eq(len(auth), 1, str(ov["authorities"]))
assert_eq((auth[0]["ready"], auth[0]["state"], auth[0].get("serving_cached", False)), (False, "error", True), str(auth))
assert_contains(cli("certs", "--env", e)["output"], "error")
def says_cache_serves():
    assert_true("still carried" in str(egress_log(e, "restrict")), "the log says why, and that the cache is serving: " + str(egress_log(e)))
retry(says_cache_serves, timeout = 30, every = 1)

# An environment that opts out gets strict refusal: the name with the leaf too.
assert_contains(cli("certs", "outage", "--strict", "--env", e)["output"], "strict")
assert_eq(api_request("GET", "/environments/" + e + "/egress/inspection")["json"]["metadata"]["serve_cached_leaves"], False)
r = proxy_https(e, "lab", "api.example.org", path = "/v1/strict", ca = "insecure", timeout = 60)
assert_eq((r["status"], r["egress"]), (503, "inspection_down"), str(r))
assert_eq(len(origin_requests(api)), seen + 1, "nothing reached the server")
ov = api_request("GET", "/egress")["json"]["metadata"]
auth = [a for a in ov["authorities"] if a["environment"] == e]
assert_eq(auth[0].get("serving_cached", False), False, str(auth))
cli("certs", "outage", "--serve-cached", "--env", e)
r = proxy_https(e, "lab", "api.example.org", path = "/v1/cache-again", timeout = 60)
assert_eq(r["status"], 200, str(r))
seen = len(origin_requests(api))

# Turned off and on again by a person: the same CA (the data stayed), and the connections are carried again.
pdisable(e, "certs")
r = proxy_https(e, "lab", "api.example.org", path = "/v1/off", ca = "insecure", timeout = 60)
assert_eq((r["status"], r["egress"]), (503, "inspection_down"), str(r))
assert_contains(r["body"], "not turned on")
assert_contains(r["body"], "wei plugin enable certs")
assert_eq(len(origin_requests(api)), seen, "a plugin that is off serves nothing from the cache")
retry(down, timeout = 60, every = 1)
r = cli("egress", "allow", "third.example.org", "--env", e, "--port", "443", "--inspect", check = False)
assert_true(r["code"] != 0 and "certs" in r["output"], "a new rule that inspects is refused: " + str(r))
penable(e, "certs")
retry(trusting, timeout = 90, every = 1)
assert_eq(jbody(pcall(e, "GET", "/v1/ca", name = "certs"))["inspection"]["fingerprint"], root, "the data stayed")
r = proxy_https(e, "lab", "api.example.org", path = "/v1/again", timeout = 60)
assert_eq(r["status"], 200, str(r))
ov = api_request("GET", "/egress")["json"]["metadata"]
assert_eq([a for a in ov["authorities"] if a["environment"] == e], [])
destroy(e)

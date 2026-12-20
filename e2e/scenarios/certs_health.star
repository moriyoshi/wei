describe("The certificate manager reports its health to the daemon: the environment CA and the inspection CA with the inspection issuer (present, and how long they last), the internal issuer for the machines' own certificates, the issuance log (writable, its size) and the trust list (readable, how many anchors and pins it holds). With no authority yet the certificate checks say so and are ok; once a rule that inspects makes the authority the checks carry the days left of each certificate; and the plugin is healthy at rest. `wei plugin status certs` prints it.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "machine_egress")
load("lib/plugin.star", "penable", "phealth", "pprobe")

env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")
h = phealth(e, "ok", name = "certs")
checks = {c["name"]: c for c in h["checks"]}
assert_eq(sorted(checks.keys()), ["environment-ca", "inspection-ca", "inspection-issuer", "internal-certificates", "internal-issuer", "log", "trust"], str(h))
assert_contains(checks["internal-certificates"]["detail"], "0 live")
assert_contains(checks["environment-ca"]["detail"], "no authority yet")
assert_eq(checks["trust"]["unit"], "entries")
assert_contains(checks["trust"]["detail"], "0 anchors, 0 pins")

# The plugin makes both authorities when it is first asked (the machines get the environment CA at once): the checks say how long each certificate lasts.
egress_allow(e, "api.example.org", ports = [443], inspect = True)
def trusting():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok")
retry(trusting, timeout = 90, every = 1)
def made():
    c = {x["name"]: x for x in pprobe(e, "certs")["health"]["checks"]}
    assert_eq(c["environment-ca"]["unit"], "days", str(c))
    return c
c = retry(made, timeout = 90, every = 1.2)
assert_true(c["environment-ca"]["value"] > 365 * 4, "the environment CA lasts five years: " + str(c["environment-ca"]))
assert_true(c["inspection-ca"]["value"] > 365 * 4, "the inspection CA lasts five years: " + str(c["inspection-ca"]))
assert_true(c["inspection-issuer"]["value"] > 80 and c["inspection-issuer"]["value"] < 91, "the inspection issuer lasts 90 days: " + str(c["inspection-issuer"]))
assert_eq((c["environment-ca"]["state"], c["inspection-ca"]["state"], c["inspection-issuer"]["state"], c["log"]["state"], c["trust"]["state"]), ("ok", "ok", "ok", "ok", "ok"))
# The authority has a second issuer, for the machines' own certificates, and the health says so.
assert_true(c["internal-issuer"]["value"] > 80 and c["internal-issuer"]["value"] < 91, "the internal issuer lasts 90 days: " + str(c.get("internal-issuer")))
assert_eq((c["internal-issuer"]["state"], c["internal-certificates"]["state"]), ("ok", "ok"))
out = cli("plugin", "status", "certs", "--env", e, "--probe")["output"]
for w in ["health: ok", "environment-ca", "inspection-ca", "inspection-issuer", "internal-issuer", "log", "trust", "days"]:
    assert_contains(out, w)
# What inspected connections do while the plugin is not running is part of how the environment stands: the daemon's wait for a plugin that is starting
# is its own setting (30 s unless the file says another), and the environment serves its cached leaves unless a person opted out (`wei certs outage`).
ov = api_request("GET", "/egress")["json"]["metadata"]
assert_true(ov["settings"]["inspect_wait_seconds"] >= 0 and ov["settings"]["inspect_wait_seconds"] <= 300, str(ov["settings"]))
assert_eq(api_request("GET", "/environments/" + e + "/egress")["json"]["metadata"]["inspection"]["serve_cached_leaves"], True)
assert_contains(cli("certs", "outage", "--env", e)["output"], "still valid")
assert_contains(cli("certs", "outage", "--strict", "--env", e)["output"], "strict")
assert_eq(api_request("GET", "/environments/" + e + "/egress")["json"]["metadata"]["inspection"]["serve_cached_leaves"], False)
assert_contains(cli("certs", "outage", "--serve-cached", "--env", e)["output"], "still valid")
destroy(e)

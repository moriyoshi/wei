describe("The environment CA is in every machine of an environment whose certs plugin is on, an ordinary machine (not isolated, with its own network and its own way out) as well as an isolated one: it is put in with no rule and no setup step, it is the same root, the inspection CA is never put in a machine that no rule inspects for, rotating the environment CA replaces it in both, and turning the plugin off takes it out of both.")
targets("fake", "podman")
requires("egress")
load("lib/egress.star", "resolver_machine", "resolver_ready", "machine_egress")
load("lib/plugin.star", "penable", "pdisable", "pcall", "jbody")

env = env_put([resolver_machine("iso"), resolver_machine("plain", isolation = "none")])
e = env["name"]
up(e)
resolver_ready(e, "iso")
resolver_ready(e, "plain", states = ["ok", "fallback"])

# The plugin is off: neither machine holds a CA.
for m in ["iso", "plain"]:
    assert_eq(machine_egress(e, m).get("environment_trust", {"state": "off"})["state"], "off", m)

# The plugin is on: both machines hold the environment CA, the very same root, and neither holds the inspection CA.
penable(e, "certs")
def trusting():
    for m in ["iso", "plain"]:
        s = machine_egress(e, m)["environment_trust"]
        assert_eq(s["state"], "ok", m + ": " + str(s))
retry(trusting, timeout = 150, every = 2)
auth = jbody(pcall(e, "GET", "/v1/ca", name = "certs"))
fp = auth["environment"]["fingerprint"]
for m in ["iso", "plain"]:
    assert_eq(machine_egress(e, m)["environment_trust"]["fingerprint"], fp, m + " holds the environment CA")
assert_eq(machine_egress(e, "iso")["inspection"]["state"], "off")
assert_true(machine_egress(e, "plain").get("inspection") == None, "a machine that is not isolated has no inspection view")

# Rotated: the new root replaces the old one in both machines.
n = api_request("POST", "/environments/" + e + "/certs/ca/environment/rotate")["json"]["metadata"]
nfp = n["fingerprint"]
assert_ne(nfp, fp)
def replaced():
    for m in ["iso", "plain"]:
        assert_eq(machine_egress(e, m)["environment_trust"]["fingerprint"], nfp, m)
retry(replaced, timeout = 120, every = 2)

# Off: the plugin's own roots go out of both machines.
pdisable(e, "certs")
def gone():
    for m in ["iso", "plain"]:
        assert_eq(machine_egress(e, m)["environment_trust"]["state"], "off", m)
retry(gone, timeout = 120, every = 2)
destroy(e)

describe("A machine whose agent is older than HTTPS inspection (it has no egress-ca/1) can't be given the CA: connections that a rule inspects are refused with the reason, never carried uninspected, and the status says to update the agent; once it is updated the rule works.")
targets("fake")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_allow", "egress_path", "machine_egress")
load("lib/plugin.star", "penable")

api = origin_start(name = "api.example.org", kind = "https")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")
penable(e, "certs")  # the CA of inspection is the certs plugin's: it has to be on
fake_old_agent(e, "lab")

egress_allow(e, "api.example.org", ports = [443], inspect = True)
def unsupported():
    st = machine_egress(e, "lab")["inspection"]
    assert_eq(st["state"], "unsupported", str(st))
    assert_contains(st["reason"], "egress-ca/1")
    return st
retry(unsupported, timeout = 60, every = 1)
assert_contains(cli("egress", "--env", e)["output"], "egress-ca/1", "the status says what is lacking")

r = proxy_https(e, "lab", "api.example.org", path = "/v1/a", ca = "insecure", timeout = 60)
assert_eq(r["status"], 403, "the connection was carried: " + str(r))
assert_eq(r["egress"], "denied")
assert_contains(r["body"], "egress-ca/1")
assert_eq(origin_requests(api), [], "nothing reached the server")

# The agent is updated: the machine gets the CA and the rule works.
fake_old_agent(e, "lab", old = False)
def ok():
    assert_eq(machine_egress(e, "lab")["inspection"]["state"], "ok", str(machine_egress(e, "lab")["inspection"]))
retry(ok, timeout = 90, every = 1)
r = proxy_https(e, "lab", "api.example.org", path = "/v1/a", timeout = 60)
assert_eq((r["status"], r["body"]), (200, "origin api.example.org GET /v1/a"), str(r))
destroy(e)

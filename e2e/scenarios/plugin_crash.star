describe("A plugin that crashes is started again by the daemon, and what it kept in its data volume is still there; while it is down every call is refused at once as plugin_down (from a person and from a machine alike: the daemon fails closed and never waits for it), a plugin that keeps failing right after it starts is given up on after a few tries (its state is error, and it says why) and is not tried again until a person turns it on again, and none of this reaches another plugin call, the machines or the environment.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")

env = env_put([machine("web")])
e = env["name"]
up(e)
penable(e)
assert_eq(pcall(e, "PUT", "/v1/data", body = "survives")["status"], 200)
assert_eq(pget(e)["restarts"], 0)

# ---- one crash: started again, with its data ----
r = pcall(e, "POST", "/v1/crash")
assert_eq(r["status"], 202, str(r))
def restarted():
    p = pget(e)
    assert_eq((p["state"], p["restarts"]), ("running", 1), str(p))
    return p
retry(restarted, timeout = 150)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "survives")
assert_eq(json.decode(pcall(e, "GET", "/v1/status")["body"])["starts"], 2)
assert_eq(status(e, "web")["state"], "running", "the machine does not notice")

# ---- while it is down, a call is refused, not waited for ----
sleep(1)
pcall(e, "POST", "/v1/crash")
saw_down = False
for i in range(100):
    r = api_request("POST", ppath(e, "probe", "/:call"), body = {"method": "GET", "path": "/v1/status"})
    if r["status"] == 503:
        assert_eq(pcode(r), "plugin_down")
        m = mcall(e, "web", "GET", "/v1/status")
        assert_true(m["status"] in [503, 200], "a machine's call while it is down: " + str(m))
        saw_down = True
        break
    sleep(0.05)
assert_true(saw_down or CAPS["incus"], "no call met the plugin while it was down")
retry(lambda: assert_eq(pget(e)["state"], "running"), timeout = 150)

# ---- it keeps failing: given up on, until a person says otherwise ----
def crash_until_error():
    p = pget(e)
    if p["state"] == "error":
        return p
    if p["state"] == "running":
        api_request("POST", ppath(e, "probe", "/:call"), body = {"method": "POST", "path": "/v1/crash"})
    fail("still " + p["state"])
p = retry(crash_until_error, timeout = 300, every = 0.5)
assert_eq(p["state"], "error")
assert_true(p["reason"] != "", "the state says why: " + str(p))
assert_true(p["restarts"] >= 3, str(p))
assert_eq(pcode(pcall(e, "GET", "/v1/status", expect = 503)), "plugin_down")
assert_eq(mcall(e, "web", "GET", "/v1/status")["status"], 503)
sleep(5)
assert_eq(pget(e)["state"], "error", "an error is not retried by itself")
assert_true(pget(e)["enabled"])
assert_eq(status(e, "web")["state"], "running", "the machine is untouched")
out = cli("plugin", "status", "probe", "--env", e)["output"]
assert_contains(out, "error")

# A person turns it on again; the data is as it was.
penable(e, timeout = 150)
assert_eq(pcall(e, "GET", "/v1/data")["body"], "survives")
assert_eq(pget(e)["restarts"], 0, "a fresh start of the count")
destroy(e)

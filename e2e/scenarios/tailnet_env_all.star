describe("A person puts every machine of an environment on the tailnet with one set of settings, in one request, with a result per machine: a stopped machine is a member that joins when it runs, a machine that is not made yet is a failure that says so, and the others are done. With the environment's default on, a machine made later, or made again under its name, joins by itself with those settings; one that a person took off is not put back. Ending the default leaves the machines; taking every machine off ends it too.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_no_leaks", "guest_link_present")

e = env_put([machine("web"), machine("cache"), machine("later")])["name"]
up(e, machines = ["web", "cache"])
halt(e, machines = ["cache"])
tailnet_start()
laptop = tn_peer("laptop")

def member(name):
    for m in tailnet_overview()["machines"]:
        if m["environment"] == e and m["machine"] == name:
            return m
    return None

def default():
    ds = [d for d in tailnet_overview()["environment_defaults"] if d["environment"] == e]
    return ds[0] if ds else None

assert_eq(default(), None, "no default to begin with")

# 1. One request: web is done, cache (stopped) is a member, later (not made) is a failure with its code.
r = tailnet_enable_all(e, ssh = True, incoming_only = True, future = True)
by = {x["machine"]: x for x in r["results"]}
assert_eq(sorted(by.keys()), ["cache", "later", "web"], "one result per machine: %s" % r)
assert_true(by["web"]["ok"] and by["cache"]["ok"], "the machines that exist are done: %s" % r)
assert_true(not by["later"]["ok"] and by["later"]["error"]["code"] == "machine_not_created", "a machine not made yet says so: %s" % by["later"])
assert_eq(by["cache"]["member"]["state"], "halted", "a stopped machine is a member that waits: %s" % by["cache"])
assert_true(r["default"]["settings"]["ssh"] and r["default"]["settings"]["incoming_only"] and r["default"]["settings"]["dns"], "the default says what the settings are: %s" % r["default"])
for n in ["web", "cache"]:
    m = member(n)
    assert_true(m["ssh"] and m["incoming_only"] and m["dns"] and not m["follow_recreate"], "the same settings on %s: %s" % (n, m))
assert_true(member("later") == None, "the failure is not a member")
assert_true(default() != None, "the overview shows the default")

# The command line says the same: which keys there are (never one) and the environment's default.
st = cli("tailnet")["output"]
assert_true("Host-wide auth key: kept" in st, "status says whether a host-wide key is kept: %s" % st)
assert_true(("Environment %s puts machines added or made again later on the tailnet" % e) in st, "status names the default: %s" % st)
assert_true("tskey-" not in st, "never a key")

# 2. web comes up; cache comes up when it runs.
def up_state(n):
    s = tailnet_status(e, n)
    assert_eq(s["state"], "up", "%s: %s" % (n, s))
    return s
web = retry(lambda: up_state("web"), timeout = 90, every = 1)
tn_ping(laptop, web["ip4"])
up(e, machines = ["cache"])
cache = retry(lambda: up_state("cache"), timeout = 90, every = 1)
assert_true(cache["ip4"] != web["ip4"], "two devices")

# 2b. A member that is up, with traffic, makes no stream of environment events: reading the members for the tailnet event must not
# publish the environment again (it once did, forty a second, and the web page could not be clicked).
for i in range(5):
    tn_ping(laptop, web["ip4"])
quiet = [x for x in events(timeout = 10) if x["kind"] == "environment"]
assert_true(len(quiet) <= 3, "%d environment events in 10 s with nothing changing" % len(quiet))

# 3. A machine made later joins by itself, with the settings of the default.
up(e, machines = ["later"])
later = retry(lambda: up_state("later"), timeout = 120, every = 1)
assert_true(later["ssh"] and later["incoming_only"], "it has the default's settings: %s" % later)
assert_eq(later["node"], "later-%s" % e)

# 4. Made again under its name: the new machine joins again, with a device of its own.
destroy(e, machines = ["later"])
retry(lambda: assert_eq(tailnet_call("node_online", target = "later-%s" % e)["text"], "loggedout", "the old device is taken off"), timeout = 60, every = 2)
up(e, machines = ["later"])
retry(lambda: up_state("later"), timeout = 120, every = 1)
retry(lambda: assert_true(guest_link_present(e, "later"), "the interface of the machine made again"), timeout = 60, every = 2)

# 5. A machine that a person takes off is not put back by the default.
tailnet_disable(e, "cache")
sleep(10)
assert_true(member("cache") == None, "cache stays off: %s" % member("cache"))

# 6. Ending the default leaves the machines.
cli("tailnet", "disable", "--future", "--env", e)
assert_eq(default(), None, "the default is gone")
assert_true(member("web") != None and member("later") != None, "the machines stay")

# 7. Another set, without the default: it is applied to every machine of the environment (cache, which was taken off, is a member again), and ends no default that is not there.
r = tailnet_enable_all(e, dns = False)
assert_true(r.get("default") == None, "no default asked for")
assert_true(not member("web")["dns"] and not member("web")["ssh"], "the new settings replace the old: %s" % member("web"))

# 8. Everyone off.
off = tailnet_disable_all(e)
assert_eq(sorted([x["machine"] for x in off["results"]]), ["cache", "later", "web"], "the members that were taken off: %s" % off)
assert_eq([m for m in tailnet_overview()["machines"] if m["environment"] == e], [], "no member is left")
assert_eq(default(), None)
retry(lambda: assert_eq(tailnet_call("state_dirs")["lines"], [], "every device's keys are deleted"), timeout = 60, every = 2)
tn_no_leaks()

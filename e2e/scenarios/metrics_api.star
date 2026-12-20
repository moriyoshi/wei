describe("The metrics API: a machine's series with since and step, the latest values of all machines at once, a reason instead of zeros for a machine that is not running, and 400 for a window that is not allowed.")
targets("fake")

load("lib/spec.star", "machine")
load("lib/metrics.star", "machine_metrics", "find", "points", "reason_for")

env = env_put([machine("web"), machine("db")])
e = env["name"]
up(e, machines = ["web"])

md = machine_metrics(e, "web")
assert_eq(md["machine"], "web")
assert_eq(md["step_seconds"], 15)
assert_true(len(md["times"]) > 200 and len(md["times"]) <= 1440, "%d points" % len(md["times"]))
cpu = find(md, "system.cpu.usage")
assert_eq(cpu["unit"], "{cpu}")
assert_eq(len(cpu["values"]), len(md["times"]))
assert_true(find(md, "system.network.io", "receive") != None and find(md, "system.network.io", "transmit") != None)
assert_true(find(md, "system.disk.io", "read") != None and find(md, "system.disk.io", "write") != None)
assert_true(len(md["operations"]) >= 1 and md["operations"][0]["action"] == "up", "the up is marked: %s" % md["operations"])
assert_true(md["sampling"]["state"] == "sampling" and md["sampling"]["interval_seconds"] == 15)

# A coarser step is honoured, and the answer says which one it used.
coarse = machine_metrics(e, "web", "?step=60")
assert_eq(coarse["step_seconds"], 60)
assert_true(len(coarse["times"]) < len(md["times"]))

# What is not allowed is refused, naming the field.
base = "/environments/%s/machines/web/metrics" % e
for query, field in [("?since=2020-01-01T00:00:00Z", "/since"), ("?since=yesterday", "/since"), ("?until=1", "/until"), ("?step=0", "/step"), ("?step=x", "/step")]:
    r = api_request("GET", base + query)
    assert_eq(r["status"], 400, "%s: %s" % (query, r["body"]))
    assert_contains(r["body"], field)
assert_eq(api_request("GET", "/environments/%s/machines/nope/metrics" % e)["status"], 404)
assert_eq(api_request("GET", "/environments/nope/metrics")["status"], 404)

# The latest values of the machines of an environment, in one request.
r = api_request("GET", "/environments/%s/metrics" % e)
assert_eq(r["status"], 200)
latest = {}
for m in r["json"]["metadata"]["machines"]:
    latest[m["machine"]] = m
assert_eq(sorted(latest.keys()), ["db", "web"])
assert_true(len(latest["web"]["values"]) > 0 and latest["web"]["at"] != None)
assert_eq(len(latest["db"]["values"]), 0)
assert_true(latest["db"]["unavailable"][0]["reason"] != "", "a machine that is not running says why")
one = api_request("GET", "/environments/%s/metrics?machines=web" % e)["json"]["metadata"]["machines"]
assert_eq(len(one), 1)

# A machine that is not running: no values, and the reason, not zeros.
db = machine_metrics(e, "db")
assert_eq(len(db["series"]), 0)
assert_true(reason_for(db, "system.cpu.usage") != "")

# Stopping a machine keeps nothing that was not there and says why.
halt(e)
web = machine_metrics(e, "web")
assert_eq(len(web["series"]), 0)
assert_true(reason_for(web, "system.memory.usage") != "")

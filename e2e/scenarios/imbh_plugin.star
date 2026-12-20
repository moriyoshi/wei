describe("The log store is a plugin (imbh, the one that ships): until it is turned on for the environment the Logs and Telemetry tabs' API says 503 log_store_unavailable and what to do (turn the plugin on), and the status of a machine whose logs are on says failing; turned on, what a machine writes to its journal is kept once each, and an application's OTLP (logs and traces, sent through the daemon unread and parsed by the plugin) is kept and read back, with the machine the daemon knows and not the one the guest claims; with no machine running the plugin stops, a read starts it again and finds everything; destroying a machine has the plugin forget it, and a new machine of the same name starts with nothing; turned off, the tabs say there is no store again. The fake target: the fake engine runs the plugin in the daemon's process over a memory store.")
targets("fake")
requires("daemon-config")

load("lib/spec.star", "machine", "shell")
load("lib/logs.star", "logs_all", "logs_base", "logs_set", "logs_status", "messages", "entries", "wait_state")
load("lib/plugin.star", "penable", "pdisable", "pget", "ppath", "pwait")

daemon_config("logs:\n  store: plugin\n")
wait_ready()

def writer(name, *lines):
    return shell(name, "\n".join(lines), run = "always")

env = env_put([machine("web", provisioners = [writer("write", "alpha one", "alpha two")])])
e = env["name"]
up(e)
tbase = "/environments/%s/machines/web/telemetry" % e

# No store turned on: the API says so, and says what to do.
logs_set(e, "web", True)
r = api_request("GET", logs_base(e, "web"))
assert_eq(r["status"], 503, r["body"])
assert_eq(r["json"]["metadata"]["code"], "log_store_unavailable")
assert_true("imbh" in r["body"], "the message says which plugin to turn on: " + r["body"])
st = logs_status(e, "web")
assert_eq(st["state"], "failing")
assert_true("imbh" in st.get("reason", ""), "the status says it too: " + str(st))
r = api_request("GET", tbase + "/traces")
assert_eq(r["status"], 503, r["body"])

# Turned on: the plugin runs while a machine does, and the journal's lines are kept once each.
p = pget(e, "imbh")
assert_eq(p["state"], "off")
assert_eq(p["manifest"]["otlp_query"], {"store": "store", "forget": "forget"})
assert_eq(p["manifest"]["reads_while_stopped"], True)
assert_eq(sorted([x["id"] for x in p["manifest"]["permissions"]]), ["otlp-sink:logs+traces+metrics", "volume:data"])
for ep in p["manifest"]["endpoints"]:
    if ep["name"] != "health":
        assert_eq(ep["callers"], ["daemon"], "the endpoint %s is reachable by more than the daemon" % ep["name"])
penable(e, "imbh")
wait_state(e, "web", "following")
provision(e, machines = ["web"])
recs = logs_all(e, "web")
assert_eq(messages(recs), ["alpha one", "alpha two"], "the journal's lines, once each, through the plugin")
st = logs_status(e, "web")
assert_eq(st["records"] >= 2, True, str(st))

# What an application sends: parsed by the plugin, stamped with the machine the daemon knows.
api_request("PUT", tbase + "/settings", body = {"enabled": True})
retry(lambda: assert_eq(api_request("GET", tbase + "/status")["json"]["metadata"]["state"], "listening"), timeout = 30, every = 0.5)
T0 = "1767225600000000000"
LOGS = '{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"liar"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%s","severityNumber":17,"body":{"stringValue":"payment failed"},"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"1112131415161718"}]}]}]}' % T0
TRACES = '{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"liar"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"1112131415161718","name":"db query","startTimeUnixNano":"%s","endTimeUnixNano":"1767225601000000000"}]}]}]}' % T0
assert_true(fake_otlp_send(e, "web", "logs", LOGS)["ok"])
assert_true(fake_otlp_send(e, "web", "traces", TRACES)["ok"])

def otlp_logs():
    r = api_request("GET", logs_base(e, "web") + "?source=otlp")
    assert_eq(r["status"], 200, r["body"])
    return [x for x in r["json"]["metadata"]["records"] if x["kind"] == "entry"]
retry(lambda: assert_eq([x["message"] for x in otlp_logs()], ["payment failed"]), timeout = 30, every = 0.5)
def traces():
    r = api_request("GET", tbase + "/traces")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]["traces"]
retry(lambda: assert_eq(len(traces()), 1), timeout = 30, every = 0.5)
r = api_request("GET", tbase + "/traces/0102030405060708090a0b0c0d0e0f10")
assert_eq(r["status"], 200, r["body"])
for s in r["json"]["metadata"]["spans"]:
    assert_eq(s["resource"]["wei.machine"], "web", "the guest's claim stood: " + str(s))
# Bytes that are no OTLP are the plugin's to refuse; the daemon took them unread, and the port stays open.
assert_true(fake_otlp_send(e, "web", "logs", "ffffffffffffffffffffffffffff", json = False, hex = True)["ok"])
assert_eq(api_request("GET", tbase + "/status")["json"]["metadata"]["state"], "listening")

# Its two settings are typed and held to their bounds, as a package's are: a value outside is refused naming the field, a good one restarts the plugin
# and what was kept stays.
r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {"retention-hours": "0"}})
assert_eq(r["status"], 400, r["body"])
assert_true("/config/retention-hours" in r["body"], r["body"])
r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {"retention-hours": "24", "max-mib": "64"}})
assert_eq(r["status"], 200, r["body"])
pwait(e, "imbh", "running")
# The memory of the container is a setting too, from 128 to 4096 MiB (256 by default): a figure outside is refused naming the field, a good one is kept.
for bad in ["64", "127", "4097", "lots"]:
    r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {"memory-mib": bad}})
    assert_eq(r["status"], 400, r["body"])
    assert_true("/config/memory-mib" in r["body"], r["body"])
r = api_request("PUT", ppath(e, "imbh", "/settings"), body = {"config": {"retention-hours": "24", "max-mib": "64", "memory-mib": "512"}})
assert_eq(r["status"], 200, r["body"])
assert_eq(r["json"]["metadata"]["config"]["memory-mib"], "512")
pwait(e, "imbh", "running")
assert_eq(messages(logs_all(e, "web"))[:2], ["alpha one", "alpha two"], "a restart for new settings lost the records")

# No machine runs: the plugin stops after its grace, and a read starts it and finds everything.
halt(e)
retry(lambda: assert_eq(pget(e, "imbh")["state"], "stopped"), timeout = 60, every = 0.5)
assert_eq(messages(logs_all(e, "web"))[:2], ["alpha one", "alpha two"], "what was kept is there after the plugin stopped")
assert_eq(len(traces()), 1)
st = logs_status(e, "web")
assert_true(st["state"] != "failing", "a stopped store is not a failing one: " + str(st))

# Destroying the machine has the plugin forget it; a new machine of the same name starts with nothing.
up(e)
wait_state(e, "web", "following")
destroy(e, machines = ["web"])
up(e)
logs_set(e, "web", True)
wait_state(e, "web", "following")
assert_eq(messages(logs_all(e, "web")), [], "the records of the destroyed machine came back")

# Turned off: no store again.
pdisable(e, "imbh")
retry(lambda: assert_eq(pget(e, "imbh")["state"], "off"), timeout = 30, every = 0.5)
r = api_request("GET", logs_base(e, "web"))
assert_eq(r["status"], 503, r["body"])
assert_true("imbh" in r["body"], r["body"])

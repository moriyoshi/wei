describe("The OpenTelemetry of a machine goes, unread, to the OTLP sink plugins of its environment (.agents/docs/design/observability-plugins.md): with the test sink on, what an application in the machine sends (OTLP/JSON logs and traces, and bytes that are no OTLP at all) reaches the sink as the application sent it, and the sink is told by the daemon, in headers, who sent it (Wei-Environment, Wei-Machine, Wei-Log-Source, the caller being the daemon, and the header the manifest fixes) and not by the guest: the machine a log record claims to be is dropped and replaced, no delivery breaks the contract, and the sink's refusal of bytes that do not decode (400) is counted as failed and not retried; a busy sink (429 with Retry-After) is asked again and then takes the request; the per-machine counters of the telemetry status and the plugin's card say what was sent, retried and failed; only a plugin whose manifest says it is a sink, a person has accepted for it and is on gets deliveries. The fake target only: the fake engine takes the requests from a folder (fake_otlp_send), and has a store of its own besides.")
targets("fake")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode")

env = env_put([machine("web")])
e = env["name"]
up(e)

base = "/environments/%s/machines/web/telemetry" % e

def tel_status():
    r = api_request("GET", base + "/status")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]

def received():
    r = pcall(e, "GET", "/v1/received", name = "testsink")
    assert_eq(r["status"], 200, str(r))
    return json.decode(r["body"])

def wait_total(n):
    return retry(lambda: assert_true(received()["total"] >= n, "the sink has got %d deliveries" % received()["total"]), timeout = 60, every = 0.5)

LOGS = '{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"liar"}},{"key":"wei.environment","value":{"stringValue":"elsewhere"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1767225600000000000","severityNumber":9,"body":{"stringValue":"hello from the app"}}]}]}]}'
TRACES = '{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"GET /cart","kind":2,"startTimeUnixNano":"1767225600000000000","endTimeUnixNano":"1767225601000000000"}]}]}]}'

# The sink is off: the plugin is listed with its manifest, which says it is a sink and for what, and it has the permission that goes with it.
p = pget(e, "testsink")
assert_eq(p["state"], "off")
assert_eq(sorted([x["id"] for x in p["manifest"]["permissions"] if x["id"].startswith("otlp-sink")]), ["otlp-sink:logs+traces+metrics"])
assert_eq(p["manifest"]["otlp_sink"]["logs"], "ingest-logs")
assert_eq(p["manifest"]["otlp_sink"]["headers"], {"X-Sink-Token": "test-token"})
for ep in p["manifest"]["endpoints"]:
    if ep["name"].startswith("ingest-"):
        assert_eq(ep["callers"], ["daemon"], "a person or a machine can't hand the sink a delivery in the daemon's name")

# Nothing is a sink yet that anybody turned on: telemetry on, the request is taken by the daemon's own store only (and the sink has none).
r = api_request("PUT", base + "/settings", body = {"enabled": True})
assert_eq(r["status"], 200, r["body"])
retry(lambda: assert_eq(tel_status()["state"], "listening"), timeout = 30, every = 0.5)
assert_eq(tel_status().get("sinks", []), [])

penable(e, "testsink")
assert_eq(pwait(e, "testsink", "running")["state"], "running")
assert_eq(received()["total"], 0)

# What an application sends.
r = fake_otlp_send(e, "web", "logs", LOGS)
assert_true(r["ok"], str(r))
r = fake_otlp_send(e, "web", "traces", TRACES)
assert_true(r["ok"], str(r))
# Bytes that are no OTLP (a varint that never ends): the daemon passes them on, and the sink, which is the parser, refuses them.
fake_otlp_send(e, "web", "logs", "ffffffffffffffffffffffffffff", json = False, hex = True)
wait_total(3)
got = received()
assert_eq(got["violations"], 0, "the contract was broken: " + str(got))
assert_eq(got["refused"], 1, str(got))
by_signal = {}
for d in got["deliveries"]:
    by_signal.setdefault(d["signal"], []).append(d)
assert_eq(sorted(by_signal.keys()), ["logs", "traces"])
good = [d for d in by_signal["logs"] if d.get("refused", 0) == 0][0]
assert_eq((good["caller"], good["environment"], good["machine"], good["source"]), ("daemon", e, "web", "otlp"), str(good))
assert_eq(good["content_type"], "application/json")
res = good["resources"][0]
assert_eq(res["wei.machine"], "web", "the guest's claim stood: " + str(res))
assert_eq(res["wei.environment"], e)
assert_eq(res["service.name"], "shop")
assert_eq(good["guest_wei_dropped"], 2)
bad = [d for d in by_signal["logs"] if d.get("refused", 0) != 0][0]
assert_eq(bad["refused"], 400)
assert_eq(bad["bytes"], 14)
assert_eq(bad["machine"], "web")

# The counters: per machine and sink in the telemetry status, per sink on the plugin's card.
def counters():
    s = tel_status()
    assert_true(len(s.get("sinks", [])) >= 2, str(s))
    return s
s = retry(lambda: counters(), timeout = 30, every = 0.5)
by = {c["signal"]: c for c in s["sinks"] if c["plugin"] == "testsink" and c["machine"] == "web"}
assert_eq(by["logs"]["sent"], 1, str(s["sinks"]))
assert_eq(by["logs"]["failed"], 1, str(s["sinks"]))
assert_eq(by["logs"]["retries"], 0, "a refusal of the body was asked again: " + str(s["sinks"]))
assert_eq(by["traces"]["sent"], 1, str(s["sinks"]))
card = pget(e, "testsink")
assert_true(len(card.get("sink", [])) >= 2, str(card))

# A busy sink: 429 with Retry-After once, and the request is asked again and taken.
r = pcall(e, "PUT", "/v1/mode", name = "testsink", body = '{"status":429,"count":1,"retry_after":1}', headers = {"Content-Type": "application/json"})
assert_eq(r["status"], 200, str(r))
before = received()["total"]
fake_otlp_send(e, "web", "logs", LOGS)
retry(lambda: assert_true(received()["total"] >= before + 2, "the sink has got %d" % received()["total"]), timeout = 60, every = 0.5)
s = tel_status()
by = {c["signal"]: c for c in s["sinks"] if c["plugin"] == "testsink" and c["machine"] == "web"}
assert_true(by["logs"]["retries"] >= 1, str(s["sinks"]))
assert_eq(received()["violations"], 0)

# Turned off, the sink gets nothing more.
pdisable(e, "testsink")
retry(lambda: assert_eq(pget(e, "testsink")["state"], "off"), timeout = 30, every = 0.5)
assert_eq(pcode(pcall(e, "GET", "/v1/received", name = "testsink", expect = 409)), "plugin_off")

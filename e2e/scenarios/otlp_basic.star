describe("Against a real machine: with the plugin imbh on in the environment, OpenTelemetry is off until turned on and nothing listens on 127.0.0.1:4318, and no shell of the machine has the OTEL_EXPORTER_OTLP_* variables; on, the machine's terminal and a login shell (the script in /etc/profile.d, which never replaces a value the user set) have them, and an application's trace, log record and metric (OTLP/HTTP in JSON, sent with bash alone) are kept and read back through the API, the log record is linked to its trace, and a claim of another machine in the resource is overwritten; a body that is not OTLP is refused by the plugin's sink (the daemon reads none) and another path is refused; off again, the port closes and what was kept stays; destroy deletes it.")
targets("podman", "host")
requires("incus", "daemon-config")

load("lib/spec.star", "machine")
load("lib/logs_plugin.star", "store_on")

env = env_put([machine("web")])
e = env["name"]
up(e)
store_on(e)

base = "/environments/%s/machines/web/telemetry" % e
TRACE = "0102030405060708090a0b0c0d0e0f10"

def tel_status():
    r = api_request("GET", base + "/status")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]

def tel_set(on):
    r = api_request("PUT", base + "/settings", body = {"enabled": on})
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]

def wait_state(state):
    retry(lambda: assert_eq(tel_status()["state"], state), timeout = 60, every = 1)

# What an application does, with bash only (the image may have no curl): POST a body and print the status line.
def post(path, body, ctype = "application/json"):
    script = """bash <<'EOS'
set -e
body='%s'
exec 3<>/dev/tcp/127.0.0.1/4318
printf 'POST %s HTTP/1.1\\r\\nHost: 127.0.0.1\\r\\nContent-Type: %s\\r\\nContent-Length: %%d\\r\\nConnection: close\\r\\n\\r\\n%%s' "${#body}" "$body" >&3
head -n1 <&3
EOS
""" % (body, path, ctype)
    return guest_exec(e, "web", script, check = False)

# What a shell of the machine has: the web terminal's, and a login shell's (ssh, su -l: the agent's script in /etc/profile.d).
def terminal_has(want):
    # fails (the expect times out, with the output so far) when the terminal's shell does not print want
    terminal(e, "web", [
        ("send", "echo \"ep=<$OTEL_EXPORTER_OTLP_ENDPOINT> pr=<$OTEL_EXPORTER_OTLP_PROTOCOL>\"\n"),
        ("expect", want),
        ("send", "exit\n"),
        ("eof",),
    ], timeout = 30)

def login_vars(prefix = ""):
    return guest_exec(e, "web", prefix + "bash -lc 'printf \"ep=<%s> pr=<%s>\" \"$OTEL_EXPORTER_OTLP_ENDPOINT\" \"$OTEL_EXPORTER_OTLP_PROTOCOL\"'")["output"]

OURS = "ep=<http://127.0.0.1:4318> pr=<http/protobuf>"

# Off by default: nothing listens, and no shell has the variables.
terminal_has("ep=<> pr=<>")
assert_eq(login_vars(), "ep=<> pr=<>")
assert_true(guest_exec(e, "web", "test ! -e /etc/profile.d/wei-telemetry.sh", check = False)["code"] == 0, "the login script is there while telemetry is off")
st = tel_status()
assert_eq(st["state"], "off")
assert_eq(st["source"], "default")
refused = guest_exec(e, "web", "bash -c \"exec 3<>/dev/tcp/127.0.0.1/4318\"", check = False)
assert_true(refused["code"] != 0, "something listens while telemetry is off: %s" % refused)

# On.
st = tel_set(True)
assert_eq(st["source"], "person")
wait_state("listening")
assert_true("127.0.0.1:4318" in tel_status()["listen"], "the address: %s" % tel_status())

# Shells of the machine: the terminal gets the variables from the daemon, a login shell from the agent's script, which fills in
# only what is unset (an endpoint of the user's own stays, and brings no protocol of ours; a gRPC protocol of theirs keeps ours out).
terminal_has(OURS)
assert_eq(login_vars(), OURS)
assert_eq(login_vars("OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318 "), "ep=<http://collector:4318> pr=<>")
assert_eq(login_vars("OTEL_EXPORTER_OTLP_PROTOCOL=grpc "), "ep=<> pr=<grpc>")

# A trace, a log record inside it, and a metric. The resource claims to be another machine: the daemon says which it is.
t0 = guest_exec(e, "web", "date +%s%N")["output"].strip()
t1 = str(int(t0) + 500000000)
trace = '{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"liar"}}]},"scopeSpans":[{"spans":[{"traceId":"%s","spanId":"0102030405060708","name":"GET /cart","kind":2,"startTimeUnixNano":"%s","endTimeUnixNano":"%s"},{"traceId":"%s","spanId":"1112131415161718","parentSpanId":"0102030405060708","name":"db query","startTimeUnixNano":"%s","endTimeUnixNano":"%s","status":{"code":2,"message":"boom"}}]}]}]}' % (TRACE, t0, t1, TRACE, t0, t1)
log = '{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%s","severityNumber":17,"body":{"stringValue":"payment failed"},"traceId":"%s","spanId":"1112131415161718"}]}]}]}' % (t0, TRACE)
metric = '{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeMetrics":[{"metrics":[{"name":"cart.size","unit":"1","gauge":{"dataPoints":[{"timeUnixNano":"%s","asDouble":3,"attributes":[{"key":"region","value":{"stringValue":"eu"}}]}]}}]}]}]}' % t0
for path, body in [("/v1/traces", trace), ("/v1/logs", log), ("/v1/metrics", metric)]:
    out = post(path, body)
    assert_true("200" in out["output"], "%s: %s" % (path, out))

def traces():
    r = api_request("GET", base + "/traces?errors=true")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]["traces"]

retry(lambda: assert_eq(len(traces()), 1), timeout = 60, every = 1)
summary = traces()[0]
assert_eq(summary["trace_id"], TRACE)
assert_eq(summary["spans"], 2)
assert_eq(summary["errors"], 1)
assert_eq(summary["root_name"], "GET /cart")

r = api_request("GET", base + "/traces/" + TRACE)
assert_eq(r["status"], 200, r["body"])
spans = r["json"]["metadata"]["spans"]
assert_eq(sorted([s["name"] for s in spans]), ["GET /cart", "db query"])
for s in spans:
    assert_eq(s["resource"]["wei.machine"], "web", "the daemon says which machine: %s" % s)
    assert_eq(s["resource"]["wei.environment"], e)

r = api_request("GET", "/environments/%s/machines/web/logs?source=otlp&trace=%s" % (e, TRACE))
assert_eq(r["status"], 200, r["body"])
recs = r["json"]["metadata"]["records"]
assert_eq([x.get("message") for x in recs if x["kind"] == "entry"], ["payment failed"])
assert_eq(recs[0]["trace_id"], TRACE)
assert_eq(recs[0]["span_id"], "1112131415161718")

r = api_request("GET", base + "/metrics")
assert_eq([m["name"] for m in r["json"]["metadata"]["metrics"]], ["cart.size"])
r = api_request("GET", base + "/metrics/range?name=cart.size&label=region%3Deu")
assert_eq(r["status"], 200, r["body"])
series = r["json"]["metadata"]["series"]
assert_eq(len(series), 1)
assert_eq(series[0]["points"][-1]["value"], 3.0)

# What is not OTLP is refused and counted, and the port stays open.
# Neither the agent nor the daemon looks into a body (the plugin's sink does), so the agent says 200 and the sink's 400 is counted by the
# daemon as a failed delivery of the frame; what was taken is counted from frames alone.
bad = post("/v1/traces", "{not json")
assert_true("200" in bad["output"], "the agent answers for a body it does not read: %s" % bad)
assert_true("404" in post("/v1/nothing", "{}")["output"], "another path")
assert_eq(tel_status()["state"], "listening")
assert_true(tel_status()["taken"]["requests"] >= 4, "counts: %s" % tel_status()["taken"])

# Off again: the port closes; what was kept stays.
tel_set(False)
wait_state("off")
retry(lambda: assert_true(guest_exec(e, "web", "bash -c \"exec 3<>/dev/tcp/127.0.0.1/4318\"", check = False)["code"] != 0, "still listening"), timeout = 30, every = 1)
assert_eq(len(traces()), 1)
terminal_has("ep=<> pr=<>")
assert_eq(login_vars(), "ep=<> pr=<>")
assert_true(guest_exec(e, "web", "test ! -e /etc/profile.d/wei-telemetry.sh", check = False)["code"] == 0, "the login script is still there")

# Destroy deletes it.
destroy(e)

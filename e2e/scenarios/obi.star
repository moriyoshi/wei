describe("eBPF tracing of a machine's services with OpenTelemetry eBPF Instrumentation (OBI) (.agents/docs/design/obi.md): a person turns it on per machine, in a container and in a virtual machine, only while telemetry is on for the machine (refused naming the field otherwise); what OBI exports for the machine reaches the OTLP sink plugin of the environment unread and stamped with the machine its channel belongs to, whatever the body claims; turning telemetry or the switch off, or a machine that can't, is shown with the reason; the Vagrantfile's telemetry_ebpf applies until a person chooses, and the CLI sets and forgets the choice. The fake target only: the fake engine takes OBI's exports from a folder (fake_obi_send), because OBI needs root and eBPF, which the podman harness has not; the real run is the checklist at the end of the design note.")
targets("fake")
load("lib/spec.star", "machine", "vm")
load("lib/plugin.star", "penable", "pcall", "pget")

env = env_put([machine("web"), vm("db"), machine("cfg", telemetry = True, telemetry_ebpf = True)])
e = env["name"]
up(e)

def base(m):
    return "/environments/%s/machines/%s/telemetry" % (e, m)

def tel(m):
    r = api_request("GET", base(m) + "/status")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]

def ebpf(m):
    return tel(m)["ebpf"]

def switch(m, enabled):
    return api_request("PUT", base(m) + "/ebpf", body = {"enabled": enabled})

def received():
    r = pcall(e, "GET", "/v1/received", name = "testsink")
    assert_eq(r["status"], 200, str(r))
    return json.decode(r["body"])

TRACES = '{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"db"}},{"key":"wei.environment","value":{"stringValue":"elsewhere"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"GET /cart","kind":2,"startTimeUnixNano":"1767225600000000000","endTimeUnixNano":"1767225601000000000"}]}]}]}'

# Off, and nothing to receive.
assert_eq(ebpf("web")["state"], "off")
assert_eq(ebpf("web")["enabled"], False)
r = fake_obi_send(e, "web", "traces", TRACES)
assert_true(not r["ok"], "OBI traced a machine it was not asked to: " + str(r))

# Refused while telemetry is off for the machine, naming the field.
r = switch("web", True)
assert_eq(r["status"], 400, str(r))
assert_contains(r["body"], "/enabled")
assert_contains(r["body"], "telemetry")
# And what the API takes: nothing else is ignored silently.
r = api_request("PUT", base("web") + "/ebpf", body = {"enabled": True, "mode": "all"})
assert_eq(r["status"], 400, str(r))
r = api_request("PUT", base("web") + "/ebpf", body = {})
assert_eq(r["status"], 400, str(r))

# Without the package that holds OBI the switch is refused, with its code, naming the package; once it is installed no restart is needed.
assert_eq(api_request("PUT", base("web") + "/settings", body = {"enabled": True})["status"], 200)
fake_obi_installed(False)
r = switch("web", True)
assert_eq(r["status"], 409, str(r))
assert_eq(r["json"]["metadata"]["code"], "obi_not_installed", str(r))
assert_contains(r["body"], "wei-obi")
assert_eq(ebpf("web")["enabled"], False)
fake_obi_installed(True)

# Telemetry on, then the switch: a container.
assert_eq(api_request("PUT", base("web") + "/settings", body = {"enabled": True})["status"], 200)
r = switch("web", True)
assert_eq(r["status"], 200, str(r))
b = r["json"]["metadata"]["ebpf"]
assert_eq((b["enabled"], b["source"]), (True, "person"), str(b))
b = retry(lambda: assert_eq(ebpf("web")["state"], "tracing"), timeout = 30, every = 0.5)
assert_eq(ebpf("web")["mode"], "container")
assert_true(ebpf("web")["version"] != "", str(ebpf("web")))

# A virtual machine: the same, through its guest agent.
assert_eq(api_request("PUT", base("db") + "/settings", body = {"enabled": True})["status"], 200)
assert_eq(switch("db", True)["status"], 200)
retry(lambda: assert_eq(ebpf("db")["state"], "tracing"), timeout = 30, every = 0.5)
assert_eq(ebpf("db")["mode"], "vm")

# The Vagrantfile's setting applies, and says it is the project's.
c = ebpf("cfg")
assert_eq((c["enabled"], c["source"]), (True, "project"), str(c))
retry(lambda: assert_eq(ebpf("cfg")["state"], "tracing"), timeout = 30, every = 0.5)

# What OBI exports reaches the sink unread, and is stamped with the machine of the channel: the body says it is "db" of "elsewhere".
penable(e, "testsink")
assert_eq(received()["total"], 0)
r = fake_obi_send(e, "web", "traces", TRACES)
assert_true(r["ok"], str(r))
r = fake_obi_send(e, "web", "metrics", "ffffffffffffffffffffffffffff", json = False, hex = True)
assert_true(r["ok"], str(r))
retry(lambda: assert_true(received()["total"] >= 2, "got %d" % received()["total"]), timeout = 60, every = 0.5)
got = received()
assert_eq(got["violations"], 0, "the contract was broken: " + str(got))
tr = [d for d in got["deliveries"] if d["signal"] == "traces"][0]
assert_eq((tr["caller"], tr["environment"], tr["machine"], tr["source"]), ("daemon", e, "web", "otlp"), str(tr))
assert_eq(tr["resources"][0]["wei.machine"], "web", "the claim of the body stood: " + str(tr))
assert_eq(tr["resources"][0]["wei.environment"], e)
assert_eq(tr["resources"][0]["service.name"], "shop")
# OBI exports no logs: the fake refuses what the real listener would.
assert_true(not fake_obi_send(e, "web", "logs", TRACES)["ok"])

# A machine that can't says why, and it is not "tracing".
fake_obi_unsupported(e, "db", "the kernel has no BTF type information (/sys/kernel/btf/vmlinux is missing); OBI needs it")
u = ebpf("db")
assert_eq(u["state"], "unsupported", str(u))
assert_contains(u["reason"], "BTF")
assert_true(not fake_obi_send(e, "db", "traces", TRACES)["ok"])
fake_obi_unsupported(e, "db", "")
assert_eq(ebpf("db")["state"], "tracing")

# Telemetry off: the switch stays as it was set, and nothing is traced until telemetry is on again.
assert_eq(api_request("PUT", base("web") + "/settings", body = {"enabled": False})["status"], 200)
w = ebpf("web")
assert_eq((w["enabled"], w["state"]), (True, "waiting"), "the switch stays as the person set it: " + str(w))
assert_contains(w["reason"], "telemetry")
# On again, it comes back by itself.
assert_eq(api_request("PUT", base("web") + "/settings", body = {"enabled": True})["status"], 200)
assert_eq(ebpf("web")["state"], "tracing")
assert_eq(switch("web", False)["json"]["metadata"]["ebpf"]["state"], "off")
assert_true(not fake_obi_send(e, "web", "traces", TRACES)["ok"])
# The person's choice forgotten: the Vagrantfile (none for web) applies, so off by default.
assert_eq(switch("web", None)["json"]["metadata"]["ebpf"]["source"], "default")
assert_true(not fake_obi_send(e, "web", "traces", TRACES)["ok"])

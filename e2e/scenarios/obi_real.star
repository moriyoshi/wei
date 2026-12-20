describe("The real OBI (.agents/docs/design/obi.md): a container with a small HTTP service, telemetry and eBPF tracing on, is traced by OBI on the host (inside the container's PID namespace, by wei-obi), and what OBI exports arrives as the machine's telemetry (the daemon's counters grow) while the helper's process is gone with the switch. Where this computer can't run OBI (no BTF, no root, no eBPF in the container the harness runs in: the podman environment has none), the scenario is SKIPPED with the reason the daemon gave, and not failed. The fake target has its own scenario (obi).")
targets("podman", "host")
requires("incus", "internet")
load("lib/spec.star", "machine")

env = env_put([machine("web")])
e = env["name"]
up(e)
base = "/environments/%s/machines/web/telemetry" % e

def ebpf():
    r = api_request("GET", base + "/status")
    assert_eq(r["status"], 200, r["body"])
    return r["json"]["metadata"]

assert_eq(api_request("PUT", base + "/settings", body = {"enabled": True})["status"], 200)
r = api_request("PUT", base + "/ebpf", body = {"enabled": True})
assert_eq(r["status"], 200, str(r))

def settled():
    s = ebpf()["ebpf"]
    assert_true(s["state"] in ("tracing", "unsupported", "failing"), "eBPF tracing is " + s["state"] + " (" + s.get("reason", "") + ")")
    return s

s = retry(settled, timeout = 120, every = 2)
if s["state"] != "tracing":
    skip("OBI can't run here: " + s["state"] + ": " + s.get("reason", ""))

# A service in the container that answers HTTP; requests to it become spans.
guest_exec(e, "web", "command -v python3 >/dev/null || (apt-get update -qq && apt-get install -y -qq python3)", timeout = 300)
guest_exec(e, "web", "nohup python3 -m http.server 8080 --bind 127.0.0.1 >/tmp/http.log 2>&1 &")
before = ebpf()["taken"]["requests"]
def traffic():
    guest_exec(e, "web", "for i in 1 2 3 4 5 6 7 8; do python3 -c \"import urllib.request;urllib.request.urlopen('http://127.0.0.1:8080/')\"; done")
    assert_true(ebpf()["taken"]["requests"] > before, "nothing came of the traffic yet: " + str(ebpf()["taken"]))
retry(traffic, timeout = 180, every = 10)

# Turned off, OBI is gone from the host.
assert_eq(api_request("PUT", base + "/ebpf", body = {"enabled": False})["status"], 200)
retry(lambda: assert_eq(sh("pgrep -x obi >/dev/null && echo yes || echo no")["output"].strip(), "no"), timeout = 60, every = 2)

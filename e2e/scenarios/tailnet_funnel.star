describe("Tailscale Funnel on a machine that is a member, through the daemon's API against the simulated tailnet: a rule opens only with the public address typed (`confirm_url`), and the daemon's `GET` says the address from the name the device was given; the host program serves it (the simulated control server allows Funnel on 443, so the rule is `up` there) and says `error` with the tailnet's own words for a public port the tailnet does not list (8443), then leaves it alone; what a Vagrantfile asks for is held and shows in the overview until a person allows it; closing a rule closes it; a machine destroyed and made again is not served and has no rule (the rule is keyed on the machine's identity), and so is a machine taken off the tailnet; the change log (`kind=funnel`) has each open and close of a person with the ports, the address and the source, the daemon's close of the rule of the machine made again, and the daemon's `error` for the port the tailnet refused. The public path (a visitor from the internet) is NOT tested: the simulated tailnet has no ingress.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_no_leaks")

env = env_put([machine("web", tailnet = {"funnel": [{"public_port": 443, "machine_port": 8080}]})])
e = env["name"]
up(e)
tailnet_start()

def fpath(public, tail = ""):
    return "/environments/" + e + "/machines/web/tailnet/funnel/" + str(public) + tail

def rules():
    return tailnet_status(e, "web").get("funnel", [])

# The ask is held: the machine is not a member yet, and nothing is public.
o = tailnet_overview()
assert_eq([a["state"] for a in o["funnel_requests"]], ["needs_member"], str(o))
assert_eq(rules(), [])

tailnet_enable(e, "web")
st = retry(lambda: tailnet_status(e, "web") if tailnet_status(e, "web")["state"] == "up" else fail("not up yet"), timeout = 90, every = 1)
suffix = tailnet_overview()["tailnet"]
url = "https://" + st["assigned"] + "." + suffix + "/"
assert_eq([a["state"] for a in tailnet_overview()["funnel_requests"]], ["pending"], "the ask waits for a person")
assert_eq(rules(), [], "an ask is not a rule")

# The daemon says the address and the sentence; a wrong or missing address opens nothing.
g = api_request("GET", fpath(443))["json"]["metadata"]
assert_eq(g["url"], url)
assert_true("Anyone on the internet can reach this service" in g["notice"], g["notice"])
for body in [{"machine_port": 8080}, {"machine_port": 8080, "confirm_url": "yes"}, {"machine_port": 8080, "confirm_url": url.replace("443", "8443") + "x"}]:
    r = api_request("PUT", fpath(443), body = body)
    assert_eq(r["status"], 400, str(r["json"]))
    assert_true("confirm_url" in str(r["json"]["metadata"]["fields"]), str(r["json"]))
assert_eq(rules(), [])

# With the address: pending, then served (the simulated tailnet allows Funnel on 443).
r = api_request("PUT", fpath(443), body = {"machine_port": 8080, "confirm_url": url.upper()})
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(r["json"]["metadata"]["source"], "vagrantfile", "a person allowed what the Vagrantfile asked")
retry(lambda: assert_eq(rules()[0]["state"], "up", str(rules())), timeout = 60, every = 1)
assert_eq(rules()[0]["machine_port"], 8080)

# A public port that the tailnet does not list: the tailnet's own words, and then it is left alone.
url8443 = url.replace(suffix + "/", suffix + ":8443/")
r = api_request("PUT", fpath(8443), body = {"machine_port": 9090, "confirm_url": url8443})
assert_eq(r["status"], 200, str(r["json"]))
def failed():
    rs = dict([(x["public_port"], x) for x in rules()])
    assert_eq(rs[8443]["state"], "error", str(rs))
    assert_true("not allowed for funnel" in rs[8443]["message"], str(rs))
retry(failed, timeout = 150, every = 3)
assert_eq(dict([(x["public_port"], x) for x in rules()])[443]["state"], "up", "one rule failing does not take the other")

# Closing.
assert_eq(api_request("DELETE", fpath(8443))["status"], 200)
assert_eq([x["public_port"] for x in rules()], [443])
assert_eq(api_request("DELETE", fpath(443))["status"], 200)
assert_eq(rules(), [])

# A rule is the machine's: opened again, then the machine is destroyed and made again.
assert_eq(api_request("PUT", fpath(443), body = {"machine_port": 8080, "confirm_url": url})["status"], 200)
retry(lambda: assert_eq(rules()[0]["state"], "up"), timeout = 60, every = 1)
destroy(e)
up(e)
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "replaced"), timeout = 40, every = 1)
assert_eq(rules(), [], "Funnel is off after the machine is made again")
r = api_request("PUT", fpath(443), body = {"machine_port": 8080, "confirm_url": url})
assert_true(r["status"] in [400, 409], "a machine that is replaced is not a member: %s" % r["json"])
tailnet_disable(e, "web")
assert_eq(rules(), [])

# The change log has each of these, oldest first: the person's opens and closes with the ports, the address and the source; the
# machine made again closes the rule by the daemon (on its next tick); the tailnet's refusal is the daemon's `error`. No visitor is named.
def funnel_log():
    r = api_request("GET", "/changes?environment=%s&kind=funnel&limit=100" % e)
    assert_eq(r["status"], 200, str(r))
    return [x for x in r["json"]["metadata"]["entries"]][::-1]

def log_shape():
    es = funnel_log()
    got = [(x["action"], x["by_class"]) for x in es if x["action"] != "error"]
    want = [("open", "person"), ("open", "person"), ("close", "person"), ("close", "person"), ("open", "person"), ("close", "daemon")]
    assert_eq(got, want, json.encode(es))
retry(log_shape, timeout = 60, every = 1)
es = funnel_log()
assert_true(all([x["kind"] == "funnel" and x["environment"] == e and x["subject"] == "web" and x["machines"] == ["web"] for x in es]), json.encode(es))
first = es[0]
assert_true(first["by"] in ["web", "socket", "incus"], json.encode(first))
for want in ["public port 443", "machine port 8080", "address " + url, "source vagrantfile"]:
    assert_contains(first["detail"], want)
assert_contains(es[1]["detail"], "public port 8443")
assert_contains(es[1]["detail"], "source person")
errors = [x for x in es if x["action"] == "error"]
assert_eq([(x["by"], x["outcome"]) for x in errors], [("daemon", "failed")], json.encode(es))
assert_contains(errors[0]["detail"], "public port 8443")
assert_contains(es[-1]["detail"], "the machine was destroyed")
assert_contains(es[-3]["detail"], "address " + url)
assert_contains(cli("changes", "--kind", "funnel", "--env", e, cwd = env["project"])["output"], "funnel")
tn_no_leaks()

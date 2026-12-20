describe("What the daemon's configuration says is a cap on every rule, whoever writes it: rules and spec rules outside egress.cap are refused naming the field and the code, a question that nobody answers ends after egress.hold_seconds with a gateway timeout, allow-once lasts egress.once_seconds, the connection limit answers 429, egress.spec_rules chooses what a Vagrantfile's allow rules do, and egress.force_isolation and egress.enabled refuse specs that go against them.")
targets("fake", "podman", "host")
requires("egress", "daemon-config")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_pending", "egress_decide", "egress_rules", "egress_path", "egress_allow")

def spec_body(env, machines):
    return {"project_path": env["project"], "owner": {"uid": 1000, "gid": 1000}, "machines": machines}

# ---- the cap, the hold time, allow-once and the connection limit ----
daemon_config("""
egress:
  hold_seconds: 5
  once_seconds: 10
  cap:
    allow: ["*.example.org", "8.8.0.0/16"]
    deny: ["bad.example.org"]
    ports: [80]
  limits:
    connections_per_machine: 2
""")
wait_ready()
slow = origin_start(name = "slow.example.org", kind = "http")
ok = origin_start(name = "ok.example.org", kind = "http")
env = env_put([proxy_machine("lab")])
e = env["name"]
up(e)
egress_ready(e, "lab")

def refusal(body, code, pointer = "/host"):
    r = api_request("POST", egress_path(e, "/rules"), body = body)
    assert_eq(r["status"], 400, str(body) + ": " + str(r["json"]))
    f = r["json"]["metadata"]["fields"][0]
    assert_eq(f["code"], code, str(f))
    assert_eq(f["pointer"], pointer)
    assert_contains(f["reason"], "egress.cap")

refusal({"host": "evil.test"}, "egress_cap")
refusal({"host": "bad.example.org"}, "egress_cap")
refusal({"host": "x.example.org", "ports": [8080]}, "egress_cap")
refusal({"host": "*"}, "egress_cap")
# `*.example.org` in the cap is one label: two labels, and `**.example.org` (which reaches deeper), are outside it.
refusal({"host": "a.b.example.org"}, "egress_cap")
refusal({"host": "**.example.org"}, "egress_cap")
refusal({"host": "*.a.example.org"}, "egress_cap")
egress_allow(e, "ok.example.org", ports = [80])
egress_allow(e, "slow.example.org", ports = [80])
egress_allow(e, "8.8.0.0/16", ports = [80])
# A rule that a person made is in the change log (the traffic stays in the egress log).
chg = api_request("GET", "/changes?environment=" + e + "&kind=egress-rule&limit=500")["json"]["metadata"]["entries"]
assert_true(("add", "ok.example.org") in [(x["action"], x["subject"]) for x in chg], str(chg))
assert_true(all([x["by_class"] == "person" for x in chg]), str(chg))
r = api_request("PUT", "/environments/" + e, body = spec_body(env, [proxy_machine("lab", allow = [{"host": "evil.test"}])]))
assert_eq(r["status"], 400, str(r["json"]))
f = r["json"]["metadata"]["fields"][0]
assert_eq((f["pointer"], f["code"]), ("/machines/0/egress/allow/0/host", "egress_cap"))
# A destination the cap denies is refused even where a rule would allow it (a rule from before the cap changed).
r = proxy_http(e, "lab", "http://ok.example.org/fine")
assert_eq(r["status"], 200, str(r))
r = proxy_http(e, "lab", "http://other.test/")
assert_eq(r["status"], 403, "outside the cap: nobody is asked: " + str(r))
assert_eq(r["egress"], "denied")

# Nobody answers: after egress.hold_seconds the program gets 504 and the question is marked expired.
t0 = now()
r = proxy_http(e, "lab", "http://hold.example.org/")
assert_eq((r["status"], r["egress"]), (504, "timeout"), str(r))
assert_true(now() - t0 < 30, "it did not wait for ever")
exp = [p for p in api_request("GET", egress_path(e, "/pending"))["json"]["metadata"] if p["state"] == "expired"]
assert_eq(len(exp), 1)
# Asking again is a new question.
h = proxy_http(e, "lab", "http://hold.example.org/", wait = False)
q = egress_pending(e, 1)[0]
assert_true(q["id"] != exp[0]["id"])
r = egress_decide(e, q["id"], "allow", "once")
assert_eq(r["status"], 200)
assert_eq(proxy_wait(h)["status"], 502, "allowed, but the name has no origin: the host could not find it")
rule = [x for x in egress_rules(e) if x["host"] == "hold.example.org"][0]
assert_true(rule.get("once"), "allow once is a rule that ends")
sleep(11)
h = proxy_http(e, "lab", "http://hold.example.org/", wait = False)
q = egress_pending(e, 1)[0]
assert_eq(q["destination"], "hold.example.org", "allow once ended after once_seconds")
egress_decide(e, q["id"], "deny", "once")
proxy_wait(h)

# The limit on connections of a machine.
hs = [proxy_http(e, "lab", "http://slow.example.org/slow/6", wait = False) for i in range(2)]
retry(lambda: assert_eq(len(origin_requests(slow)), 2), timeout = 20, every = 0.5)
r = proxy_http(e, "lab", "http://slow.example.org/slow/6")
assert_eq((r["status"], r["egress"]), (429, "limit"), str(r))
for h in hs:
    assert_eq(proxy_wait(h)["status"], 200)
destroy(e)

# ---- what a Vagrantfile's allow rules do: honor (above is the default), propose, ignore ----
rule = [{"host": "ok.example.org", "ports": [80]}, {"action": "deny", "host": "slow.example.org"}]
for mode in ["propose", "ignore"]:
    daemon_config("egress:\n  hold_seconds: 5\n  spec_rules: %s\n" % mode)
    wait_ready()
    ok = origin_start(name = "ok.example.org", kind = "http")
    slow = origin_start(name = "slow.example.org", kind = "http")
    env = env_put([proxy_machine("lab", allow = rule)])
    e = env["name"]
    up(e)
    egress_ready(e, "lab")
    rules = egress_rules(e)
    states = {x["host"]: x.get("state", "") for x in rules}
    assert_true(states["ok.example.org"].startswith(mode + "d" if mode == "propose" else "ignored"), "the allow rule is " + str(states))
    assert_eq(states["slow.example.org"], "", "a deny rule of the Vagrantfile is always in force")
    r = proxy_http(e, "lab", "http://slow.example.org/")
    assert_eq((r["status"], r["egress"]), (403, "denied"), str(r))
    h = proxy_http(e, "lab", "http://ok.example.org/", wait = False)
    q = egress_pending(e, 1)[0]
    assert_eq(q["destination"], "ok.example.org", "the Vagrantfile's allow rule did not allow it")
    if mode == "propose":
        # A person adopts what the Vagrantfile proposes: it becomes the person's rule, and the question's connection can retry.
        r = api_request("POST", egress_path(e, "/adopt"))
        assert_eq((r["status"], r["json"]["metadata"]["adopted"]), (200, 1), str(r))
        egress_decide(e, q["id"], "deny", "once")
        proxy_wait(h)
        r = proxy_http(e, "lab", "http://ok.example.org/")
        assert_eq(r["status"], 200, "after the person adopted the rule: " + str(r))
    else:
        egress_decide(e, q["id"], "deny", "once")
        proxy_wait(h)
    destroy(e)

# ---- a daemon that forces isolation, and one that turns the feature off ----
daemon_config("egress:\n  force_isolation: peers\n")
wait_ready()
env = {"name": "e2e-" + RUN_ID + "-capforce", "project": "/tmp"}
r = api_request("PUT", "/environments/" + env["name"], body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [{"name": "a", "box": "images:debian/13/cloud", "egress": {"isolation": "none"}}]})
assert_eq(r["status"], 400, str(r["json"]))
f = r["json"]["metadata"]["fields"][0]
assert_eq((f["pointer"], f["code"]), ("/machines/0/egress/isolation", "isolation_forced"))

daemon_config("egress:\n  enabled: false\n")
wait_ready()
r = api_request("PUT", "/environments/e2e-" + RUN_ID + "-capoff", body = {"project_path": "/tmp", "owner": {"uid": 1000, "gid": 1000}, "machines": [{"name": "a", "box": "images:debian/13/cloud", "egress": {"isolation": "alone", "via": "proxy"}}]})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "egress_off")

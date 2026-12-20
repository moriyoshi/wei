describe("The first reach of a machine to a destination no rule covers waits for a person: one question for any number of connections, shown with the program and the names the host looked up, answered once, for the machine or for the environment; the answer releases every connection, and a second window that answers the opposite is told it came too late. Repeated denials mute the machine until a person unmutes it.")
targets("fake", "podman", "host")
requires("egress")
load("lib/egress.star", "proxy_machine", "egress_ready", "egress_pending", "egress_decide", "egress_rules", "egress_path", "egress_allow")

site = origin_start(name = "news.example.org", kind = "http")
bare = origin_start(addr = site["addr"], port = 8081, kind = "http")
env = env_put([proxy_machine("lab"), proxy_machine("lab2")])
e = env["name"]
up(e)
egress_ready(e, "lab")
egress_ready(e, "lab2")

# Two programs ask for the same destination: one question, two attempts.
h1 = proxy_http(e, "lab", "http://news.example.org/a", wait = False)
h2 = proxy_http(e, "lab", "http://news.example.org/b", wait = False)
def two_attempts():
    got = egress_pending(e, 1)
    assert_eq(len(got), 1, "one question, not two: " + str(got))
    assert_eq(got[0]["attempts"], 2)
    return got[0]
q = retry(two_attempts, timeout = 30, every = 0.5)
assert_eq(q["destination"], "news.example.org")
assert_eq(q["port"], 80)
assert_eq(q["machines"], ["lab"])
assert_eq(q["state"], "waiting")
if q.get("program"):
    assert_true(q["program"]["name"] != "", "the program is named as the machine reports it")
assert_eq(origin_requests(site), [], "nothing reaches the origin while a person has not answered")
assert_true(len(q["suggestions"]) >= 1)

# Allow for the machine: both connections go through, and a rule is kept.
r = egress_decide(e, q["id"], "allow", "machine")
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(r["json"]["metadata"]["pending"]["decision"], "allow")
for h in [h1, h2]:
    got = proxy_wait(h)
    assert_eq(got["status"], 200, str(got))
assert_eq(len(origin_requests(site)), 2)
rules = egress_rules(e)
assert_eq([(x["host"], x["machine"], x["source"]) for x in rules], [("news.example.org", "lab", "person")])

# Another machine of the environment asks: its own question (the rule was for the machine).
h3 = proxy_http(e, "lab2", "http://news.example.org/c", wait = False)
q2 = egress_pending(e, 1)[0]
assert_eq(q2["machines"], ["lab2"])
# A second window answers first with the opposite; the first answer stands.
r = egress_decide(e, q2["id"], "deny", "once")
assert_eq(r["status"], 200)
late = egress_decide(e, q2["id"], "allow", "environment")
assert_eq(late["status"], 409, str(late))
assert_eq(late["json"]["metadata"]["code"], "already_decided")
# The late answer is told what stands.
standing = late["json"]["metadata"]["pending"]
assert_eq((standing["decision"], standing["scope"]), ("deny", "once"), str(standing))
got = proxy_wait(h3)
assert_eq(got["status"], 403)
assert_eq(got["egress"], "denied")
assert_eq(len(egress_rules(e)), 1, "the late answer made no rule")
# Asking again for the same thing: the same answer, without a question (a deny lasts a minute).
got = proxy_http(e, "lab2", "http://news.example.org/d")
assert_eq(got["egress"], "denied")

# The same answer given twice is not an error.
assert_eq(egress_decide(e, q2["id"], "deny", "once")["status"], 200)

# A bare address: the question names what the machine looked up.
h4 = proxy_http(e, "lab", "http://%s:8081/x" % site["addr"], wait = False)
q3 = egress_pending(e, 1)[0]
assert_eq(q3["destination"], site["addr"])
assert_true("news.example.org" in (q3.get("names") or []), "the lookups of the machine name the address: " + str(q3))
r = egress_decide(e, q3["id"], "allow", "environment", rule = {"host": site["addr"], "ports": [8081]})
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(proxy_wait(h4)["status"], 200)

# A person's answer may not widen into what is never reachable.
h5 = proxy_http(e, "lab", "http://8.8.5.78/", wait = False)
q4 = egress_pending(e, 1)[0]
r = egress_decide(e, q4["id"], "allow", "environment", rule = {"host": "10.0.0.0/8"})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["code"], "egress_refused_destination")
egress_decide(e, q4["id"], "deny", "once")
assert_eq(proxy_wait(h5)["status"], 403)

# A question that two machines asked, answered for one of them by name; a machine that did not ask is refused naming the field.
ha = proxy_http(e, "lab", "http://shared.example.org/", wait = False)
hb = proxy_http(e, "lab2", "http://shared.example.org/", wait = False)
def both_asked():
    got = [p for p in egress_pending(e, 1) if p["destination"] == "shared.example.org"]
    assert_eq(len(got), 1, str(got))
    assert_eq(sorted(got[0]["machines"]), ["lab", "lab2"])
    return got[0]
qs = retry(both_asked, timeout = 30, every = 0.5)
r = api_request("POST", egress_path(e, "/pending/" + qs["id"]), body = {"decision": "allow", "scope": "machine", "machine": "nobody"})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/machine")
r = api_request("POST", egress_path(e, "/pending/" + qs["id"]), body = {"decision": "allow", "scope": "machine", "machine": "lab2"})
assert_eq(r["status"], 200, str(r["json"]))
assert_eq([(x["host"], x["machine"]) for x in egress_rules(e) if x["host"] == "shared.example.org"], [("shared.example.org", "lab2")])
proxy_wait(hb)
proxy_wait(ha)

# Forget: every rule a person made goes, in one request; asking again forgets none.
before = len(egress_rules(e))
assert_true(before >= 2, "rules made by people exist")
r = api_request("POST", egress_path(e, "/forget"))
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(r["json"]["metadata"]["forgotten"], before)
assert_eq(egress_rules(e), [])
assert_eq(api_request("POST", egress_path(e, "/forget"))["json"]["metadata"]["forgotten"], 0)

# Five denials in a row mute the machine (an allow, as above, starts the count again): its questions stop reaching the
# person until the person unmutes it.
for i in range(5):
    h = proxy_http(e, "lab2", "http://deny%d.example.org/" % i, wait = False)
    q = egress_pending(e, 1)[0]
    egress_decide(e, q["id"], "deny", "once")
    proxy_wait(h)
m = api_request("GET", "/environments/" + e + "/machines/lab2/egress")["json"]["metadata"]
assert_true(m["muted"], "five denials mute the machine")
got = proxy_http(e, "lab2", "http://six.example.org/")
assert_eq(got["status"], 403)
assert_contains(got["body"], "unmute it")
assert_eq([p for p in api_request("GET", egress_path(e, "/pending"))["json"]["metadata"] if p["state"] == "waiting"], [], "a muted machine raises no question")
r = api_request("POST", "/environments/" + e + "/machines/lab2/egress/unmute")
assert_eq(r["status"], 200)
assert_true(not r["json"]["metadata"]["muted"])
h = proxy_http(e, "lab2", "http://seven.example.org/", wait = False)
q = egress_pending(e, 1)[0]
assert_eq(q["destination"], "seven.example.org", "asks again after the unmute")
egress_decide(e, q["id"], "deny", "once")
proxy_wait(h)
destroy(e)

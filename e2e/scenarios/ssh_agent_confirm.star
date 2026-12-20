describe("With the default policy (a person confirms each signature) a program's signature request waits for a person: it is allowed once, denied (and the same request again is refused at once), allowed for some minutes for the same kind of thing and no other, or it gives up after ssh_agent.confirm_seconds; the person sees the key (with its comment), what it is for and which program asked, decisions are idempotent or a conflict, the audit says what happened, and the command line decides the same way.")
targets("fake", "podman", "host")
requires("ssh-agent", "daemon-config")
load("lib/sshagent.star", "agent_machine", "ssh_path", "ssh_state", "ssh_pending", "ssh_decide", "ssh_log", "daemon_with_agent", "fingerprints", "HELLO")

agent = ssh_agent_start(keys = 2)
fps = fingerprints(agent["keys"])
daemon_with_agent(agent, "  confirm_seconds: 8\n  max_grant_minutes: 20\n")

env = env_put([agent_machine("lab")])
e = env["name"]
up(e)
st = ssh_state(e, "lab")
assert_eq((st["origin"], st["policy"]["confirm"]), ("vagrantfile", "each"), "confirming each signature is the default")

# ---- allow once ----
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO}], wait = False)
q = ssh_pending(e)[0]
assert_eq(q["state"], "waiting")
assert_eq(q["machine"], "lab")
assert_eq(q["key"]["fingerprint"], fps[0])
assert_eq(q["key"]["comment"], "wei-e2e-key-1", "the person sees the key's own name")
assert_eq(q["purpose"]["kind"], "other", "data that is neither a login nor a signed message")
assert_true(q["purpose"]["digest"] != "")
assert_true(q["program"]["pid"] > 0, str(q))
done = ssh_decide(e, q["id"], "allow")
assert_eq((done["state"], done["scope"]), ("allowed", "once"))
r = ssh_agent_wait(h)["results"][0]
assert_eq((r["ok"], r["type"]), (True, 14), str(r))
assert_true(r["elapsed"] < 8, "answered by the person, not by the timeout")
# The same answer again is fine; the opposite one is a conflict that says what stands.
assert_eq(ssh_decide(e, q["id"], "allow")["state"], "allowed")
c = api_request("POST", ssh_path(e, "", "/pending/" + q["id"]), body = {"decision": "deny"})
assert_eq(c["status"], 409, str(c["json"]))
assert_eq(c["json"]["metadata"]["code"], "already_decided")
assert_eq(api_request("POST", ssh_path(e, "", "/pending/sa_0000"), body = {"decision": "allow"})["status"], 404)

# ---- deny ----
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": b64("deny me")}], wait = False)
q = ssh_pending(e)[0]
assert_eq(ssh_decide(e, q["id"], "deny")["state"], "denied")
r = ssh_agent_wait(h)["results"][0]
assert_eq((r["ok"], r["type"]), (False, 5), str(r))
# The same request again is refused at once, from memory, without asking again.
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": b64("deny me")}], timeout = 5)["results"][0]
assert_eq((r["ok"], r["type"]), (False, 5), str(r))
assert_true(r["elapsed"] < 4, str(r))

# ---- give up ----
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 1, "data": b64("nobody answers")}], timeout = 30)["results"][0]
assert_eq((r["ok"], r["type"]), (False, 5), str(r))
assert_true(r["elapsed"] >= 6, "it waited for a person for the configured time: " + str(r))
expired = [x for x in api_request("GET", ssh_path(e, "", "/pending"))["json"]["metadata"] if x["state"] == "expired"]
assert_eq(len(expired), 1)

# ---- a grant for the same kind of thing ----
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO, "namespace": "git"}], wait = False)
q = ssh_pending(e)[0]
assert_eq((q["purpose"]["kind"], q["purpose"]["namespace"]), ("sshsig", "git"))
g = ssh_decide(e, q["id"], "allow", scope = "minutes", minutes = 600)  # capped by the daemon at 20
assert_eq(g["scope"], "minutes")
assert_eq(ssh_agent_wait(h)["results"][0]["ok"], True)
# Another message in the same namespace with the same key is signed with no question; another namespace or another key asks.
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": b64("another commit"), "namespace": "git"}], timeout = 5)["results"][0]
assert_eq(r["ok"], True, "the grant covers it: " + str(r))
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO, "namespace": "file"}], timeout = 3)["results"][0]
assert_eq(r["ok"], False, "another namespace is another question")
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 1, "data": HELLO, "namespace": "git"}], timeout = 3)["results"][0]
assert_eq(r["ok"], False, "another key is another question")
# Something that is neither a login nor a signed message can be allowed once only.
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": b64("not a grant")}], wait = False)
q = ssh_pending(e)[0]
ssh_decide(e, q["id"], "allow", scope = "minutes", minutes = 5)
assert_eq(ssh_agent_wait(h)["results"][0]["ok"], True)
r = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": b64("not a grant")}], timeout = 3)["results"][0]
assert_eq(r["ok"], False, "a grant does not cover what has no host or namespace")

# ---- the audit ----
kinds = sorted({x["kind"] + ":" + x.get("outcome", ""): True for x in ssh_log(e)}.keys())
for want in ["ask:", "decide:allowed", "decide:denied", "decide:expired", "grant:allowed"]:
    assert_true(want in kinds or any([k.startswith(want) for k in kinds]), want + " is in the log: " + str(kinds))
for x in ssh_log(e):
    assert_not_contains(str(x), "comment", "the log carries no key comments")
counters = ssh_state(e, "lab")["counters"]
assert_true(counters["signed"] >= 4 and counters["denied"] >= 1 and counters["asked"] >= 4, str(counters))

# ---- the command line decides the same way ----
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 1, "data": b64("from the cli")}], wait = False)
q = ssh_pending(e)[0]
out = cli("ssh-agent", "pending", "--env", e)["output"]
assert_contains(out, q["id"])
assert_contains(out, fps[1])
assert_contains(out, "wei-e2e-key-2")
out = cli("ssh-agent", "allow", q["id"])["output"]
assert_contains(out, "Allowed " + q["id"])
assert_eq(ssh_agent_wait(h)["results"][0]["ok"], True)
h = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 1, "data": b64("denied from the cli")}], wait = False)
q = ssh_pending(e)[0]
assert_contains(cli("ssh-agent", "deny", q["id"])["output"], "Denied " + q["id"])
assert_eq(ssh_agent_wait(h)["results"][0]["ok"], False)
assert_contains(cli("ssh-agent", "pending", "--env", e)["output"], "Nothing waits for you")
out = cli("ssh-agent", "log", "--env", e)["output"]
assert_contains(out, "decide")
destroy(e)

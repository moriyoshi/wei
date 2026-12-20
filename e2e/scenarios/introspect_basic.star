describe("The AI agent inside a machine uses the host's MCP tools through `wei-agent mcp`, and only as far as a person granted: with the endpoint on and nothing granted it lists no tool and every call is refused; with its own tools granted it lists exactly those (the descriptions say what the scope is), reads what the machine itself has (its own status, logs and usage) and its own terminal, and is refused another machine's, another environment's, a tool it was not granted and a tool that can never be granted (which a person can not grant either, the API names the field); an environment grant reaches the machine's neighbours and nothing outside the environment; a Vagrantfile's requests are proposals until a person adopts them; revoking takes effect at once and closes what the machine opened; every call, refused ones too, is in the log; and a machine that is destroyed and made again has no grants of the old one, and its Vagrantfile's requests are pending again.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/introspect.star", "ipath", "istate", "igrant", "irevoke", "iendpoint", "wait_connected", "ix", "listed", "refused", "by_gateway", "served", "words", "call", "log_of")

env = env_put([
    machine("web", introspection = {"requests": [{"tool": "usage_get", "scope": "self"}, {"tool": "observe_status", "scope": "machines", "machines": ["db"]}]}),
    machine("db"),
])
e = env["name"]
up(e)

# ---- off until somebody turns it on; a request alone turns the endpoint on, and grants nothing ----
st = istate(e, "web")
assert_eq((st["endpoint"]["on"], st["endpoint"]["origin"]), (True, "vagrantfile"), str(st["endpoint"]))
assert_eq(len(st["grants"]), 0, "a request is not a grant: " + str(st["grants"]))
assert_eq([p["state"] for p in st["proposals"]], ["pending", "pending"], str(st["proposals"]))
st = istate(e, "db")
assert_eq((st["endpoint"]["on"], st["endpoint"]["state"]), (False, "off"), "a machine that asked for nothing has no endpoint: " + str(st["endpoint"]))

wait_connected(e, "web")
r = ix(e, "web", {"method": "tools/list"}, call("logs_search"), call("terminal_open"))
assert_eq(listed(r[0]), [], "nothing is granted, nothing is listed")
assert_true(by_gateway(r[1]) and by_gateway(r[2]), "nothing is granted, nothing is served: " + words(r[1]))

# ---- a grant of its own tools ----
igrant(e, "web", "observe")
igrant(e, "web", "terminal")
r = ix(e, "web", {"method": "tools/list"})
names = listed(r[0])
for n in ["logs_search", "machines_list", "usage_get", "terminal_open", "terminal_send", "terminal_read"]:
    assert_contains(names, n)
for n in ["screen_open", "screen_input", "screen_screenshot", "token_create", "egress_allow", "machine_destroy"]:
    assert_true(n not in names, n + " is listed without a grant: " + str(names))
logs = [t for t in r[0]["result"]["tools"] if t["name"] == "logs_search"][0]
assert_contains(logs["description"], "only this machine (" + e + "/web)")
assert_true("machine" not in logs["inputSchema"].get("properties", {}), "the machine is fixed by the scope, not an argument: " + str(logs["inputSchema"]))

# What the machine itself has (the tools may say they can't, on a daemon without a log store: they were reached), and a terminal of its own.
r = ix(e, "web", call("observe_status"), call("logs_search"), call("terminal_open"))
assert_true(served(r[0]), words(r[0]))
assert_true(served(r[1]), words(r[1]))
assert_true(not refused(r[2]), words(r[2]))
r = r[1:]
handle = [w for w in words(r[1]).replace("\n", " ").split(" ") if w.startswith("term_")][0]
r = ix(e, "web", call("terminal_send", handle = handle, text = "echo introspect-ok\n"))
assert_true(not refused(r[0]), words(r[0]))
r = ix(e, "web", call("terminal_read", handle = handle, pattern = "echo introspect-ok", timeout_s = 8))
assert_true(not refused(r[0]) and "echo introspect-ok" in words(r[0]), words(r[0]))

# Not another machine's, not another environment's, not what was not granted, not what can never be.
r = ix(e, "web",
    call("logs_search", machine = "db"),
    call("logs_search", environment = "somewhere-else", machine = "web"),
    call("terminal_open", machine = "db"),
    call("screen_open"),
    call("token_create"),
    call("egress_allow"),
    call("machine_destroy"),
    call("ssh_agent_decide"),
)
for i in range(len(r)):
    assert_true(by_gateway(r[i]), "call %d was served: %s" % (i, words(r[i])))
assert_contains(words(r[0]), "this grant reaches this machine")
assert_contains(words(r[3]), "not granted")

# ---- what a person cannot grant ----
for tool in ["token_create", "egress_allow", "ssh_agent_decide", "machine_destroy", "introspect_grant", "frobnicate"]:
    g = igrant(e, "web", tool, expect = 400)
    assert_eq(g["json"]["metadata"]["fields"][0]["pointer"], "/tool", str(g["json"]))
assert_eq(igrant(e, "web", "token_create", expect = 400)["json"]["metadata"]["fields"][0]["code"], "introspection_never")
assert_eq(igrant(e, "web", "terminal", scope = "environment", expect = 400)["json"]["metadata"]["fields"][0]["pointer"], "/scope", "a tool that acts is for the machine itself")
assert_eq(igrant(e, "web", "observe", scope = "machines", machines = ["ghost"], expect = 400)["json"]["metadata"]["fields"][0]["pointer"], "/machines/0")

# ---- the Vagrantfile's requests are proposals ----
st = istate(e, "web")
pending = [p for p in st["proposals"] if p["state"] == "pending"]
assert_eq(len(pending), 2, str(st["proposals"]))
assert_true(by_gateway(ix(e, "web", call("observe_status", machine = "db"))[0]), "db is not named yet")
r = api_request("POST", ipath(e, "web", "/proposals"), body = {"decision": "adopt", "id": pending[1]["id"]})
assert_eq(r["status"], 200, str(r["json"]))
assert_eq(api_request("POST", ipath(e, "web", "/proposals"), body = {"decision": "adopt", "id": "ip_000000000000"})["status"], 404)
r = ix(e, "web", call("observe_status", machine = "db"), call("observe_status", machine = "web"))
assert_true(served(r[0]), "the adopted proposal names db: " + words(r[0]))
assert_true(served(r[1]), words(r[1]))

# ---- the environment scope reaches the neighbours, and nothing outside ----
igrant(e, "web", "usage_get", scope = "environment")
r = ix(e, "web", {"method": "tools/list"})
usage = [t for t in r[0]["result"]["tools"] if t["name"] == "usage_get"][0]
assert_contains(usage["description"], "every machine of environment " + e)
r = ix(e, "web", call("usage_get", machine = "db"), call("usage_get", environment = "somewhere-else", machine = "db"))
assert_true(served(r[0]), words(r[0]))
assert_true(by_gateway(r[1]), words(r[1]))

# ---- revoking takes effect at once and closes what the machine opened ----
irevoke(e, "web", "terminal")
r = ix(e, "web", {"method": "tools/list"}, call("terminal_send", handle = handle, text = "echo again\n"))
assert_true("terminal_open" not in listed(r[0]), str(listed(r[0])))
assert_true(by_gateway(r[1]), words(r[1]))

# ---- the log has every call, refused ones too, and nothing of what was said ----
entries = log_of(e, "web")
calls = [x for x in entries if x["method"] == "tools/call"]
assert_true(len([x for x in calls if x["result"] == "refused"]) >= 12, str(len(calls)))
assert_true(len([x for x in calls if x["result"] == "ok"]) >= 5, str(len(calls)))
assert_true(len([x for x in entries if x["machine"] != "web"]) == 0, "only this machine's entries")
for x in entries:
    assert_true("introspect-ok" not in str(x), "the log has no arguments or output: " + str(x))
assert_contains([x["tool"] for x in calls], "token_create")
assert_eq(len(log_of(e, "db")), 0, "db never used its endpoint")

# ---- off ----
iendpoint(e, "web", False)
st = retry(lambda: istate(e, "web") if istate(e, "web")["endpoint"]["state"] == "off" else fail("still " + istate(e, "web")["endpoint"]["state"]), timeout = 60)

# ---- a destroyed machine's grants are gone: made again, what its Vagrantfile asks for is new, and the endpoint is the Vagrantfile's ----
destroy(e)
up(e)
st = istate(e, "web")
assert_eq(len(st["grants"]), 0, "the grants of a destroyed machine came back: " + str(st["grants"]))
assert_eq([p["state"] for p in st["proposals"]], ["pending", "pending"], str(st["proposals"]))
assert_eq((st["endpoint"]["on"], st["endpoint"]["origin"]), (True, "vagrantfile"), "the person's choice of the old machine is gone: " + str(st["endpoint"]))

describe("Logs are off until somebody turns them on: nothing a machine wrote before is kept. On, what the machine writes is kept, once each; off, it stops and what was kept stays; the project's `logs` and a person's choice go together as documented; a machine's logs are found by severity, unit and text, and paged; destroying the machine deletes its records.")
targets("fake")

load("lib/spec.star", "machine", "shell")
load("lib/logs.star", "logs_all", "logs_base", "logs_set", "logs_status", "messages", "entries", "wait_state")

def writer(name, *lines):
    return shell(name, "\n".join(lines), run = "always")

env = env_put([machine("web", provisioners = [writer("write", "alpha one", "alpha two")]), machine("db")])
e = env["name"]
up(e)

# Off by default, and said so.
st = logs_status(e, "web")
assert_eq(st["enabled"], False)
assert_eq(st["state"], "off")
assert_eq(st["source"], "default")
assert_eq(st["records"], 0)
assert_eq(logs_all(e, "web"), [], "nothing is kept while logs are off")
provision(e, machines = ["web"])  # writes two lines while off
assert_eq(logs_all(e, "web"), [], "what was written while off was kept")

# On: from now on.
st = logs_set(e, "web", True)
assert_eq(st["enabled"], True)
assert_eq(st["source"], "person")
wait_state(e, "web", "following")
provision(e, machines = ["web"])
recs = logs_all(e, "web")
assert_eq(recs[0]["kind"], "started")
assert_eq(messages(recs), ["alpha one", "alpha two"], "from now on, each line once")
for r in entries(recs):
    assert_eq(r["unit"], "provision.service")
    assert_eq(r.get("control", 0), 0)

# Severity, unit, text and paging.
assert_eq(len(logs_all(e, "web", "&unit=nothing.service")), 0)
assert_eq(messages(logs_all(e, "web", "&q=TWO")), ["alpha two"], "a text search is not case sensitive")
r = api_request("GET", logs_base(e, "web") + "?order=asc&limit=1")
assert_eq(len(r["json"]["metadata"]["records"]), 1)
assert_true(r["json"]["metadata"].get("next"), "one record of several is a page with a next")
for q in ["?severity=loud", "?limit=0", "?since=yesterday", "?order=sideways"]:
    assert_eq(api_request("GET", logs_base(e, "web") + q)["status"], 400, q)

# The body of the settings is checked.
assert_eq(api_request("PUT", logs_base(e, "web") + "/settings", body = {})["status"], 400)
assert_eq(api_request("PUT", logs_base(e, "web") + "/settings", body = {"enabled": True, "nope": 1})["status"], 400)
assert_eq(api_request("PUT", logs_base(e, "web") + "/settings", body = {"enabled": False, "from_start": True})["status"], 400)
assert_eq(api_request("PUT", logs_base(e, "nope") + "/settings", body = {"enabled": True})["status"], 404)

# The other machine is its own: nothing of web in it.
assert_eq(logs_status(e, "db")["state"], "off")
assert_eq(logs_all(e, "db"), [])

# Off: it stops, what was kept stays.
kept = len(logs_all(e, "web"))
st = logs_set(e, "web", False)
assert_eq(st["state"], "off")
provision(e, machines = ["web"])
assert_eq(len(logs_all(e, "web")), kept, "a line was kept while logs were off")
assert_true(logs_status(e, "web")["records"] >= kept - 1)

# The person's choice is kept beside the spec: a later `put` that says nothing does not undo it,
# one that says logs: true or false does, at the next up.
logs_set(e, "web", True)
env_put([machine("web", provisioners = [writer("write", "alpha one", "alpha two")]), machine("db")], update = env)
assert_eq(logs_status(e, "web")["enabled"], True, "a Vagrantfile that says nothing undid the person's choice")
assert_eq(logs_status(e, "web")["source"], "person")
env_put([machine("web", logs = False, provisioners = [writer("write", "alpha one", "alpha two")]), machine("db", logs = True)], update = env)
up(e)
assert_eq(logs_status(e, "web")["enabled"], False, "the project says off")
assert_eq(logs_status(e, "web")["source"], "project")
assert_eq(logs_status(e, "db")["enabled"], True)
assert_eq(logs_status(e, "db")["source"], "project")
# A person's choice wins over the project until the next up that says it again; forgetting goes back to the project.
logs_set(e, "web", True)
assert_eq(logs_status(e, "web")["source"], "person")
st = logs_set(e, "web", None)
assert_eq(st["source"], "project")
assert_eq(st["enabled"], False)

# The status of the environment.
r = api_request("GET", "/environments/%s/logs/status" % e)
assert_eq(r["status"], 200)
md = r["json"]["metadata"]
assert_eq(sorted([m["machine"] for m in md["machines"]]), ["db", "web"])
assert_true(md["store"]["bytes"] > 0 and md["store"]["limit_bytes"] > 0)

# Delete by hand, then by destroying the machine.
logs_set(e, "web", True)
provision(e, machines = ["web"])
n = logs_status(e, "web")["records"]
assert_true(n > 0)
r = api_request("DELETE", logs_base(e, "web"))
assert_eq(r["status"], 200)
assert_eq(r["json"]["metadata"]["records"], n)
assert_eq(logs_all(e, "web"), [])

provision(e, machines = ["web"])
assert_true(len(logs_all(e, "web")) > 0)
destroy(e)
assert_eq(logs_all(e, "web"), [], "the records of a destroyed machine are still kept")
assert_eq(logs_status(e, "web")["records"], 0)
assert_eq(logs_status(e, "web")["source"], "project", "a person's choice outlived the machine")
assert_eq(logs_status(e, "web")["enabled"], False)

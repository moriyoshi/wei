describe("A plugin is a service of an environment, and a person turns it on knowing what it may do: the manifest says its endpoints, who may call each, what it may ask of the daemon and that it reaches nothing on the network, and enabling needs the hash of that manifest (a missing or other hash is refused, naming the field). Once on, the plugin runs in a container of its own that is never listed as a machine; a person reaches it through the API as `person`, a program in a machine through the socket the guest agent made as `machine` with its own name, and the plugin asks the daemon, through its callback, which machines the environment has. Its data is a volume of the environment that a person can't change; a stream endpoint on a loopback port carries bytes for the machine; `wei plugin` shows all of it.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")

env = env_put([machine("web"), machine("db")])
e = env["name"]
up(e)

# ---- off, with a manifest to read ----
listed = api_request("GET", ppath(e))
assert_eq(listed["status"], 200, str(listed))
names = [p["name"] for p in listed["json"]["metadata"]]
assert_contains(names, "probe")
p = pget(e)
assert_eq((p["enabled"], p["state"]), (False, "off"), str(p))
m = p["manifest"]
assert_true(len(m["hash"]) >= 32, str(m))
assert_eq(m["egress"], [], "a plugin has no network: " + str(m["egress"]))
assert_eq(m["callbacks"], ["machines.list"])
eps = {x["name"]: x for x in m["endpoints"]}
assert_eq(sorted(eps.keys()), ["big", "crash", "data", "echo", "headers", "health", "health-set", "lines", "machines", "status"])
# It says what it requires, in words, and the manifest names the endpoint the daemon asks for its health.
perms = {x["id"]: x for x in m["permissions"]}
assert_eq(sorted(perms.keys()), ["callback:machines.list", "serves-machines:big", "serves-machines:echo", "serves-machines:headers", "serves-machines:lines", "serves-machines:machines", "serves-machines:status", "volume:data"])
assert_contains(perms["volume:data"]["summary"], "wei-plugin-probe")
assert_true(all([x["summary"] != "" for x in m["permissions"]]), str(m["permissions"]))
assert_eq(m["health_endpoint"], "health")
assert_eq(eps["health"]["callers"], ["daemon", "person"], "a machine does not read the plugin's health")
assert_eq(eps["data"]["callers"], ["person"], "only a person reads and writes the data")
assert_eq(eps["lines"]["listener"], "loopback:5100")
assert_eq(api_request("GET", ppath(e, "nothing"))["status"], 404)
assert_eq(pcode(api_request("GET", ppath(e, "nothing"))), "plugin_unknown")

# A call to a plugin that is off is refused, and so is turning it on without the word of the person who saw the manifest.
assert_eq(pcode(pcall(e, "GET", "/v1/status", expect = 409)), "plugin_off")
for body in [{"enabled": True}, {"enabled": True, "accept": "not-the-hash"}, {"enabled": True, "accept": m["hash"], "delete_data": True}, {"enabled": True, "config": {"colour": "red"}, "accept": m["hash"]}]:
    r = api_request("PUT", ppath(e, "probe"), body = body)
    assert_eq(r["status"], 400, str(body) + ": " + str(r))
assert_contains(str(api_request("PUT", ppath(e, "probe"), body = {"enabled": True})["json"]), "/accept")
assert_contains(str(api_request("PUT", ppath(e, "probe"), body = {"enabled": True, "config": {"colour": "red"}, "accept": m["hash"]})["json"]), "/config/colour")
assert_eq(pget(e)["state"], "off", "a refusal turned it on")

# ---- on ----
p = penable(e)
assert_eq((p["enabled"], p["state"]), (True, "running"), str(p))
assert_eq(p["data_volume"], "wei-plugin-probe")
# What the person accepted is stored with the record: the manifest's list, and its hash.
assert_eq(sorted(p["accepted_permissions"]), sorted(perms.keys()), str(p))
assert_eq((p["accepted_hash"], p.get("needs_review", False)), (m["hash"], False))

# It is not a machine: not in the environment's machines, not in its status, not in the daemon's list of instances.
st = status(e)
assert_eq(sorted([x["name"] for x in st["machines"]]), ["db", "web"], str(st))

# The machines' guest agents carry the plugin's socket.
def linked():
    links = {l["machine"]: l["state"] for l in pget(e)["links"]}
    assert_eq(links, {"web": "connected", "db": "connected"}, str(links))
retry(linked, timeout = 90)

# ---- a person ----
r = pcall(e, "GET", "/v1/status")
assert_eq(r["status"], 200, str(r))
who = json.decode(r["body"])
assert_eq((who["caller"], who["machine"]), ("person", ""), str(who))
assert_true(who["person"] != "", "the daemon says which person: " + str(who))

# ---- a machine says who it is by being the machine it is ----
r = mcall(e, "web", "GET", "/v1/status")
assert_eq(r["status"], 200, str(r))
assert_eq((jbody(r)["caller"], jbody(r)["machine"]), ("machine", "web"))
r = mcall(e, "db", "GET", "/v1/status")
assert_eq((jbody(r)["caller"], jbody(r)["machine"]), ("machine", "db"), "the daemon names the machine whose agent carried the call: " + str(r))

# What the plugin asks of the daemon (its callback) is the environment's machines and nothing else.
r = mcall(e, "web", "GET", "/v1/machines")
assert_eq(r["status"], 200, str(r))
got = jbody(r)
assert_eq(got["status"], 200, str(got))
assert_eq(sorted([x["name"] for x in got["answer"]["machines"]]), ["db", "web"], str(got))

# ---- its data is a volume of the environment, which a person can't change ----
r = pcall(e, "PUT", "/v1/data", body = "kept-across-everything")
assert_eq(r["status"], 200, str(r))
assert_eq(pcall(e, "GET", "/v1/data")["body"], "kept-across-everything")
r = api_request("GET", "/environments/" + e + "/volumes")
vols = {v["name"]: v for v in r["json"]["metadata"]}
assert_true("wei-plugin-probe" in vols, str(vols.keys()))
assert_eq(vols["wei-plugin-probe"]["source"], "plugin:probe")
assert_eq(vols["wei-plugin-probe"].get("members", []), [], "no machine has the plugin's data")
for r in [api_request("DELETE", "/environments/" + e + "/volumes/wei-plugin-probe"),
          api_request("PATCH", "/environments/" + e + "/volumes/wei-plugin-probe", {"size_bytes": 1 << 30}),
          api_request("POST", "/environments/" + e + "/volumes/wei-plugin-probe/members", {"machine": "web"})]:
    assert_eq(r["status"], 409, str(r))
    assert_eq(pcode(r), "volume_plugin_owned")
r = api_request("POST", "/environments/" + e + "/volumes", {"name": "wei-plugin-mine"})
assert_eq(r["status"], 400, "the name belongs to the plugins: " + str(r))
# A machine can't ask for the data, and can't ask for what a person only may.
assert_eq(mcall(e, "web", "GET", "/v1/data")["status"], 403)

# ---- a stream endpoint on a loopback port ----
r = guest_plugin(e, "web", "connect", "-tcp", "127.0.0.1:5100", relay = "probe-lines", stdin = "one\ntwo\n", check = False)
assert_eq(r["code"], 0, str(r))
assert_contains(r["output"], "machine:web> one")
assert_contains(r["output"], "machine:web> two")

# ---- the command line ----
out = cli("plugin", "--env", e)["output"]
for w in ["probe", "running"]:
    assert_contains(out, w)
out = cli("plugin", "status", "probe", "--env", e)["output"]
for w in ["no network card", "reaches nothing on the network", "endpoint status", "wei-plugin-probe", "web", "connected", "Permissions probe requires:", "[volume:data]", "health: ok"]:
    assert_contains(out, w)
out = cli("plugin", "call", "probe", "GET", "/v1/status", "--env", e)["output"]
for w in ["HTTP 200", '"caller":"person"']:
    assert_contains(out, w)

pdisable(e)
assert_eq(pget(e)["state"], "off")
assert_eq(pcode(pcall(e, "GET", "/v1/status", expect = 409)), "plugin_off")
destroy(e)

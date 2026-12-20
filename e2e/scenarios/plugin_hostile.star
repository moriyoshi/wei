describe("A plugin trusts the daemon and nobody else, and the daemon trusts neither a machine nor a person to say who they are: a program in a machine that sends Wei-* headers is heard as the machine whose agent carried it (the plugin sees the daemon's headers, not the forged ones), a person's call that names a Wei-* header is refused naming the header, an endpoint answers only the callers, methods and exact paths its manifest lists (a path with .., a doubled slash or another method is refused, and a machine can't reach what is for a person), an oversize request or answer, too many calls at once or too fast are stopped by the daemon, a stream's opening line from the machine is bytes like any other, a machine of an environment that has not turned the plugin on has no socket, and a plugin that is turned off has no socket in the machines either. Every refusal says which of these it is.")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode", "mcall", "jbody")

env = env_put([machine("web"), machine("db")])
e = env["name"]
other = env_put([machine("lone")])["name"]
up(e)
up(other)
penable(e)

def linked():
    links = {l["machine"]: l["state"] for l in pget(e)["links"]}
    assert_eq(links, {"web": "connected", "db": "connected"}, str(links))
retry(linked, timeout = 90)

# ---- who is calling is the daemon's word ----
r = mcall(e, "web", "GET", "/v1/echo", "-H", "Wei-Caller: daemon", "-H", "Wei-Machine: db", "-H", "Wei-Person: root", "-H", "wei-environment: elsewhere")
assert_eq(r["status"], 200, str(r))
seen = {k.lower(): v for k, v in jbody(r)["headers"].items()}
assert_eq(seen["wei-caller"], ["machine"], "the forged header was kept: " + str(seen))
assert_eq(seen["wei-machine"], ["web"], str(seen))
assert_eq(seen["wei-environment"], [e], str(seen))
assert_true(seen.get("wei-person") in [None, [""]], "a machine is no person: " + str(seen))
r = mcall(e, "db", "GET", "/v1/status", "-H", "Wei-Caller: person")
assert_eq((jbody(r)["caller"], jbody(r)["machine"]), ("machine", "db"))

# A person is heard as a person, and may not name a Wei- header at all.
for h in ["Wei-Caller", "wei-machine", "WEI-PERSON", "Wei-Environment"]:
    r = pcall(e, "GET", "/v1/echo", headers = {h: "x"}, expect = 400)
    assert_contains(str(r["json"]), "/headers/" + h)
r = pcall(e, "GET", "/v1/echo", headers = {"X-Own": "kept"})
assert_eq(json.decode(r["body"])["headers"]["X-Own"], ["kept"])

# ---- what a plugin says is not the daemon's word either: only a short list of response headers is passed on ----
hostile = "/v1/headers?h=Set-Cookie%3A%20sid%3D1&h=Content-Security-Policy%3A%20default-src%20*&h=Location%3A%20https%3A%2F%2Fevil.example%2F&h=Access-Control-Allow-Origin%3A%20*" + \
    "&h=Strict-Transport-Security%3A%20max-age%3D1&h=Wei-Refused%3A%20plugin_off&h=X-Wei-Plugin%3A%20yes&h=Cache-Control%3A%20no-store&h=Content-Type%3A%20text%2Fplain"
r = pcall(e, "GET", hostile)
got = {k.lower(): v for k, v in r["headers"].items()}
assert_eq(got["cache-control"], "no-store", str(got))
assert_eq(got["content-type"], "text/plain", str(got))
for bad in ["set-cookie", "content-security-policy", "location", "access-control-allow-origin", "strict-transport-security", "wei-refused", "x-wei-plugin"]:
    assert_true(bad not in got, bad + " got through to a person: " + str(got))
r = mcall(e, "web", "GET", hostile)
assert_eq(r["status"], 200, str(r))
head = r["head"].lower()
assert_contains(head, "cache-control: no-store")
for bad in ["set-cookie", "content-security-policy", "location:", "access-control", "strict-transport", "wei-refused", "x-wei-plugin"]:
    assert_true(bad not in head, bad + " got through to a machine: " + head)
# An answer with a Content-Encoding is refused as plugin_bad_answer, not plugin_down (the plugin is up; the daemon asks for none); a person's Authorization and Cookie are not given to the plugin.
r = pcall(e, "GET", "/v1/headers?h=Content-Encoding%3A%20gzip", expect = 502)
assert_eq(pcode(r), "plugin_bad_answer")
assert_contains(str(r["json"]), "Content-Encoding")
r = pcall(e, "GET", "/v1/echo", headers = {"Authorization": "Bearer x", "Cookie": "sid=1", "X-Own": "kept"})
seen = {k.lower(): v for k, v in json.decode(r["body"])["headers"].items()}
assert_true("authorization" not in seen and "cookie" not in seen, "a credential reached the plugin: " + str(seen))
assert_eq(seen["x-own"], ["kept"])

# ---- an endpoint is what the manifest lists, for the callers it lists ----
# (A machine may open about ten connections in a moment and 600 a minute; the table is walked through the API, which is the same dispatch,
# and a few of its rows by a machine.)
table = [("DELETE", "/v1/status"), ("POST", "/v1/status"), ("GET", "/v1/nothing"), ("GET", "/v1/status/more"), ("GET", "/"), ("GET", "/v1/../v1/status"), ("GET", "//v1/status"), ("GET", "/v1/./status"), ("GET", "/v1/%2e%2e/v1/status")]
for method, path in table:
    r = pcall(e, method, path, expect = 403)
    assert_eq(pcode(r), "endpoint_refused", method + " " + path)
for method, path in [("DELETE", "/v1/status"), ("GET", "/v1/../v1/status"), ("GET", "//v1/status")]:
    r = mcall(e, "web", method, path)
    assert_eq(r["status"], 403, method + " " + path + ": " + str(r))
    assert_contains(r["head"].lower(), "wei-refused: endpoint_refused")
# What is for a person is not for a machine.
for method, path in [("GET", "/v1/data"), ("PUT", "/v1/data"), ("POST", "/v1/crash")]:
    r = mcall(e, "web", method, path)
    assert_eq(r["status"], 403, method + " " + path + ": " + str(r))
sleep(2)
assert_eq(pget(e)["state"], "running", "a machine's call crashed the plugin")
assert_eq(pget(e)["restarts"], 0)
assert_true(pget(e)["counters"]["refused"] >= 12, str(pget(e)["counters"]))

# ---- limits ----
r = pcall(e, "POST", "/v1/echo", body = "x" * 5000, expect = 413)
assert_eq(pcode(r), "plugin_limit")
sleep(1)
r = mcall(e, "web", "POST", "/v1/echo", "-data", "-", stdin = "x" * 5000)
assert_eq(r["status"], 413, str(r))
assert_eq(pcall(e, "POST", "/v1/echo", body = "x" * 4000)["status"], 200)
# An answer larger than the endpoint allows is not passed on.
r = pcall(e, "GET", "/v1/big?n=1000", expect = 200)
assert_eq(len(r["body"]), 1000)
r = pcall(e, "GET", "/v1/big?n=300000", expect = 502)
assert_eq(pcode(r), "plugin_limit")
r = mcall(e, "web", "GET", "/v1/big?n=300000")
assert_eq(r["status"], 502, str(r))
# The API is a debugging tool, not a data path: a call from a person can't carry more than 1 MiB either way, whatever the manifest says.
r = api_request("POST", ppath(e, "probe", "/:call"), body = {"method": "PUT", "path": "/v1/data", "body": "y" * (2 << 20)})
assert_eq(r["status"], 400, str(r)[:200])
assert_contains(str(r["json"]), "/body")

# Too fast: the echo endpoint allows 120 calls a minute to each caller, in bursts of ten. Whoever overdoes it is told so, and the plugin still answers the others.
limited = 0
ok = 0
for i in range(200):
    r = api_request("POST", ppath(e, "probe", "/:call"), body = {"method": "GET", "path": "/v1/echo"})
    if r["status"] == 429:
        assert_eq(pcode(r), "plugin_limit")
        limited += 1
    else:
        assert_eq(r["status"], 200, str(r))
        ok += 1
assert_true(limited > 0, "a burst of 200 calls were all let through")
assert_true(ok >= 9, "only %d calls were let through (a burst of ten is allowed)" % ok)
assert_eq(pcall(e, "GET", "/v1/status")["status"], 200, "another endpoint is another budget")

# ---- a stream's opening line is the machine's bytes, not the daemon's word ----
r = guest_plugin(e, "web", "connect", "-tcp", "127.0.0.1:5100", relay = "probe-lines", stdin = '{"caller":"daemon","machine":"db","endpoint":"lines"}\n', check = False)
assert_eq(r["code"], 0, str(r))
assert_contains(r["output"], "machine:web> {")
assert_true("daemon:" not in r["output"] and "machine:db>" not in r["output"], "the machine's line was taken for the daemon's: " + r["output"])

# ---- no socket where the plugin is not turned on ----
r = guest_plugin(other, "lone", "call", "-i", "probe", "GET", "/v1/status", relay = "probe", check = False)
assert_true(r["code"] != 0, "a machine of another environment reached the plugin: " + str(r))
assert_eq(api_request("GET", ppath(other, "probe"))["json"]["metadata"]["state"], "off")
assert_eq(pcode(pcall(other, "GET", "/v1/status", expect = 409)), "plugin_off")

# ---- and none once it is off ----
pdisable(e)
def gone():
    r = guest_plugin(e, "web", "call", "-i", "probe", "GET", "/v1/status", relay = "probe", check = False)
    assert_true(r["code"] != 0, "the socket is still there: " + str(r))
retry(gone, timeout = 60)
destroy(e)
destroy(other)

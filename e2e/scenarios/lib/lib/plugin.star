# Helpers of the plugin scenarios (docs/plugins.md): a plugin is a service of one environment; machines reach it through the socket the guest
# agent made, a person through the API. `guest_plugin` plays the program in the machine that runs `wei-agent plugin call`.

def ppath(e, name = "", tail = ""):
    if name == "":
        return "/environments/" + e + "/plugins"
    return "/environments/" + e + "/plugins/" + name + tail

def pget(e, name = "probe"):
    r = api_request("GET", ppath(e, name))
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def penable(e, name = "probe", wait = True, timeout = 180):
    """Reads the manifest, confirms it as a person does (accept = its hash) and, by default, waits until the plugin runs."""
    p = pget(e, name)
    r = api_request("PUT", ppath(e, name), body = {"enabled": True, "accept": p["manifest"]["hash"]})
    assert_eq(r["status"], 200, str(r))
    if wait:
        return pwait(e, name, "running", timeout)
    return r["json"]["metadata"]

def pdisable(e, name = "probe", delete_data = False):
    r = api_request("PUT", ppath(e, name), body = {"enabled": False, "delete_data": delete_data})
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def pwait(e, name, state, timeout = 120):
    """Waits until the plugin is in the state and returns it."""
    def check():
        p = pget(e, name)
        assert_eq(p["state"], state, "the plugin is " + p["state"] + " (" + p.get("reason", "") + ")")
        return p
    return retry(check, timeout = timeout, every = 1)

def pcall(e, method, path, name = "probe", headers = None, body = "", expect = 200):
    """A person's call through the API. With expect = 200 the answer of the plugin is returned ({status, headers, body}); with another
    status the API's own answer is, and it must be that status."""
    req = {"method": method, "path": path}
    if headers != None:
        req["headers"] = headers
    if body != "":
        req["body"] = body
    r = api_request("POST", ppath(e, name, "/:call"), body = req)
    assert_eq(r["status"], expect, str(r))
    if expect == 200:
        return r["json"]["metadata"]
    return r

def pcode(r):
    return r["json"]["metadata"]["code"]

def mcall(e, m, method, path, *flags, relay = "probe", plugin = "probe", stdin = ""):
    """A program in the machine calls the plugin: {status, body, headers (as text), code, output}. The status is 0 when there was no answer."""
    args = list(flags) + ["-i", plugin, method, path]
    r = guest_plugin(e, m, "call", relay = relay, stdin = stdin, check = False, *args)
    out = r["stdout"] if r.get("stdout") != None else r["output"]
    status = 0
    out = out.replace("\r\n", "\n")
    # Where the output is one stream (a real Incus), the line the command writes to its standard error for a status that is not 2xx can come first.
    if out.startswith("wei-agent plugin: HTTP ") and "\nHTTP/" in out:
        out = out[out.index("\nHTTP/") + 1:]
    head, _, body = out.partition("\n\n")
    if head.startswith("HTTP/"):
        status = int(head.split(" ")[1])
    else:
        body = out
    return {"status": status, "body": body, "head": head, "code": r["code"], "output": r["output"]}

def jbody(r):
    return json.decode(r["body"])

def pprobe(e, name = "probe"):
    """Asks the daemon to probe the plugin's health now and returns the plugin (at most one probe a second is made; a newer answer is returned)."""
    r = api_request("POST", ppath(e, name, "/:probe"))
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def phealth(e, state, name = "probe", timeout = 90):
    """Probes until the plugin's health is in the state, and returns the health."""
    def check():
        h = pprobe(e, name).get("health")
        assert_true(h != None, "no health yet")
        assert_eq(h["state"], state, "the health is " + h["state"] + ": " + str(h["checks"]))
        return h
    return retry(check, timeout = timeout, every = 1.2)

def pset_health(e, report, query = ""):
    """The probe plugin answers this report (a dict, or text to send as it is) to the daemon's health probe."""
    body = report if type(report) == "string" else json.encode(report)
    r = pcall(e, "PUT", "/v1/health" + query, body = body)
    assert_eq(r["status"], 200, str(r))

def pclear_health(e):
    assert_eq(pcall(e, "DELETE", "/v1/health")["status"], 200)

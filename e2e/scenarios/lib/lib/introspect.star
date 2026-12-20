# Helpers of the introspection scenarios (docs/introspection.md): the AI agent inside a machine uses `wei-agent mcp`; mcp_exchange plays it.

load("lib/spec.star", "machine")

def ipath(e, m = "", tail = ""):
    if m == "":
        return "/introspection" + tail
    return "/environments/" + e + "/machines/" + m + "/introspection" + tail

def istate(e, m):
    return api_request("GET", ipath(e, m))["json"]["metadata"]

def igrant(e, m, tool, scope = "self", machines = None, expect = 200):
    body = {"tool": tool, "scope": scope}
    if machines != None:
        body["machines"] = machines
    r = api_request("POST", ipath(e, m, "/grants"), body = body)
    assert_eq(r["status"], expect, str(body) + ": " + str(r["json"]))
    return r

def irevoke(e, m, tool, scope = ""):
    q = "?tool=" + tool + ("&scope=" + scope if scope else "")
    r = api_request("DELETE", ipath(e, m, "/grants" + q))
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def iendpoint(e, m, on):
    r = api_request("PUT", ipath(e, m), body = {"enabled": on})
    assert_eq(r["status"], 200, str(r["json"]))
    return r["json"]["metadata"]

def wait_connected(e, m, timeout = 90):
    """Waits until the machine's endpoint is up."""
    def check():
        st = istate(e, m)["endpoint"]
        assert_eq(st["state"], "connected", "the endpoint is " + str(st))
        return st
    return retry(check, timeout = timeout, every = 1)

def ix(e, m, *calls, timeout = 60):
    """One exchange with the machine's endpoint: the replies, in order."""
    return mcp_exchange(e, m, list(calls), timeout = timeout)["replies"]

def listed(reply):
    """The names of the tools of a tools/list reply."""
    return sorted([t["name"] for t in reply["result"]["tools"]])

def refused(reply):
    """Whether a reply says no: a protocol error or a tool's error."""
    if "error" in reply:
        return True
    return reply.get("result", {}).get("isError", False) == True

def by_gateway(reply):
    """Whether the endpoint itself said no (not granted, no such tool, an argument the scope does not allow), as opposed to a tool that
    was reached and failed on its own (the log store is not installed, say)."""
    if "error" in reply:
        return True
    t = words(reply)
    return reply["result"].get("isError", False) and (t.startswith("The tool ") or t.startswith("There is no tool ") or t.startswith("Refused: "))

def served(reply):
    """Whether the call reached its tool: the tool may have said it failed, but the endpoint let it through."""
    return not by_gateway(reply)

def words(reply):
    """The text of a reply (or its error's message)."""
    if "error" in reply:
        return reply["error"]["message"]
    return "\n".join([c.get("text", "") for c in reply["result"].get("content", [])])

def call(tool, **arguments):
    return {"tool": tool, "arguments": arguments}

def log_of(e, m):
    return api_request("GET", "/introspection/log?environment=" + e + "&machine=" + m + "&limit=500")["json"]["metadata"]["entries"]

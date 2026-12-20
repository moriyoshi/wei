# Helpers of the egress scenarios (docs/egress.md): isolated machines whose programs reach the internet through the proxy of
# their guest agent, and a person (the scenario, through the API) who decides.

load("lib/spec.star", "machine")

def proxy_machine(name, isolation = "alone", allow = None, ask = None, proxy_port = None, bytes_per_second = None, **fields):
    """A machine with no way out but the proxy. allow is a list of rules of the spec (a Vagrantfile's egress_allow)."""
    eg = {"isolation": isolation, "via": "proxy"}
    if allow != None:
        eg["allow"] = allow
    if ask != None:
        eg["ask"] = ask
    if proxy_port != None:
        eg["proxy_port"] = proxy_port
    if bytes_per_second != None:
        eg["bytes_per_second"] = bytes_per_second
    return machine(name, egress = eg, **fields)

def egress_path(e, tail = ""):
    return "/environments/" + e + "/egress" + tail

def egress_ready(e, name, timeout = 120):
    """Waits until the daemon is attached to the machine's proxy."""
    def check():
        st = api_request("GET", "/environments/" + e + "/machines/" + name + "/egress")["json"]["metadata"]
        assert_eq(st["state"], "ok", "the machine's way out is " + st["state"] + " " + st.get("reason", ""))
        return st
    return retry(check, timeout = timeout, every = 1)

def egress_pending(e, n = 1, timeout = 30):
    """Waits until n questions wait for a person, and returns them."""
    def check():
        got = [p for p in api_request("GET", egress_path(e, "/pending"))["json"]["metadata"] if p["state"] == "waiting"]
        assert_true(len(got) >= n, "%d questions wait, want %d" % (len(got), n))
        return got
    return retry(check, timeout = timeout, every = 0.5)

def egress_decide(e, pid, decision, scope = "once", rule = None):
    body = {"decision": decision, "scope": scope}
    if rule != None:
        body["rule"] = rule
    return api_request("POST", egress_path(e, "/pending/" + pid), body = body)

def egress_rules(e):
    return api_request("GET", egress_path(e, "/rules"))["json"]["metadata"]

def egress_allow(e, host, **fields):
    body = {"host": host}
    body.update(fields)
    r = api_request("POST", egress_path(e, "/rules"), body = body)
    assert_eq(r["status"], 200, "allow " + host + ": " + str(r["json"]))
    return r["json"]["metadata"]

def egress_log(e, kind = ""):
    ents = api_request("GET", egress_path(e, "/log"))["json"]["metadata"]["entries"]
    return [x for x in ents if kind == "" or x["kind"] == kind]

def transparent_machine(name, allow = None, ask = None, via = "transparent", bytes_per_second = None, peer_network = None, **fields):
    """A machine on its environment's isolated network (peers) whose way out is the host's transparent one: no proxy, no
    settings, the programs only have a default route and a resolver that the agent set to the gateway."""
    eg = {"isolation": "peers", "via": via}
    if peer_network != None:
        eg["peer_network"] = peer_network
    if allow != None:
        eg["allow"] = allow
    if ask != None:
        eg["ask"] = ask
    if bytes_per_second != None:
        eg["bytes_per_second"] = bytes_per_second
    return machine(name, egress = eg, **fields)

def machine_egress(e, name):
    return api_request("GET", "/environments/" + e + "/machines/" + name + "/egress")["json"]["metadata"]

def resolver_machine(name, isolation = "peers", via = "none", allow = None, **fields):
    """A machine whose names come from its guest agent's resolver (the agent's DNS on 127.0.0.57): isolated on its environment's
    network (peers) with no way out (via none) or with the proxy; isolation "none" is a machine that is not isolated."""
    if isolation == "none":
        return machine(name, **fields)
    eg = {"isolation": isolation, "via": via}
    if allow != None:
        eg["allow"] = allow
    return machine(name, egress = eg, **fields)

def resolver_ready(e, name, states = ["ok"], timeout = 120):
    """Waits until the machine's resolver is in one of the states (ok: the machine's own resolution reaches it; fallback: it runs and
    the names are lines of /etc/hosts), and returns the resolver's part of what the API says."""
    def check():
        m = machine_egress(e, name)
        r = m.get("resolver")
        assert_true(r != None, name + " has no resolver in its egress view: " + str(m))
        assert_true(r["state"] in states, "%s: the resolver is %s %s, want %s" % (name, r["state"], r.get("reason", ""), states))
        return r
    return retry(check, timeout = timeout, every = 1)

def zone_of(e):
    """The environment's zone, as the machines' resolvers answer it: its name folded to one DNS label (letters and digits, a hyphen
    for any run of other characters), (at most 24 characters), then .wei.internal."""
    out = ""
    dash = True
    for c in e.elems():
        c = c.lower()
        if (c >= "a" and c <= "z") or (c >= "0" and c <= "9"):
            out += c
            dash = False
        elif not dash:
            out += "-"
            dash = True
    out = out.rstrip("-")
    if len(out) > 24:
        out = out[:24].rstrip("-")
    if out == "":
        out = "x"
    if out[0] >= "0" and out[0] <= "9":
        out = ("e" + out)[:24].rstrip("-")
    return out + ".wei.internal"

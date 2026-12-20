describe("Tailscale Funnel is a person's act and a Vagrantfile can only ask: a machine's `tailnet.funnel` asks are checked in the spec (a public port other than 443, 8443 and 10000, a machine port out of range, one public port asked twice, and any field that would make the machine a member are `400` naming the field), and an ask never makes the machine out of date; with the Tailscale feature off the Funnel routes say so (`409 tailnet_off`) and open nothing, closing is harmless, `GET` gives the sentence every place says, and a public port Funnel does not serve is `400` naming `public_port`; an unknown machine is `404`; and none of this writes a line in the change log (`kind=funnel` is a known kind, and empty). (A tailnet that really serves Funnel is beyond what a simulated control server and these runs prove: the public path is not tested here.)")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")

NOTICE = "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are."

def ask(public, port):
    return {"funnel": [{"public_port": public, "machine_port": port}]}

def fpath(e, public, tail = ""):
    return "/environments/" + e + "/machines/web/tailnet/funnel/" + str(public) + tail

# ---- the asks of a Vagrantfile are part of the spec ----
env = env_put([machine("web", tailnet = ask(443, 8080))])
e = env["name"]
up(e)
assert_eq(status(e, "web")["spec_pending"], False)

# A different ask changes nothing about the machine: it is not out of date.
env = env_put([machine("web", tailnet = {"funnel": [{"public_port": 443, "machine_port": 8080}, {"public_port": 8443, "machine_port": 3000}]})], update = env)
assert_eq(status(e, "web")["spec_pending"], False, "an ask for Funnel is not part of what the machine is made of")

# ---- what is refused, naming the field ----
SPEC = {"project_path": env["project"], "owner": {"uid": 1000, "gid": 1000}}
def put_spec(tailnet):
    s = dict(SPEC)
    s["machines"] = [machine("web", tailnet = tailnet)]
    return api_request("PUT", "/environments/" + e, body = s)

def refused(tailnet, field):
    r = put_spec(tailnet)
    assert_eq(r["status"], 400, "%s: %s" % (tailnet, r["json"]))
    pointers = [f["pointer"] for f in r["json"]["metadata"]["fields"]]
    assert_true(any([field in p for p in pointers]), "%s should be named in %s" % (field, pointers))

refused(ask(80, 8080), "/tailnet/funnel/0/public_port")
refused(ask(443, 0), "/tailnet/funnel/0/machine_port")
refused(ask(443, 70000), "/tailnet/funnel/0/machine_port")
refused({"funnel": [{"public_port": 443, "machine_port": 1}, {"public_port": 443, "machine_port": 2}]}, "/tailnet/funnel/1/public_port")
refused({"enabled": True}, "/tailnet")
assert_eq(put_spec(ask(443, 8080))["status"], 200, "the right ask is accepted after the wrong ones")

# ---- with the feature off ----
r = api_request("GET", fpath(e, 443))
assert_eq(r["status"], 200, str(r["json"]))
m = r["json"]["metadata"]
assert_eq(m["notice"], NOTICE)
assert_true("url" not in m or m["url"] == "", "no address while the feature is off: %s" % m)
r = api_request("PUT", fpath(e, 443), body = {"machine_port": 8080, "confirm_url": "https://web.example.ts.net/"})
assert_eq(r["status"], 409, str(r["json"]))
assert_eq(r["json"]["metadata"]["code"], "tailnet_off")
assert_eq(api_request("POST", fpath(e, 443, "/decline"))["json"]["metadata"]["code"], "tailnet_off")
assert_eq(api_request("DELETE", fpath(e, 443))["status"], 200, "closing what is not open is harmless")
r = api_request("PUT", fpath(e, 80), body = {"machine_port": 8080, "confirm_url": "x"})
assert_eq(r["status"], 400, str(r["json"]))
assert_true("public_port" in str(r["json"]["metadata"]["fields"]), str(r["json"]))
assert_eq(api_request("GET", "/environments/" + e + "/machines/nope/tailnet/funnel/443")["status"], 404)

# A refused or harmless request leaves nothing in the change log (only what a person did, or the daemon ended, is a line), and the kind is known.
r = api_request("GET", "/changes?environment=%s&kind=funnel" % e)
assert_eq(r["status"], 200, str(r))
assert_eq(r["json"]["metadata"]["entries"], [], "the feature is off: nothing was opened, closed or declined")
assert_eq(api_request("GET", "/changes?kind=funnel&kind=nonsense")["status"], 400, "an unknown kind is refused")

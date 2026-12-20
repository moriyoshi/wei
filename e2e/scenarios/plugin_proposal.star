describe("A Vagrantfile can list the plugins it depends on (config.wei.plugins), and that is a proposal: the spec turns nothing on, the plugin is offered to a person as pending (in the plugins list and the plugins event of the state stream), a person confirms by turning it on knowing its permissions or declines (a declined plugin is not offered again while the Vagrantfile lists it), the stored spec keeps the list, a name that no plugin has is refused naming the field, and turning a plugin on records exactly the permissions its manifest lists (and a manifest hash that is not the one seen is refused).")
targets("fake", "podman", "host")
load("lib/spec.star", "machine")
load("lib/plugin.star", "ppath", "pget", "penable", "pdisable", "pwait", "pcall", "pcode")

def proposals(e):
    ov = api_request("GET", "/plugins")["json"]["metadata"]
    return [x["plugin"] for x in ov["proposals"] if x["environment"] == e]

# ---- a name that no plugin has is refused, naming the field ----
r = api_request("PUT", "/environments/e2e-nothing-listed", body = {"machines": [machine("web")], "plugins": ["gossip-nope"]})
assert_eq(r["status"], 400, str(r))
assert_contains(str(r["json"]), "/plugins/0")
assert_contains(str(api_request("PUT", "/environments/e2e-nothing-listed", body = {"machines": [machine("web")], "plugins": ["Probe"]})["json"]), "/plugins/0")

# ---- listed: proposed, and off ----
env = env_put([machine("web")], plugins = ["probe"])
e = env["name"]
assert_eq(env_spec(e)["plugins"], ["probe"], "the stored spec keeps the list")
p = pget(e)
assert_eq((p["enabled"], p["state"], p["proposal"]), (False, "off", "pending"), str(p))
assert_eq(proposals(e), ["probe"])
up(e)
assert_eq(pget(e)["state"], "off", "a Vagrantfile turned a plugin on")
assert_contains(cli("plugin", "--env", e)["output"], "the Vagrantfile lists it")

# ---- declined: stays off, and is not offered again by the spec put again ----
r = api_request("POST", ppath(e, "probe", "/:decline"))
assert_eq(r["status"], 200, str(r))
assert_eq(r["json"]["metadata"]["proposal"], "declined")
assert_eq(proposals(e), [])
env_put([machine("web")], plugins = ["probe"], update = env)
assert_eq(pget(e)["proposal"], "declined", "the spec put again forgot the decline")
assert_eq(proposals(e), [])
# A Vagrantfile that stops listing it, and lists it again, proposes it anew.
env_put([machine("web")], update = env)
assert_eq(pget(e).get("proposal", ""), "")
env_put([machine("web")], plugins = ["probe"], update = env)
assert_eq((pget(e)["proposal"], proposals(e)), ("pending", ["probe"]))
assert_eq(api_request("POST", ppath(e, "nothing", "/:decline"))["status"], 404)

# ---- confirmed: turning it on is the confirmation, with the permissions the manifest lists ----
m = pget(e)["manifest"]
perms = sorted([x["id"] for x in m["permissions"]])
bad = api_request("PUT", ppath(e, "probe"), body = {"enabled": True, "accept": "not-the-hash"})
assert_eq(bad["status"], 400, str(bad))
assert_contains(str(bad["json"]), "/accept")
assert_eq(pget(e)["state"], "off")
p = penable(e)
assert_eq((p["enabled"], p.get("proposal", "")), (True, ""), str(p))
assert_eq(sorted(p["accepted_permissions"]), perms, str(p))
assert_eq(proposals(e), [])
assert_eq(api_request("POST", ppath(e, "probe", "/:decline"))["status"], 409, "a plugin that is on can't be declined")
# Turning it off is an answer too: the spec put again does not propose it.
pdisable(e)
env_put([machine("web")], plugins = ["probe"], update = env)
assert_eq((pget(e)["proposal"], proposals(e)), ("declined", []))
destroy(e)

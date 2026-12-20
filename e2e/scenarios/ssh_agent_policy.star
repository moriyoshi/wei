describe("A machine whose spec turns agent forwarding on gets an SSH agent socket in its terminal's shell (owner only, removed with the shell) that lists the daemon's agent's keys with no comments and refuses everything but listing and signing; a machine that did not turn it on has none; a person's policy (chosen keys, named hosts, confirm) wins over the Vagrantfile's until it is reset, a person can turn forwarding off, what is wrong in a policy is refused naming the field, and a machine that is destroyed and made again has the Vagrantfile's policy and not the person's. The agent is a real ssh-agent with keys the scenario generated.")
targets("fake", "podman", "host")
requires("ssh-agent", "daemon-config")
load("lib/sshagent.star", "agent_machine", "ssh_path", "ssh_state", "ssh_set", "ssh_log", "daemon_with_agent", "fingerprints", "HELLO")
load("lib/spec.star", "machine")

agent = ssh_agent_start(keys = 2)
fps = fingerprints(agent["keys"])
assert_eq(len(fps), 2)
daemon_with_agent(agent, "  confirm_seconds: 30\n")

ov = api_request("GET", "/ssh-agent")["json"]["metadata"]
assert_eq(ov["enabled"], True)
assert_eq(ov["global"]["kind"], "socket")
assert_eq(ov["confirm_seconds"], 30)

env = env_put([agent_machine("lab", agent = {"confirm": "never"}), machine("plain")])
e = env["name"]
up(e)

# ---- the socket ----
p = ssh_agent_probe(e, "lab", [{"op": "list"}])
assert_ne(p["socket"], "", "the shell has an agent socket")
assert_eq(p["mode"], "600")
assert_eq(p["gone"], True, "the socket goes with the terminal")
r = p["results"][0]
assert_eq(r["ok"], True, str(r))
assert_eq(sorted(fingerprints(r["keys"])), sorted(fps), "the daemon's agent's keys")
for k in r["keys"]:
    assert_eq(k["comment"], "", "a key's comment is the person's own and never reaches the machine")

# A machine that did not turn forwarding on has no socket.
assert_eq(ssh_agent_probe(e, "plain", [{"op": "list"}])["socket"], "")
st = ssh_state(e, "lab")
assert_eq((st["enabled"], st["origin"], st["policy"]["confirm"]), (True, "vagrantfile", "never"))
assert_eq(st["global"], "ok")
assert_eq(ssh_state(e, "plain")["enabled"], False)

# ---- what a program may ask ----
# Adding, removing and locking are refused whatever the agent behind would do, and the real agent is left as it was.
ops = [{"op": "raw", "type": t, "body": ""} for t in [17, 18, 19, 22, 23, 25]]
ops.append({"op": "raw", "type": 27, "body": "AAAABHRlc3Q="})  # an extension nobody knows
p = ssh_agent_probe(e, "lab", ops)
for r in p["results"]:
    assert_eq(r["type"], 5, "refused: " + str(r))
assert_eq(sorted(ssh_agent_keys(agent)), sorted(fps), "the agent still holds its keys")
# A garbage signature request is refused, not passed on.
p = ssh_agent_probe(e, "lab", [{"op": "raw", "type": 13, "body": "AAAA"}])
assert_eq(p["results"][0]["type"], 5)
# With confirm never a signature is made at once.
p = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO}])
assert_eq((p["results"][0]["ok"], p["results"][0]["type"]), (True, 14), str(p["results"]))
assert_true(p["results"][0]["signature_bytes"] > 0)
assert_eq([x for x in ssh_log(e, "refuse")][0]["kind"], "refuse")

# ---- a person's policy ----
st = ssh_set(e, "lab", {"enabled": True, "confirm": "never", "keys": [fps[1]]})
assert_eq((st["origin"], st["policy"]["keys"]), ("person", [fps[1]]))
p = ssh_agent_probe(e, "lab", [{"op": "list"}, {"op": "sign", "key": fps[0], "data": HELLO}])
assert_eq(fingerprints(p["results"][0]["keys"]), [fps[1]], "only the chosen key is listed")
assert_eq(p["results"][1]["ok"], False, "a key that is not chosen is not there to sign with")

# What is wrong in a policy is refused, naming the field.
r = api_request("PUT", ssh_path(e, "lab"), body = {"enabled": True, "keys": ["not-a-fingerprint"]})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/keys/0")
r = api_request("PUT", ssh_path(e, "lab"), body = {"enabled": True, "hosts": ["nowhere.invalid"]})
assert_eq(r["status"], 400, str(r["json"]))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/hosts/0")
r = api_request("PUT", ssh_path(e, "lab"), body = {"enabled": True, "confirm": "sometimes"})
assert_eq(r["status"], 400)

# Named hosts: a client that does not bind its signature to a host key is refused, not asked.
st = ssh_set(e, "lab", {"enabled": True, "confirm": "each", "hosts": ["git.example.test " + fps[0]]})
assert_eq(st["hosts"][0]["names"], ["git.example.test"])
p = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO}], timeout = 15)
assert_eq((p["results"][0]["ok"], p["results"][0]["type"]), (False, 5), str(p["results"]))
assert_eq([x for x in api_request("GET", ssh_path(e, "", "/pending"))["json"]["metadata"] if x["state"] == "waiting"], [])
# A signed message is not a login, so no host holds for it.
p = ssh_agent_probe(e, "lab", [{"op": "sign", "key": 0, "data": HELLO, "namespace": "git"}], timeout = 15)
assert_eq(p["results"][0]["ok"], False)

# Back to the Vagrantfile's policy.
st = api_request("DELETE", ssh_path(e, "lab"))["json"]["metadata"]
assert_eq((st["origin"], st["policy"]["confirm"], len(st["policy"].get("keys", []))), ("vagrantfile", "never", 0))

# A person can turn forwarding off whatever the Vagrantfile says.
st = ssh_set(e, "lab", {"enabled": False})
assert_eq((st["enabled"], st["origin"]), (False, "person"))
assert_eq(ssh_agent_probe(e, "lab", [{"op": "list"}])["socket"], "")
api_request("DELETE", ssh_path(e, "lab"))
assert_ne(ssh_agent_probe(e, "lab", [{"op": "list"}])["socket"], "")

# What a person set does not outlive the machine: made again under the name, it has the Vagrantfile's policy.
st = ssh_set(e, "lab", {"enabled": True, "confirm": "each", "keys": [fps[1]]})
assert_eq((st["origin"], st["policy"]["confirm"]), ("person", "each"))
destroy(e)
up(e)
st = ssh_state(e, "lab")
assert_eq((st["enabled"], st["origin"], st["policy"]["confirm"], len(st["policy"].get("keys", []))), (True, "vagrantfile", "never", 0), "a destroyed machine's policy is gone")
destroy(e)

# ---- the daemon's switch ----
daemon_config("ssh_agent:\n  enabled: false\n")
wait_ready()
assert_eq(api_request("GET", "/ssh-agent")["json"]["metadata"]["enabled"], False)
env = env_put([agent_machine("lab", agent = {"confirm": "never"})])
e = env["name"]
up(e)
assert_eq(ssh_agent_probe(e, "lab", [{"op": "list"}])["socket"], "", "the daemon has the feature off")
r = api_request("PUT", ssh_path(e, "lab"), body = {"enabled": True})
assert_eq(r["status"], 409, str(r["json"]))
assert_eq(r["json"]["metadata"]["code"], "ssh_agent_off")
destroy(e)

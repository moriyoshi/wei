describe("In a real machine the shell of the web terminal has an agent socket that the guest agent made (owner only, in a folder of its own, removed when the shell ends), a program in the machine lists the daemon's agent's keys and has a signature confirmed by a person through the API, adding a key or locking the agent is refused and the real agent still holds exactly what it held, a machine without forwarding has no socket, and an isolated machine (no way out but the proxy) works the same, since the agent is not a network.")
targets("podman", "host")
requires("incus", "ssh-agent", "daemon-config")
load("lib/spec.star", "DEBIAN", "machine")
load("lib/sshagent.star", "agent_machine", "ssh_path", "ssh_state", "ssh_pending", "ssh_decide", "daemon_with_agent", "fingerprints", "HELLO")

agent = ssh_agent_start(keys = 2)
fps = fingerprints(agent["keys"])
daemon_with_agent(agent, "  confirm_seconds: 30\n")

iso = agent_machine("sealed", egress = {"isolation": "alone", "via": "proxy"})
env = env_put([agent_machine("lab"), iso, machine("plain")])
e = env["name"]
up(e)

for name in ["lab", "sealed"]:
    p = ssh_agent_probe(e, name, [{"op": "list"}])
    assert_ne(p["socket"], "", name + ": the shell has an agent socket")
    assert_eq(p["mode"], "600", name)
    assert_contains(p["socket"], "/agent.sock")
    assert_eq(p["gone"], True, name + ": the socket goes with the shell")
    r = p["results"][0]
    assert_eq(sorted(fingerprints(r["keys"])), sorted(fps), name)
    for k in r["keys"]:
        assert_eq(k["comment"], "")
assert_eq(ssh_agent_probe(e, "plain", [{"op": "list"}])["socket"], "")

# What a program may not ask, in a real machine, against a real agent.
ops = [{"op": "raw", "type": t, "body": ""} for t in [17, 18, 19, 22, 23, 25]]
p = ssh_agent_probe(e, "lab", ops)
for r in p["results"]:
    assert_eq(r["type"], 5, str(r))
assert_eq(sorted(ssh_agent_keys(agent)), sorted(fps))

# A signature waits for a person: the default policy.
for name in ["lab", "sealed"]:
    h = ssh_agent_probe(e, name, [{"op": "sign", "key": 0, "data": HELLO}], wait = False)
    q = [x for x in ssh_pending(e) if x["machine"] == name][0]
    assert_eq(q["key"]["fingerprint"], fps[0])
    ssh_decide(e, q["id"], "allow")
    r = ssh_agent_wait(h)["results"][0]
    assert_eq((r["ok"], r["type"]), (True, 14), name + ": " + str(r))
    h = ssh_agent_probe(e, name, [{"op": "sign", "key": 1, "data": HELLO}], wait = False)
    q = [x for x in ssh_pending(e) if x["machine"] == name][0]
    ssh_decide(e, q["id"], "deny")
    r = ssh_agent_wait(h)["results"][0]
    assert_eq((r["ok"], r["type"]), (False, 5), name + ": " + str(r))

# Turning it off for a machine takes effect for the next shell.
api_request("PUT", ssh_path(e, "lab"), body = {"enabled": False})
assert_eq(ssh_agent_probe(e, "lab", [{"op": "list"}])["socket"], "")
destroy(e)

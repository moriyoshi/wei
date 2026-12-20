# Helpers of the ssh-agent scenarios (docs/ssh-agent.md): a machine's programs use an SSH agent through the guest agent and the
# daemon, which applies the machine's policy and asks a person (the scenario, through the API) before it signs.

load("lib/spec.star", "machine")

def agent_machine(name, forward = True, agent = None, **fields):
    """A machine whose spec turns agent forwarding on (config.ssh.forward_agent) and says its policy (the Vagrantfile's ssh_agent)."""
    ssh = {"forward_agent": forward}
    if agent != None:
        ssh["agent"] = agent
    return machine(name, ssh = ssh, **fields)

def ssh_path(e, machine_name = "", tail = ""):
    if machine_name == "":
        return "/environments/" + e + "/ssh-agent" + tail
    return "/environments/" + e + "/machines/" + machine_name + "/ssh-agent" + tail

def ssh_state(e, machine_name):
    return api_request("GET", ssh_path(e, machine_name))["json"]["metadata"]

def ssh_set(e, machine_name, policy, expect = 200):
    r = api_request("PUT", ssh_path(e, machine_name), body = policy)
    assert_eq(r["status"], expect, str(policy) + ": " + str(r["json"]))
    return r["json"]["metadata"]

def ssh_pending(e, n = 1, timeout = 30):
    """Waits until n signatures wait for a person, and returns them."""
    def check():
        got = [p for p in api_request("GET", ssh_path(e, "", "/pending"))["json"]["metadata"] if p["state"] == "waiting"]
        assert_true(len(got) >= n, "%d requests wait, want %d" % (len(got), n))
        return got
    return retry(check, timeout = timeout, every = 0.5)

def ssh_decide(e, pid, decision, scope = "once", minutes = None, expect = 200):
    body = {"decision": decision, "scope": scope}
    if minutes != None:
        body["minutes"] = minutes
    r = api_request("POST", ssh_path(e, "", "/pending/" + pid), body = body)
    assert_eq(r["status"], expect, str(r["json"]))
    return r["json"]["metadata"]

def ssh_log(e, kind = ""):
    ents = api_request("GET", ssh_path(e, "", "/log"))["json"]["metadata"]["entries"]
    return [x for x in ents if kind == "" or x["kind"] == kind]

def daemon_with_agent(agent, extra = ""):
    """Makes the real agent that ssh_agent_start made the daemon's own, and waits for the daemon."""
    daemon_config("ssh_agent:\n  socket: " + agent["socket"] + "\n" + extra)
    wait_ready()
    return retry(lambda: assert_eq(api_request("GET", "/ssh-agent")["json"]["metadata"]["global"]["state"], "ok"), timeout = 30)

def fingerprints(keys):
    return [k["fingerprint"] for k in keys]

# The data a program asks an agent to sign is base64 here; b64 of "hello".
HELLO = "aGVsbG8="

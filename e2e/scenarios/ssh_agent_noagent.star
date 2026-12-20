describe("A machine with agent forwarding on, in a daemon that has no agent of its own, gets no SSH_AUTH_SOCK in its terminal (a web terminal carries no command-line agent) and says why: last_session names no_agent (or no_lease, no_daemon_agent for a machine whose source is cli or daemon). With a daemon agent that is configured but gone, the shell does get a socket and the machine says that the agent does not answer; a machine that did not turn forwarding on says nothing. The agent behind is never the person's own.")
targets("fake", "podman", "host")
requires("ssh-agent", "daemon-config")
load("lib/sshagent.star", "agent_machine", "ssh_path", "ssh_state", "ssh_set")
load("lib/spec.star", "machine")

# The default configuration of the daemon names no agent.
ov = api_request("GET", "/ssh-agent")["json"]["metadata"]
assert_eq(ov["global"]["state"], "absent")

env = env_put([agent_machine("lab", agent = {"confirm": "never"}), agent_machine("pinned", agent = {"source": "daemon"}), agent_machine("cli", agent = {"source": "cli"}), machine("plain")])
e = env["name"]
up(e)

assert_eq(ssh_state(e, "lab").get("last_session"), None, "nothing began yet")
for name, why in [("lab", "no_agent"), ("pinned", "no_daemon_agent"), ("cli", "no_lease")]:
    p = ssh_agent_probe(e, name, [{"op": "list"}])
    assert_eq(p["socket"], "", name + ": no agent for the terminal's shell")
    ls = ssh_state(e, name)["last_session"]
    assert_eq(ls["socket"], False, name)
    assert_eq(ls["why"], why, name)
    assert_contains(ls["message"], "ssh_agent" if why != "no_lease" else "wei ssh")
assert_eq(ssh_agent_probe(e, "plain", [{"op": "list"}])["socket"], "")
assert_eq(ssh_state(e, "plain").get("last_session"), None, "a machine that does not forward has nothing to explain")

# A person's change of the policy drops what the last session found: it was under the old one.
ssh_set(e, "lab", {"enabled": True, "confirm": "never", "source": "daemon"})
assert_eq(ssh_state(e, "lab").get("last_session"), None)
destroy(e)

# An agent that is named and not there: the shell has a socket, and the machine says the agent does not answer.
daemon_config("ssh_agent:\n  socket: /nonexistent/wei-e2e-agent.sock\n")
wait_ready()
retry(lambda: assert_eq(api_request("GET", "/ssh-agent")["json"]["metadata"]["global"]["state"], "down"), timeout = 30)
env = env_put([agent_machine("lab", agent = {"confirm": "never"})])
e = env["name"]
up(e)
p = ssh_agent_probe(e, "lab", [{"op": "list"}])
assert_ne(p["socket"], "", "the socket is made; the agent behind it is what is missing")
ls = ssh_state(e, "lab")["last_session"]
assert_eq((ls["socket"], ls["why"]), (True, "agent_down"))
assert_ne(ls["message"], "")
destroy(e)

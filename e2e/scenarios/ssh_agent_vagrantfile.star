describe("A Vagrantfile turns agent forwarding on with config.ssh.forward_agent = true, and the provider's ssh_agent says what may be done with it (confirm, keys, hosts); `wei up` brings it up through Ruby and the daemon, the machine's shell has an agent socket, `wei ssh-agent` shows and changes the policy (what a person sets wins until reset), and what the Vagrantfile gets wrong is refused naming the setting.")
targets("fake", "podman", "host")
requires("ssh-agent", "daemon-config")
load("lib/spec.star", "DEBIAN")
load("lib/sshagent.star", "daemon_with_agent", "fingerprints", "ssh_state", "HELLO")

agent = ssh_agent_start(keys = 2)
fps = fingerprints(agent["keys"])
daemon_with_agent(agent)

dir = temp_dir("lab")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.define "lab"
  config.ssh.forward_agent = true
  config.vm.provider :incus do |i|
    i.ssh_agent = { confirm: :never, keys: ["%s"] }
  end
end
""" % (DEBIAN, fps[1]))
cli("up", cwd = dir)
envs = [x for x in api_request("GET", "/environments")["json"]["metadata"] if x["project_path"] == dir]
assert_eq(len(envs), 1)
e = envs[0]["name"]

st = ssh_state(e, "lab")
assert_eq((st["enabled"], st["origin"], st["policy"]["confirm"], st["policy"]["keys"]), (True, "vagrantfile", "never", [fps[1]]))
p = ssh_agent_probe(e, "lab", [{"op": "list"}, {"op": "sign", "key": fps[1], "data": HELLO}])
assert_eq(fingerprints(p["results"][0]["keys"]), [fps[1]], "the Vagrantfile chose one key")
assert_eq(p["results"][1]["ok"], True)

# The command line shows it.
out = cli("ssh-agent", cwd = dir)["output"]
assert_contains(out, "lab")
assert_contains(out, "from the Vagrantfile")

# A person changes it from the command line; what they set wins.
cli("ssh-agent", "set", "lab", "--confirm", "each", "--key", fps[0], "--yes", cwd = dir)
st = ssh_state(e, "lab")
assert_eq((st["origin"], st["policy"]["confirm"], st["policy"]["keys"]), ("person", "each", [fps[0]]))
cli("ssh-agent", "reset", "lab", cwd = dir)
assert_eq(ssh_state(e, "lab")["origin"], "vagrantfile")
cli("ssh-agent", "set", "lab", "--off", cwd = dir)
assert_eq(ssh_state(e, "lab")["enabled"], False)
cli("destroy", "-f", cwd = dir)

# What the Vagrantfile gets wrong is said, with the setting.
bad = temp_dir("bad")
for name, lines, want in [
    ("no forwarding", "i.ssh_agent = { confirm: :never }", "forward_agent"),
    ("a bad confirm", "i.ssh_agent = { confirm: :sometimes }", "confirm"),
    ("a key that is not a fingerprint", "i.ssh_agent = { keys: [\"nope\"] }", "config.ssh.agent"),
]:
    write_file(bad + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.ssh.forward_agent = %s
  config.vm.provider :incus do |i|
    %s
  end
end
""" % (DEBIAN, "false" if name == "no forwarding" else "true", lines))
    r = cli("up", cwd = bad, check = False)
    assert_ne(r["code"], 0, name)
    assert_contains(r["output"], want, name + ": " + r["output"])

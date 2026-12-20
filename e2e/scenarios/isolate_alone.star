describe("A machine with isolation alone has no network card and no address, boots without waiting two minutes for a network, answers through the agent, and the daemon made no network and asked nothing of the host's firewall.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell")
load("lib/egress.star", "egress_ready")

env = env_put([
    machine("lab", egress = {"isolation": "alone"}, provisioners = [shell("hello", "echo hello-from-$(hostname)")]),
])
e = env["name"]
t0 = now()
r = up(e)
took = now() - t0
assert_contains(op_output(r, machine = "lab", provisioner = "hello"), "hello-from-lab", "the agent runs the provisioner of a machine with no network")
# Without the agent's help the boot waits for a network for two minutes (systemd-networkd-wait-online) and `up` with it.
assert_true(took < 100, "up took %d s: the boot waited for a network that never comes" % int(took))

inst = instance(e, "lab")
info = incus_query("/1.0/instances/" + inst)
cards = [n for n, d in info["expanded_devices"].items() if d["type"] == "nic"]
assert_eq(cards, [], "no network card, not even the profile's")
assert_eq(info["expanded_devices"]["eth0"]["type"], "none", "the profile's card is hidden, not removed from the profile")

# `up` does not wait for the daemon to attach the machine's proxy, and the agent re-executes systemd when it writes the proxy's settings (DefaultEnvironment=):
# for that moment `systemctl` has no bus ("Failed to connect to system scope bus ... Connection refused"). So the first question to systemd waits for the attach.
egress_ready(e, "lab")
out = guest_exec(e, "lab", "ip -br link | grep -vc '^lo '; true")["output"].strip()
assert_eq(out, "0", "the guest has no interface but lo")
assert_eq(guest_exec(e, "lab", "ping -c1 -W2 1.1.1.1 >/dev/null 2>&1; echo $?")["output"].strip() != "0", True, "nothing is reachable")
state = guest_exec(e, "lab", "systemctl is-system-running")["output"].strip()
assert_eq(state, "running", "the boot finished without a failed unit")

assert_eq([n["name"] for n in incus_query("/1.0/networks?recursion=1") if n["name"].startswith("iso")], [], "alone needs no network")

# A restart: the agent's drop-in is in place from the start of the second boot.
halt(e)
t0 = now()
up(e)
assert_true(now() - t0 < 100, "the second start took too long")
egress_ready(e, "lab")
assert_eq(guest_exec(e, "lab", "systemctl is-system-running")["output"].strip(), "running")

# Turn it off: the profile's card is back and the machine has an address and a way out again.
env_put([machine("lab")], update = env)
halt(e)
up(e)
info = incus_query("/1.0/instances/" + inst)
assert_eq(info["expanded_devices"]["eth0"]["type"], "nic", "the profile's card is back")
assert_true("eth0" not in info["devices"], "the mask is gone")
assert_true(len(status(e, "lab")["addresses"]) > 0, "an address again")
destroy(e)

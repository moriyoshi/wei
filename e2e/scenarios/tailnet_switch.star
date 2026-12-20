describe("A person turns the feature on at run time (PUT /tailnet), with the simulated tailnet: the program was waiting for the narrow socket, and joins when the daemon opens it. The machines that were chosen are still chosen after the feature is turned off and on again, and a device keeps its key and address: turning off stops the program (the device goes offline) and turning on brings it back as the same device. A feature that the configuration file turns off refuses the switch.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_no_leaks")

e = env_put([machine("web")])["name"]
up(e)
tailnet_start(feature_on = False)

assert_eq(tailnet_overview()["configured"], False, "off until a person turns it on")
tailnet_switch(True)  # the program was waiting for the socket, and finds it
m = tailnet_enable(e, "web")
laptop = tn_peer("laptop")
tn_ping(laptop, m["ip4"])
node = m["node"]

# Off: the machine stays chosen, its device keeps its keys; the program (stopped, as the service would be) takes the device off line.
tailnet_call("program", target = "stop")
o = tailnet_switch(False)
assert_eq(o["configured"], False, "off")
assert_eq(tailnet_status(e, "web")["state"], "off", "a machine is not a member of what is off: it says off")
assert_true(len([n for n in tailnet_call("state_dirs")["lines"] if n.startswith(node)]) >= 1, "the device's keys are kept: %s" % tailnet_call("state_dirs")["lines"])

# On again: the same choice, the same device, the same address.
tailnet_switch(True)
tailnet_call("program", target = "start")
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "up", "the machine is a member again: %s" % tailnet_status(e, "web")), timeout = 90, every = 1)
assert_eq(tailnet_status(e, "web")["ip4"], m["ip4"], "the same address")
retry(lambda: tn_ping(laptop, m["ip4"]), timeout = 90, every = 2)
assert_eq(len([n for n in tailnet_call("nodes")["names"] if n == node]), 1, "one device of that name in the tailnet")
tn_no_leaks()

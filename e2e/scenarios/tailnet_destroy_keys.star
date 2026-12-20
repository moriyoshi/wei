describe("What becomes of a device's keys when its machine is destroyed: they are deleted from the host and the device is logged out of the tailnet. When the control server can't be reached at that moment, the device is still on the tailnet's list (offline), its keys stay in the program's own directory marked as kept only to log it out, and they are deleted once the control server is back and the logout has worked.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web")
node = m["node"]

# Control server reachable: logged out and deleted.
env2 = env_put([machine("db")])
e2 = env2["name"]
up(e2)
m2 = tailnet_enable(e2, "db")
assert_eq(len(tailnet_call("state_dirs")["lines"]), 2, "two devices on the host: %s" % tailnet_call("state_dirs")["lines"])
destroy(e2)
retry(lambda: assert_eq(tailnet_call("node_online", target = m2["node"])["text"], "loggedout"), timeout = 40, every = 1)
retry(lambda: assert_eq(len(tailnet_call("state_dirs")["lines"]), 1, "the keys of the destroyed machine are deleted"), timeout = 40, every = 1)

# Control server away: the logout can't be done. What is left, and who can see it.
tailnet_call("control", down = True)
destroy(e)
retry(lambda: assert_true(len([l for l in tailnet_call("state_dirs")["lines"] if l.endswith(" pending")]) == 1, "the keys are kept, marked as pending a logout: %s\n" % tailnet_call("state_dirs")["lines"] + "\n".join(tailnet_call("program_log", count = 25)["lines"])), timeout = 40, every = 1)
assert_eq(tailnet_call("node_online", target = node)["text"], "online", "the control server still lists the device (it could not be told)")
sleep(6)
assert_eq(len(tailnet_call("state_dirs")["lines"]), 1, "still waiting: %s" % tailnet_call("state_dirs")["lines"])

# Control server back: the logout happens and the keys are deleted.
tailnet_call("control", down = False)
retry(lambda: assert_eq(tailnet_call("node_online", target = node)["text"], "loggedout", "the device is logged out once the control server is back"), timeout = 90, every = 2)
retry(lambda: assert_eq(tailnet_call("state_dirs")["lines"], [], "the keys are deleted"), timeout = 60, every = 2)
tn_no_leaks()

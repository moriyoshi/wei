describe("What enables a machine is the machine, not its name: when a machine is destroyed and made again under the same name (another box, another project, or `up` after `destroy`), the new one is not a member of the tailnet and its old device is gone; a person enables it again and it gets a device of its own. A rule that says to follow a re-creation does it without being asked again, with new keys.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_no_leaks", "guest_link_present")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")

def devices():
    return tailnet_call("state_dirs")["lines"]

# 1. Enabled: a member, with one directory of keys.
m1 = tailnet_enable(e, "web")
node = m1["node"]
guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20)
assert_eq(len(devices()), 1, "one device on the host: %s" % devices())

# 2. Destroyed and made again under the same name. The rule is still in the policy.
uuid1 = sh("incus config get %s volatile.uuid" % instance(e, "web"))["output"].strip()
destroy(e)
up(e)
uuid2 = sh("incus config get %s volatile.uuid" % instance(e, "web"))["output"].strip()
log("identity before %s, after %s" % (uuid1, uuid2))
assert_true(uuid1 != uuid2, "the machine made again has the same identity: " + uuid1)
retry(lambda: assert_eq(tailnet_call("node_online", target = node)["text"], "loggedout", "the old device of %s is taken off the tailnet\n" % node + "\n".join(tailnet_call("program_log", count = 25)["lines"])), timeout = 60, every = 2)
retry(lambda: assert_eq(devices(), [], "the keys of the old device are deleted"), timeout = 60, every = 2)
sleep(8)  # long enough for the program to have looked at the machine more than once
assert_true(not guest_link_present(e, "web"), "the machine made again has no interface: nobody enabled it")
assert_eq(devices(), [], "no device was made for the machine that was made again")
assert_true(guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], check = False)["code"] != 0, "the new machine can't reach the tailnet")

# 3. A person enables it again: a device of its own, other keys.
m2 = tailnet_enable(e, "web")
guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20)
tn_ping(laptop, m2["ip4"])
assert_eq(len(devices()), 1, "one device on the host: %s" % devices())
first_dir = devices()[0]

# 4. A rule that follows a re-creation (the person said so): it works again by itself, with new keys.
tailnet_enable(e, "web", follow_recreate = True)
destroy(e)
up(e)
retry(lambda: assert_true(guest_link_present(e, "web"), "the rule follows the re-created machine"), timeout = 90, every = 2)
m3 = tailnet_call("node_addrs", target = node)
retry(lambda: guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20), timeout = 60, every = 2)
now_dirs = devices()
assert_eq(len(now_dirs), 1, "the old keys are gone and there is one new set: %s" % now_dirs)
assert_true(now_dirs[0] != first_dir, "the re-created machine has keys of its own, not those of the one before: %s" % now_dirs)
tn_no_leaks()

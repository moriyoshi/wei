describe("The device of a machine is named with a DNS label made from the machine's and the environment's names, whatever they are: Web_1 and web.1 (the same text) get different labels, a name that is too long is cut and ends with a hash, the daemon tells both what it asked for and what the network assigned, and the device is found, and SSH works, under that name.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_serve", "tn_no_leaks", "SUFFIX")

LONG = "Server_With_A.Long_Name_That_Will_Not_Fit_In_A_Label"
env = env_put([machine("Web_1"), machine("web.1"), machine(LONG)])
e = env["name"]
up(e)

# SFTP over SSH is how the scenario proves that SSH works under the new name.
guest_exec(e, "Web_1", "[ -x /usr/lib/openssh/sftp-server ] || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-sftp-server)", timeout = 300)

tailnet_start()
laptop = tn_peer("laptop")

# One at a time, in this order: the first is the first to have the plain label.
tailnet_enable(e, "Web_1", ssh = True, wait = False)
tailnet_enable(e, "web.1", wait = False)
tailnet_enable(e, LONG, wait = False)

def up_with_name(m):
    def f():
        s = tailnet_status(e, m)
        assert_eq(s["state"], "up", "state of %s: %s" % (m, s))
        assert_true(s["assigned"] != "", "the network told the name: %s" % s)
        return s
    return retry(f, timeout = 120, every = 1)

a = up_with_name("Web_1")
b = up_with_name("web.1")
c = up_with_name(LONG)

OK = "abcdefghijklmnopqrstuvwxyz0123456789-"
def is_label(x):
    if len(x) < 1 or len(x) > 63 or x[0] == "-" or x[-1] == "-":
        return False
    for ch in x.elems():
        if ch not in OK:
            return False
    return True

# The names asked for.
assert_eq(a["node"], "web-1-" + e, "the first has the plain label (underscore and capital become a hyphen and lower case): %s" % a)
assert_true(b["node"] != a["node"] and b["node"].startswith("web-1-" + e + "-") and len(b["node"]) == len(a["node"]) + 7, "the second, which makes the same text, has the hash: %s" % b["node"])
assert_true(len(c["node"]) <= 63 and len(c["node"]) > 40, "the long one is cut, not dropped: %s" % c["node"])
assert_true(c["node"].startswith("server-with-a-long"), "and the machine's part is still recognisable: %s" % c["node"])
assert_true(c["node"][-7] == "-" and c["node"][-6:].isalnum(), "and ends with the hash: %s" % c["node"])
for s in [a, b, c]:
    assert_true(is_label(s["node"]), "a DNS label: %s" % s["node"])
    assert_true(is_label(s["assigned"]), "the assigned name is a label too: %s" % s["assigned"])
    assert_true(s["assigned"].startswith(s["node"]), "the network gave what was asked for (it may add a number): %s" % s)
assert_true(len({a["node"]: 1, b["node"]: 1, c["node"]: 1}) == 3, "three different devices")

# The overview carries both names, and the CLI-facing list is the same.
o = tailnet_overview()
assert_eq(sorted([m["node"] for m in o["machines"]]), sorted([a["node"], b["node"], c["node"]]))

# The devices are found by those names, and are the machines' (not another's).
for s in [a, b, c]:
    assert_eq(tailnet_call("node_addrs", target = s["assigned"])["ip4"], s["ip4"], "the device %s has the address of its machine" % s["assigned"])
guest_serve(e, "Web_1", "tcp", 7001)
where = tailnet_call("peer_resolve", peer = "laptop", target = "%s.%s" % (a["assigned"], SUFFIX))["text"]
assert_true(a["ip4"] in where or a["ip6"] in where.replace("[", "").replace("]", ""), "the peer reaches the machine by its name: " + where)

# SSH under the assigned name, with a file that goes in and comes back (the name is what a person types: ssh <name>).
r = tailnet_call("peer_sftp", peer = "laptop", target = a["assigned"], data = "vagrant", bytes = 123457, b = "/tmp/by-name.bin", timeout = 60)
want = guest_exec(e, "Web_1", "sha256sum /tmp/by-name.bin | cut -d' ' -f1")["output"].strip()
assert_contains(r["text"], "sha256=" + want, "the file is in Web_1, under the name %s" % a["assigned"])

# Taking the first off the tailnet does not rename the second: its label stays as it was.
tailnet_disable(e, "Web_1")
b2 = tailnet_status(e, "web.1")
assert_eq(b2["node"], b["node"], "a device is not renamed when another leaves")
assert_eq(b2["assigned"], b["assigned"])
tn_no_leaks()

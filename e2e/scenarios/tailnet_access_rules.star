describe("What refuses a member's traffic: a rule of the tailnet (the peers may not talk to the machine) and 'incoming only' (the machine may not start connections, but answers). Refusals are quick, and the allowed direction goes on working.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_tcp", "guest_serve", "guest_tcp", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web")
guest_serve(e, "web", "tcp", 8080)
assert_eq(tn_tcp(laptop, m["ip4"], 8080, "x"), "x")
assert_eq(guest_tcp(e, "web", laptop["ip4"], 7000, "y")["output"], "y")

# A rule of the tailnet: the control server does not let the two see each other.
tailnet_call("jail", a = m["node"], b = "laptop")
t0 = now()
r = guest_exec(e, "web", "ping -c 2 -W 2 %s; true" % laptop["ip4"], check = False, timeout = 30)
assert_true("0 received" in r["output"] or "100% packet loss" in r["output"], "the machine can no longer reach the peer:\n" + r["output"])
refused = guest_tcp(e, "web", laptop["ip4"], 7000, "z", check = False)
assert_true(refused["code"] != 0, "a connection from the machine to the peer fails")
tailnet_call("jail", a = m["node"], b = "laptop", down = True)
retry(lambda: assert_eq(guest_tcp(e, "web", laptop["ip4"], 7000, "back")["output"], "back"), timeout = 40, every = 2)

# Incoming only.
tailnet_enable(e, "web", incoming_only = True)
retry(lambda: assert_eq(tn_tcp(laptop, m["ip4"], 8080, "in"), "in"), timeout = 30, every = 1)
# The program reads the policy once a second: wait until it is applied, then look at how fast the refusal is.
retry(lambda: assert_true(guest_tcp(e, "web", laptop["ip4"], 7000, "out", check = False)["code"] != 0, "the policy 'incoming only' is not applied yet"), timeout = 20, every = 1)
t0 = now()
out = guest_tcp(e, "web", laptop["ip4"], 7000, "out", check = False)
took = now() - t0
assert_true(out["code"] != 0, "a connection the machine starts is refused:\n" + out["output"])
assert_true(took < 8, "refused at once, not after a timeout: %d ms" % int(took * 1000))
log("refused after %d ms: %s" % (int(took * 1000), out["output"].strip().split("\n")[-1]))
ping = guest_exec(e, "web", "ping -c 1 -W 3 %s 2>&1; true" % laptop["ip4"], check = False)["output"]
assert_true("1 received" not in ping, "a ping the machine starts is refused:\n" + ping)
# The tailnet starts connections and the machine answers them, and pings from the peer are answered.
assert_eq(tn_tcp(laptop, m["ip4"], 8080, "again"), "again")
assert_true(tailnet_call("peer_ping", peer = "laptop", target = m["ip4"])["number"] > 0)
# Back to both directions.
tailnet_enable(e, "web", incoming_only = False)
retry(lambda: assert_eq(guest_tcp(e, "web", laptop["ip4"], 7000, "both")["output"], "both"), timeout = 40, every = 2)
tn_no_leaks()

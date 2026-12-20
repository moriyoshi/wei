describe("Numbers of a member machine, measured where the machine really is: TCP speed to a peer in both directions, and what a person typing in the machine's terminal waits for while the machine transfers at full speed (the terminal and the link share the machine's one connection to the daemon). It fails only when the terminal becomes unusable.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "guest_bulk", "guest_bulk_result", "terminal_ms", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web")

idle = [terminal_ms(e, "web") for i in range(3)]
for direction in ["up", "down"]:
    guest_bulk(e, "web", laptop["ip4"], 7000, direction, 8)
    sleep_a = guest_exec(e, "web", "sleep 2")
    busy = [terminal_ms(e, "web") for i in range(5)]
    speed = guest_bulk_result(e, "web")
    log("%s: %d MB/s; a terminal answers in %s ms when idle, and in %s ms during the transfer" % (direction, speed, idle, busy))
    assert_true(speed > 5, "the machine moves data %s at more than 5 MB/s: %d" % (direction, speed))
    assert_true(max(busy) < 3000, "the terminal stays usable during the transfer (%s): %s ms" % (direction, busy))
tn_no_leaks()

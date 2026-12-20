describe("Two machines in different environments, both enabled, talk to each other over the tailnet and see each other's tailnet addresses; a machine that is not enabled is not reachable that way.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "guest_serve", "guest_seen", "tn_no_leaks")

e1 = env_put([machine("app")])["name"]
e2 = env_put([machine("db")])["name"]
e3 = env_put([machine("other")])["name"]
up(e1)
up(e2)
up(e3)
tailnet_start()
a = tailnet_enable(e1, "app")
b = tailnet_enable(e2, "db")
assert_true(a["ip4"] != b["ip4"], "each machine is a device of its own")
guest_serve(e2, "db", "tcp", 5432)
code = "import socket\ns = socket.create_connection(('%s', 5432), timeout = 10)\ns.sendall(b'select 1')\ns.shutdown(socket.SHUT_WR)\nprint(s.makefile('rb').read().decode(), end = '')" % b["ip4"]
assert_eq(guest_exec(e1, "app", "python3 - <<'PY'\n%s\nPY" % code)["output"], "select 1")
assert_eq(guest_seen(e2, "db", "tcp", 5432), [a["ip4"]], "db sees app's tailnet address")
# The machine that is not enabled has no tailnet address and no part in it.
assert_true(guest_exec(e3, "other", "ip link show wei0", check = False)["code"] != 0)
tn_no_leaks()

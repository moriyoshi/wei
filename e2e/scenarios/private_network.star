describe("Machines on a private network reach each other and the host, and the bridge is the daemon's own and marked so.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "private_net", "http_server_script", "http_get_script")
load("lib/guest.star", "guest_http_get")

WEB, DB = "192.168.60.10", "192.168.60.11"
env = env_put([
    machine("web", networks = [private_net(WEB)], provisioners = [
        shell("serve", http_server_script(8080, "hello-from-web")),
        shell("reach-db", http_get_script(DB, 5432)),
    ]),
    machine("db", networks = [private_net(DB)], provisioners = [
        shell("db-listen", http_server_script(5432, "hello-from-db")),
    ]),
])
e = env["name"]
r = up(e)
assert_contains(op_output(r, machine = "web", provisioner = "reach-db"), "hello-from-db", "web reached db by its address")

assert_true(WEB in status(e, "web")["addresses"])
assert_true(DB in status(e, "db")["addresses"])

# From the host, through the managed bridge, and from the other direction.
assert_contains(http_get("http://%s:5432/" % DB)["body"], "hello-from-db")
assert_contains(guest_http_get(e, "db", WEB, 8080), "hello-from-web")

# The bridge is the daemon's, and says so.
net = incus_query("/1.0/networks/" + bridge_name("192.168.60.0/24"))
assert_true(net["managed"])
assert_eq(net["config"]["user.wei.managed"], "true")

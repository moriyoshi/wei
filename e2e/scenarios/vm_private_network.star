describe("A VM and a container on one private network reach each other, in both directions, and the host reaches both through the daemon's own bridge.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "machine", "vm", "shell", "private_net", "http_server_script", "http_get_script")
load("lib/guest.star", "guest_http_get")

VMIP, CTIP = "192.168.61.10", "192.168.61.11"
env = env_put([
    vm("vm", networks = [private_net(VMIP)], provisioners = [
        shell("serve", http_server_script(8080, "hello-from-vm")),
        shell("reach-ct", http_get_script(CTIP, 5432)),
    ]),
    machine("ct", networks = [private_net(CTIP)], provisioners = [
        shell("db-listen", http_server_script(5432, "hello-from-ct")),
    ]),
])
e = env["name"]
r = up(e)
assert_contains(op_output(r, machine = "vm", provisioner = "reach-ct"), "hello-from-ct", "the VM reached the container by its address")
assert_true(VMIP in status(e, "vm")["addresses"], "the VM reports its private address")
assert_true(CTIP in status(e, "ct")["addresses"])
assert_contains(guest_http_get(e, "ct", VMIP, 8080), "hello-from-vm", "the container reached the VM")
assert_contains(http_get("http://%s:8080/" % VMIP)["body"], "hello-from-vm", "the host reaches the VM")
assert_contains(http_get("http://%s:5432/" % CTIP)["body"], "hello-from-ct")

net = incus_query("/1.0/networks/" + bridge_name("192.168.61.0/24"))
assert_true(net["managed"])
assert_eq(net["config"]["user.wei.managed"], "true")

# The address is still there after a reboot of the guest and a halt and up.
halt(e)
up(e)
assert_true(VMIP in status(e, "vm")["addresses"])
assert_contains(guest_http_get(e, "ct", VMIP, 8080), "hello-from-vm")

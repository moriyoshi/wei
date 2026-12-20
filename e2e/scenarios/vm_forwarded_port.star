describe("A VM's forwarded port is served by the daemon: it answers on 127.0.0.1, still after the daemon restarts, and after the guest reboots by itself, during which the machine is never shown as powered off.")
targets("host")
requires("incus", "vm", "internet", "daemon-control")

load("lib/spec.star", "vm", "shell", "forward", "http_server_script")

port = free_port()
env = env_put([vm("vm", networks = [forward(8080, port, auto_correct = True)], provisioners = [
    shell("serve", http_server_script(8080, "hello-from-vm")),
])])
e = env["name"]
up(e)

ports = [p for p in status(e, "vm")["ports"] if p["guest"] == 8080]
assert_eq(len(ports), 1, "the 8080 mapping is reported")
assert_eq(ports[0]["host"], port)
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-vm"), timeout = 60)
inst = status(e, "vm")["instance"]
assert_true("provision-port-0" not in incus_query("/1.0/instances/" + inst)["devices"], "a VM's ports are not Incus proxy devices")

# A daemon restart: the forward comes back from what the instance records.
pid = daemon_pid()
daemon_restart()
assert_ne(daemon_pid(), pid)
wait_ready()
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-vm"), timeout = 90, every = 1)

# The guest reboots itself. Incus reports the VM as Error and Stopped for a few seconds without any stop event.
before = guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip()
guest_exec(e, "vm", "systemd-run --on-active=1 systemctl reboot", check = False)
seen = []
def rebooted():
    seen.append(status(e, "vm")["state"])
    assert_ne(guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), before, "the guest has not rebooted yet")
retry(rebooted, timeout = 240, every = 0.3)
log("states seen while the guest rebooted: " + ",".join(seen))
assert_not_contains(seen, "poweroff", "a rebooting guest is not powered off")
assert_not_contains(seen, "error", "and not in an error")
assert_eq(status(e, "vm")["state"], "running")
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port, retries = 0)["body"], "hello-from-vm"), timeout = 90, every = 1)

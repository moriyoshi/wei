describe("A VM suspended with its memory saved is still saved after incusd restarts, and resumes from it with its boot intact.")
targets("host")
requires("incus", "vm", "internet", "daemon-control")   # daemon-control: the machine's services may be restarted

load("lib/spec.star", "vm")
load("lib/envsnap.star", "writer")

env = env_put([vm("plain", provisioners = [writer()])])
e = env["name"]
up(e)
boot = guest_exec(e, "plain", "cat /proc/sys/kernel/random/boot_id")["output"].strip()
retry(lambda: assert_true(int(guest_exec(e, "plain", "tail -n1 /var/lib/e2e/ticks")["output"].split()[1]) > 20), timeout = 60)

suspend(e, machines = ["plain"])
assert_eq(status(e, "plain")["state"], "saved")
res = sh("systemctl restart incus </dev/null", timeout = 180)
log("systemctl restart incus: " + res["output"].strip())
retry(lambda: incus("info")["output"], timeout = 120, every = 2)
wait_ready()   # the daemon reconnects up to 3 s after Incus is back, and its list of machines is the old one until then
retry(lambda: assert_eq(status(e, "plain")["state"], "saved"), timeout = 120, every = 2)

resume(e, machines = ["plain"])
assert_eq(status(e, "plain")["state"], "running")
assert_eq(guest_exec(e, "plain", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), boot, "the saved memory survived incusd restarting")

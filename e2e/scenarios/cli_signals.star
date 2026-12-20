describe("The command line while things go wrong: the daemon restarts in the middle of an up (output continues, nothing runs twice), and Ctrl-C cancels an up, a second one leaves at once.")
targets("podman", "host")
requires("incus", "daemon-control")

def project(name, script):
    d = temp_dir(name)
    write_file(d + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "m"
  config.vm.provision "shell", name: "long", inline: %s
end
""" % script)
    return d

def wait_for(h, text, timeout = 300):
    retry(lambda: assert_contains(cli_output(h), text), timeout = timeout, every = 0.3)

# --- the daemon restarts while up runs a provisioner --------------------------------------
long = 'mkdir -p /var/lib/e2e; echo run >> /var/lib/e2e/long; for i in $(seq 1 25); do echo line-$i; sleep 1; done; echo finished'
d = project("restart", "'%s'" % long)
h = cli_start("up", cwd = d)
wait_for(h, "line-6")
pid = daemon_pid()
daemon_restart()
assert_ne(daemon_pid(), pid, "the daemon was restarted")
res = cli_wait(h, timeout = 300, check = False)
out = res["output"]
log("up while the daemon restarted:\n" + out)
assert_eq(res["code"], 0, "up goes on after the daemon restarts: " + out)
plain = [l.strip() for l in out.split("\n") if "line-" in l and "echo" not in l]
for i in range(1, 26):
    n = len([l for l in plain if l.endswith(": line-%d" % i)])
    assert_eq(n, 1, "line-%d appears once in the output (a gap or a repeat otherwise):\n%s" % (i, out))
assert_contains(out, "finished")
assert_contains(cli("status", cwd = d)["output"], "running")
assert_eq(cli("ssh", "-c", "wc -l < /var/lib/e2e/long", cwd = d)["output"].strip().split("\n")[-1], "1", "the provisioner ran once")
cli("destroy", "-f", cwd = d)

# --- Ctrl-C --------------------------------------------------------------------------------
d = project("ctrlc", "'echo started; sleep 300; echo not-reached'")
h = cli_start("up", cwd = d)
wait_for(h, "started")
cli_signal(h, "INT")
res = cli_wait(h, timeout = 120, check = False)
out = res["output"]
log("up after Ctrl-C:\n" + out)
assert_ne(res["code"], 0, "an interrupted up is a failure")
assert_true("not-reached" not in out)
ops_now = [o for o in ops(limit = 5) if o["action"] == "up" and o["status"] in ("running", "cancelling")]
assert_eq(len(ops_now), 0, "no operation is left running after Ctrl-C")
# the machine is usable and up can be repeated
st = cli("status", cwd = d)["output"]
assert_true("running" in st or "poweroff" in st or "not created" in st, st)

# a second Ctrl-C leaves at once and says how to look at the operation again
h = cli_start("up", cwd = d)
wait_for(h, "started")
cli_signal(h, "INT")
cli_signal(h, "INT")
res = cli_wait(h, timeout = 30, check = False)
out = res["output"]
log("up after two Ctrl-C:\n" + out)
assert_ne(res["code"], 0)
assert_contains(out, "operation")
# The daemon is still cancelling: the machine is busy, and the command says which operation holds it.
# Once the cancel is done the machine can be destroyed.
retry(lambda: cli("destroy", "-f", cwd = d), timeout = 120, every = 2)

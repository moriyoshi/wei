describe("A multi-machine Vagrantfile written as a user would (private network, forwarded port, synced folder, run: once and always, triggers) goes through the whole life: up, up again, reload, halt, suspend, resume, snapshots, destroy.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "http_server_script", "http_get_script")

# Vagrantfiles rely on `privileged: false` together with sudo. It works on an
# ordinary Incus; it cannot where the machines' file systems are mounted
# nosuid (podman's default for the volume of the old test environment).
nosuid = "nosuid" in sh("findmnt -T /var/lib/incus -n -o OPTIONS 2>/dev/null; true", check = False)["output"]
if nosuid:
    log("Incus's storage is mounted nosuid here, so sudo can't work in a machine; that check is left out")
SUDO = "true" if nosuid else "sudo -n id -u > ~/sudo-id"

port = free_port()
dir = temp_dir("shop")
write_file(dir + "/site/index.txt", "from the host folder\n")
write_file(dir + "/provision/www.sh", http_server_script(80, "hello-from-web"))
write_file(dir + "/provision/once.sh", "#!/bin/sh\nmkdir -p /var/lib/shop && echo ran >> /var/lib/shop/once && echo once-ran\n")
write_file(dir + "/provision/always.sh", "#!/bin/sh\nmkdir -p /var/lib/shop && echo ran >> /var/lib/shop/always && echo always-ran\n")
write_file(dir + "/provision/reach.sh", http_get_script("192.168.61.11", 5432))
write_file(dir + "/Vagrantfile", """
# A shop with a web machine and a database machine.
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"

  config.trigger.before :up do |t|
    t.info = "starting the shop"
    t.run = { inline: "echo before-up >> triggers.log" }
  end
  config.trigger.after :destroy do |t|
    t.run = { inline: "echo after-destroy >> triggers.log" }
  end

  config.vm.define "web", primary: true do |web|
    web.trigger.after :up do |t|
      t.run = { inline: "echo web-after-up >> triggers.log" }
    end
    web.vm.hostname = "web"
    web.vm.network "private_network", ip: "192.168.61.10"
    web.vm.network "forwarded_port", guest: 80, host: @PORT@
    web.vm.synced_folder "site", "/srv/site"
    web.vm.provision "shell", name: "www", path: "provision/www.sh"
    web.vm.provision "shell", name: "once", path: "provision/once.sh", run: "once"
    web.vm.provision "shell", name: "always", path: "provision/always.sh", run: "always"
    web.vm.provision "shell", name: "reach", path: "provision/reach.sh"
    web.vm.provision "shell", name: "as-user", privileged: false, inline: "@SUDO@"
  end

  config.vm.define "db" do |db|
    db.vm.hostname = "db"
    db.vm.network "private_network", ip: "192.168.61.11"
    db.vm.provision "shell", name: "listen", inline: "echo db-listening", run: "once"
    db.vm.provision "shell", name: "serve", path: "provision/db.sh"
  end
end
""".replace("@PORT@", str(port)).replace("@SUDO@", SUDO))
write_file(dir + "/provision/db.sh", http_server_script(5432, "hello-from-db"))

def guest(machine, script):
    return cli("ssh", "-c", script, machine, cwd = dir)["output"]

def runs(machine, name):
    return int(guest(machine, "cat /var/lib/shop/%s | wc -l" % name).strip().split("\n")[-1])

up_out = cli("up", cwd = dir)["output"]
log("up output:\n" + up_out)
assert_contains(up_out, "Bringing machine 'web' up with 'incus' provider...")
assert_contains(up_out, "Bringing machine 'db' up with 'incus' provider...")
assert_contains(up_out, "starting the shop")
# a trigger outside the machines' blocks runs for each machine's part, a machine's own for that machine only
def logged(line):
    return len([l for l in read_file(dir + "/triggers.log").strip().split("\n") if l == line])

assert_eq(logged("before-up"), 2, "the outer before-trigger ran once for each of the two machines")
assert_eq(logged("web-after-up"), 1, "web's own trigger ran once, for web")
assert_contains(up_out, "once-ran")
assert_contains(up_out, "always-ran")
assert_contains(up_out, "hello-from-db", "web reached db over the private network")
assert_contains(http_get("http://127.0.0.1:%d/" % port)["body"], "hello-from-web", "the forwarded port answers on the host")
assert_contains(guest("web", "cat /srv/site/index.txt"), "from the host folder")
guest("web", "echo from-guest > /srv/site/from-guest.txt")
assert_eq(read_file(dir + "/site/from-guest.txt").strip(), "from-guest", "a guest write lands in the host folder")
assert_contains(guest("web", "hostname"), "web")
st = cli("status", cwd = dir)["output"]
assert_contains(st, "web")
assert_contains(st, "running")
assert_contains(cli("port", "web", cwd = dir)["output"], str(port))
assert_eq(runs("web", "once"), 1)
assert_eq(runs("web", "always"), 1)
if not nosuid:
    assert_eq(guest("web", "cat ~/sudo-id").strip().split("\n")[-1], "0", "a provisioner with privileged: false can sudo to root")
    assert_eq(guest("web", "sudo -n id -u").strip().split("\n")[-1], "0", "the ssh user has passwordless sudo")

# up again: nothing is created, run: once does not run again, run: always does
second = cli("up", cwd = dir)["output"]
assert_contains(second, "always-ran")
assert_true("once-ran" not in second, "run: once ran again: " + second)
assert_eq(runs("web", "once"), 1)
assert_eq(runs("web", "always"), 2)

# reload restarts and applies the Vagrantfile; the same provisioning rules hold
rl = cli("reload", cwd = dir)["output"]
assert_contains(rl, "==> web:")
assert_eq(runs("web", "once"), 1)
assert_eq(runs("web", "always"), 3)
assert_contains(http_get("http://127.0.0.1:%d/" % port)["body"], "hello-from-web", "the forwarded port answers after reload")

# --provision forces run: once ones too
cli("provision", "--provision-with", "once", "web", cwd = dir)
assert_eq(runs("web", "once"), 2)

# halt, then up brings it back
cli("halt", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "poweroff")
assert_true(port_listening(port) == False, "the forwarded port is closed while halted")
cli("up", "web", cwd = dir)
assert_contains(cli("status", "web", cwd = dir)["output"], "running")

# suspend and resume
cli("suspend", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "saved")
cli("resume", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "running")
assert_contains(guest("web", "cat /srv/site/index.txt"), "from the host folder")

# snapshots: one machine, then the whole environment
guest("web", "echo before > ~/marker")
cli("snapshot", "save", "web", "clean", cwd = dir)
guest("web", "echo after > ~/marker")
assert_contains(cli("snapshot", "list", "web", cwd = dir)["output"], "clean")
cli("snapshot", "restore", "web", "clean", cwd = dir)
assert_contains(guest("web", "cat ~/marker"), "before")
cli("snapshot", "save", "both", cwd = dir)
assert_contains(cli("snapshot", "list", cwd = dir)["output"], "both")
cli("snapshot", "delete", "both", cwd = dir)

# destroy asks, and without a terminal refuses
refused = cli("destroy", cwd = dir, check = False)
assert_ne(refused["code"], 0, "destroy without -f and without a terminal refuses")
assert_contains(cli("status", cwd = dir)["output"], "running")
cli("destroy", "-f", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "not created")
assert_eq(logged("after-destroy"), 2, "the outer after-trigger ran once for each machine")
assert_eq(port_listening(port), False)

describe("A real Vagrantfile goes through Ruby, the command line and the daemon to real machines: up, status, ssh -c through the API terminal, snapshots, reload, destroy.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "DEBIAN")

dir = temp_dir("project")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "%s"
  config.vm.provision "shell", name: "mark", inline: "echo provisioned-by-vagrantfile > /var/lib/mark"
  config.vm.provision "shell", name: "again", run: "always", inline: "echo runs-every-time"
  config.vm.define "web", primary: true
  config.vm.define "db", autostart: false
end
""" % DEBIAN)

up_out = cli("up", cwd = dir)["output"]
assert_contains(up_out, "Bringing machine 'web' up")
assert_contains(up_out, "runs-every-time")
assert_contains(cli("status", cwd = dir)["output"], "running")
assert_contains(cli("status", cwd = dir)["output"], "not created")

# The cloud images have no SSH server: ssh -c goes through the API's terminal, and keeps the status.
r = cli("ssh", "-c", "cat /var/lib/mark; exit 3", cwd = dir, check = False)
assert_eq(r["code"], 3, "the remote command's status is ours")
assert_contains(r["output"], "provisioned-by-vagrantfile")
assert_contains(r["output"], "terminal")  # said once, on stderr

# run: once does not run again; run: always does
second = cli("up", cwd = dir)["output"]
assert_contains(second, "runs-every-time")
assert_true('"mark"' not in second, "the run: once provisioner did not run again")

cli("ssh", "-c", "echo original > ~/note", cwd = dir)
cli("snapshot", "save", "clean", cwd = dir)
cli("ssh", "-c", "echo changed > ~/note", cwd = dir)
cli("snapshot", "restore", "clean", cwd = dir)
assert_contains(cli("ssh", "-c", "cat ~/note; cat /var/lib/mark", cwd = dir)["output"], "original")

cli("halt", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "poweroff")
cli("up", cwd = dir)
cli("reload", cwd = dir)
cli("destroy", "-f", cwd = dir)
assert_contains(cli("status", cwd = dir)["output"], "not created")

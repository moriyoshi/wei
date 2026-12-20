describe("A synced folder shows host files in the guest as the SSH user, and guest writes land on the host owned by the folder's owner.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "folder")

proj = temp_dir("shop")
write_file(proj + "/from-host.txt", "hello from the host\n")
env = env_put([machine("web", synced_folders = [folder(proj, "/vagrant")], provisioners = [
    shell("as-user", "#!/bin/sh\nid -un\necho from-guest > /vagrant/from-guest.txt\n", privileged = False),
])], project = proj)
e = env["name"]
r = up(e)

out = guest_exec(e, "web", "cat /vagrant/from-host.txt && stat -c '%U:%G' /vagrant/from-host.txt")["output"]
assert_contains(out, "hello from the host")
assert_contains(out, "vagrant:vagrant", "host files belong to the SSH user in the guest")
assert_true(op_output(r, machine = "web", provisioner = "as-user").strip().startswith("vagrant"), "a non-privileged provisioner runs as the SSH user")

# Guest to host: owned by the environment's owner.
assert_eq(sh("stat -c %u:%g " + proj + "/from-guest.txt")["output"].strip(), "1000:1000")

# A file made on the host later is seen without any action.
write_file(proj + "/later.txt", "later\n")
assert_eq(guest_exec(e, "web", "cat /vagrant/later.txt")["output"].strip(), "later")

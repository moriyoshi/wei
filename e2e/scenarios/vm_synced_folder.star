describe("A VM's synced folder is shared over virtiofs in both directions: host files belong to the SSH user in the guest, guest writes land on the host owned by the folder's owner, and the image's own account that held the uid was moved.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "shell", "folder")

proj = temp_dir("vmshop")
write_file(proj + "/from-host.txt", "hello from the host\n")
env = env_put([vm("vm", synced_folders = [folder(proj, "/vagrant")], provisioners = [
    shell("as-user", "#!/bin/sh\nid -un\nid -u\necho from-guest > /vagrant/from-guest.txt\n", privileged = False),
])], project = proj)
e = env["name"]
r = up(e)

assert_eq(guest_exec(e, "vm", "findmnt -no FSTYPE /vagrant")["output"].strip(), "virtiofs", "the folder is a virtiofs share")
out = guest_exec(e, "vm", "cat /vagrant/from-host.txt && stat -c '%U:%G' /vagrant/from-host.txt")["output"]
assert_contains(out, "hello from the host")
assert_contains(out, "vagrant:vagrant", "host files belong to the SSH user in the guest")
prov = op_output(r, machine = "vm", provisioner = "as-user").split()
assert_eq(prov[0], "vagrant", "a non-privileged provisioner runs as the SSH user")
assert_eq(prov[1], "1000", "the SSH user has the folder owner's uid")

# The image's own account (debian on this image) had that uid and was moved to a free one.
moved = guest_exec(e, "vm", "id -u debian 2>/dev/null || echo none")["output"].strip()
assert_ne(moved, "1000", "the image's account was moved off the folder owner's uid")
log("the image's own account now has uid " + moved)

# Guest to host: owned by the environment's owner.
assert_eq(sh("stat -c %u:%g " + proj + "/from-guest.txt")["output"].strip(), "1000:1000")
assert_eq(read_file(proj + "/from-guest.txt"), "from-guest\n")

# A file made on the host later is seen without any action, and the other way round, as root in the guest too (the content only).
write_file(proj + "/later.txt", "later\n")
assert_eq(guest_exec(e, "vm", "cat /vagrant/later.txt")["output"].strip(), "later")
guest_exec(e, "vm", "echo as-root > /vagrant/root-wrote.txt")
assert_eq(read_file(proj + "/root-wrote.txt"), "as-root\n")
# What the folder promises is about the SSH user. virtiofs passes ids through, so root's own files are root's on the host.
log("a file root wrote is owned on the host by " + sh("stat -c %u:%g " + proj + "/root-wrote.txt")["output"].strip())

# After a halt and up the share is back (the daemon attaches it again).
halt(e)
up(e)
assert_eq(guest_exec(e, "vm", "cat /vagrant/from-host.txt")["output"].strip(), "hello from the host")
assert_eq(guest_exec(e, "vm", "stat -c '%U:%G' /vagrant/from-host.txt")["output"].strip(), "vagrant:vagrant")

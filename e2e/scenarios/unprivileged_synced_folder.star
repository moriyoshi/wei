describe("In an unprivileged container (shifted IDs), host files appear as the SSH user, the SSH user's guest writes land owned by the folder's owner, and root in the guest is not root on the host.")
targets("podman", "host")
requires("incus", "unprivileged")

load("lib/spec.star", "machine", "shell", "folder")

proj = temp_dir("unpriv")
write_file(proj + "/from-host.txt", "hello\n")
env = env_put([machine("m", synced_folders = [folder(proj, "/vagrant")], provisioners = [
    shell("write", "#!/bin/sh\necho from-guest > /vagrant/from-guest.txt\n", privileged = False),
])], project = proj)
e = env["name"]
up(e)
inst = status(e, "m")["instance"]

cfg = incus_query("/1.0/instances/" + inst + "?recursion=1")["expanded_config"]
assert_ne(cfg.get("security.privileged", "false"), "true", "the container is not privileged")
uidmap = guest_exec(e, "m", "head -n1 /proc/self/uid_map")["output"].split()
assert_eq(uidmap[0], "0")
assert_ne(uidmap[1], "0", "uid 0 inside is not uid 0 outside")

assert_contains(guest_exec(e, "m", "stat -c '%U:%G' /vagrant/from-host.txt")["output"], "vagrant:vagrant")
assert_eq(sh("stat -c %u:%g " + proj + "/from-guest.txt")["output"].strip(), "1000:1000", "a guest write is owned by the folder's owner")

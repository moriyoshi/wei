describe("In a privileged container (where raw.idmap has no effect) the SSH user can use its synced folder: it takes the folder owner's uid and gid, the image's own account that had them having been moved to free ids.")
targets("podman")
requires("incus", "reset")

# Evidence of the bug this guards against (podman environment, Incus 7.7): the instance had raw.idmap
# "uid 1000 1001 / gid 1000 1001", the guest's vagrant user was 1001:1001 because the image's debian account
# had 1000, but /vagrant showed as 1000:1000 mode 0700 and the user got "Permission denied". The promise in
# internal/machine/folders.go is that synced-folder files are owned by the SSH user. Which accounts are moved,
# and on which distributions, is privileged_synced_folder_ids.

load("lib/spec.star", "machine", "shell", "folder")

env_reset(privileged = "yes")
proj = temp_dir("priv")
write_file(proj + "/from-host.txt", "hello\n")
env = env_put([machine("m", synced_folders = [folder(proj, "/vagrant")], provisioners = [
    shell("write", "#!/bin/sh\necho from-guest > /vagrant/from-guest.txt\n", privileged = False),
])], project = proj)
e = env["name"]
up(e)
assert_contains(guest_exec(e, "m", "stat -c '%U:%G' /vagrant/from-host.txt")["output"], "vagrant:vagrant", "host files belong to the SSH user")
assert_eq(sh("stat -c %u:%g " + proj + "/from-guest.txt")["output"].strip(), "1000:1000", "a guest write is owned by the folder's owner")

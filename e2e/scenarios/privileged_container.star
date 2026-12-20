describe("Where Incus's default profile makes containers privileged (as it must where unprivileged ones cannot run), a machine still comes up with its agent and sees its synced folder, with no extra ID shift.")
targets("podman")
requires("incus", "reset")

load("lib/spec.star", "machine", "folder")

env_reset(privileged = "yes")
proj = temp_dir("priv")
write_file(proj + "/from-host.txt", "hello\n")
env = env_put([machine("m", synced_folders = [folder(proj, "/vagrant")])], project = proj)
e = env["name"]
up(e)
inst = status(e, "m")["instance"]
assert_eq(incus_query("/1.0/instances/" + inst + "?recursion=1")["expanded_config"]["security.privileged"], "true")
# Not shifted: the container's root is whatever the environment's own root is. (Inside rootless podman
# that is not 0, so compare with the runner's own map rather than with 0.)
assert_eq(guest_exec(e, "m", "head -n1 /proc/self/uid_map")["output"].split()[1], sh("head -n1 /proc/self/uid_map")["output"].split()[1], "ids are shifted further than the environment's own")
assert_true(status(e, "m")["agent"]["current"])
assert_eq(guest_exec(e, "m", "cat /vagrant/from-host.txt")["output"], "hello\n", "the synced folder is mounted")

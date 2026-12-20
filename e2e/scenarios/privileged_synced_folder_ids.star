describe("In a privileged container the SSH user takes the synced folder owner's uid and gid on Debian, Ubuntu, Fedora and Alpine: the image's own account that had them is moved to free ids with its home directory, nothing else is touched, and the ids hold after a reboot in which cloud-init runs again.")
targets("podman")
requires("incus", "reset", "internet")

load("lib/spec.star", "machine", "shell", "folder")
load("lib/agent.star", "pick_image")

DISTROS = {
    "deb": ["images:debian/13/cloud", "images:debian/12/cloud"],
    "ubu": ["images:ubuntu/24.04/cloud", "images:ubuntu/22.04/cloud"],
    "fed": ["images:fedora/43/cloud", "images:fedora/42/cloud"],
    "alp": ["images:alpine/3.23/cloud", "images:alpine/3.22/cloud"],
}

# Prints "uid:gid" of the SSH user, then every other ordinary account (an id from 1000 up, below nobody) as
# "name uid:gid home-owner" where the home-owner is who owns its home directory. Accounts are read from the
# files, which every distribution has; stat -c works in BusyBox too.
INSPECT = """
echo "vagrant $(id -u vagrant):$(id -g vagrant)"
awk -F: '$1 != "vagrant" && $3 >= 1000 && $3 < 60000 {print $1 ":" $3 ":" $4 ":" $6}' /etc/passwd | while IFS=: read name uid gid home; do
  [ -d "$home" ] && owner=$(stat -c %u:%g "$home") || owner=none
  echo "other $name $uid:$gid $owner"
done
echo "holders $(awk -F: '$3 == 1000 {print $1}' /etc/passwd | tr '\\n' ' ')"
"""

def check(e, name):
    """The SSH user must have the owner's uid and gid, on every distribution. Where the gid's number belongs to a
    group that is no account's own (Ubuntu's lxd) that group stays and becomes the user's primary group."""
    out = guest_exec(e, name, INSPECT)["output"]
    log(name + ":\n" + out)
    assert_contains(out, "vagrant 1000:1000", name + ": the SSH user has the folder owner's ids")
    assert_contains(out, "holders vagrant \n", name + ": nobody else has uid 1000")
    for line in out.split("\n"):
        f = line.split(" ")
        if f[0] == "other":
            assert_eq(f[2], f[3], name + ": the moved account " + f[1] + " owns its home directory")
            assert_ne(f[2].split(":")[0], "1000", name + ": " + f[1] + " is not left on the SSH user's uid")
    return out

env_reset(privileged = "yes")
proj = temp_dir("privids")
write_file(proj + "/from-host.txt", "hello\n")
machines = []
for name, candidates in DISTROS.items():
    machines.append(machine(name, box = pick_image(candidates), synced_folders = [folder(proj, "/vagrant")], provisioners = [
        shell("write", "#!/bin/sh\necho from-" + name + " > /vagrant/" + name + ".txt\n", privileged = False),
    ]))
env = env_put(machines, project = proj)
e = env["name"]
res = up(e)

for name in DISTROS:
    cfg = incus_query("/1.0/instances/" + status(e, name)["instance"] + "?recursion=1")["expanded_config"]
    assert_eq(cfg["security.privileged"], "true")
    check(e, name)
    assert_eq(sh("stat -c %u:%g " + proj + "/" + name + ".txt")["output"].strip(), "1000:1000", name + ": the SSH user wrote to the folder")

# What is said about the move goes in the operation's steps: the account that was moved. The ids are had
# everywhere, so there is no warning.
steps = "\n".join(res["steps"])
log(steps)
assert_contains(steps, "Moved ", "the move is reported:\n" + steps)
assert_not_contains(steps, "Warning", "no warning when every machine got the owner's uid:\n" + steps)

# A reboot, and then the first-boot run of cloud-init again, as when an instance is copied or its seed is
# changed: the default account exists already (it was only moved), so it is neither recreated at 1000 nor
# given the SSH user's ids back.
halt(e)
up(e)
for name in DISTROS:
    check(e, name)
ran_ci = []
for name in DISTROS:
    out = guest_exec(e, name, "if command -v cloud-init >/dev/null 2>&1; then cloud-init clean --logs && echo CLEANED; else echo NO-CLOUD-INIT; fi", check = False)["output"]
    if "CLEANED" in out:
        ran_ci.append(name)
log("cloud-init was reset on: " + ", ".join(ran_ci))
assert_true(len(ran_ci) > 0, "cloud-init is in at least one of the images")
halt(e)
up(e)
for name in DISTROS:
    check(e, name)
for name in ran_ci:
    out = guest_exec(e, name, "cloud-init status --wait >/dev/null 2>&1; test -e /var/lib/cloud/instance/boot-finished && echo RAN-AGAIN", check = False)["output"]
    assert_contains(out, "RAN-AGAIN", name + ": cloud-init ran again after being reset")
    check(e, name)

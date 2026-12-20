describe("A box made from a running machine, as the daemon does it on a real Incus (.agents/docs/design/box-from-environment.md): a snapshot of the machine is copied with no network, the copy has the machine's identity and keys taken out, and the box is published; a machine started from it has the files the person left (and the provisioner's), a machine-id and SSH host keys of its own. The machine itself is untouched, and the snapshot and the copy are gone.")
targets("podman")
requires("incus")

load("lib/spec.star", "machine", "shell")

env = env_put([machine("src", provisioners = [shell("mark", "#!/bin/sh\nmkdir -p /var/lib/e2e && echo packaged > /var/lib/e2e/mark\n")])])
e = env["name"]
up(e)

# What a person left in it, and what the machine is.
guest_exec(e, "src", "mkdir -p /root/work && echo my-work > /root/work/notes.txt && sync")
src_id = guest_exec(e, "src", "cat /etc/machine-id")["output"].strip()
assert_ne(src_id, "", "the machine has no id")
src_key = guest_exec(e, "src", "cat /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null || true", check = False)["output"].strip()

name = "e2e/live-" + RUN_ID
package(e, "src", name, live = True)

# The machine runs on, with its own id and keys, and nothing was left behind.
assert_eq(status(e, "src")["state"], "running")
assert_eq(guest_exec(e, "src", "cat /etc/machine-id")["output"].strip(), src_id, "the machine's own id changed")
inst = instance(e, "src")
assert_eq(sh("incus snapshot list '%s' --format csv" % inst, check = False)["output"].strip(), "", "the temporary snapshot was left")
assert_eq(sh("incus list --format csv -c n | grep -c '^wei-box-' || true")["output"].strip(), "0", "the temporary copy was left")

mine = [b for b in boxes() if b["name"] == name]
assert_eq(len(mine), 1, "the box is listed")
r = box_launch(mine[0]["id"], label = "fromlive")
e2 = r["environment"]
assert_eq(r["status"], "succeeded", str(r))

assert_contains(guest_exec(e2, e2, "cat /root/work/notes.txt")["output"], "my-work", "a file the person left is not in the box")
assert_contains(guest_exec(e2, e2, "cat /var/lib/e2e/mark")["output"], "packaged", "the provisioner's file is not in the box")
new_id = guest_exec(e2, e2, "cat /etc/machine-id")["output"].strip()
assert_ne(new_id, "", "the new machine has no id")
assert_ne(new_id, src_id, "the new machine has the machine's id")
if src_key != "":
    new_key = guest_exec(e2, e2, "cat /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null || true", check = False)["output"].strip()
    assert_ne(new_key, src_key, "the new machine has the machine's SSH host key")
destroy(e2)

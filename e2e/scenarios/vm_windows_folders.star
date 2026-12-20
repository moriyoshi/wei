describe("A Windows VM gets its synced folders as virtiofs shares that our agent mounts (virtiofs.exe, by the tag Incus gives the device): a file of the host is read in the guest, a file written in the guest shows on the host owned by the project's owner, a read-only folder refuses writes, and the folders are back after a reboot before the next provisioner runs. Needs the virtio-win folder driver and WinFsp in the image. Never run so far: no Windows image has been available (see docs/windows.md).")
targets("host")
requires("incus", "vm", "windows-image")

# What this checks that the unit tests can't: that the mount tag of Incus is the one the agent is given, that
# virtiofs.exe takes the options we pass, and that a folder as a mount point (and not only a drive letter) works.
# The first run on a real image decides; docs/windows.md says what to do when a part fails.

load("lib/spec.star", "machine", "shell", "folder")

box = windows_image()
box_add(box, type = "vm")

proj = temp_dir("winproj")
ro = temp_dir("winro")
write_file(proj + "/from-host.txt", "hello-from-host\n")
write_file(ro + "/ro.txt", "read-only\n")

env = env_put([machine("win", box = box, type = "vm", memory_mib = windows_memory_mib(), cpus = 2, boot_timeout_seconds = 1800,
    synced_folders = [folder(proj, "C:/vagrant"), folder(ro, "C:/ro", read_only = True)],
    provisioners = [
        shell("read", "Get-Content C:\\vagrant\\from-host.txt\nGet-Content C:\\ro\\ro.txt\n"),
        shell("reboots", "Write-Output before-reboot\n", reboot = True),
        shell("after", "Get-Content C:\\vagrant\\from-guest.txt\n"),
    ])], project = proj)
e = env["name"]
r = up(e)
assert_contains(op_output(r, machine = "win", provisioner = "read"), "hello-from-host")
assert_contains(op_output(r, machine = "win", provisioner = "read"), "read-only")
assert_contains(op_output(r, machine = "win", provisioner = "write"), "RO-DENIED")
assert_eq(read_file(proj + "/from-guest.txt").strip(), "hello-from-guest")
assert_eq(sh("stat -c %u:%g " + proj + "/from-guest.txt")["output"].strip(), sh("stat -c %u:%g " + proj)["output"].strip(), "a guest write is owned by the folder's owner")
assert_contains(op_output(r, machine = "win", provisioner = "after"), "hello-from-guest")

describe("A Windows VM boots, gets our agent through Incus's agent, has the agent drive and secure boot as its image needs, runs a PowerShell and a cmd provisioner as SYSTEM and as its user, gives a PowerShell terminal as that user, survives a reboot by a provisioner and is destroyed. Never run so far: no Windows image has been available (see docs/windows.md).")
targets("host")
requires("incus", "vm", "windows-image")

load("lib/spec.star", "machine", "shell")

# The image is named by WEI_E2E_WINDOWS_IMAGE and is already in this Incus.
# The memory comes from WEI_E2E_WINDOWS_MEMORY_MIB (default 2048): on AMD hosts under WSL a VM with
# 2816 MiB or more crashes in the firmware.
box = windows_image()
box_add(box, type = "vm")

env = env_put([machine("win", box = box, type = "vm", memory_mib = windows_memory_mib(), cpus = 2, boot_timeout_seconds = 1800, provisioners = [
    shell("ps", "Write-Output ('PS-' + (20 + 22))\n$PSVersionTable.PSVersion.Major\nwhoami\n"),
    shell("user", "whoami\n", privileged = False),
    shell("bat", "@echo off\r\necho BAT-OK\r\nver\r\n", interpreter = "cmd"),
    shell("reboots", "Write-Output before-reboot\n", reboot = True),
    shell("after", "Write-Output after-reboot\n"),
])])
e = env["name"]
r = up(e)
out = op_output(r, machine = "win", provisioner = "ps")
assert_contains(out, "PS-42")
assert_contains(out.lower(), "nt authority\\system")
assert_contains(op_output(r, machine = "win", provisioner = "user").lower(), "\\vagrant")
assert_contains(op_output(r, machine = "win", provisioner = "bat"), "BAT-OK")
assert_contains(op_output(r, machine = "win", provisioner = "after"), "after-reboot")

m = status(e, "win")
assert_eq(m["type"], "vm")
assert_true(m["agent"]["current"])
inst = incus_query("/1.0/instances/" + m["instance"])
assert_eq(inst["devices"]["provision-agent"]["source"], "agent:config")
assert_eq(inst["config"]["security.secureboot"], "false")

# The terminal is PowerShell as the machine's user, not SYSTEM.
t = terminal(e, "win", [
    ("send", "Write-Output ('READY-' + (20 + 22))\r"),
    ("expect", "READY-42"),
    ("send", "whoami\r"),
    ("expect", "\\vagrant"),
    ("send", "exit 7\r"),
    ("eof",),
], cols = 120, rows = 30)
assert_eq(t["exit_code"], 7)

halt(e)
up(e)
assert_eq(status(e, "win")["state"], "running")

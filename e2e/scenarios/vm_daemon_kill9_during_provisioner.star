describe("Killing the daemon with SIGKILL while a VM's provisioner runs, and letting systemd restart it, loses no output and does not run the provisioner twice.")
targets("host")
requires("incus", "vm", "internet", "daemon-control")

load("lib/resilience.star", "during_provisioner")
load("lib/spec.star", "VM")

during_provisioner(daemon_kill, **VM)

describe("Killing the daemon with SIGKILL while a provisioner runs, and letting systemd restart it, loses no output and does not run the provisioner twice.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/resilience.star", "during_provisioner")

during_provisioner(daemon_kill)

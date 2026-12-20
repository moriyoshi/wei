describe("Restarting the daemon while a provisioner runs loses no output and does not run the provisioner twice; a follower reconnects by itself.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/resilience.star", "during_provisioner")

during_provisioner(daemon_restart)

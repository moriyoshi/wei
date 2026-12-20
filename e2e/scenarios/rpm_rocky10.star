describe("A machine from Rocky Linux 10 (an RPM-based image): up with the vagrant user and passwordless sudo, host name, a fixed address on a private network, a synced folder with writes both ways, a shell provisioner that installs a package, ansible_local with install, a reboot during provisioning, sshd with wei ssh and plain ssh. Each feature is reported on its own line; the scenario fails with the table when any does not work.")
targets("podman", "host")
requires("incus", "internet")

load("lib/rpm.star", "check_rpm_guest")

check_rpm_guest("rocky10", ["images:rockylinux/10/cloud"], family = "dnf", net = 73)

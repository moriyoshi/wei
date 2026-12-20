describe("A machine from the newest Fedora (an RPM-based image): up with the vagrant user and passwordless sudo, host name, a fixed address on a private network, a synced folder with writes both ways, a shell provisioner that installs a package, ansible_local with install, a reboot during provisioning, sshd with wei ssh and plain ssh, and the desktop (D-Bus installed on request, a GTK program). Each feature is reported on its own line; the scenario fails with the table when any does not work.")
targets("podman", "host")
requires("incus", "internet")

load("lib/rpm.star", "check_rpm_guest")

check_rpm_guest("fedora", ["images:fedora/45/cloud", "images:fedora/44/cloud", "images:fedora/43/cloud"], family = "dnf", net = 71, desktop = True)
